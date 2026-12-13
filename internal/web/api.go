package web

import (
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"monitor/internal/auth"
	"monitor/internal/model"
	"monitor/internal/status"
	"monitor/internal/store"
	"monitor/internal/updates"
)

const (
	barDays      = 90
	sparkWindow  = 24 * time.Hour
	sparkStep    = 15 * 60 // seconds per sparkline bucket (96 points a day)
	historySpan  = 7 * 24 * time.Hour
	historyStep  = 60 * 60
	cacheFor     = 60 * time.Second
	badDayPolls  = 4 // a day turns yellow/red after ~1 minute of trouble (4 polls at 15 s)
	incidentRows = 20
)

type dayBar struct {
	Day    int64   `json:"day"`
	Level  string  `json:"level"` // green, yellow, red or "" for no data
	Uptime float64 `json:"uptime"`
	Yellow int     `json:"yellow"`
	Red    int     `json:"red"`
	Total  int     `json:"total"`
}

type service struct {
	ID      string             `json:"id"`
	Kind    model.Kind         `json:"kind"`
	Name    string             `json:"name"`
	Level   model.Level        `json:"level"`
	Reason  string             `json:"reason,omitempty"`
	Since   int64              `json:"since"`
	Metrics map[string]float64 `json:"metrics"`
	Info    map[string]string  `json:"info,omitempty"`
	Spark   []store.Point      `json:"spark,omitempty"`
	Days    []dayBar           `json:"days"`
	Uptime  *float64           `json:"uptime"`
}

type group struct {
	Name       string      `json:"name"`
	Level      model.Level `json:"level"`
	Days       []dayBar    `json:"days"`
	Uptime     *float64    `json:"uptime"`
	Components []service   `json:"components"`
}

type statusResponse struct {
	Generated int64            `json:"generated"`
	Polled    int64            `json:"polled"`
	Version   string           `json:"version"`
	Deployed  int64            `json:"deployed"`
	Overall   overall          `json:"overall"`
	Host      *service         `json:"host"`
	Groups    []group          `json:"groups"`
	TLS       []service        `json:"tls"`
	Versions  []service        `json:"versions"`
	Updates   *updates.Summary `json:"updates,omitempty"`
	Incidents []store.Incident `json:"incidents"`
	Activity  []store.Event    `json:"activity"`
}

type overall struct {
	Level  model.Level `json:"level"`
	Issues int         `json:"issues"`
	Red    int         `json:"red"`
	Yellow int         `json:"yellow"`
	Total  int         `json:"total"`
}

// cached returns sparklines and day counts, refreshed at most once a minute.
func (s *Server) cached(now time.Time) (map[string][]store.Point, map[string][]store.Day) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.spark != nil && now.Sub(s.cacheAt) < cacheFor {
		return s.spark, s.daily
	}
	spark, err := s.Store.Sparklines(now.Add(-sparkWindow).Unix(), now.Unix(), sparkStep)
	if err != nil {
		slog.Error("sparklines", "err", err)
		spark = map[string][]store.Point{}
	}
	first := store.DayStart(now.AddDate(0, 0, -(barDays - 1)))
	daily, err := s.Store.Daily(first)
	if err != nil {
		slog.Error("daily", "err", err)
		daily = map[string][]store.Day{}
	}
	s.spark, s.daily, s.cacheAt = spark, daily, now
	return spark, daily
}

// dayKeys lists the local-midnight timestamps of the last barDays days, oldest first.
func dayKeys(now time.Time) []int64 {
	keys := make([]int64, barDays)
	for i := 0; i < barDays; i++ {
		keys[i] = store.DayStart(now.AddDate(0, 0, -(barDays - 1 - i)))
	}
	return keys
}

func bars(keys []int64, days []store.Day) ([]dayBar, *float64) {
	byDay := map[int64]store.Day{}
	for _, d := range days {
		byDay[d.Day] = d
	}
	out := make([]dayBar, len(keys))
	var total, red int
	for i, k := range keys {
		b := dayBar{Day: k}
		if d, ok := byDay[k]; ok && d.Total > 0 {
			b.Total, b.Yellow, b.Red = d.Total, d.Yellow, d.Red
			b.Uptime = 100 * float64(d.Total-d.Red) / float64(d.Total)
			b.Level = string(dayLevel(d))
			total += d.Total
			red += d.Red
		}
		out[i] = b
	}
	if total == 0 {
		return out, nil
	}
	up := 100 * float64(total-red) / float64(total)
	return out, &up
}

