package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ---------- Turnstile ----------

const turnstileURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

type Turnstile struct {
	secret string
	client *http.Client
}

func NewTurnstile(secret string) *Turnstile {
	return &Turnstile{secret: secret, client: &http.Client{Timeout: 10 * time.Second}}
}

func (t *Turnstile) Enabled() bool { return t.secret != "" }

// Verify checks a widget token with Cloudflare's siteverify endpoint.
func (t *Turnstile) Verify(ctx context.Context, token, ip string) error {
	if token == "" {
		return errors.New("missing turnstile token")
	}
	if len(token) > 2048 {
		return errors.New("turnstile token too long")
	}
	form := url.Values{"secret": {t.secret}, "response": {token}}
	if ip != "" {
		form.Set("remoteip", ip)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, turnstileURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("turnstile: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		Success bool     `json:"success"`
		Codes   []string `json:"error-codes"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return fmt.Errorf("turnstile: %w", err)
	}
	if !out.Success {
		return fmt.Errorf("turnstile rejected: %v", out.Codes)
	}
	return nil
}

// ---------- Cloudflare Access JWT ----------

// Access verifies the Cf-Access-Jwt-Assertion header (RS256) against the team's
// public keys at https://<team>.cloudflareaccess.com/cdn-cgi/access/certs.
type Access struct {
	issuer   string
	certsURL string
	aud      string
	client   *http.Client

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
}

func NewAccess(teamDomain, aud string) *Access {
	team := strings.TrimSuffix(strings.TrimPrefix(teamDomain, "https://"), "/")
	return &Access{
		issuer:   "https://" + team,
		certsURL: "https://" + team + "/cdn-cgi/access/certs",
		aud:      aud,
		client:   &http.Client{Timeout: 5 * time.Second},
		keys:     map[string]*rsa.PublicKey{},
	}
}

var b64url = base64.RawURLEncoding

// Verify returns the signed-in email when the token is valid.
func (a *Access) Verify(ctx context.Context, token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("malformed jwt")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodeSegment(parts[0], &hdr); err != nil {
		return "", err
	}
	if hdr.Alg != "RS256" {
		return "", fmt.Errorf("unexpected alg %q", hdr.Alg)
	}
	key, err := a.key(ctx, hdr.Kid)
	if err != nil {
		return "", err
	}
	sig, err := b64url.DecodeString(parts[2])
	if err != nil {
		return "", errors.New("bad signature encoding")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig); err != nil {
		return "", errors.New("bad signature")
	}
	var c struct {
		Aud   json.RawMessage `json:"aud"`
		Iss   string          `json:"iss"`
		Exp   float64         `json:"exp"`
		Nbf   float64         `json:"nbf"`
		Email string          `json:"email"`
	}
	if err := decodeSegment(parts[1], &c); err != nil {
		return "", err
	}
	now := float64(time.Now().Unix())
	const leeway = 60
	if c.Iss != a.issuer {
		return "", fmt.Errorf("unexpected issuer %q", c.Iss)
	}
	if c.Exp == 0 || now > c.Exp+leeway {
		return "", errors.New("token expired")
	}
	if c.Nbf != 0 && now+leeway < c.Nbf {
		return "", errors.New("token not yet valid")
	}
	if !audContains(c.Aud, a.aud) {
		return "", errors.New("audience mismatch")
	}
	return c.Email, nil
}

func decodeSegment(seg string, out any) error {
	raw, err := b64url.DecodeString(seg)
	if err != nil {
		return errors.New("bad jwt encoding")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("bad jwt json")
	}
	return nil
}

func audContains(raw json.RawMessage, want string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == want
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		for _, a := range many {
			if a == want {
				return true
			}
		}
	}
	return false
}

func (a *Access) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k, ok := a.keys[kid]
	age := time.Since(a.fetched)
	if ok && age < time.Hour {
		return k, nil
	}
	// Unknown kid: refetch at most once a minute (keys rotate), never per request.
	if !ok && !a.fetched.IsZero() && age < time.Minute {
		return nil, fmt.Errorf("unknown key id %q", kid)
	}
	if err := a.refresh(ctx); err != nil {
		if ok {
			return k, nil // keep serving with the cached key if Cloudflare is briefly unreachable
		}
		return nil, err
	}
	if k, ok = a.keys[kid]; !ok {
		return nil, fmt.Errorf("unknown key id %q", kid)
	}
	return k, nil
}

func (a *Access) refresh(ctx context.Context) error {
	a.fetched = time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.certsURL, nil)
	if err != nil {
		return err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch access certs: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch access certs: %s", resp.Status)
	}
	var set struct {
		Keys []struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set); err != nil {
		return err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" {
			continue
		}
		n, err1 := b64url.DecodeString(k.N)
		e, err2 := b64url.DecodeString(k.E)
		if err1 != nil || err2 != nil {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if len(keys) == 0 {
		return errors.New("no RSA keys in access certs")
	}
	a.keys = keys
	return nil
}
