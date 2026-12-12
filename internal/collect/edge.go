package collect

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"monitor/internal/config"
	"monitor/internal/model"
)

func fetch(ctx context.Context, client *http.Client, url string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", shortErr(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return string(body), nil
}

// ---------- Nginx stub_status ----------

type Nginx struct {
	targets []config.URLTarget
	client  *http.Client
	mu      sync.Mutex
	prev    map[string]reqSample
}

type reqSample struct {
	at  time.Time
	req float64
}

func NewNginx(targets []config.URLTarget) *Nginx {
	return &Nginx{targets: targets, client: &http.Client{}, prev: map[string]reqSample{}}
}

func (n *Nginx) Collect(ctx context.Context) []model.Result {
	return parallel(len(n.targets), 8, func(i int) model.Result {
		t := n.targets[i]
		r := model.NewResult("nginx:"+t.Name, model.KindNginx, t.Name)
		body, err := fetch(ctx, n.client, t.URL)
		if err != nil {
			r.Fail(err)
			return r
		}
		vals, err := parseStubStatus(body)
		if err != nil {
			r.Fail(err)
			return r
		}
		for k, v := range vals {
			r.Set(k, v)
		}
		now := time.Now()
		n.mu.Lock()
		if p, ok := n.prev[t.Name]; ok && vals["requests"] >= p.req {
			if dt := now.Sub(p.at).Seconds(); dt > 0 {
				r.Set("rps", (vals["requests"]-p.req)/dt)
			}
		}
		n.prev[t.Name] = reqSample{at: now, req: vals["requests"]}
		n.mu.Unlock()
		return r
	})
}

// parseStubStatus reads nginx's stub_status page:
//
//	Active connections: 2
//	server accepts handled requests
//	 10 10 31
//	Reading: 0 Writing: 1 Waiting: 1
func parseStubStatus(body string) (map[string]float64, error) {
	f := strings.Fields(body)
	out := map[string]float64{}
	num := func(i int) (float64, bool) {
		if i >= len(f) {
			return 0, false
		}
		v, err := strconv.ParseFloat(f[i], 64)
		return v, err == nil
	}
	for i, w := range f {
		switch w {
		case "connections:":
			if v, ok := num(i + 1); ok {
				out["active"] = v
			}
		case "requests":
			if v, ok := num(i + 3); ok {
				out["requests"] = v
			}
		case "Reading:", "Writing:", "Waiting:":
			if v, ok := num(i + 1); ok {
				out[strings.ToLower(strings.TrimSuffix(w, ":"))] = v
			}
		}
	}
	if _, ok := out["active"]; !ok {
		return nil, fmt.Errorf("not a stub_status page")
	}
	return out, nil
}

// ---------- LiveKit Prometheus metrics ----------

type LiveKit struct {
	targets []config.LiveKitTarget
	client  *http.Client
}

func NewLiveKit(targets []config.LiveKitTarget) *LiveKit {
	return &LiveKit{targets: targets, client: &http.Client{}}
}

func (l *LiveKit) Collect(ctx context.Context) []model.Result {
	return parallel(len(l.targets), 4, func(i int) model.Result {
		t := l.targets[i]
		r := model.NewResult("livekit:"+t.Name, model.KindLiveKit, t.Name)
		r.Limits["packet_loss_warn"] = t.PacketLossWarn
		body, err := fetch(ctx, l.client, t.URL)
		if err != nil {
			r.Fail(err)
			return r
		}
		m := parseProm(body)
		var missing []string
		for key, name := range map[string]string{
			"rooms": t.Metrics.Rooms, "participants": t.Metrics.Participants,
			"packet_loss": t.Metrics.PacketLoss, "jitter": t.Metrics.Jitter,
		} {
			if name == "" {
				continue
			}
			if v, ok := promValue(m, name); ok {
				r.Set(key, v)
			} else {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			r.Info["missing_metrics"] = strings.Join(missing, ", ")
		}
		return r
	})
}

// parseProm sums every series of each metric name, ignoring labels.
func parseProm(body string) map[string]float64 {
	out := map[string]float64{}
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		var name, rest string
		if i := strings.IndexByte(line, '{'); i >= 0 {
			j := strings.LastIndexByte(line, '}')
			if j < i {
				continue
			}
			name, rest = line[:i], line[j+1:]
		} else {
			name, rest, _ = strings.Cut(line, " ")
		}
		fs := strings.Fields(rest)
		if len(fs) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(fs[0], 64)
		if err != nil {
			continue
		}
		out[name] += v
	}
	return out
}

// promValue returns a gauge/counter, or a histogram's mean from _sum/_count.
func promValue(m map[string]float64, name string) (float64, bool) {
	if v, ok := m[name]; ok {
		return v, true
	}
	sum, ok1 := m[name+"_sum"]
	cnt, ok2 := m[name+"_count"]
	if ok1 && ok2 && cnt > 0 {
		return sum / cnt, true
	}
	return 0, false
}

