package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"monitor/internal/model"
)

// Docker talks to the Docker Engine API over plain HTTP. In production that is the
// read-only docker-socket-proxy (CONTAINERS=1, INFO=1); for local runs it can be the socket.
// Containers named in exclude, or labelled monitor.ignore=true, are skipped.
type Docker struct {
	base    string
	client  *http.Client
	exclude map[string]bool

	mu   sync.Mutex
	prev map[string]dockerSample
}

type dockerSample struct {
	total, system uint64
	read          time.Time
	counters      map[string]uint64
}

func NewDocker(endpoint string, exclude []string) (*Docker, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("docker endpoint: %w", err)
	}
	tr := &http.Transport{MaxIdleConns: 16, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second}
	d := &Docker{
		client:  &http.Client{Transport: tr, Timeout: 10 * time.Second},
		exclude: map[string]bool{},
		prev:    map[string]dockerSample{},
	}
	for _, n := range exclude {
		d.exclude[n] = true
	}
	switch u.Scheme {
	case "unix":
		path := u.Path
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dl net.Dialer
			return dl.DialContext(ctx, "unix", path)
		}
		d.base = "http://docker"
	case "tcp", "http":
		d.base = "http://" + u.Host
	default:
		return nil, fmt.Errorf("docker endpoint %q: use unix:///path or tcp://host:port", endpoint)
	}
	return d, nil
}

type dockerContainer struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Image  string            `json:"Image"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
}

type dockerInspect struct {
	RestartCount int `json:"RestartCount"`
	State        struct {
		Status   string `json:"Status"`
		ExitCode int    `json:"ExitCode"`
		Health   *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
}

type dockerStats struct {
	Read     time.Time `json:"read"`
	Networks map[string]struct {
		Rx uint64 `json:"rx_bytes"`
		Tx uint64 `json:"tx_bytes"`
	} `json:"networks"`
	Block struct {
		Bytes []struct {
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
	Pids struct {
		Current *uint64 `json:"current"`
	} `json:"pids_stats"`

	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs  int    `json:"online_cpus"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

func (d *Docker) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+path, nil)
	if err != nil {
		return err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return shortErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("docker API %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}

func (d *Docker) Collect(ctx context.Context) []model.Result {
	var list []dockerContainer
	if err := d.get(ctx, "/containers/json?all=1", &list); err != nil {
		r := model.NewResult("docker", model.KindDocker, "Docker API")
		r.Fail(err)
		return []model.Result{r}
	}
	kept := list[:0]
	for _, c := range list {
		if d.exclude[containerName(c)] || c.Labels["monitor.ignore"] == "true" {
			continue
		}
		kept = append(kept, c)
	}
	results := parallel(len(kept), 8, func(i int) model.Result { return d.one(ctx, kept[i]) })

	live := map[string]bool{}
	for _, c := range kept {
		live[c.ID] = c.State == "running"
	}
	d.mu.Lock()
	for id := range d.prev {
		if !live[id] {
			delete(d.prev, id)
		}
	}
	d.mu.Unlock()
	return results
}

// EngineVersion returns the Docker engine version (GET /version).
func (d *Docker) EngineVersion(ctx context.Context) (string, error) {
	var v struct {
		Version string `json:"Version"`
	}
	err := d.get(ctx, "/version", &v)
	return v.Version, err
}

func containerName(c dockerContainer) string {
	if len(c.Names) > 0 {
		return strings.TrimPrefix(c.Names[0], "/")
	}
	if len(c.ID) >= 12 {
		return c.ID[:12]
	}
	return c.ID
}

func (d *Docker) one(ctx context.Context, c dockerContainer) model.Result {
	name := containerName(c)
	r := model.NewResult("docker:"+name, model.KindDocker, name)
	r.Info["state"] = c.State
	r.Info["image"] = c.Image
	r.Info["status"] = c.Status
	if len(c.ID) >= 12 {
		r.Info["container_id"] = c.ID[:12]
	}
	if p := c.Labels["com.docker.compose.project"]; p != "" {
		r.Info["project"] = p
	}
	r.Up = c.State == "running"

	var ins dockerInspect
	if err := d.get(ctx, "/containers/"+c.ID+"/json", &ins); err != nil {
		r.Err = err.Error()
	} else {
		r.Set("restarts", float64(ins.RestartCount))
		if ins.State.Status != "" {
			r.Info["state"] = ins.State.Status
		}
		if ins.State.Health != nil {
			r.Info["health"] = ins.State.Health.Status
		}
		if ins.State.Status == "exited" {
			r.Info["exit_code"] = fmt.Sprint(ins.State.ExitCode)
		}
	}
	if c.State != "running" {
		return r
	}

	var st dockerStats
	if err := d.get(ctx, "/containers/"+c.ID+"/stats?stream=false&one-shot=true", &st); err != nil {
		return r
	}
	// one-shot stats carry no previous sample, so CPU % is computed against our last poll.
	cur := dockerSample{total: st.CPUStats.CPUUsage.TotalUsage, system: st.CPUStats.SystemUsage, read: st.Read, counters: map[string]uint64{}}
	for _, nic := range st.Networks {
		cur.counters["net_in_bps"] += nic.Rx
		cur.counters["net_out_bps"] += nic.Tx
	}
	for _, op := range st.Block.Bytes {
		switch strings.ToLower(op.Op) {
		case "read":
			cur.counters["disk_read_bps"] += op.Value
		case "write":
			cur.counters["disk_write_bps"] += op.Value
		}
	}
	if st.Pids.Current != nil {
		r.Set("pids", float64(*st.Pids.Current))
	}
	d.mu.Lock()
	prev, ok := d.prev[c.ID]
	d.prev[c.ID] = cur
	d.mu.Unlock()
	// Missing counters (e.g. host networking) and resets are gaps, not zero traffic.
	if seconds := cur.read.Sub(prev.read).Seconds(); ok && !prev.read.IsZero() && seconds > 0 {
		for key, value := range cur.counters {
			if last, exists := prev.counters[key]; exists && value >= last {
				r.Set(key, float64(value-last)/seconds)
			}
		}
	}
	if ok && cur.system > prev.system && cur.total >= prev.total {
		cpus := st.CPUStats.OnlineCPUs
		if cpus == 0 {
			cpus = 1
		}
		r.Set("cpu_pct", float64(cur.total-prev.total)/float64(cur.system-prev.system)*float64(cpus)*100)
	}
	used := st.MemoryStats.Usage
	if v, ok := st.MemoryStats.Stats["inactive_file"]; ok && v < used {
		used -= v // cgroup v2
	} else if v, ok := st.MemoryStats.Stats["cache"]; ok && v < used {
		used -= v // cgroup v1
	}
	if used > 0 {
		r.Set("mem_mb", float64(used)/(1<<20))
		if st.MemoryStats.Limit > 0 {
			r.Set("mem_limit_mb", float64(st.MemoryStats.Limit)/(1<<20))
			r.Set("mem_pct", float64(used)/float64(st.MemoryStats.Limit)*100)
		}
	}
	return r
}
