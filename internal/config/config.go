// Package config loads monitor.yaml and the secrets that come from the environment.
package config

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Listen    string        `yaml:"listen"`
	DataDir   string        `yaml:"data_dir"`
	Interval  time.Duration `yaml:"interval"`
	Retention time.Duration `yaml:"retention"`

	Host     HostConfig        `yaml:"host"`
	Docker   DockerConfig      `yaml:"docker"`
	HTTP     []HTTPTarget      `yaml:"http"`
	PM2      PM2Config         `yaml:"pm2"`
	Postgres []DSNTarget       `yaml:"postgres"`
	Redis    []RedisTarget     `yaml:"redis"`
	Mongo    []DSNTarget       `yaml:"mongo"`
	Nginx    []URLTarget       `yaml:"nginx"`
	LiveKit  []LiveKitTarget   `yaml:"livekit"`
	TLS      TLSConfig         `yaml:"tls"`
	Versions VersionsConfig    `yaml:"versions"`
	Updates  UpdatesConfig     `yaml:"updates"`
	Groups   map[string]string `yaml:"groups"`
	Auth     AuthConfig        `yaml:"auth"`
	Alerts   AlertConfig       `yaml:"alerts"`

	// Secrets, read from the environment only.
	AdminHash       string `yaml:"-"`
	TurnstileSecret string `yaml:"-"`
	DiscordWebhook  string `yaml:"-"`
}

type HostConfig struct {
	Enabled  bool   `yaml:"enabled"`
	DiskPath string `yaml:"disk_path"`
}

type DockerConfig struct {
	Enabled  bool     `yaml:"enabled"`
	Endpoint string   `yaml:"endpoint"`
	Exclude  []string `yaml:"exclude"`
}

type HTTPTarget struct {
	Name    string        `yaml:"name"`
	URL     string        `yaml:"url"`
	SlowMs  int           `yaml:"slow_ms"`
	Timeout time.Duration `yaml:"timeout"`
}

type PM2Config struct {
	Enabled bool     `yaml:"enabled"`
	Command []string `yaml:"command"`
	File    string   `yaml:"file"`
}

// DSNTarget names an environment variable that holds the connection string,
// so passwords stay out of monitor.yaml.
type DSNTarget struct {
	Name   string `yaml:"name"`
	DSNEnv string `yaml:"dsn_env"`
	DSN    string `yaml:"-"`
}

type RedisTarget struct {
	Name        string `yaml:"name"`
	Addr        string `yaml:"addr"`
	PasswordEnv string `yaml:"password_env"`
	Password    string `yaml:"-"`
}

type URLTarget struct {
	Name string `yaml:"name"`
	URL  string `yaml:"url"`
}

type LiveKitTarget struct {
	Name           string         `yaml:"name"`
	URL            string         `yaml:"url"`
	Metrics        LiveKitMetrics `yaml:"metrics"`
	PacketLossWarn float64        `yaml:"packet_loss_warn"`
}

type LiveKitMetrics struct {
	Rooms        string `yaml:"rooms"`
	Participants string `yaml:"participants"`
	PacketLoss   string `yaml:"packet_loss"`
	Jitter       string `yaml:"jitter"`
}

type TLSConfig struct {
	Domains    []string      `yaml:"domains"`
	WarnDays   int           `yaml:"warn_days"`
	CritDays   int           `yaml:"crit_days"`
	CheckEvery time.Duration `yaml:"check_every"`
	RequirePQ  bool          `yaml:"require_post_quantum"`
}

type VersionsConfig struct {
	Enabled  bool             `yaml:"enabled"`
	EOLCheck bool             `yaml:"eol_check"`
	Commands []VersionCommand `yaml:"commands"`
	// File, when set, is a JSON object {"node": "v22.11.0", ...} of command output
	// written on the host (deploy/host-snapshot.sh). Monitor reads each command's
	// output from it by name instead of running the command, for use in a container.
	File string `yaml:"file"`
}

