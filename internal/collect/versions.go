package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/host"

	"monitor/internal/config"
	"monitor/internal/model"
)

// Versions reports installed runtime versions (node, python, go, pm2, nginx, the
// Docker engine, the OS) and, optionally, end-of-life and update status from
// endoflife.date. Versions change rarely, so results are cached for 10 minutes.
type Versions struct {
	cmds   []config.VersionCommand
	file   string
	docker *Docker
	eol    *EOL

	mu    sync.Mutex
	at    time.Time
	cache []model.Result
}

func NewVersions(cfg config.VersionsConfig, docker *Docker) *Versions {
	v := &Versions{cmds: cfg.Commands, file: cfg.File, docker: docker}
	if cfg.EOLCheck {
		// When a lookup finishes, drop the cache so the next poll shows it.
		v.eol = NewEOL(func() { v.mu.Lock(); v.at = time.Time{}; v.mu.Unlock() })
	}
	return v
}

// Refresh drops cached runtime versions and end-of-life data so the next Collect re-reads them.
func (v *Versions) Refresh() {
	v.mu.Lock()
	v.at = time.Time{}
	v.cache = nil
	v.mu.Unlock()
	if v.eol != nil {
		v.eol.Clear()
	}
}

var versionRe = regexp.MustCompile(`\d+(?:\.\d+)+`)

func (v *Versions) Collect(ctx context.Context) []model.Result {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.cache != nil && time.Since(v.at) < 10*time.Minute {
		return v.cache
	}
	var out []model.Result
	add := func(name, product, version string, info map[string]string) {
		r := model.NewResult("version:"+name, model.KindVersion, name)
		r.Info["version"] = version
		if product != "" {
			r.Info["product"] = product
		}
		for k, val := range info {
			r.Info[k] = val
		}
		if v.eol != nil && product != "" && info["source"] == "" {
			v.eol.Annotate(&r, product, version)
		}
		out = append(out, r)
	}

	var snapshot map[string]string
	if v.file != "" {
		raw, err := os.ReadFile(v.file)
		if err == nil {
			err = json.Unmarshal(raw, &snapshot)
		}
		if err != nil {
			slog.Warn("versions snapshot unreadable", "file", v.file, "err", err)
		}
	}

	for _, c := range v.cmds {
		if len(c.Cmd) == 0 {
			continue
		}
		if v.file != "" {
			// Container mode: the host wrote each command's output into the snapshot.
			if ver := versionRe.FindString(snapshot[c.Name]); ver != "" {
				info := map[string]string{"command": strings.Join(c.Cmd, " ") + " (host snapshot)"}
				if installed, candidate := snapshot[c.Name+"_deb"], snapshot[c.Name+"_candidate"]; installed != "" && candidate != "" {
					ver = installed
					info["latest"] = candidate
					info["source"] = "Ubuntu APT"
					info["eol"] = "Ubuntu package"
					if installed != candidate {
						info["update"] = candidate
					}
				}
				add(c.Name, c.Product, ver, info)
			}
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		raw, err := exec.CommandContext(cctx, c.Cmd[0], c.Cmd[1:]...).CombinedOutput()
		cancel()
		if errors.Is(err, exec.ErrNotFound) {
			continue // not installed here: nothing to report
		}
		ver := versionRe.FindString(string(raw))
		if ver == "" {
			if err != nil {
				slog.Debug("version command failed", "name", c.Name, "err", err)
			}
			continue
		}
		add(c.Name, c.Product, ver, map[string]string{"command": strings.Join(c.Cmd, " ")})
	}

	if v.docker != nil {
		if ver, err := v.docker.EngineVersion(ctx); err == nil && ver != "" {
			add("docker", "docker-engine", ver, nil)
		}
	}

	if hi, err := host.InfoWithContext(ctx); err == nil && hi.PlatformVersion != "" {
		product := map[string]string{
			"ubuntu": "ubuntu", "debian": "debian", "darwin": "macos", "alpine": "alpine-linux",
			"centos": "centos", "rocky": "rocky-linux", "almalinux": "almalinux", "fedora": "fedora",
			"amazon": "amazon-linux", "rhel": "rhel",
		}[hi.Platform]
		name := "os"
		label := hi.Platform
		if hi.Platform == "darwin" {
			label = "macos"
		}
		version := hi.PlatformVersion
		if release := snapshot["ubuntu_release"]; product == "ubuntu" && strings.HasPrefix(release, version+".") {
			version = release
		}
		add(name, product, version, map[string]string{"platform": label, "kernel": hi.KernelVersion, "arch": hi.KernelArch})
	}

	v.cache, v.at = out, time.Now()
	return out
}

// ---------- endoflife.date ----------

// EOL looks up release lines on endoflife.date. Lookups run in the background and
// are cached for a day, so a poll never waits on the network.
type EOL struct {
	client   *http.Client
	onUpdate func()
	mu       sync.Mutex
	cache    map[string]eolEntry
	inflight map[string]bool
}

type eolEntry struct {
	at     time.Time
	cycles []eolCycle
	err    error
}

type eolCycle struct {
	Cycle  json.RawMessage `json:"cycle"`
	EOL    json.RawMessage `json:"eol"`
	Latest json.RawMessage `json:"latest"`
	LTS    json.RawMessage `json:"lts"`
}

func NewEOL(onUpdate func()) *EOL {
	return &EOL{client: &http.Client{Timeout: 15 * time.Second}, onUpdate: onUpdate,
		cache: map[string]eolEntry{}, inflight: map[string]bool{}}
}

// Clear drops all cached endoflife.date responses.
func (e *EOL) Clear() {
	e.mu.Lock()
	e.cache = map[string]eolEntry{}
	e.mu.Unlock()
}

func rawString(r json.RawMessage) string {
	var s string
	if json.Unmarshal(r, &s) == nil {
		return s
	}
	return strings.Trim(string(r), `"`)
}

// lookup returns cached cycles and starts a refresh when they are missing or stale.
func (e *EOL) lookup(product string) (cycles []eolCycle, err error, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c, have := e.cache[product]
	fresh := have && (c.err == nil && time.Since(c.at) < 24*time.Hour || c.err != nil && time.Since(c.at) < time.Hour)
	if !fresh && !e.inflight[product] {
		e.inflight[product] = true
		go e.refresh(product)
	}
	return c.cycles, c.err, have
}

func (e *EOL) refresh(product string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cycles, err := e.fetch(ctx, product)
	if err != nil {
		slog.Warn("end-of-life lookup failed", "product", product, "err", err)
	}
	e.mu.Lock()
	e.cache[product] = eolEntry{at: time.Now(), cycles: cycles, err: err}
	delete(e.inflight, product)
	e.mu.Unlock()
	if e.onUpdate != nil {
		e.onUpdate()
	}
}

func (e *EOL) fetch(ctx context.Context, product string) ([]eolCycle, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://endoflife.date/api/"+product+".json", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, shortErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("endoflife.date %s: %s", product, resp.Status)
	}
	var out []eolCycle
	err = json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&out)
	return out, err
}

