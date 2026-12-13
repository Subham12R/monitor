package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"monitor/internal/alert"
	"monitor/internal/store"
	"monitor/internal/updates"
)

func TestCheckUpdatesTransitionsAndBaseline(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "monitor.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	updPath := filepath.Join(dir, "updates.json")
	writeReport := func(r updates.RawReport) {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(updPath, b, 0o600); err != nil {
			t.Fatal(err)
		}
		// Ensure mtime differs across rapid writes in tests.
		now := time.Now().Add(time.Second)
		_ = os.Chtimes(updPath, now, now)
	}

	writeReport(updates.RawReport{
		Checked: 100,
		Reboot:  false,
		Packages: map[string]updates.RawPackage{
			"curl": {Version: "8.0", Update: "8.1", Security: true},
		},
		Images: map[string]updates.RawImage{
			"web": {Ref: "nginx:latest", Version: "sha256:111", Status: "Current"},
		},
	})

	rdr := updates.New(updPath, "")
	eng := New(nil, st, alert.NewDiscord("", time.Minute), []string{"update", "reboot"}, 15*time.Second, 7*24*time.Hour)
	eng.SetUpdates(rdr)

	// 1. First call records baseline without emitting events.
	eng.checkUpdates()
	evs, err := st.RecentEvents(50)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 0 {
		t.Fatalf("expected 0 baseline events, got %+v", evs)
	}

	// 2. Unchanged checked timestamp emits nothing.
	eng.checkUpdates()
	evs, _ = st.RecentEvents(50)
	if len(evs) != 0 {
		t.Fatalf("expected 0 events when checked unchanged, got %+v", evs)
	}

	// 3. New security update, regular update, Docker image update, and reboot required.
	time.Sleep(15 * time.Millisecond)
	writeReport(updates.RawReport{
		Checked: 200,
		Reboot:  true,
		Reasons: []string{"linux-image-6.8", "libc6"},
		Packages: map[string]updates.RawPackage{
			"curl":    {Version: "8.0", Update: "8.1", Security: true},
			"openssl": {Version: "3.0", Update: "3.1", Security: true},
			"git":     {Version: "2.40", Update: "2.41"},
			"heldpkg": {Version: "1.0", Update: "1.1", Held: true},
		},
		Images: map[string]updates.RawImage{
			"web": {Ref: "nginx:latest", Version: "sha256:111", Status: "Tag changed", Update: "sha256:222"},
		},
	})
	eng.checkUpdates()

	evs, err = st.RecentEvents(50)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 4 {
		t.Fatalf("expected 4 events, got %d: %+v", len(evs), evs)
	}
	byTarget := map[string]store.Event{}
	for _, ev := range evs {
		byTarget[ev.Target] = ev
	}
	if e := byTarget["updates:security"]; e.Kind != EvUpdate || !strings.Contains(e.Message, "openssl") || strings.Contains(e.Message, "curl") {
		t.Errorf("security event = %+v", e)
	}
	if e := byTarget["updates:packages"]; e.Kind != EvUpdate || !strings.Contains(e.Message, "git") || strings.Contains(e.Message, "heldpkg") {
		t.Errorf("packages event = %+v", e)
	}
	if e := byTarget["updates:images"]; e.Kind != EvUpdate || !strings.Contains(e.Message, "web (nginx:latest)") {
		t.Errorf("images event = %+v", e)
	}
	if e := byTarget["updates:reboot"]; e.Kind != EvReboot || !strings.Contains(e.Message, "Ubuntu reboot required") {
		t.Errorf("reboot event = %+v", e)
	}

	// 4. Reboot cleared emits green reboot completion event; unchanged items do not re-emit.
	time.Sleep(15 * time.Millisecond)
	writeReport(updates.RawReport{
		Checked: 300,
		Reboot:  false,
		Packages: map[string]updates.RawPackage{
			"curl":    {Version: "8.0", Update: "8.1", Security: true},
			"openssl": {Version: "3.0", Update: "3.1", Security: true},
			"git":     {Version: "2.40", Update: "2.41"},
		},
		Images: map[string]updates.RawImage{
			"web": {Ref: "nginx:latest", Version: "sha256:111", Status: "Tag changed", Update: "sha256:222"},
		},
	})
	eng.checkUpdates()
	evs, _ = st.RecentEvents(50)
	if len(evs) != 5 {
		t.Fatalf("expected 5 total events, got %d: %+v", len(evs), evs)
	}
	if evs[0].Kind != EvReboot || evs[0].Level != "green" {
		t.Errorf("latest event = %+v, want green EvReboot", evs[0])
	}
}
