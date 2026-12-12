// Package status turns raw results into green / yellow / red, keeping the per-target
// memory the rules need ("twice in a row", "for 5 minutes", "3 restarts in 10 minutes").
package status

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"monitor/internal/model"
)

// Thresholds from the plan. Per-target overrides arrive in Result.Limits.
const (
	diskRed, diskYellow = 90.0, 80.0
	ramRed, ramYellow   = 95.0, 85.0
	cpuYellow           = 90.0
	loadPerCoreYellow   = 1.5
	sustain             = 5 * time.Minute
	restartWindow       = 10 * time.Minute
	restartRed          = 3
	httpFailsRed        = 2
	httpSlowMs          = 1500.0
	dbSlowMs            = 500.0
	connWarnRatio       = 0.8
	forgetAfter         = time.Hour
)

// Status is a result with its verdict.
type Status struct {
	model.Result
	Level   model.Level `json:"level"`
	Reason  string      `json:"reason,omitempty"`
	Since   time.Time   `json:"since"`
	Prev    model.Level `json:"-"`
	Changed bool        `json:"-"`
}

type Evaluator struct {
	mu     sync.Mutex
	states map[string]*state
}

type state struct {
	level    model.Level
	since    time.Time
	seen     time.Time
	fails    int
	conds    map[string]time.Time
	restarts []obs
}

type obs struct {
	at time.Time
	n  float64
}

func NewEvaluator() *Evaluator { return &Evaluator{states: map[string]*state{}} }

// Evaluate scores every result. Call it once per poll with all results.
func (e *Evaluator) Evaluate(now time.Time, results []model.Result) []Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Status, 0, len(results))
	for _, r := range results {
		st := e.states[r.ID]
		if st == nil {
			st = &state{conds: map[string]time.Time{}}
			e.states[r.ID] = st
		}
		st.seen = now
		lvl, reason := rule(now, r, st)
		s := Status{Result: r, Level: lvl, Reason: reason, Prev: st.level}
		if lvl != st.level {
			s.Changed = true
			st.level = lvl
			st.since = now
		}
		s.Since = st.since
		out = append(out, s)
	}
	for id, st := range e.states {
		if now.Sub(st.seen) > forgetAfter {
			delete(e.states, id)
		}
	}
	return out
}

// hold tracks how long cond has been continuously true; -1 when it is false.
func (st *state) hold(key string, cond bool, now time.Time) time.Duration {
	if !cond {
		delete(st.conds, key)
		return -1
	}
	t, ok := st.conds[key]
	if !ok {
		st.conds[key] = now
		t = now
	}
	return now.Sub(t)
}

// restartDelta returns how many restarts happened in the last 10 minutes.
func (st *state) restartDelta(now time.Time, count float64) float64 {
	st.restarts = append(st.restarts, obs{now, count})
	cut := now.Add(-restartWindow)
	i := 0
	for i < len(st.restarts) && st.restarts[i].at.Before(cut) {
		i++
	}
	st.restarts = st.restarts[i:]
	low := count
	for _, o := range st.restarts {
		low = math.Min(low, o.n)
	}
	return count - low
}

func rule(now time.Time, r model.Result, st *state) (model.Level, string) {
	switch r.Kind {
	case model.KindHost:
		return hostRule(now, r, st)
	case model.KindDocker:
		return dockerRule(now, r, st)
	case model.KindHTTP:
		return httpRule(r, st)
	case model.KindPM2:
		return pm2Rule(now, r, st)
	case model.KindPostgres, model.KindMongo:
		return dbRule(r)
	case model.KindRedis:
		if !r.Up {
			return model.Red, r.Err
		}
		if v, ok := r.Metrics["latency_ms"]; ok && v > dbSlowMs {
			return model.Yellow, fmt.Sprintf("slow PING: %.0f ms", v)
		}
		if used, max := r.Metrics["mem_mb"], r.Metrics["maxmem_mb"]; max > 0 && used/max > 0.9 {
			return model.Yellow, fmt.Sprintf("memory %.0f%% of maxmemory", used/max*100)
		}
	case model.KindLiveKit:
		if !r.Up {
			return model.Red, r.Err
		}
		if v, ok := r.Metrics["packet_loss"]; ok && v > r.Limits["packet_loss_warn"] {
			return model.Yellow, fmt.Sprintf("packet loss %.1f%%", v)
		}
	case model.KindTLS:
		if !r.Up {
			return model.Red, "TLS handshake failed: " + r.Err
		}
		d := r.Metrics["days_left"]
		switch {
		case d < r.Limits["crit_days"]:
			return model.Red, fmt.Sprintf("certificate expires in %.0f days", d)
		case d < r.Limits["warn_days"]:
			return model.Yellow, fmt.Sprintf("certificate expires in %.0f days", d)
		case r.Limits["require_pq"] == 1 && r.Info["post_quantum"] != "yes":
			return model.Yellow, "no post-quantum key exchange (" + r.Info["key_exchange"] + ")"
		}
	case model.KindVersion:
		if d, ok := r.Metrics["eol_days"]; ok {
			switch {
			case d < 0:
				return model.Yellow, fmt.Sprintf("%s %s is past end of life (%s)", r.Name, r.Info["cycle"], r.Info["eol"])
			case d < 60:
				return model.Yellow, fmt.Sprintf("%s %s reaches end of life in %.0f days", r.Name, r.Info["cycle"], d)
			}
		}
	default:
		if !r.Up {
			return model.Red, r.Err
		}
	}
	return model.Green, ""
}

