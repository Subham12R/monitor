// Package web serves the dashboard, the JSON API and the login flow.
package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"monitor/internal/alert"
	"monitor/internal/auth"
	"monitor/internal/engine"
	"monitor/internal/store"
	"monitor/internal/updates"
	assets "monitor/web"
)

const cookieName = "__Host-monitor_session"

const genericLoginError = "Sign-in failed. Check your password and try again in a few minutes."

type Deps struct {
	Engine           *engine.Engine
	Store            *store.Store
	Updates          *updates.Reader
	Sessions         *auth.Sessions
	Limiter          *auth.Limiter
	Turnstile        *auth.Turnstile
	Access           *auth.Access // nil turns the JWT check off
	Alerts           *alert.Discord
	AdminHash        string
	TurnstileSiteKey string
	TrustCFIP        bool
	Groups           map[string]string
	Version          string
	Deployed         time.Time
}

type Server struct {
	Deps
	tmpl      *template.Template
	verifySem chan struct{}
	cssHash   string
	jsHash    string

	cacheMu sync.Mutex
	cacheAt time.Time
	spark   map[string][]store.Point
	daily   map[string][]store.Day
}

func hashAsset(name string) string {
	b, err := fs.ReadFile(assets.FS, name)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:10]
}

func New(d Deps) (*Server, error) {
	tmpl, err := template.ParseFS(assets.FS, "index.html", "login.html")
	if err != nil {
		return nil, err
	}
	// argon2id uses 64 MB per check; never run more than two at once.
	return &Server{
		Deps:      d,
		tmpl:      tmpl,
		verifySem: make(chan struct{}, 2),
		cssHash:   hashAsset("style.css"),
		jsHash:    hashAsset("app.js"),
	}, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.loginSubmit)
	mux.HandleFunc("GET /static/style.css", s.static) // the login page needs these before sign-in
	mux.HandleFunc("GET /static/logo.svg", s.static)
	mux.Handle("GET /static/", s.requireSession(http.HandlerFunc(s.static)))
	mux.Handle("GET /{$}", s.requireSession(http.HandlerFunc(s.index)))
	mux.Handle("GET /api/status", s.requireSession(http.HandlerFunc(s.apiStatus)))
	mux.Handle("GET /api/history", s.requireSession(http.HandlerFunc(s.apiHistory)))
	mux.Handle("GET /api/packages", s.requireSession(http.HandlerFunc(s.apiPackages)))
	mux.Handle("POST /api/updates/check", s.requireSession(http.HandlerFunc(s.apiUpdatesCheck)))
	mux.Handle("POST /logout", s.requireSession(http.HandlerFunc(s.logout)))
	mux.Handle("/", s.requireSession(http.NotFoundHandler()))

	var h http.Handler = mux
	if s.Access != nil {
		h = s.requireAccess(h)
	}
	// /healthz answers "ok" to the container healthcheck without a session or Access
	// JWT. It reveals nothing else, and Cloudflare Access still guards it at the edge.
	return securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("ok\n"))
			return
		}
		h.ServeHTTP(w, r)
	}))
}

func securityHeaders(next http.Handler) http.Handler {
	csp := strings.Join([]string{
		"default-src 'none'",
		"script-src 'self' https://challenges.cloudflare.com",
		"frame-src https://challenges.cloudflare.com",
		"style-src 'self'",
		"img-src 'self' data:",
		"connect-src 'self'",
		"form-action 'self'",
		"base-uri 'none'",
		"frame-ancestors 'none'",
	}, "; ")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("Cf-Access-Jwt-Assertion")
		if tok == "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if _, err := s.Access.Verify(r.Context(), tok); err != nil {
			slog.Warn("access jwt rejected", "ip", s.clientIP(r), "err", err)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type ctxKey struct{}

func (s *Server) currentSession(r *http.Request) (*auth.Session, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil, false
	}
	return s.Sessions.Get(c.Value)
}

func (s *Server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := s.currentSession(r)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, sess)))
	})
}

func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if s.TrustCFIP {
		if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); net.ParseIP(ip) != nil {
			return ip
		}
	}
	return host
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/static/")
	var expected string
	switch name {
	case "style.css":
		expected = s.cssHash
	case "app.js":
		expected = s.jsHash
	case "logo.svg":
	default:
		http.NotFound(w, r)
		return
	}
	if expected != "" && r.URL.Query().Get("v") == expected {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	http.ServeFileFS(w, r, assets.FS, name)
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	sess := r.Context().Value(ctxKey{}).(*auth.Session)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = s.tmpl.ExecuteTemplate(w, "index.html", map[string]any{
		"CSRF":    sess.CSRF,
		"Version": s.Version,
		"CSSHash": s.cssHash,
		"JSHash":  s.jsHash,
	})
}

// ---------- login / logout ----------

func (s *Server) renderLogin(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = s.tmpl.ExecuteTemplate(w, "login.html", map[string]any{
		"SiteKey": s.TurnstileSiteKey,
		"Error":   msg,
		"CSSHash": s.cssHash,
	})
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentSession(r); ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	s.renderLogin(w, http.StatusOK, "")
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	ip := s.clientIP(r)
	now := time.Now()
	fail := func(reason string) {
		slog.Warn("login failed", "ip", ip, "reason", reason)
		if err := s.Store.LogLogin(now, ip, false); err != nil {
			slog.Error("log login", "err", err)
		}
		s.renderLogin(w, http.StatusUnauthorized, genericLoginError)
	}
	if err := r.ParseForm(); err != nil {
		fail("bad form")
		return
	}
	if ok, lockedNow := s.Limiter.Check(ip, now); !ok {
		if lockedNow {
			s.Engine.Event(engine.EvLockout, "", "", "", "Sign-in locked for 15 min after repeated failures from "+ip)
		}
		fail("rate limited")
		return
	}
	if s.Turnstile.Enabled() {
		if err := s.Turnstile.Verify(r.Context(), r.PostFormValue("cf-turnstile-response"), ip); err != nil {
			fail(err.Error())
			return
		}
	}
	if !s.checkPassword(r.Context(), r.PostFormValue("password")) {
		fail("wrong password")
		return
	}
	s.Limiter.Reset(ip)
	known, _ := s.Store.KnownLoginIP(ip)
	if err := s.Store.LogLogin(now, ip, true); err != nil {
		slog.Error("log login", "err", err)
	}
	if old, ok := s.currentSession(r); ok {
		s.Sessions.Delete(old.Token)
	}
	sess, err := s.Sessions.Create(ip)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: sess.Token, Path: "/",
		MaxAge: int(s.Sessions.TTL().Seconds()), HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	slog.Info("login ok", "ip", ip, "new_ip", !known)
	msg := "Signed in from " + ip
	if !known {
		msg = "Signed in from a new IP: " + ip
	}
	if !known {
		s.Engine.Event(engine.EvLogin, "", "", "", msg)
	} else {
		s.Store.AddEvent(store.Event{TS: now.Unix(), Kind: engine.EvLogin, Message: msg})
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) checkPassword(ctx context.Context, pw string) bool {
	if pw == "" || len(pw) > 1024 {
		return false
	}
	select {
	case s.verifySem <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	defer func() { <-s.verifySem }()
	return auth.VerifyPassword(pw, s.AdminHash)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	sess := r.Context().Value(ctxKey{}).(*auth.Session)
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if subtle.ConstantTimeCompare([]byte(r.PostFormValue("csrf")), []byte(sess.CSRF)) != 1 {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	s.Sessions.Delete(sess.Token)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("encode json", "err", err)
	}
}