// dayLevel colours a day bar: red for a minute or more of downtime (or over 1% of the
// day), yellow for any shorter downtime or a minute of degradation, else green.
func dayLevel(d store.Day) model.Level {
	share := func(n int) float64 { return float64(n) / float64(d.Total) }
	switch {
	case d.Red >= badDayPolls || share(d.Red) > 0.01:
		return model.Red
	case d.Red > 0 || d.Yellow >= badDayPolls || share(d.Yellow) > 0.01:
		return model.Yellow
	}
	return model.Green
}

func groupName(st status.Status, overrides map[string]string) string {
	if g, ok := overrides[st.ID]; ok && g != "" {
		return g
	}
	switch st.Kind {
	case model.KindDocker:
		if p := st.Info["project"]; p != "" {
			return "Containers · " + p
		}
		return "Containers"
	case model.KindHTTP:
		return "Web apps"
	case model.KindPM2:
		return "PM2 processes"
	case model.KindPostgres, model.KindRedis, model.KindMongo:
		return "Databases"
	case model.KindNginx, model.KindLiveKit:
		return "Edge & media"
	}
	return "Other"
}

func (s *Server) apiStatus(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	snap := s.Engine.Snapshot()
	spark, daily := s.cached(now)
	keys := dayKeys(now)

	resp := statusResponse{
		Generated: now.Unix(), Version: s.Version, Deployed: s.Deployed.Unix(),
		Groups: []group{}, TLS: []service{}, Versions: []service{},
	}
	if !snap.At.IsZero() {
		resp.Polled = snap.At.Unix()
	}
	ov := overall{Level: model.Unknown}
	if len(snap.Statuses) > 0 {
		ov.Level = model.Green
	}
	byGroup := map[string]*group{}
	for _, st := range snap.Statuses {
		sv := service{
			ID: st.ID, Kind: st.Kind, Name: st.Name, Level: st.Level, Reason: st.Reason,
			Since: st.Since.Unix(), Metrics: st.Metrics, Info: st.Info, Spark: spark[st.ID],
		}
		sv.Days, sv.Uptime = bars(keys, daily[st.ID])
		ov.Total++
		ov.Level = model.Worse(ov.Level, st.Level)
		switch st.Level {
		case model.Red:
			ov.Red++
		case model.Yellow:
			ov.Yellow++
		}
		switch st.Kind {
		case model.KindHost:
			h := sv
			resp.Host = &h
			continue
		case model.KindTLS:
			sv.Spark = nil
			resp.TLS = append(resp.TLS, sv)
			continue
		case model.KindVersion:
			sv.Spark, sv.Days, sv.Uptime = nil, nil, nil
			resp.Versions = append(resp.Versions, sv)
			continue
		}
		name := groupName(st, s.Groups)
		g := byGroup[name]
		if g == nil {
			g = &group{Name: name, Level: model.Green}
			byGroup[name] = g
		}
		g.Level = model.Worse(g.Level, st.Level)
		g.Components = append(g.Components, sv)
	}
	ov.Issues = ov.Red + ov.Yellow
	resp.Overall = ov

	for _, g := range byGroup {
		sort.Slice(g.Components, func(i, j int) bool { return less(g.Components[i], g.Components[j]) })
		g.Days, g.Uptime = groupBars(keys, g.Components)
		resp.Groups = append(resp.Groups, *g)
	}
	sort.Slice(resp.Groups, func(i, j int) bool {
		a, b := resp.Groups[i], resp.Groups[j]
		if a.Level.Rank() != b.Level.Rank() {
			return a.Level.Rank() > b.Level.Rank()
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	sort.Slice(resp.TLS, func(i, j int) bool { return less(resp.TLS[i], resp.TLS[j]) })

	inc, err := s.Store.RecentIncidents(incidentRows)
	if err != nil {
		slog.Error("incidents", "err", err)
	}
	resp.Incidents = inc
	if resp.Activity, err = s.Store.RecentEvents(50); err != nil {
		slog.Error("events", "err", err)
	}
	if s.Updates != nil {
		u := s.Updates.Summary()
		resp.Updates = &u
	}
	sort.Slice(resp.Versions, func(i, j int) bool { return less(resp.Versions[i], resp.Versions[j]) })
	writeJSON(w, resp)
}

// less sorts red first, then yellow, then by name.
func less(a, b service) bool {
	if a.Level.Rank() != b.Level.Rank() {
		return a.Level.Rank() > b.Level.Rank()
	}
	return strings.ToLower(a.Name) < strings.ToLower(b.Name)
}

// groupBars merges component bars: worst level per day, polls summed for uptime.
func groupBars(keys []int64, comps []service) ([]dayBar, *float64) {
	out := make([]dayBar, len(keys))
	var total, red int
	for i, k := range keys {
		b := dayBar{Day: k}
		for _, c := range comps {
			cb := c.Days[i]
			if cb.Total == 0 {
				continue
			}
			b.Total += cb.Total
			b.Yellow += cb.Yellow
			b.Red += cb.Red
			if model.Level(cb.Level).Rank() > model.Level(b.Level).Rank() {
				b.Level = cb.Level
			}
		}
		if b.Total > 0 {
			b.Uptime = 100 * float64(b.Total-b.Red) / float64(b.Total)
			total += b.Total
			red += b.Red
		}
		out[i] = b
	}
	if total == 0 {
		return out, nil
	}
	up := 100 * float64(total-red) / float64(total)
	return out, &up
}

var metricRe = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)

var ranges = map[string]struct {
	span time.Duration
	step int64
}{
	"1h":  {time.Hour, 60},
	"24h": {24 * time.Hour, 300},
	"7d":  {historySpan, historyStep},
}

// apiHistory serves one metric of one target over 1h, 24h or 7d, plus summary stats.
func (s *Server) apiHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	target := q.Get("target")
	if target == "" || len(target) > 256 {
		http.Error(w, "target required", http.StatusBadRequest)
		return
	}
	metric := q.Get("metric")
	if metric != "" && !metricRe.MatchString(metric) {
		http.Error(w, "bad metric", http.StatusBadRequest)
		return
	}
	rg, ok := ranges[q.Get("range")]
	if !ok {
		rg = ranges["7d"]
	}
	now := time.Now()
	since := now.Add(-rg.span).Unix()
	pts, err := s.Store.History(target, metric, since, now.Unix(), rg.step)
	if err != nil {
		slog.Error("history", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	stats, err := s.Store.Stats(target, metric, since)
	if err != nil {
		slog.Error("stats", "err", err)
	}
	writeJSON(w, map[string]any{"target": target, "metric": metric, "step": rg.step, "points": pts, "stats": stats})
}

// apiPackages serves the full installed APT package list for the Packages tab.
func (s *Server) apiPackages(w http.ResponseWriter, r *http.Request) {
	if s.Updates == nil {
		writeJSON(w, map[string]any{
			"available": false,
			"packages":  []updates.Package{},
		})
		return
	}
	pkgs, sum := s.Updates.AllPackages()
	if pkgs == nil {
		pkgs = []updates.Package{}
	}
	writeJSON(w, map[string]any{
		"available":  sum.Available,
		"checked":    sum.Checked,
		"total":      sum.PackagesTotal,
		"upgradable": sum.PackagesUpgradable,
		"security":   sum.PackagesSecurity,
		"held":       sum.PackagesHeld,
		"packages":   pkgs,
	})
}

// apiUpdatesCheck refreshes runtime collectors and requests an immediate host inventory scan.
func (s *Server) apiUpdatesCheck(w http.ResponseWriter, r *http.Request) {
	sess := r.Context().Value(ctxKey{}).(*auth.Session)
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	tok := r.Header.Get("X-CSRF-Token")
	if tok == "" {
		tok = r.PostFormValue("csrf")
	}
	if subtle.ConstantTimeCompare([]byte(tok), []byte(sess.CSRF)) != 1 {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	if s.Engine != nil {
		s.Engine.RefreshNow()
	}
	if s.Updates == nil {
		writeJSON(w, map[string]any{"ok": true, "requested": int64(0), "queued": false})
		return
	}
	stamp, err := s.Updates.RequestCheck()
	if errors.Is(err, updates.ErrRateLimited) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"Wait a few seconds before checking again."}`))
		return
	}
	if err != nil {
		slog.Warn("request update check failed", "err", err)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"Could not request host check."}`))
		return
	}
	writeJSON(w, map[string]any{
		"ok":        true,
		"requested": stamp,
		"queued":    s.Updates.CanCheck(),
	})
}
