package collect

import (
	"context"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	psnet "github.com/shirou/gopsutil/v4/net"

	"monitor/internal/model"
)

// Host reads CPU, memory, disk, load, network and uptime. In a container, set
// HOST_PROC and HOST_SYS to the host's /proc and /sys mounts (gopsutil reads them).
type Host struct {
	diskPath string
	cores    int
	prevAt   time.Time
	prevRx   uint64
	prevTx   uint64
}

func NewHost(diskPath string) *Host {
	if diskPath == "" {
		diskPath = "/"
	}
	n, _ := cpu.Counts(true)
	return &Host{diskPath: diskPath, cores: n}
}

func (h *Host) Collect(ctx context.Context) []model.Result {
	r := model.NewResult("host", model.KindHost, "VPS host")
	var warnings []string
	warn := func(what string, err error) { warnings = append(warnings, what+": "+err.Error()) }

	if p, err := cpu.PercentWithContext(ctx, 0, false); err != nil {
		warn("cpu", err)
	} else if len(p) > 0 {
		r.Set("cpu", p[0])
	}
	if vm, err := mem.VirtualMemoryWithContext(ctx); err != nil {
		warn("memory", err)
	} else {
		r.Set("ram", vm.UsedPercent)
		r.Set("ram_total_gb", float64(vm.Total)/(1<<30))
	}
	if du, err := disk.UsageWithContext(ctx, h.diskPath); err != nil {
		warn("disk", err)
	} else {
		r.Set("disk", du.UsedPercent)
		r.Set("disk_free_gb", float64(du.Free)/(1<<30))
	}
	if la, err := load.AvgWithContext(ctx); err != nil {
		warn("load", err)
	} else {
		r.Set("load1", la.Load1)
		r.Set("load5", la.Load5)
		r.Set("load15", la.Load15)
	}
	if h.cores > 0 {
		r.Set("cores", float64(h.cores))
	}
	if up, err := host.UptimeWithContext(ctx); err != nil {
		warn("uptime", err)
	} else {
		r.Set("uptime_s", float64(up))
	}
	if rx, tx, err := netTotals(ctx); err != nil {
		warn("network", err)
	} else {
		now := time.Now()
		if !h.prevAt.IsZero() && rx >= h.prevRx && tx >= h.prevTx {
			if dt := now.Sub(h.prevAt).Seconds(); dt > 0 {
				r.Set("net_in_bps", float64(rx-h.prevRx)/dt)
				r.Set("net_out_bps", float64(tx-h.prevTx)/dt)
			}
		}
		h.prevAt, h.prevRx, h.prevTx = now, rx, tx
	}
	if len(warnings) > 0 {
		r.Info["warnings"] = strings.Join(warnings, "; ")
	}
	return []model.Result{r}
}

// netTotals sums traffic on real interfaces, skipping loopback and Docker bridges.
func netTotals(ctx context.Context) (rx, tx uint64, err error) {
	counters, err := psnet.IOCountersWithContext(ctx, true)
	if err != nil {
		return 0, 0, err
	}
	for _, c := range counters {
		n := c.Name
		if n == "lo" || strings.HasPrefix(n, "lo0") || strings.HasPrefix(n, "veth") ||
			strings.HasPrefix(n, "docker") || strings.HasPrefix(n, "br-") {
			continue
		}
		rx += c.BytesRecv
		tx += c.BytesSent
	}
	return rx, tx, nil
}
