// Package model holds the types shared by collectors, rules, storage and the web layer.
package model

import "math"

// Level is the health verdict for one target.
type Level string

const (
	Unknown Level = ""
	Green   Level = "green"
	Yellow  Level = "yellow"
	Red     Level = "red"
)

// Rank orders levels so the worst can be picked: green 0, yellow 1, red 2, unknown -1.
func (l Level) Rank() int {
	switch l {
	case Green:
		return 0
	case Yellow:
		return 1
	case Red:
		return 2
	}
	return -1
}

// LevelFromRank is the inverse of Rank.
func LevelFromRank(r int) Level {
	switch r {
	case 0:
		return Green
	case 1:
		return Yellow
	case 2:
		return Red
	}
	return Unknown
}

// Worse returns whichever of a and b is less healthy.
func Worse(a, b Level) Level {
	if b.Rank() > a.Rank() {
		return b
	}
	return a
}

// Kind says which collector produced a result.
type Kind string

const (
	KindHost     Kind = "host"
	KindDocker   Kind = "docker"
	KindHTTP     Kind = "http"
	KindPM2      Kind = "pm2"
	KindPostgres Kind = "postgres"
	KindRedis    Kind = "redis"
	KindMongo    Kind = "mongo"
	KindNginx    Kind = "nginx"
	KindLiveKit  Kind = "livekit"
	KindTLS      Kind = "tls"
	KindVersion  Kind = "version"
)

// Result is one observation of one target.
type Result struct {
	ID      string             `json:"id"`
	Kind    Kind               `json:"kind"`
	Name    string             `json:"name"`
	Up      bool               `json:"up"`
	Err     string             `json:"error,omitempty"`
	Metrics map[string]float64 `json:"metrics"`
	Info    map[string]string  `json:"info,omitempty"`
	// Limits carries per-target thresholds from config to the rules. Not sent to the browser.
	Limits map[string]float64 `json:"-"`
}

// NewResult returns a healthy result with empty maps.
func NewResult(id string, kind Kind, name string) Result {
	return Result{ID: id, Kind: kind, Name: name, Up: true,
		Metrics: map[string]float64{}, Info: map[string]string{}, Limits: map[string]float64{}}
}

// Fail marks the result down with the error text.
func (r *Result) Fail(err error) {
	r.Up = false
	if err != nil {
		r.Err = err.Error()
	}
}

// Set stores a metric, dropping NaN and Inf so JSON encoding never fails.
func (r *Result) Set(key string, v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	r.Metrics[key] = v
}

var primaryMetric = map[Kind]string{
	KindHost:     "cpu",
	KindDocker:   "cpu_pct",
	KindHTTP:     "latency_ms",
	KindPM2:      "mem_mb",
	KindPostgres: "latency_ms",
	KindRedis:    "latency_ms",
	KindMongo:    "latency_ms",
	KindNginx:    "active",
	KindLiveKit:  "participants",
	KindTLS:      "days_left",
}

// Primary returns the metric drawn in sparklines and drill-down charts.
func (r Result) Primary() (float64, bool) {
	v, ok := r.Metrics[primaryMetric[r.Kind]]
	return v, ok
}