type UpdatesConfig struct {
	Enabled     bool   `yaml:"enabled"`
	File        string `yaml:"file"`
	RequestFile string `yaml:"request_file"`
}

// VersionCommand runs Cmd and reads the first dotted version number from its output.
// Product is the endoflife.date product id used for end-of-life checks ("" skips them).
type VersionCommand struct {
	Name    string   `yaml:"name"`
	Product string   `yaml:"product"`
	Cmd     []string `yaml:"cmd"`
}

// DefaultVersionCommands are checked when versions.commands is empty.
var DefaultVersionCommands = []VersionCommand{
	{Name: "node", Product: "nodejs", Cmd: []string{"node", "--version"}},
	{Name: "python", Product: "python", Cmd: []string{"python3", "--version"}},
	{Name: "go", Product: "go", Cmd: []string{"go", "version"}},
	{Name: "pm2", Cmd: []string{"pm2", "--version"}},
	{Name: "nginx", Product: "nginx", Cmd: []string{"nginx", "-v"}},
	{Name: "bun", Product: "bun", Cmd: []string{"bun", "--version"}},
	{Name: "java", Product: "oracle-jdk", Cmd: []string{"java", "-version"}},
	{Name: "php", Product: "php", Cmd: []string{"php", "--version"}},
}

type AuthConfig struct {
	TurnstileSiteKey    string        `yaml:"turnstile_site_key"`
	AccessTeamDomain    string        `yaml:"access_team_domain"`
	AccessAUD           string        `yaml:"access_aud"`
	SessionTTL          time.Duration `yaml:"session_ttl"`
	TrustCFConnectingIP bool          `yaml:"trust_cf_connecting_ip"`
}

type AlertConfig struct {
	Cooldown time.Duration `yaml:"cooldown"`
	// NotifyOn picks which activity goes to Discord: down, recovery, degraded,
	// restart, deploy, appeared, gone, login, lockout, update, reboot.
	NotifyOn []string `yaml:"notify_on"`
}

// Default returns the config used for any field monitor.yaml leaves out.
func Default() *Config {
	return &Config{
		Listen:    "127.0.0.1:8080",
		DataDir:   "./data",
		Interval:  15 * time.Second,
		Retention: 7 * 24 * time.Hour,
		Host:      HostConfig{Enabled: true, DiskPath: "/"},
		Docker:    DockerConfig{Enabled: true, Endpoint: "unix:///var/run/docker.sock"},
		PM2:       PM2Config{Command: []string{"pm2", "jlist"}},
		TLS:       TLSConfig{WarnDays: 21, CritDays: 7, CheckEvery: time.Hour},
		Versions:  VersionsConfig{Enabled: true, EOLCheck: true},
		Updates:   UpdatesConfig{Enabled: true},
		Auth:      AuthConfig{SessionTTL: 12 * time.Hour, TrustCFConnectingIP: true},
		Alerts:    AlertConfig{Cooldown: 10 * time.Minute, NotifyOn: []string{"down", "recovery", "login", "update", "reboot"}},
	}
}