// Annotate adds cycle, latest, update and end-of-life facts for version of product.
func (e *EOL) Annotate(r *model.Result, product, version string) {
	cycles, err, ok := e.lookup(product)
	switch {
	case !ok:
		r.Info["eol"] = "checking…"
		return
	case err != nil:
		r.Info["eol"] = "lookup failed"
		return
	}
	var best *eolCycle
	bestLen := 0
	for i := range cycles {
		c := rawString(cycles[i].Cycle)
		if (version == c || strings.HasPrefix(version, c+".")) && len(c) > bestLen {
			best, bestLen = &cycles[i], len(c)
		}
	}
	if best == nil {
		r.Info["eol"] = "unknown release line"
		return
	}
	r.Info["cycle"] = rawString(best.Cycle)
	if latest := rawString(best.Latest); latest != "" {
		r.Info["latest"] = latest
		if compareVersions(version, latest) < 0 {
			r.Info["update"] = latest
		}
	}
	if lts := rawString(best.LTS); lts != "" && lts != "false" {
		r.Info["lts"] = "yes"
	}
	switch eol := rawString(best.EOL); eol {
	case "true":
		r.Info["eol"] = "ended"
		r.Set("eol_days", -1)
	case "false", "":
		r.Info["eol"] = "not scheduled"
	default:
		if t, err := time.Parse("2006-01-02", eol); err == nil {
			r.Info["eol"] = eol
			r.Set("eol_days", time.Until(t).Hours()/24)
		}
	}
}

// compareVersions compares dotted numeric versions: -1, 0 or 1.
func compareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
