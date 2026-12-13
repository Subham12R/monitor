package updates

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMissingFileReturnsUnavailableWithEmptySlices(t *testing.T) {
	r := New(filepath.Join(t.TempDir(), "missing.json"), "")
	sum := r.Summary()
	if sum.Available {
		t.Fatalf("Available = true, want false")
	}
	if sum.CanCheck {
		t.Fatalf("CanCheck = true, want false")
	}
	if sum.Packages == nil || sum.Images == nil || sum.History == nil || sum.Errors == nil || sum.Reasons == nil {
		t.Fatalf("expected non-nil empty slices in %+v", sum)
	}
}

func TestLoadSortAndAllPackages(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "updates.json")

	hist := make([]Change, 60)
	for i := range hist {
		hist[i] = Change{TS: int64(1000 - i), Group: "packages", Name: fmt.Sprintf("p%02d", i), Old: "1.0", New: "1.1"}
	}

	raw := RawReport{
		Checked: 1700000000,
		Request: 50,
		Reboot:  true,
		Reasons: []string{"linux-image-6.8"},
		Kernel:  "6.8.0-45-generic",
		Indexes: 1699999000,
		Packages: map[string]RawPackage{
			"vim":     {Version: "9.0"},
			"curl":    {Version: "8.0", Update: "8.1", Security: true},
			"git":     {Version: "2.40", Update: "2.41"},
			"systemd": {Version: "255", Update: "256", Held: true},
			"openssl": {Version: "3.0", Update: "3.1", Security: true, Held: true},
		},
		Images: map[string]RawImage{
			"web":   {Ref: "nginx:latest", Version: "sha256:1111222233334444", Status: "Current", Checked: 1700000000},
			"api":   {Ref: "ghcr.io/a/b:latest", Version: "sha256:aaaabbbbccccdddd", Status: "Tag changed", Update: "sha256:eeeeffff00001111", Checked: 1700000000},
			"db":    {Ref: "postgres:16", Version: "sha256:9999888877776666", Status: "Unavailable", Checked: 1700000000},
			"redis": {Ref: "redis@sha256:1234", Version: "sha256:5555666677778888", Status: "Pinned"},
		},
		History: hist,
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}

	r := New(path, filepath.Join(dir, "check"))
	sum := r.Summary()
	if !sum.Available || !sum.CanCheck || !sum.Reboot {
		t.Fatalf("unexpected flags: %+v", sum)
	}
	if sum.PackagesTotal != 5 || sum.PackagesUpgradable != 4 || sum.PackagesSecurity != 2 || sum.PackagesHeld != 2 {
		t.Fatalf("unexpected counts: %+v", sum)
	}
	if len(sum.Packages) != 4 {
		t.Fatalf("upgradable len = %d, want 4", len(sum.Packages))
	}
	wantPkgOrder := []string{"curl", "openssl", "git", "systemd"}
	for i, want := range wantPkgOrder {
		if sum.Packages[i].Name != want {
			t.Errorf("upgradable[%d] = %q, want %q", i, sum.Packages[i].Name, want)
		}
	}
	if sum.ImagesTotal != 4 || sum.ImagesChanged != 1 || sum.ImagesUnavailable != 1 {
		t.Fatalf("unexpected image counts: %+v", sum)
	}
	wantImgOrder := []string{"api", "db", "web", "redis"}
	for i, want := range wantImgOrder {
		if sum.Images[i].Container != want {
			t.Errorf("images[%d] = %q, want %q", i, sum.Images[i].Container, want)
		}
	}
	if sum.Images[0].Version != "aaaabbbbcccc" || sum.Images[0].Update != "eeeeffff0000" {
		t.Errorf("short digest formatting: %+v", sum.Images[0])
	}
	if len(sum.History) != maxSummaryHist {
		t.Errorf("history len = %d, want %d", len(sum.History), maxSummaryHist)
	}

	all, _ := r.AllPackages()
	if len(all) != 5 || all[4].Name != "vim" {
		t.Errorf("AllPackages = %+v", all)
	}
}

func TestCacheReloadAndRequestCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "updates.json")
	req := filepath.Join(dir, "check")
	if err := os.WriteFile(req, nil, 0o622); err != nil {
		t.Fatal(err)
	}

	writeReport := func(reqStamp int64, kernel string) {
		raw := RawReport{Checked: 100, Request: reqStamp, Kernel: kernel}
		b, _ := json.Marshal(raw)
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeReport(0, "6.8.0-1")
	r := New(path, req)
	if s := r.Summary(); s.Kernel != "6.8.0-1" {
		t.Fatalf("kernel = %q", s.Kernel)
	}

	stamp, err := r.RequestCheck()
	if err != nil {
		t.Fatalf("RequestCheck: %v", err)
	}
	if stamp <= 0 {
		t.Fatalf("stamp = %d, want > 0", stamp)
	}
	st, err := os.Stat(req)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() != 0 {
		t.Errorf("signal file size = %d, want 0", st.Size())
	}

	if s := r.Summary(); !s.PendingCheck {
		t.Errorf("PendingCheck = false, want true")
	}

	// Rate limit on immediate repeat.
	if _, err := r.RequestCheck(); !errors.Is(err, ErrRateLimited) {
		t.Errorf("second RequestCheck err = %v, want ErrRateLimited", err)
	}

	// Ensure mtime changes on fast filesystems.
	time.Sleep(10 * time.Millisecond)
	writeReport(stamp, "6.8.0-2-extra-len")
	s := r.Summary()
	if s.Kernel != "6.8.0-2-extra-len" {
		t.Errorf("reloaded kernel = %q", s.Kernel)
	}
	if s.PendingCheck {
		t.Errorf("PendingCheck = true after request matched, want false")
	}
}
