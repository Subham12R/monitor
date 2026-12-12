package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"monitor/internal/model"
)

// PM2 reads `pm2 jlist`. When Monitor runs in a container (no pm2 inside), point
// `file` at a JSON snapshot a host cron job writes: `pm2 jlist > /var/lib/monitor/pm2.json`.
type PM2 struct {
	command []string
	file    string
}

func NewPM2(command []string, file string) *PM2 {
	if len(command) == 0 {
		command = []string{"pm2", "jlist"}
	}
	return &PM2{command: command, file: file}
}

type pm2Proc struct {
	Name  string `json:"name"`
	PMID  int    `json:"pm_id"`
	Monit struct {
		Memory float64 `json:"memory"`
		CPU    float64 `json:"cpu"`
	} `json:"monit"`
	Env struct {
		Status   string  `json:"status"`
		Restarts float64 `json:"restart_time"`
		Uptime   int64   `json:"pm_uptime"`
	} `json:"pm2_env"`
}

func (p *PM2) read(ctx context.Context) ([]byte, error) {
	if p.file != "" {
		st, err := os.Stat(p.file)
		if err != nil {
			return nil, err
		}
		if age := time.Since(st.ModTime()); age > 2*time.Minute {
			return nil, fmt.Errorf("pm2 snapshot is %s old", age.Round(time.Second))
		}
		return os.ReadFile(p.file)
	}
	out, err := exec.CommandContext(ctx, p.command[0], p.command[1:]...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return nil, fmt.Errorf("%s: %s", p.command[0], bytes.TrimSpace(ee.Stderr))
		}
		return nil, err
	}
	return out, nil
}

func (p *PM2) Collect(ctx context.Context) []model.Result {
	fail := func(err error) []model.Result {
		r := model.NewResult("pm2", model.KindPM2, "PM2")
		r.Fail(err)
		return []model.Result{r}
	}
	raw, err := p.read(ctx)
	if err != nil {
		return fail(err)
	}
	// pm2 sometimes prints warnings before the JSON array.
	if i := bytes.IndexByte(raw, '['); i > 0 {
		raw = raw[i:]
	}
	var procs []pm2Proc
	if err := json.Unmarshal(raw, &procs); err != nil {
		return fail(fmt.Errorf("parse pm2 jlist: %w", err))
	}
	count := map[string]int{}
	for _, pr := range procs {
		count[pr.Name]++
	}
	out := make([]model.Result, 0, len(procs))
	for _, pr := range procs {
		name := pr.Name
		if count[name] > 1 {
			name = fmt.Sprintf("%s#%d", pr.Name, pr.PMID)
		}
		r := model.NewResult("pm2:"+name, model.KindPM2, name)
		r.Info["status"] = pr.Env.Status
		r.Up = pr.Env.Status == "online"
		r.Set("restarts", pr.Env.Restarts)
		r.Set("mem_mb", pr.Monit.Memory/(1<<20))
		r.Set("cpu_pct", pr.Monit.CPU)
		if r.Up && pr.Env.Uptime > 0 {
			r.Set("uptime_s", time.Since(time.UnixMilli(pr.Env.Uptime)).Seconds())
		}
		out = append(out, r)
	}
	return out
}
