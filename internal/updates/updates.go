// Package updates reads the host software/image inventory written by deploy/updates.py
// and manages the signal file used to request an immediate host check.
package updates

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxReportBytes = 16 << 20
	checkCooldown  = 15 * time.Second
	pendingTimeout = 3 * time.Minute
	maxSummaryHist = 50
)

// ErrRateLimited is returned by RequestCheck when called within the 15s cooldown.
var ErrRateLimited = errors.New("rate limited")

// Raw JSON types matching deploy/updates.py output.
type RawReport struct {
	Checked  int64                 `json:"checked"`
	Request  int64                 `json:"request"`
	Reboot   bool                  `json:"reboot"`
	Errors   []string              `json:"errors"`
	Reasons  []string              `json:"reasons"`
	Kernel   string                `json:"kernel"`
	Indexes  int64                 `json:"indexes"`
	Packages map[string]RawPackage `json:"packages"`
	Runtimes map[string]RawRuntime `json:"runtimes"`
	Images   map[string]RawImage   `json:"images"`
	History  []Change              `json:"history"`
}

type RawPackage struct {
	Version  string `json:"version"`
	Update   string `json:"update,omitempty"`
	Security bool   `json:"security,omitempty"`
	Held     bool   `json:"held,omitempty"`
}

type RawRuntime struct {
	Version string `json:"version"`
}

type RawImage struct {
	Ref     string   `json:"ref"`
	Version string   `json:"version"`
	Status  string   `json:"status"`
	Update  string   `json:"update,omitempty"`
	Checked int64    `json:"checked,omitempty"`
	Digests []string `json:"digests,omitempty"`
}

type Change struct {
	TS    int64  `json:"ts"`
	Group string `json:"group"`
	Name  string `json:"name"`
	Old   string `json:"old"`
	New   string `json:"new"`
}

// API response types.
type Package struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Update   string `json:"update,omitempty"`
	Security bool   `json:"security,omitempty"`
	Held     bool   `json:"held,omitempty"`
}

type Image struct {
	Container    string `json:"container"`
	Ref          string `json:"ref"`
	Version      string `json:"version"`
	Status       string `json:"status"`
	Update       string `json:"update,omitempty"`
	UpdateDigest string `json:"update_digest,omitempty"`
	Checked      int64  `json:"checked,omitempty"`
}

type Summary struct {
	Available          bool      `json:"available"`
	CanCheck           bool      `json:"can_check"`
	PendingCheck       bool      `json:"pending_check"`
	Checked            int64     `json:"checked"`
	Request            int64     `json:"request"`
	Indexes            int64     `json:"indexes"`
	Errors             []string  `json:"errors"`
	Reboot             bool      `json:"reboot"`
	Reasons            []string  `json:"reasons"`
	Kernel             string    `json:"kernel"`
	PackagesTotal      int       `json:"packages_total"`
	PackagesUpgradable int       `json:"packages_upgradable"`
	PackagesSecurity   int       `json:"packages_security"`
	PackagesHeld       int       `json:"packages_held"`
	Packages           []Package `json:"packages"`
	ImagesTotal        int       `json:"images_total"`
	ImagesChanged      int       `json:"images_changed"`
	ImagesUnavailable  int       `json:"images_unavailable"`
	Images             []Image   `json:"images"`
	History            []Change  `json:"history"`
}

type Reader struct {
	file        string
	requestFile string

	mu            sync.Mutex
	mtime         time.Time
	size          int64
	hasCache      bool
	raw           RawReport
	summary       Summary
	allPackages   []Package
	lastCheckAt   time.Time
	lastRequested int64
}

func New(file, requestFile string) *Reader {
	return &Reader{
		file:        file,
		requestFile: requestFile,
	}
}

func (r *Reader) CanCheck() bool {
	return r != nil && r.requestFile != ""
}

func (r *Reader) emptySummary() Summary {
	return Summary{
		Available: false,
		CanCheck:  r.CanCheck(),
		Errors:    []string{},
		Reasons:   []string{},
		Packages:  []Package{},
		Images:    []Image{},
		History:   []Change{},
	}
}

// Summary returns the cached update summary, reloading updates.json only when mtime or size changes.
func (r *Reader) Summary() Summary {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refreshLocked()
	sum := r.summary
	sum.CanCheck = r.CanCheck()
	sum.PendingCheck = r.isPendingLocked()
	return sum
}

// AllPackages returns all installed packages sorted (security -> upgradable -> name) alongside the summary.
func (r *Reader) AllPackages() ([]Package, Summary) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refreshLocked()
	sum := r.summary
	sum.CanCheck = r.CanCheck()
	sum.PendingCheck = r.isPendingLocked()
	pkgs := make([]Package, len(r.allPackages))
	copy(pkgs, r.allPackages)
	return pkgs, sum
}

func (r *Reader) isPendingLocked() bool {
	if r.lastRequested <= 0 || time.Since(r.lastCheckAt) >= pendingTimeout {
		return false
	}
	return r.summary.Request < r.lastRequested
}

