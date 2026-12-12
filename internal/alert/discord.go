// Package alert posts messages to a Discord webhook with a per-key cooldown.
package alert

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"
)

type Discord struct {
	url      string
	cooldown time.Duration
	client   *http.Client

	mu   sync.Mutex
	last map[string]time.Time
}

// NewDiscord returns a notifier. With an empty url it only logs.
func NewDiscord(url string, cooldown time.Duration) *Discord {
	return &Discord{url: url, cooldown: cooldown, client: &http.Client{Timeout: 10 * time.Second}, last: map[string]time.Time{}}
}

func (d *Discord) Enabled() bool { return d.url != "" }

// Notify sends msg unless key was notified within the cooldown. It reports whether it sent.
func (d *Discord) Notify(key, msg string) bool {
	d.mu.Lock()
	if t, ok := d.last[key]; ok && time.Since(t) < d.cooldown {
		d.mu.Unlock()
		slog.Info("alert suppressed by cooldown", "key", key)
		return false
	}
	d.last[key] = time.Now()
	d.mu.Unlock()
	d.Send(msg)
	return true
}

// Send posts msg in the background, bypassing the cooldown.
func (d *Discord) Send(msg string) {
	slog.Info("alert", "msg", msg, "discord", d.Enabled())
	if !d.Enabled() {
		return
	}
	go d.post(msg)
}

func (d *Discord) post(msg string) {
	body, _ := json.Marshal(map[string]any{
		"username":         "Monitor",
		"content":          msg,
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
	for attempt := 0; attempt < 3; attempt++ {
		resp, err := d.client.Post(d.url, "application/json", bytes.NewReader(body))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 300 {
				return
			}
			if resp.StatusCode == http.StatusTooManyRequests {
				if s, _ := strconv.ParseFloat(resp.Header.Get("Retry-After"), 64); s > 0 && s < 30 {
					time.Sleep(time.Duration(s * float64(time.Second)))
					continue
				}
			}
			slog.Warn("discord webhook failed", "status", resp.Status)
		} else {
			slog.Warn("discord webhook failed", "err", err)
		}
		time.Sleep(2 * time.Second)
	}
}