func verdict(red, yellow []string) (model.Level, string) {
	if len(red) > 0 {
		return model.Red, strings.Join(append(red, yellow...), "; ")
	}
	if len(yellow) > 0 {
		return model.Yellow, strings.Join(yellow, "; ")
	}
	return model.Green, ""
}

func hostRule(now time.Time, r model.Result, st *state) (model.Level, string) {
	m := r.Metrics
	if len(m) == 0 {
		return model.Red, "no host metrics: " + r.Info["warnings"]
	}
	var red, yellow []string
	if v, ok := m["disk"]; ok {
		if v > diskRed {
			red = append(red, fmt.Sprintf("disk %.0f%%", v))
		} else if v > diskYellow {
			yellow = append(yellow, fmt.Sprintf("disk %.0f%%", v))
		}
	}
	ram, hasRAM := m["ram"]
	ramR := st.hold("ram_red", hasRAM && ram > ramRed, now)
	ramY := st.hold("ram_yellow", hasRAM && ram > ramYellow, now)
	switch {
	case ramR >= sustain:
		red = append(red, fmt.Sprintf("RAM %.0f%% for 5+ min", ram))
	case ramR >= 0 || ramY >= sustain:
		yellow = append(yellow, fmt.Sprintf("RAM %.0f%%", ram))
	}
	cpu, hasCPU := m["cpu"]
	if st.hold("cpu_yellow", hasCPU && cpu > cpuYellow, now) >= sustain {
		yellow = append(yellow, fmt.Sprintf("CPU %.0f%% for 5+ min", cpu))
	}
	if cores := m["cores"]; cores > 0 {
		l5 := m["load5"]
		if st.hold("load_yellow", l5 > cores*loadPerCoreYellow, now) >= 0 {
			yellow = append(yellow, fmt.Sprintf("load %.1f on %.0f cores", l5, cores))
		}
	}
	return verdict(red, yellow)
}

func dockerRule(now time.Time, r model.Result, st *state) (model.Level, string) {
	if r.ID == "docker" {
		return model.Red, "Docker API unreachable: " + r.Err
	}
	state, health := r.Info["state"], r.Info["health"]
	restarts := 0.0
	if v, ok := r.Metrics["restarts"]; ok {
		restarts = st.restartDelta(now, v)
	}
	switch {
	case state == "exited" || state == "dead":
		reason := "container " + state
		if c := r.Info["exit_code"]; c != "" {
			reason += " (code " + c + ")"
		}
		return model.Red, reason
	case health == "unhealthy":
		return model.Red, "health check failing"
	case restarts > restartRed:
		return model.Red, fmt.Sprintf("restarted %.0f× in 10 min", restarts)
	case state == "restarting":
		return model.Yellow, "restarting"
	case state == "paused" || state == "created":
		return model.Yellow, "container " + state
	case health == "starting":
		return model.Yellow, "health check starting"
	case restarts > 0:
		return model.Yellow, fmt.Sprintf("restarted %.0f× in 10 min", restarts)
	case r.Err != "":
		return model.Yellow, "inspect failed: " + r.Err
	}
	return model.Green, ""
}

func httpRule(r model.Result, st *state) (model.Level, string) {
	if !r.Up {
		st.fails++
		if st.fails >= httpFailsRed {
			return model.Red, fmt.Sprintf("%s (%d checks in a row)", r.Err, st.fails)
		}
		return model.Yellow, r.Err + " (1 failed check)"
	}
	st.fails = 0
	slow := httpSlowMs
	if v, ok := r.Limits["slow_ms"]; ok {
		slow = v
	}
	if v := r.Metrics["latency_ms"]; v > slow {
		return model.Yellow, fmt.Sprintf("slow: %.0f ms", v)
	}
	return model.Green, ""
}

func pm2Rule(now time.Time, r model.Result, st *state) (model.Level, string) {
	if r.ID == "pm2" {
		return model.Red, "PM2 unavailable: " + r.Err
	}
	if s := r.Info["status"]; s != "online" {
		return model.Red, "status " + s
	}
	if v, ok := r.Metrics["restarts"]; ok {
		if d := st.restartDelta(now, v); d > 0 {
			return model.Yellow, fmt.Sprintf("restarted %.0f× in 10 min", d)
		}
	}
	return model.Green, ""
}

func dbRule(r model.Result) (model.Level, string) {
	if !r.Up {
		return model.Red, "ping failed: " + r.Err
	}
	if v := r.Metrics["latency_ms"]; v > dbSlowMs {
		return model.Yellow, fmt.Sprintf("slow ping: %.0f ms", v)
	}
	if c, m := r.Metrics["connections"], r.Metrics["max_connections"]; m > 0 && c/m > connWarnRatio {
		return model.Yellow, fmt.Sprintf("%.0f of %.0f connections in use", c, m)
	}
	return model.Green, ""
}
