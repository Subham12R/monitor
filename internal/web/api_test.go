package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"monitor/internal/alert"
	"monitor/internal/auth"
	"monitor/internal/engine"
	"monitor/internal/store"
	"monitor/internal/updates"
)

func TestUpdatesAPIEndpoints(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "monitor.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	updPath := filepath.Join(dir, "updates.json")
	reqPath := filepath.Join(dir, "check")
	if err := os.WriteFile(reqPath, nil, 0o622); err != nil {
		t.Fatal(err)
	}
	raw := updates.RawReport{
		Checked: 1700000000,
		Reboot:  true,
		Reasons: []string{"linux-image-6.8"},
		Kernel:  "6.8.0-45-generic",
		Packages: map[string]updates.RawPackage{
			"curl": {Version: "8.0", Update: "8.1", Security: true},
			"bash": {Version: "5.2"},
		},
		Images: map[string]updates.RawImage{
			"web": {Ref: "nginx:latest", Version: "sha256:111122223333", Status: "Tag changed", Update: "sha256:aaaabbbbcccc"},
		},
	}
	b, _ := json.Marshal(raw)
	if err := os.WriteFile(updPath, b, 0o600); err != nil {
		t.Fatal(err)
	}

	rdr := updates.New(updPath, reqPath)
	eng := engine.New(nil, st, alert.NewDiscord("", time.Minute), nil, 15*time.Second, 7*24*time.Hour)
	eng.SetUpdates(rdr)
	sessions := auth.NewSessions(time.Hour)
	sess, err := sessions.Create("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	srv, err := New(Deps{
		Engine:   eng,
		Store:    st,
		Updates:  rdr,
		Sessions: sessions,
		Version:  "test",
		Deployed: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	cookie := &http.Cookie{Name: cookieName, Value: sess.Token}

	// 1. GET /api/status includes updates summary.
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/status = %d: %s", rec.Code, rec.Body.String())
	}
	var statusResp struct {
		Updates *updates.Summary `json:"updates"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &statusResp); err != nil {
		t.Fatal(err)
	}
	if statusResp.Updates == nil || !statusResp.Updates.Available || !statusResp.Updates.Reboot || statusResp.Updates.PackagesSecurity != 1 {
		t.Fatalf("unexpected updates summary: %+v", statusResp.Updates)
	}

	// 2. GET /api/packages returns all installed packages.
	req = httptest.NewRequest(http.MethodGet, "/api/packages", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/packages = %d: %s", rec.Code, rec.Body.String())
	}
	var pkgResp struct {
		Available bool              `json:"available"`
		Total     int               `json:"total"`
		Packages  []updates.Package `json:"packages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pkgResp); err != nil {
		t.Fatal(err)
	}
	if !pkgResp.Available || pkgResp.Total != 2 || len(pkgResp.Packages) != 2 {
		t.Fatalf("unexpected packages response: %+v", pkgResp)
	}

	// 3. POST /api/updates/check rejects missing/wrong CSRF.
	req = httptest.NewRequest(http.MethodPost, "/api/updates/check", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/updates/check without CSRF = %d, want 403", rec.Code)
	}

	// 4. POST /api/updates/check succeeds with valid X-CSRF-Token.
	req = httptest.NewRequest(http.MethodPost, "/api/updates/check", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", sess.CSRF)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/updates/check = %d: %s", rec.Code, rec.Body.String())
	}
	var chkResp struct {
		OK        bool  `json:"ok"`
		Requested int64 `json:"requested"`
		Queued    bool  `json:"queued"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &chkResp); err != nil {
		t.Fatal(err)
	}
	if !chkResp.OK || !chkResp.Queued || chkResp.Requested <= 0 {
		t.Fatalf("unexpected check response: %+v", chkResp)
	}

	// 5. Immediate repeat is rate-limited (429).
	req = httptest.NewRequest(http.MethodPost, "/api/updates/check", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", sess.CSRF)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("repeat POST /api/updates/check = %d, want 429", rec.Code)
	}
}

func TestStaticAssetCacheBusting(t *testing.T) {
	sessions := auth.NewSessions(time.Hour)
	sess, err := sessions.Create("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(Deps{
		Sessions: sessions,
		Version:  "latest",
		Deployed: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	cookie := &http.Cookie{Name: cookieName, Value: sess.Token}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d", rec.Code)
	}
	body := rec.Body.String()
	cssRe := regexp.MustCompile(`/static/style\.css\?v=([0-9a-f]{10})`)
	jsRe := regexp.MustCompile(`/static/app\.js\?v=([0-9a-f]{10})`)
	cssMatch := cssRe.FindStringSubmatch(body)
	jsMatch := jsRe.FindStringSubmatch(body)
	if cssMatch == nil || jsMatch == nil {
		t.Fatalf("expected 10-hex cache-busted asset URLs in index.html, got:\n%s", body)
	}

	// Valid hash gets immutable caching.
	req = httptest.NewRequest(http.MethodGet, "/static/app.js?v="+jsMatch[1], nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/app.js?v=%s = %d", jsMatch[1], rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("Cache-Control with matching hash = %q, want immutable", cc)
	}

	// Missing or mismatched version gets no-store.
	for _, target := range []string{"/static/app.js", "/static/app.js?v=latest", "/static/style.css?v=wrong"} {
		req = httptest.NewRequest(http.MethodGet, target, nil)
		req.AddCookie(cookie)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", target, rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control for %s = %q, want no-store", target, cc)
		}
	}
}
