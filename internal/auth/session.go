package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"
)

// Session is a signed-in admin. The token lives only in the cookie; the map is keyed
// by its SHA-256 so a memory dump does not hand out live tokens.
type Session struct {
	Token   string
	CSRF    string
	IP      string
	Expires time.Time
}

type Sessions struct {
	mu  sync.Mutex
	ttl time.Duration
	m   map[[32]byte]*Session
}

func NewSessions(ttl time.Duration) *Sessions {
	return &Sessions{ttl: ttl, m: map[[32]byte]*Session{}}
}

func (s *Sessions) TTL() time.Duration { return s.ttl }

func randToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *Sessions) Create(ip string) (*Session, error) {
	tok, err := randToken(32)
	if err != nil {
		return nil, err
	}
	csrf, err := randToken(32)
	if err != nil {
		return nil, err
	}
	sess := &Session{Token: tok, CSRF: csrf, IP: ip, Expires: time.Now().Add(s.ttl)}
	s.mu.Lock()
	s.m[sha256.Sum256([]byte(tok))] = sess
	s.mu.Unlock()
	return sess, nil
}

func (s *Sessions) Get(tok string) (*Session, bool) {
	if tok == "" {
		return nil, false
	}
	k := sha256.Sum256([]byte(tok))
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.m[k]
	if !ok {
		return nil, false
	}
	if time.Now().After(sess.Expires) {
		delete(s.m, k)
		return nil, false
	}
	return sess, true
}

func (s *Sessions) Delete(tok string) {
	s.mu.Lock()
	delete(s.m, sha256.Sum256([]byte(tok)))
	s.mu.Unlock()
}

// Sweep removes expired sessions.
func (s *Sessions) Sweep(now time.Time) {
	s.mu.Lock()
	for k, v := range s.m {
		if now.After(v.Expires) {
			delete(s.m, k)
		}
	}
	s.mu.Unlock()
}

// Limiter allows max attempts per window per key, then locks the key out.
type Limiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	lockout time.Duration
	m       map[string]*bucket
}

type bucket struct {
	hits        []time.Time
	lockedUntil time.Time
}

func NewLimiter(max int, window, lockout time.Duration) *Limiter {
	return &Limiter{max: max, window: window, lockout: lockout, m: map[string]*bucket{}}
}

// Attempt records an attempt and reports whether it may go ahead. With max=5 the
// sixth attempt inside the window starts the lockout.
func (l *Limiter) Attempt(key string, now time.Time) bool {
	ok, _ := l.Check(key, now)
	return ok
}

// Check is Attempt that also reports whether this attempt started a lockout.
func (l *Limiter) Check(key string, now time.Time) (ok, lockedNow bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.m[key]
	if b == nil {
		b = &bucket{}
		l.m[key] = b
	}
	if now.Before(b.lockedUntil) {
		return false, false
	}
	cut := now.Add(-l.window)
	i := 0
	for i < len(b.hits) && b.hits[i].Before(cut) {
		i++
	}
	b.hits = b.hits[i:]
	if len(b.hits) >= l.max {
		b.hits = nil
		b.lockedUntil = now.Add(l.lockout)
		return false, true
	}
	b.hits = append(b.hits, now)
	return true, false
}

func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

func (l *Limiter) Sweep(now time.Time) {
	l.mu.Lock()
	for k, b := range l.m {
		if now.After(b.lockedUntil) && (len(b.hits) == 0 || now.Sub(b.hits[len(b.hits)-1]) > l.window) {
			delete(l.m, k)
		}
	}
	l.mu.Unlock()
}
