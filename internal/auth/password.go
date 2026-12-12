// Package auth holds password hashing, sessions, rate limiting, Turnstile and
// Cloudflare Access JWT verification.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// argon2id parameters from the plan: 64 MB, 3 iterations, parallelism 2, 16-byte salt.
const (
	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
	saltLen      = 16
)

var b64 = base64.RawStdEncoding

// HashPassword returns a PHC-format argon2id hash.
func HashPassword(pw string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

type params struct {
	m, t uint32
	p    uint8
	salt []byte
	key  []byte
}

func parse(encoded string) (params, error) {
	var ps params
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return ps, errors.New("not an argon2id hash")
	}
	var v int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &v); err != nil || v != argon2.Version {
		return ps, errors.New("unsupported argon2 version")
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &ps.m, &ps.t, &ps.p); err != nil {
		return ps, errors.New("bad argon2 parameters")
	}
	if ps.m < 8*1024 || ps.t < 1 || ps.p < 1 {
		return ps, errors.New("argon2 parameters too weak")
	}
	var err error
	if ps.salt, err = b64.DecodeString(parts[4]); err != nil || len(ps.salt) < 8 {
		return ps, errors.New("bad salt")
	}
	if ps.key, err = b64.DecodeString(parts[5]); err != nil || len(ps.key) < 16 {
		return ps, errors.New("bad key")
	}
	return ps, nil
}

// CheckHash validates the format of a stored hash (used at startup).
func CheckHash(encoded string) error {
	if encoded == "" {
		return errors.New("not set")
	}
	_, err := parse(encoded)
	return err
}

// VerifyPassword derives the key for pw and compares it in constant time.
func VerifyPassword(pw, encoded string) bool {
	ps, err := parse(encoded)
	if err != nil {
		return false
	}
	got := argon2.IDKey([]byte(pw), ps.salt, ps.t, ps.m, ps.p, uint32(len(ps.key)))
	return subtle.ConstantTimeCompare(got, ps.key) == 1
}
