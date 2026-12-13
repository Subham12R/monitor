package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUpdatesConfigAutoDerive(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "monitor.yaml")
	yaml := "versions:\n  enabled: true\n  file: /run/host/versions.json\n"
	if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Updates.Enabled {
		t.Errorf("Updates.Enabled = false, want true")
	}
	if cfg.Updates.File != "/run/host/updates.json" {
		t.Errorf("Updates.File = %q, want /run/host/updates.json", cfg.Updates.File)
	}
	hasUpdate, hasReboot := false, false
	for _, k := range cfg.Alerts.NotifyOn {
		if k == "update" {
			hasUpdate = true
		}
		if k == "reboot" {
			hasReboot = true
		}
	}
	if !hasUpdate || !hasReboot {
		t.Errorf("NotifyOn = %v, want update and reboot included", cfg.Alerts.NotifyOn)
	}
}