// ---------- TLS certificate expiry ----------

type TLSCheck struct {
	cfg   config.TLSConfig
	mu    sync.Mutex
	cache map[string]tlsCached
}

type tlsCached struct {
	at time.Time
	r  model.Result
}

func NewTLS(cfg config.TLSConfig) *TLSCheck {
	if cfg.CheckEvery <= 0 {
		cfg.CheckEvery = time.Hour
	}
	return &TLSCheck{cfg: cfg, cache: map[string]tlsCached{}}
}

func (t *TLSCheck) Collect(ctx context.Context) []model.Result {
	return parallel(len(t.cfg.Domains), 8, func(i int) model.Result {
		domain := t.cfg.Domains[i]
		t.mu.Lock()
		c, ok := t.cache[domain]
		t.mu.Unlock()
		// Certificates change rarely: recheck hourly, or every 5 min after a failure.
		if ok && (c.r.Up && time.Since(c.at) < t.cfg.CheckEvery || !c.r.Up && time.Since(c.at) < 5*time.Minute) {
			return c.r
		}
		r := t.check(ctx, domain)
		t.mu.Lock()
		t.cache[domain] = tlsCached{at: time.Now(), r: r}
		t.mu.Unlock()
		return r
	})
}

func (t *TLSCheck) check(ctx context.Context, domain string) model.Result {
	r := model.NewResult("tls:"+domain, model.KindTLS, domain)
	r.Limits["warn_days"] = float64(t.cfg.WarnDays)
	r.Limits["crit_days"] = float64(t.cfg.CritDays)
	if t.cfg.RequirePQ {
		r.Limits["require_pq"] = 1
	}
	host, port, err := net.SplitHostPort(domain)
	if err != nil {
		host, port = domain, "443"
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// A nil CurvePreferences keeps Go's defaults, which offer the hybrid
	// post-quantum X25519MLKEM768 key exchange first; the server's pick tells us
	// whether it supports it.
	d := tls.Dialer{NetDialer: &net.Dialer{}, Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}
	start := time.Now()
	conn, err := d.DialContext(cctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		r.Fail(shortErr(err))
		return r
	}
	defer conn.Close()
	r.Set("handshake_ms", float64(time.Since(start).Microseconds())/1000)
	if !TLSDetails(&r, conn.(*tls.Conn).ConnectionState()) {
		r.Fail(fmt.Errorf("no certificate"))
	}
	return r
}

// TLSDetails records protocol, cipher, key exchange (post-quantum or not) and
// certificate facts from a finished handshake. It reports false without a certificate.
func TLSDetails(r *model.Result, st tls.ConnectionState) bool {
	r.Info["tls_version"] = tls.VersionName(st.Version)
	r.Info["cipher"] = tls.CipherSuiteName(st.CipherSuite)
	if st.CurveID != 0 {
		kx := st.CurveID.String()
		r.Info["key_exchange"] = kx
		if IsPostQuantum(st.CurveID) {
			r.Info["post_quantum"] = "yes"
		} else {
			r.Info["post_quantum"] = "no"
		}
	}
	if len(st.OCSPResponse) > 0 {
		r.Info["ocsp_stapled"] = "yes"
	}
	if len(st.PeerCertificates) == 0 {
		return false
	}
	leaf := st.PeerCertificates[0]
	r.Set("days_left", time.Until(leaf.NotAfter).Hours()/24)
	r.Set("chain_len", float64(len(st.PeerCertificates)))
	r.Info["expires"] = leaf.NotAfter.UTC().Format(time.RFC3339)
	r.Info["issued"] = leaf.NotBefore.UTC().Format(time.RFC3339)
	r.Info["issuer"] = firstNonEmpty(leaf.Issuer.CommonName, strings.Join(leaf.Issuer.Organization, ", "))
	r.Info["subject"] = leaf.Subject.CommonName
	r.Info["key"] = keyDesc(leaf)
	r.Info["signature"] = leaf.SignatureAlgorithm.String()
	if n := len(leaf.DNSNames); n > 0 {
		names := leaf.DNSNames
		if n > 6 {
			names = append(names[:6:6], fmt.Sprintf("+%d more", n-6))
		}
		r.Info["names"] = strings.Join(names, ", ")
	}
	return true
}

// IsPostQuantum reports whether a negotiated key exchange is a hybrid ML-KEM group.
func IsPostQuantum(id tls.CurveID) bool {
	return strings.Contains(strings.ToUpper(id.String()), "MLKEM")
}

func keyDesc(c *x509.Certificate) string {
	switch k := c.PublicKey.(type) {
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", k.N.BitLen())
	case *ecdsa.PublicKey:
		return "ECDSA " + k.Curve.Params().Name
	case ed25519.PublicKey:
		return "Ed25519"
	}
	return c.PublicKeyAlgorithm.String()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
