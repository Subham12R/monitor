package collect

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDockerUsage(t *testing.T) {
	samples := []string{
		`{"read":"2026-01-01T00:00:00Z","networks":{"eth0":{"rx_bytes":100,"tx_bytes":25}},"blkio_stats":{"io_service_bytes_recursive":[{"op":"Read","value":10},{"op":"Write","value":100}]}}`,
		`{"read":"2026-01-01T00:00:02Z","networks":{"eth0":{"rx_bytes":150,"tx_bytes":25},"eth1":{"rx_bytes":10,"tx_bytes":20}},"blkio_stats":{"io_service_bytes_recursive":[{"op":"Read","value":50},{"op":"Read","value":20},{"op":"Write","value":100},{"op":"Total","value":170}]},"memory_stats":{"usage":2097152,"limit":4194304,"stats":{"inactive_file":1048576}},"pids_stats":{"current":8}}`,
		`{"read":"2026-01-01T00:00:03Z","networks":{"eth0":{"rx_bytes":1,"tx_bytes":1}}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/containers/json":
			fmt.Fprint(w, `[{"Id":"abc","State":"running"}]`)
		case "/containers/abc/json":
			fmt.Fprint(w, "{}")
		case "/containers/abc/stats":
			fmt.Fprint(w, samples[0])
			samples = samples[1:]
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	d, err := NewDocker(srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		m := d.Collect(t.Context())[0].Metrics
		if i == 1 {
			for key, want := range map[string]float64{"net_in_bps": 30, "net_out_bps": 10, "disk_read_bps": 30, "disk_write_bps": 0, "pids": 8, "mem_mb": 1, "mem_limit_mb": 4, "mem_pct": 25} {
				if got, ok := m[key]; !ok || got != want {
					t.Errorf("%s: got %v, want %v", key, m, want)
				}
			}
		} else {
			for _, key := range []string{"net_in_bps", "net_out_bps", "disk_read_bps", "disk_write_bps", "pids"} {
				if _, ok := m[key]; ok {
					t.Errorf("sample %d: unexpected %s", i, key)
				}
			}
		}
	}
}
