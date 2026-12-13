// Command monitor is a single-binary VPS health dashboard.
//
//	monitor serve [-config monitor.yaml]   run the collector, API and dashboard
//	monitor hash-password                  print an argon2id hash for MONITOR_ADMIN_HASH
//	monitor healthcheck [-url URL]         exit 0 when the server answers /healthz (for Docker HEALTHCHECK)
//	monitor version
package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"monitor/internal/alert"
	"monitor/internal/auth"
	"monitor/internal/collect"
	"monitor/internal/config"
	"monitor/internal/engine"
	"monitor/internal/store"
	"monitor/internal/updates"
	"monitor/internal/web"
)

// Set at build time: -ldflags "-X main.version=... -X main.buildTime=2026-12-13T10:00:00Z"
var (
	version   = "dev"
	buildTime = ""
)

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  monitor serve [-config monitor.yaml]
  monitor hash-password
  monitor healthcheck [-url http://127.0.0.1:8080/healthz]
  monitor version`)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "hash-password":
		err = hashPassword()
	case "healthcheck":
		err = healthcheck(os.Args[2:])
	case "version":
		fmt.Println(version)
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "monitor:", err)
		os.Exit(1)
	}
}

// healthcheck is for the image's HEALTHCHECK: distroless has no curl or wget.
func healthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ExitOnError)
	def := os.Getenv("MONITOR_HEALTH_URL")
	if def == "" {
		def = "http://127.0.0.1:8080/healthz"
	}
	url := fs.String("url", def, "health endpoint")
	_ = fs.Parse(args)
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get(*url)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("health check: %s", res.Status)
	}
	return nil
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	def := os.Getenv("MONITOR_CONFIG")
	if def == "" {
		def = "monitor.yaml"
	}
	cfgPath := fs.String("config", def, "path to monitor.yaml")
	_ = fs.Parse(args)

	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if err := auth.CheckHash(cfg.AdminHash); err != nil {
		return fmt.Errorf("MONITOR_ADMIN_HASH %v (create one with: monitor hash-password)", err)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "monitor.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	collectors, err := collect.Build(cfg)
	if err != nil {
		return err
	}
	alerts := alert.NewDiscord(cfg.DiscordWebhook, cfg.Alerts.Cooldown)
	if !alerts.Enabled() {
		slog.Warn("MONITOR_DISCORD_WEBHOOK is empty: alerts are only logged")
	}
	eng := engine.New(collectors, st, alerts, cfg.Alerts.NotifyOn, cfg.Interval, cfg.Retention)
	var upd *updates.Reader
	if cfg.Updates.Enabled {
		upd = updates.New(cfg.Updates.File, cfg.Updates.RequestFile)
		eng.SetUpdates(upd)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go eng.Run(ctx)

	sessions := auth.NewSessions(cfg.Auth.SessionTTL)
	limiter := auth.NewLimiter(5, 15*time.Minute, 15*time.Minute)
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				sessions.Sweep(now)
				limiter.Sweep(now)
			}
		}
	}()

	turnstile := auth.NewTurnstile(cfg.TurnstileSecret)
	if !turnstile.Enabled() {
		slog.Warn("Turnstile is OFF (no MONITOR_TURNSTILE_SECRET); fine for local use, not for production")
	}
	var access *auth.Access
	if cfg.Auth.AccessTeamDomain != "" {
		access = auth.NewAccess(cfg.Auth.AccessTeamDomain, cfg.Auth.AccessAUD)
	} else {
		slog.Warn("Cloudflare Access JWT check is OFF (auth.access_team_domain not set)")
	}

	deployed := time.Now()
	if t, err := time.Parse(time.RFC3339, buildTime); err == nil {
		deployed = t
	}
	srv, err := web.New(web.Deps{
		Engine: eng, Store: st, Updates: upd, Sessions: sessions, Limiter: limiter, Turnstile: turnstile,
		Access: access, Alerts: alerts, AdminHash: cfg.AdminHash,
		TurnstileSiteKey: cfg.Auth.TurnstileSiteKey, TrustCFIP: cfg.Auth.TrustCFConnectingIP,
		Groups: cfg.Groups, Version: version, Deployed: deployed,
	})
	if err != nil {
		return err
	}
	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(sctx)
	}()
	slog.Info("monitor listening", "addr", cfg.Listen, "version", version, "collectors", len(collectors))
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func hashPassword() error {
	var pw []byte
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "Admin password: ")
		p1, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		fmt.Fprint(os.Stderr, "Repeat: ")
		p2, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		if !bytes.Equal(p1, p2) {
			return errors.New("passwords do not match")
		}
		pw = p1
	} else {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return errors.New("no password on stdin")
		}
		pw = []byte(strings.TrimRight(line, "\r\n"))
	}
	if len(pw) < 12 {
		return errors.New("use at least 12 characters")
	}
	h, err := auth.HashPassword(string(pw))
	if err != nil {
		return err
	}
	fmt.Println(h)
	fmt.Fprintln(os.Stderr, "\nPut it in .env with single quotes so $ is not expanded:\nMONITOR_ADMIN_HASH='"+h+"'")
	return nil
}