// Load reads the YAML file at path, then the secrets from the environment.
func Load(path string) (*Config, error) {
	cfg := Default()
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open config: %w", err)
	}
	defer f.Close()
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cfg.AdminHash = strings.TrimSpace(os.Getenv("MONITOR_ADMIN_HASH"))
	cfg.TurnstileSecret = strings.TrimSpace(os.Getenv("MONITOR_TURNSTILE_SECRET"))
	cfg.DiscordWebhook = strings.TrimSpace(os.Getenv("MONITOR_DISCORD_WEBHOOK"))
	if ep := strings.TrimSpace(os.Getenv("MONITOR_DOCKER_ENDPOINT")); ep != "" {
		cfg.Docker.Endpoint = ep
	}
	if err := cfg.resolve(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

func (c *Config) resolve() error {
	if c.Interval < 5*time.Second {
		return errors.New("interval must be at least 5s")
	}
	if c.Retention < 24*time.Hour {
		return errors.New("retention must be at least 24h")
	}
	names := map[string]bool{}
	unique := func(kind, name string) error {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("%s target without a name", kind)
		}
		key := kind + ":" + name
		if names[key] {
			return fmt.Errorf("duplicate %s target %q", kind, name)
		}
		names[key] = true
		return nil
	}
	checkURL := func(kind, name, raw string) error {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%s %q: url must be http(s)://host/...", kind, name)
		}
		return nil
	}
	for _, t := range c.HTTP {
		if err := unique("http", t.Name); err != nil {
			return err
		}
		if err := checkURL("http", t.Name, t.URL); err != nil {
			return err
		}
	}
	for _, t := range c.Nginx {
		if err := unique("nginx", t.Name); err != nil {
			return err
		}
		if err := checkURL("nginx", t.Name, t.URL); err != nil {
			return err
		}
	}
	for i := range c.LiveKit {
		t := &c.LiveKit[i]
		if err := unique("livekit", t.Name); err != nil {
			return err
		}
		if err := checkURL("livekit", t.Name, t.URL); err != nil {
			return err
		}
		if t.Metrics.Rooms == "" {
			t.Metrics.Rooms = "livekit_room_total"
		}
		if t.Metrics.Participants == "" {
			t.Metrics.Participants = "livekit_participant_total"
		}
		if t.PacketLossWarn == 0 {
			t.PacketLossWarn = 5
		}
	}
	for _, list := range []struct {
		kind    string
		targets []DSNTarget
	}{{"postgres", c.Postgres}, {"mongo", c.Mongo}} {
		for i := range list.targets {
			t := &list.targets[i]
			if err := unique(list.kind, t.Name); err != nil {
				return err
			}
			if t.DSNEnv == "" {
				return fmt.Errorf("%s %q: set dsn_env to the name of an environment variable", list.kind, t.Name)
			}
			t.DSN = os.Getenv(t.DSNEnv)
			if t.DSN == "" {
				return fmt.Errorf("%s %q: environment variable %s is empty", list.kind, t.Name, t.DSNEnv)
			}
		}
	}
	for i := range c.Redis {
		t := &c.Redis[i]
		if err := unique("redis", t.Name); err != nil {
			return err
		}
		if t.Addr == "" {
			return fmt.Errorf("redis %q: addr is required (host:port)", t.Name)
		}
		if t.PasswordEnv != "" {
			t.Password = os.Getenv(t.PasswordEnv)
		}
	}
	if len(c.Versions.Commands) == 0 {
		c.Versions.Commands = DefaultVersionCommands
	}
	if c.Updates.Enabled && c.Updates.File == "" && c.Versions.File != "" {
		c.Updates.File = filepath.Join(filepath.Dir(c.Versions.File), "updates.json")
	}
	if c.Updates.Enabled && c.Updates.RequestFile == "" {
		if _, err := os.Stat("/run/monitor-check"); err == nil {
			c.Updates.RequestFile = "/run/monitor-check"
		}
	}
	if c.TLS.CritDays <= 0 || c.TLS.WarnDays < c.TLS.CritDays {
		return errors.New("tls: need 0 < crit_days <= warn_days")
	}
	if c.Auth.AccessTeamDomain != "" && c.Auth.AccessAUD == "" {
		return errors.New("auth: access_aud is required when access_team_domain is set")
	}
	if c.Auth.TurnstileSiteKey != "" && c.TurnstileSecret == "" {
		return errors.New("auth: turnstile_site_key is set but MONITOR_TURNSTILE_SECRET is empty")
	}
	if c.Auth.SessionTTL <= 0 {
		return errors.New("auth: session_ttl must be positive")
	}
	return nil
}
