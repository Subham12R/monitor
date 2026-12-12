// Package engine runs the poll loop: collect, evaluate, store, record incidents and
// activity, and send notifications.
package engine

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"monitor/internal/alert"
	"monitor/internal/collect"
	"monitor/internal/model"
	"monitor/internal/status"
	"monitor/internal/store"
)

// Activity kinds. They are also the names used in alerts.notify_on.
const (
	EvDown     = "down"
	EvRecovery = "recovery"
	EvDegraded = "degraded"
	EvRestart  = "restart"
	EvDeploy   = "deploy"
	EvAppeared = "appeared"
	EvGone     = "gone"
	EvLogin    = "login"
	EvLockout  = "lockout"
)

type Engine struct {
	collectors []collect.Collector
	eval       *status.Evaluator
	store      *store.Store
	alerts     *alert.Discord
	notifyOn   map[string]bool
	interval   time.Duration
	retention  time.Duration

	mu      sync.RWMutex
	snap    Snapshot
	alerted map[string]bool // targets with an open "down" alert, so recovery gets a message
	seenRed map[string]bool // targets this process has seen red, to tell old incidents from new ones
}

// Snapshot is the latest verdict for every target.
type Snapshot struct {
	At       time.Time
	Statuses []status.Status
}

func New(cs []collect.Collector, st *store.Store, a *alert.Discord, notifyOn []string, interval, retention time.Duration) *Engine {
	on := map[string]bool{}
	for _, k := range notifyOn {
		on[k] = true
	}
	return &Engine{collectors: cs, eval: status.NewEvaluator(), store: st, alerts: a, notifyOn: on,
		interval: interval, retention: retention, alerted: map[string]bool{}, seenRed: map[string]bool{}}
}

func (e *Engine) Snapshot() Snapshot {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.snap
}

func (e *Engine) Run(ctx context.Context) {
	e.prune()
	e.tick(ctx)
	t := time.NewTicker(e.interval)
	defer t.Stop()
	p := time.NewTicker(time.Hour)
	defer p.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.tick(ctx)
		case <-p.C:
			e.prune()
		}
	}
}

func (e *Engine) prune() {
	if err := e.store.Prune(time.Now(), e.retention); err != nil {
		slog.Error("prune failed", "err", err)
	}
}

// Event records one activity line and, if its kind is in alerts.notify_on, sends it to
// Discord (with the per-key cooldown unless bypass is set).
func (e *Engine) Event(kind, target, name string, lvl model.Level, msg string) {
	if _, err := e.store.AddEvent(store.Event{TS: time.Now().Unix(), Kind: kind, Target: target,
		Name: name, Level: string(lvl), Message: msg}); err != nil {
		slog.Error("add event", "err", err)
	}
	slog.Info("activity", "kind", kind, "msg", msg)
	if !e.notifyOn[kind] {
		return
	}
	icon := map[string]string{EvDown: "🔴", EvRecovery: "🟢", EvDegraded: "🟡", EvRestart: "🔁",
		EvDeploy: "🚀", EvAppeared: "➕", EvGone: "➖", EvLogin: "🔐", EvLockout: "⛔"}[kind]
	text := icon + " " + msg
	switch kind {
	case EvDown:
		if e.alerts.Notify(target, text) {
			e.alerted[target] = true
		}
	case EvRecovery, EvLogin, EvLockout:
		e.alerts.Send(text)
	default:
		e.alerts.Notify(kind+":"+target, text)
	}
}

