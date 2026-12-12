// Package store keeps 7 days of samples, per-day uptime counts for the status bars,
// incidents and login attempts in a single SQLite file (pure Go, no CGO).
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	_ "modernc.org/sqlite"

	"monitor/internal/model"
)

const schema = `
CREATE TABLE IF NOT EXISTS samples (
  ts INTEGER NOT NULL, target TEXT NOT NULL, lvl INTEGER NOT NULL, value REAL, metrics TEXT
);
CREATE INDEX IF NOT EXISTS samples_target_ts ON samples(target, ts);
CREATE INDEX IF NOT EXISTS samples_ts ON samples(ts);
CREATE TABLE IF NOT EXISTS daily (
  target TEXT NOT NULL, day INTEGER NOT NULL,
  total INTEGER NOT NULL DEFAULT 0, yellow INTEGER NOT NULL DEFAULT 0, red INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (target, day)
);
CREATE TABLE IF NOT EXISTS incidents (
  id INTEGER PRIMARY KEY AUTOINCREMENT, target TEXT NOT NULL, name TEXT NOT NULL,
  lvl INTEGER NOT NULL, reason TEXT NOT NULL DEFAULT '', started INTEGER NOT NULL, ended INTEGER
);
CREATE INDEX IF NOT EXISTS incidents_open ON incidents(target, ended);
CREATE INDEX IF NOT EXISTS incidents_started ON incidents(started);
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, kind TEXT NOT NULL,
  target TEXT NOT NULL DEFAULT '', name TEXT NOT NULL DEFAULT '', lvl INTEGER NOT NULL DEFAULT -1, message TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS events_ts ON events(ts);
CREATE TABLE IF NOT EXISTS logins (ts INTEGER NOT NULL, ip TEXT NOT NULL, ok INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS logins_ip ON logins(ip, ok);
`

// DailyKeep is how long the per-day uptime counts are kept (one small row per target per day).
const DailyKeep = 90 * 24 * time.Hour

type Store struct{ db *sql.DB }

func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Sample is one target's observation at one poll.
type Sample struct {
	Target  string
	Level   model.Level
	Value   *float64
	Metrics map[string]float64
}

// DayStart returns the unix time of local midnight for t.
func DayStart(t time.Time) int64 {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location()).Unix()
}

