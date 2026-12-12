// Package collect gathers raw observations from the host, Docker, apps and databases.
package collect

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"

	"monitor/internal/config"
	"monitor/internal/model"
)

// Collector produces results for one or more targets. Failures are reported as
// results with Up=false, never as a Go error, so one bad target never hides the others.
type Collector interface {
	Collect(ctx context.Context) []model.Result
}

// Build creates every collector monitor.yaml enables.
func Build(cfg *config.Config) ([]Collector, error) {
	var cs []Collector
	var docker *Docker
	// Database servers report their version; annotate it with end-of-life data too.
	var dbEOL *EOL
	if cfg.Versions.Enabled && cfg.Versions.EOLCheck {
		dbEOL = NewEOL(nil)
	}
	withEOL := func(c Collector, product string) Collector {
		if dbEOL == nil {
			return c
		}
		return eolAnnotated{c, dbEOL, product}
	}
	if cfg.Host.Enabled {
		cs = append(cs, NewHost(cfg.Host.DiskPath))
	}
	if cfg.Docker.Enabled {
		d, err := NewDocker(cfg.Docker.Endpoint, cfg.Docker.Exclude)
		if err != nil {
			return nil, err
		}
		docker = d
		cs = append(cs, d)
	}
	if len(cfg.HTTP) > 0 {
		cs = append(cs, NewHTTP(cfg.HTTP))
	}
	if cfg.PM2.Enabled {
		cs = append(cs, NewPM2(cfg.PM2.Command, cfg.PM2.File))
	}
	if len(cfg.Postgres) > 0 {
		p, err := NewPostgres(cfg.Postgres)
		if err != nil {
			return nil, err
		}
		cs = append(cs, withEOL(p, "postgresql"))
	}
	if len(cfg.Redis) > 0 {
		cs = append(cs, withEOL(NewRedis(cfg.Redis), "redis"))
	}
	if len(cfg.Mongo) > 0 {
		m, err := NewMongo(cfg.Mongo)
		if err != nil {
			return nil, err
		}
		cs = append(cs, withEOL(m, "mongodb"))
	}
	if len(cfg.Nginx) > 0 {
		cs = append(cs, NewNginx(cfg.Nginx))
	}
	if len(cfg.LiveKit) > 0 {
		cs = append(cs, NewLiveKit(cfg.LiveKit))
	}
	if len(cfg.TLS.Domains) > 0 {
		cs = append(cs, NewTLS(cfg.TLS))
	}
	if cfg.Versions.Enabled {
		cs = append(cs, NewVersions(cfg.Versions, docker))
	}
	return cs, nil
}

// eolAnnotated adds end-of-life info to results that carry Info["version"].
type eolAnnotated struct {
	Collector
	eol     *EOL
	product string
}

func (e eolAnnotated) Collect(ctx context.Context) []model.Result {
	rs := e.Collector.Collect(ctx)
	for i := range rs {
		if v := rs[i].Info["version"]; v != "" {
			e.eol.Annotate(&rs[i], e.product, v)
		}
	}
	return rs
}

// parallel runs fn for each index with bounded concurrency and collects the results in order.
func parallel(n, limit int, fn func(i int) model.Result) []model.Result {
	out := make([]model.Result, n)
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			out[i] = fn(i)
		}(i)
	}
	wg.Wait()
	return out
}

// shortErr turns network errors into something that fits on a card.
func shortErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return errors.New("timeout")
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return errors.New("timeout")
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		msg := oe.Err.Error()
		if strings.Contains(msg, "connection refused") {
			return errors.New("connection refused")
		}
		return fmt.Errorf("%s: %s", oe.Op, msg)
	}
	return err
}