func (e *Engine) tick(ctx context.Context) {
	timeout := e.interval - 2*time.Second
	if timeout < 5*time.Second {
		timeout = 5 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	parts := make([][]model.Result, len(e.collectors))
	var wg sync.WaitGroup
	for i, c := range e.collectors {
		wg.Add(1)
		go func(i int, c collect.Collector) {
			defer wg.Done()
			defer func() {
				if p := recover(); p != nil {
					slog.Error("collector panicked", "collector", fmt.Sprintf("%T", c), "panic", p)
				}
			}()
			parts[i] = c.Collect(cctx)
		}(i, c)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}

	var all []model.Result
	for _, p := range parts {
		all = append(all, p...)
	}
	now := time.Now()
	statuses := e.eval.Evaluate(now, all)

	samples := make([]store.Sample, 0, len(statuses))
	for _, s := range statuses {
		smp := store.Sample{Target: s.ID, Level: s.Level, Metrics: s.Metrics}
		if v, ok := s.Primary(); ok {
			smp.Value = &v
		}
		samples = append(samples, smp)
	}
	if err := e.store.WriteSamples(now, samples); err != nil {
		slog.Error("write samples failed", "err", err)
	}

	prev := map[string]status.Status{}
	old := e.Snapshot()
	for _, s := range old.Statuses {
		prev[s.ID] = s
	}
	seen := map[string]bool{}
	for _, s := range statuses {
		seen[s.ID] = true
		if s.Changed {
			e.onChange(now, s)
		}
		p, had := prev[s.ID]
		switch {
		case !had && len(old.Statuses) > 0:
			e.Event(EvAppeared, s.ID, s.Name, s.Level, fmt.Sprintf("%s appeared (%s)", s.Name, s.Kind))
		case had:
			e.diff(p, s)
		}
	}
	// Targets that vanished (container removed): close what they left open.
	for _, o := range old.Statuses {
		if seen[o.ID] {
			continue
		}
		e.store.CloseIncident(o.ID, now.Unix())
		delete(e.alerted, o.ID)
		e.Event(EvGone, o.ID, o.Name, "", fmt.Sprintf("%s is no longer reported", o.Name))
	}

	e.mu.Lock()
	e.snap = Snapshot{At: now, Statuses: statuses}
	e.mu.Unlock()
}

// diff turns changes between two polls of one target into activity.
func (e *Engine) diff(p, s status.Status) {
	if a, b := p.Metrics["restarts"], s.Metrics["restarts"]; b > a {
		e.Event(EvRestart, s.ID, s.Name, s.Level, fmt.Sprintf("%s restarted (%.0f restarts in total)", s.Name, b))
	}
	switch s.Kind {
	case model.KindDocker:
		if a, b := p.Info["container_id"], s.Info["container_id"]; a != "" && b != "" && a != b {
			msg := fmt.Sprintf("%s was recreated", s.Name)
			if p.Info["image"] != s.Info["image"] {
				msg = fmt.Sprintf("%s was redeployed: %s → %s", s.Name, p.Info["image"], s.Info["image"])
			}
			e.Event(EvDeploy, s.ID, s.Name, s.Level, msg)
		}
	case model.KindVersion, model.KindPostgres, model.KindRedis, model.KindMongo:
		if a, b := p.Info["version"], s.Info["version"]; a != "" && b != "" && a != b {
			e.Event(EvDeploy, s.ID, s.Name, s.Level, fmt.Sprintf("%s changed version: %s → %s", s.Name, a, b))
		}
	}
}

func (e *Engine) onChange(now time.Time, s status.Status) {
	ts := now.Unix()
	slog.Info("state change", "target", s.ID, "from", string(s.Prev), "to", string(s.Level), "reason", s.Reason)
	if s.Level == model.Green {
		started, worst, err := e.store.CloseIncident(s.ID, ts)
		if err != nil {
			slog.Error("close incident", "err", err)
		}
		closed := worst != model.Unknown
		delete(e.seenRed, s.ID)
		// First sight after start-up: only news if it was down before the restart.
		// (Yellow incidents from counters like restarts reset with the process.)
		if s.Prev == model.Unknown && worst != model.Red {
			return
		}
		msg := fmt.Sprintf("%s recovered", s.Name)
		if closed {
			msg += fmt.Sprintf(" after %s", time.Duration(ts-started)*time.Second)
		}
		if e.alerted[s.ID] || !e.notifyOn[EvDown] {
			delete(e.alerted, s.ID)
			e.Event(EvRecovery, s.ID, s.Name, s.Level, msg)
		} else {
			e.store.AddEvent(store.Event{TS: ts, Kind: EvRecovery, Target: s.ID, Name: s.Name, Level: string(s.Level), Message: msg})
		}
		return
	}

	created, prevInc, err := e.store.OpenIncident(s.ID, s.Name, s.Level, s.Reason, ts)
	if err != nil {
		slog.Error("open incident", "err", err)
	}
	if s.Level == model.Red {
		// After a restart the evaluator has no memory and some rules need a few polls
		// (two HTTP failures, restart counts), so a target can pass through yellow on
		// its way back to red. An incident that was already red before this process
		// saw the target is old news.
		oldNews := prevInc == model.Red && !e.seenRed[s.ID]
		e.seenRed[s.ID] = true
		fresh := s.Prev != model.Unknown && s.Prev != model.Red
		afterRestart := s.Prev == model.Unknown && (created || prevInc != model.Red)
		if !oldNews && (fresh || afterRestart) {
			e.Event(EvDown, s.ID, s.Name, s.Level, fmt.Sprintf("%s is down: %s", s.Name, s.Reason))
		}
		return
	}
	// Yellow.
	if s.Prev == model.Red {
		msg := fmt.Sprintf("%s is back up but degraded: %s", s.Name, s.Reason)
		if e.alerted[s.ID] {
			delete(e.alerted, s.ID)
			e.alerts.Send("🟡 " + msg)
		}
		e.store.AddEvent(store.Event{TS: ts, Kind: EvRecovery, Target: s.ID, Name: s.Name, Level: string(s.Level), Message: msg})
		return
	}
	if created || s.Prev == model.Green {
		e.Event(EvDegraded, s.ID, s.Name, s.Level, fmt.Sprintf("%s is degraded: %s", s.Name, s.Reason))
	}
}