func (r *Reader) refreshLocked() {
	if r.file == "" {
		r.hasCache = false
		r.summary = r.emptySummary()
		r.allPackages = nil
		return
	}
	info, err := os.Stat(r.file)
	if err != nil || info.Size() == 0 {
		r.hasCache = false
		r.summary = r.emptySummary()
		r.allPackages = nil
		return
	}
	if r.hasCache && info.ModTime().Equal(r.mtime) && info.Size() == r.size {
		return
	}
	f, err := os.Open(r.file)
	if err != nil {
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxReportBytes))
	if err != nil {
		return
	}
	var raw RawReport
	if err := json.Unmarshal(data, &raw); err != nil {
		return
	}
	r.mtime = info.ModTime()
	r.size = info.Size()
	r.hasCache = true
	r.raw = raw
	r.summary, r.allPackages = buildSummary(raw, r.CanCheck())
}

// RequestCheck touches the signal file so deploy/updates.py runs a forced scan on the next cron tick.
func (r *Reader) RequestCheck() (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.lastCheckAt.IsZero() && time.Since(r.lastCheckAt) < checkCooldown {
		return 0, ErrRateLimited
	}
	r.lastCheckAt = time.Now()
	if r.requestFile == "" {
		return 0, nil
	}
	// Open without O_CREAT first: in the container /run/monitor-check is a bind-mounted
	// 0622 file owned by the host deploy user on a read_only filesystem.
	f, err := os.OpenFile(r.requestFile, os.O_WRONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		f, err = os.OpenFile(r.requestFile, os.O_WRONLY|os.O_CREATE, 0o622)
	}
	if err != nil {
		return 0, err
	}
	if _, err := f.Write([]byte{'\n'}); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Truncate(0); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	st, err := os.Stat(r.requestFile)
	if err != nil {
		return 0, err
	}
	stamp := st.ModTime().UnixMilli()
	r.lastRequested = stamp
	return stamp, nil
}

func shortDigest(s string) string {
	s = strings.TrimPrefix(s, "sha256:")
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

var imageStatusOrder = map[string]int{
	"Tag changed": 0,
	"Unavailable": 1,
	"No digest":   2,
	"Unsupported": 3,
	"Current":     4,
	"Pinned":      5,
}

func buildSummary(raw RawReport, canCheck bool) (Summary, []Package) {
	errorsSlice := raw.Errors
	if errorsSlice == nil {
		errorsSlice = []string{}
	}
	reasonsSlice := raw.Reasons
	if reasonsSlice == nil {
		reasonsSlice = []string{}
	}

	allPkgs := make([]Package, 0, len(raw.Packages))
	upgradable := make([]Package, 0)
	var secCount, heldCount int
	for name, p := range raw.Packages {
		pkg := Package{
			Name:     name,
			Version:  p.Version,
			Update:   p.Update,
			Security: p.Security,
			Held:     p.Held,
		}
		allPkgs = append(allPkgs, pkg)
		if p.Update != "" {
			upgradable = append(upgradable, pkg)
			if p.Security {
				secCount++
			}
			if p.Held {
				heldCount++
			}
		}
	}

	// Upgradable packages: security first, then non-held before held, then name.
	sort.Slice(upgradable, func(i, j int) bool {
		a, b := upgradable[i], upgradable[j]
		if a.Security != b.Security {
			return a.Security
		}
		if a.Held != b.Held {
			return !a.Held
		}
		return a.Name < b.Name
	})

	// All packages: security first, then upgradable, then non-held before held, then name.
	sort.Slice(allPkgs, func(i, j int) bool {
		a, b := allPkgs[i], allPkgs[j]
		if a.Security != b.Security {
			return a.Security
		}
		aUp, bUp := a.Update != "", b.Update != ""
		if aUp != bUp {
			return aUp
		}
		if a.Held != b.Held {
			return !a.Held
		}
		return a.Name < b.Name
	})

	imgs := make([]Image, 0, len(raw.Images))
	var changedCount, unavailCount int
	for container, im := range raw.Images {
		if im.Status == "Tag changed" {
			changedCount++
		} else if im.Status == "Unavailable" {
			unavailCount++
		}
		imgs = append(imgs, Image{
			Container:    container,
			Ref:          im.Ref,
			Version:      shortDigest(im.Version),
			Status:       im.Status,
			Update:       shortDigest(im.Update),
			UpdateDigest: im.Update,
			Checked:      im.Checked,
		})
	}
	sort.Slice(imgs, func(i, j int) bool {
		a, b := imgs[i], imgs[j]
		ra, okA := imageStatusOrder[a.Status]
		if !okA {
			ra = 99
		}
		rb, okB := imageStatusOrder[b.Status]
		if !okB {
			rb = 99
		}
		if ra != rb {
			return ra < rb
		}
		return strings.ToLower(a.Container) < strings.ToLower(b.Container)
	})

	hist := raw.History
	if hist == nil {
		hist = []Change{}
	} else if len(hist) > maxSummaryHist {
		hist = hist[:maxSummaryHist]
	}

	return Summary{
		Available:          true,
		CanCheck:           canCheck,
		Checked:            raw.Checked,
		Request:            raw.Request,
		Indexes:            raw.Indexes,
		Errors:             errorsSlice,
		Reboot:             raw.Reboot,
		Reasons:            reasonsSlice,
		Kernel:             raw.Kernel,
		PackagesTotal:      len(allPkgs),
		PackagesUpgradable: len(upgradable),
		PackagesSecurity:   secCount,
		PackagesHeld:       heldCount,
		Packages:           upgradable,
		ImagesTotal:        len(imgs),
		ImagesChanged:      changedCount,
		ImagesUnavailable:  unavailCount,
		Images:             imgs,
		History:            hist,
	}, allPkgs
}