// WriteSamples stores one poll's samples and bumps the per-day counters.
func (s *Store) WriteSamples(at time.Time, samples []Sample) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ins, err := tx.Prepare(`INSERT INTO samples(ts, target, lvl, value, metrics) VALUES(?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer ins.Close()
	day, err := tx.Prepare(`INSERT INTO daily(target, day, total, yellow, red) VALUES(?,?,1,?,?)
		ON CONFLICT(target, day) DO UPDATE SET total=total+1, yellow=yellow+excluded.yellow, red=red+excluded.red`)
	if err != nil {
		return err
	}
	defer day.Close()
	ts, d := at.Unix(), DayStart(at)
	for _, smp := range samples {
		var v sql.NullFloat64
		if smp.Value != nil {
			v = sql.NullFloat64{Float64: *smp.Value, Valid: true}
		}
		mj, _ := json.Marshal(smp.Metrics)
		if _, err := ins.Exec(ts, smp.Target, smp.Level.Rank(), v, string(mj)); err != nil {
			return err
		}
		y, r := 0, 0
		switch smp.Level {
		case model.Yellow:
			y = 1
		case model.Red:
			r = 1
		}
		if _, err := day.Exec(smp.Target, d, y, r); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Point is one bucket of a chart. V is nil when there is no data.
type Point struct {
	T int64    `json:"t"`
	V *float64 `json:"v"`
	L string   `json:"l,omitempty"`
}

func buckets(since, until, step int64) (start int64, n int) {
	start = since / step * step
	n = int((until-start)/step) + 1
	return
}

// Sparklines returns the averaged primary metric of every target, bucketed by step seconds.
func (s *Store) Sparklines(since, until, step int64) (map[string][]Point, error) {
	rows, err := s.db.Query(`SELECT target, (ts/?)*? AS b, AVG(value), MAX(lvl) FROM samples
		WHERE ts >= ? GROUP BY target, b`, step, step, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	start, n := buckets(since, until, step)
	out := map[string][]Point{}
	for rows.Next() {
		var target string
		var b int64
		var v sql.NullFloat64
		var lvl int
		if err := rows.Scan(&target, &b, &v, &lvl); err != nil {
			return nil, err
		}
		pts, ok := out[target]
		if !ok {
			pts = make([]Point, n)
			for i := range pts {
				pts[i].T = start + int64(i)*step
			}
			out[target] = pts
		}
		i := int((b - start) / step)
		if i < 0 || i >= n {
			continue
		}
		if v.Valid {
			f := v.Float64
			pts[i].V = &f
		}
		pts[i].L = string(model.LevelFromRank(lvl))
	}
	return out, rows.Err()
}

// History returns one target's metric (the primary one when metric is "") and worst
// level per bucket. metric must already be validated as [a-z0-9_]+.
func (s *Store) History(target, metric string, since, until, step int64) ([]Point, error) {
	expr := "value"
	args := []any{step, step}
	if metric != "" {
		expr = "json_extract(metrics, '$.' || ?)"
		args = append(args, metric)
	}
	args = append(args, target, since)
	rows, err := s.db.Query(`SELECT (ts/?)*? AS b, AVG(`+expr+`), MAX(lvl) FROM samples
		WHERE target = ? AND ts >= ? GROUP BY b`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	got := map[int64]Point{}
	for rows.Next() {
		var p Point
		var v sql.NullFloat64
		var lvl int
		if err := rows.Scan(&p.T, &v, &lvl); err != nil {
			return nil, err
		}
		if v.Valid {
			f := v.Float64
			p.V = &f
		}
		p.L = string(model.LevelFromRank(lvl))
		got[p.T] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	start, n := buckets(since, until, step)
	pts := make([]Point, n)
	for i := range pts {
		pts[i].T = start + int64(i)*step
		if p, ok := got[pts[i].T]; ok {
			pts[i] = p
		}
	}
	return pts, nil
}

// Stats summarises one metric of one target since a time.
type Stats struct {
	Count        int      `json:"count"`
	Min          *float64 `json:"min"`
	Avg          *float64 `json:"avg"`
	P50          *float64 `json:"p50"`
	P95          *float64 `json:"p95"`
	Max          *float64 `json:"max"`
	Availability *float64 `json:"availability"` // % of polls that were not red
}

func (s *Store) Stats(target, metric string, since int64) (Stats, error) {
	expr := "value"
	args := []any{}
	if metric != "" {
		expr = "json_extract(metrics, '$.' || ?)"
		args = append(args, metric)
	}
	args = append(args, target, since)
	rows, err := s.db.Query(`SELECT `+expr+`, lvl FROM samples WHERE target = ? AND ts >= ?`, args...)
	if err != nil {
		return Stats{}, err
	}
	defer rows.Close()
	var vals []float64
	polls, up := 0, 0
	for rows.Next() {
		var v sql.NullFloat64
		var lvl int
		if err := rows.Scan(&v, &lvl); err != nil {
			return Stats{}, err
		}
		polls++
		if lvl < 2 {
			up++
		}
		if v.Valid {
			vals = append(vals, v.Float64)
		}
	}
	st := Stats{Count: len(vals)}
	if polls > 0 {
		a := 100 * float64(up) / float64(polls)
		st.Availability = &a
	}
	if len(vals) == 0 {
		return st, rows.Err()
	}
	sort.Float64s(vals)
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	pick := func(q float64) *float64 { v := vals[int(q*float64(len(vals)-1)+0.5)]; return &v }
	avg := sum / float64(len(vals))
	st.Min, st.Max, st.Avg = &vals[0], &vals[len(vals)-1], &avg
	st.P50, st.P95 = pick(0.5), pick(0.95)
	return st, rows.Err()
}

// Day is one day's uptime counts for one target (each count is one poll).
type Day struct {
	Day    int64 `json:"day"`
	Total  int   `json:"total"`
	Yellow int   `json:"yellow"`
	Red    int   `json:"red"`
}

// Daily returns per-day counts since the given day start, per target.
func (s *Store) Daily(sinceDay int64) (map[string][]Day, error) {
	rows, err := s.db.Query(`SELECT target, day, total, yellow, red FROM daily WHERE day >= ? ORDER BY day`, sinceDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Day{}
	for rows.Next() {
		var t string
		var d Day
		if err := rows.Scan(&t, &d.Day, &d.Total, &d.Yellow, &d.Red); err != nil {
			return nil, err
		}
		out[t] = append(out[t], d)
	}
	return out, rows.Err()
}

// Incident is one non-green stretch of a target.
type Incident struct {
	ID      int64  `json:"id"`
	Target  string `json:"target"`
	Name    string `json:"name"`
	Level   string `json:"level"`
	Reason  string `json:"reason"`
	Started int64  `json:"started"`
	Ended   *int64 `json:"ended"`
}

// OpenIncident starts an incident for target, or raises the level of the open one.
// It reports whether a new incident was created and the open incident's previous level.
func (s *Store) OpenIncident(target, name string, lvl model.Level, reason string, at int64) (bool, model.Level, error) {
	var id int64
	var prev int
	err := s.db.QueryRow(`SELECT id, lvl FROM incidents WHERE target=? AND ended IS NULL ORDER BY id DESC LIMIT 1`, target).Scan(&id, &prev)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = s.db.Exec(`INSERT INTO incidents(target, name, lvl, reason, started) VALUES(?,?,?,?,?)`,
			target, name, lvl.Rank(), reason, at)
		return true, model.Unknown, err
	}
	if err != nil {
		return false, model.Unknown, err
	}
	if lvl.Rank() > prev {
		_, err = s.db.Exec(`UPDATE incidents SET lvl=?, reason=? WHERE id=?`, lvl.Rank(), reason, id)
	}
	return false, model.LevelFromRank(prev), err
}

// CloseIncident ends the open incident of target, if any, and returns when it
// started and the worst level it reached (Unknown when nothing was open).
func (s *Store) CloseIncident(target string, at int64) (started int64, worst model.Level, err error) {
	var lvl int
	err = s.db.QueryRow(`UPDATE incidents SET ended=? WHERE target=? AND ended IS NULL RETURNING started, lvl`, at, target).Scan(&started, &lvl)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, model.Unknown, nil
	}
	if err != nil {
		return 0, model.Unknown, err
	}
	return started, model.LevelFromRank(lvl), nil
}

// RecentIncidents returns the latest n incidents, newest first.
func (s *Store) RecentIncidents(n int) ([]Incident, error) {
	rows, err := s.db.Query(`SELECT id, target, name, lvl, reason, started, ended FROM incidents ORDER BY started DESC, id DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Incident{}
	for rows.Next() {
		var in Incident
		var lvl int
		var ended sql.NullInt64
		if err := rows.Scan(&in.ID, &in.Target, &in.Name, &lvl, &in.Reason, &in.Started, &ended); err != nil {
			return nil, err
		}
		in.Level = string(model.LevelFromRank(lvl))
		if ended.Valid {
			in.Ended = &ended.Int64
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// Event is one line of the activity feed.
type Event struct {
	ID      int64  `json:"id"`
	TS      int64  `json:"ts"`
	Kind    string `json:"kind"`
	Target  string `json:"target,omitempty"`
	Name    string `json:"name,omitempty"`
	Level   string `json:"level,omitempty"`
	Message string `json:"message"`
}

func (s *Store) AddEvent(e Event) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO events(ts, kind, target, name, lvl, message) VALUES(?,?,?,?,?,?)`,
		e.TS, e.Kind, e.Target, e.Name, model.Level(e.Level).Rank(), e.Message)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// RecentEvents returns the latest n events, newest first.
func (s *Store) RecentEvents(n int) ([]Event, error) {
	rows, err := s.db.Query(`SELECT id, ts, kind, target, name, lvl, message FROM events ORDER BY id DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var lvl int
		if err := rows.Scan(&e.ID, &e.TS, &e.Kind, &e.Target, &e.Name, &lvl, &e.Message); err != nil {
			return nil, err
		}
		e.Level = string(model.LevelFromRank(lvl))
		out = append(out, e)
	}
	return out, rows.Err()
}

// LogLogin records a sign-in attempt.
func (s *Store) LogLogin(at time.Time, ip string, ok bool) error {
	_, err := s.db.Exec(`INSERT INTO logins(ts, ip, ok) VALUES(?,?,?)`, at.Unix(), ip, ok)
	return err
}

// KnownLoginIP reports whether ip has signed in successfully before.
func (s *Store) KnownLoginIP(ip string) (bool, error) {
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM logins WHERE ip=? AND ok=1 LIMIT 1`, ip).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Prune drops samples and closed incidents older than retention, day counts older than
// DailyKeep, and login records older than 90 days.
func (s *Store) Prune(now time.Time, retention time.Duration) error {
	cut := now.Add(-retention).Unix()
	stmts := []struct {
		q   string
		arg int64
	}{
		{`DELETE FROM samples WHERE ts < ?`, cut},
		{`DELETE FROM incidents WHERE ended IS NOT NULL AND ended < ?`, cut},
		{`DELETE FROM events WHERE ts < ?`, cut},
		{`DELETE FROM daily WHERE day < ?`, now.Add(-DailyKeep).Unix()},
		{`DELETE FROM logins WHERE ts < ?`, now.Add(-90 * 24 * time.Hour).Unix()},
	}
	for _, st := range stmts {
		if _, err := s.db.Exec(st.q, st.arg); err != nil {
			return err
		}
	}
	return nil
}
