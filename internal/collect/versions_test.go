package collect

import (
	"os"
	"path/filepath"
	"testing"

	"monitor/internal/config"
)

func TestUbuntuPackageSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "versions.json")
	snapshot := `{"nginx":"nginx/1.24.0","nginx_deb":"1.24.0-2ubuntu7.21","nginx_candidate":"1.24.0-2ubuntu7.21","python":"Python 3.12.3","python_deb":"3.12.3-1ubuntu0.17","python_candidate":"3.12.3-1ubuntu0.18","node":"v22.23.1"}`
	if err := os.WriteFile(path, []byte(snapshot), 0600); err != nil {
		t.Fatal(err)
	}
	v := NewVersions(config.VersionsConfig{File: path, Commands: config.DefaultVersionCommands}, nil)
	seen := map[string]map[string]string{}
	for _, r := range v.Collect(t.Context()) {
		seen[r.Name] = r.Info
	}
	if n := seen["nginx"]; n["source"] != "Ubuntu APT" || n["latest"] != "1.24.0-2ubuntu7.21" || n["update"] != "" {
		t.Errorf("nginx: %v", n)
	}
	if p := seen["python"]; p["update"] != "3.12.3-1ubuntu0.18" {
		t.Errorf("python: %v", p)
	}
	if n := seen["node"]; n["version"] != "22.23.1" || n["source"] != "" {
		t.Errorf("node: %v", n)
	}
}
