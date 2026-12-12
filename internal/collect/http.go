package collect

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"

	"monitor/internal/config"
	"monitor/internal/model"
)

// HTTPCheck GETs each app's health URL on a fresh connection, timing every phase.
type HTTPCheck struct {
	targets []config.HTTPTarget
	client  *http.Client
}

func NewHTTP(targets []config.HTTPTarget) *HTTPCheck {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true // measure DNS/connect/TLS on every check
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	return &HTTPCheck{
		targets: targets,
		client: &http.Client{
			Transport: tr,
			CheckRedirect: func(_ *http.Request, via []*http.Request) error {
				if len(via) >= 3 {
					return http.ErrUseLastResponse
				}
				return nil
			},
		},
	}
}

func (h *HTTPCheck) Collect(ctx context.Context) []model.Result {
	return parallel(len(h.targets), 16, func(i int) model.Result { return h.one(ctx, h.targets[i]) })
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func (h *HTTPCheck) one(ctx context.Context, t config.HTTPTarget) model.Result {
	r := model.NewResult("http:"+t.Name, model.KindHTTP, t.Name)
	r.Info["url"] = t.URL
	if t.SlowMs > 0 {
		r.Limits["slow_ms"] = float64(t.SlowMs)
	}
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Trace callbacks can run on dialer goroutines, so collect timings under a lock.
	var mu sync.Mutex
	var dnsStart, connStart, tlsStart, wrote time.Time
	phase := map[string]float64{}
	mark := func(p *time.Time) { mu.Lock(); *p = time.Now(); mu.Unlock() }
	done := func(key string, since *time.Time) {
		mu.Lock()
		if !since.IsZero() {
			phase[key] = ms(time.Since(*since))
		}
		mu.Unlock()
	}
	trace := &httptrace.ClientTrace{
		DNSStart:     func(httptrace.DNSStartInfo) { mark(&dnsStart) },
		DNSDone:      func(httptrace.DNSDoneInfo) { done("dns_ms", &dnsStart) },
		ConnectStart: func(_, _ string) { mark(&connStart) },
		ConnectDone: func(_, _ string, err error) {
			if err == nil {
				done("connect_ms", &connStart)
			}
		},
		TLSHandshakeStart: func() { mark(&tlsStart) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil {
				done("tls_ms", &tlsStart)
			}
		},
		WroteRequest:         func(httptrace.WroteRequestInfo) { mark(&wrote) },
		GotFirstResponseByte: func() { done("ttfb_ms", &wrote) },
	}
	defer func() {
		mu.Lock()
		for k, v := range phase {
			r.Set(k, v)
		}
		mu.Unlock()
	}()
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(cctx, trace), http.MethodGet, t.URL, nil)
	if err != nil {
		r.Fail(err)
		return r
	}
	req.Header.Set("User-Agent", "monitor-healthcheck/1")
	start := time.Now()
	resp, err := h.client.Do(req)
	if err != nil {
		r.Set("latency_ms", ms(time.Since(start)))
		if errors.Is(cctx.Err(), context.DeadlineExceeded) {
			r.Fail(fmt.Errorf("timeout after %s", timeout))
		} else {
			r.Fail(shortErr(err))
		}
		return r
	}
	n, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	r.Set("latency_ms", ms(time.Since(start)))
	r.Set("code", float64(resp.StatusCode))
	r.Set("bytes", float64(n))
	r.Info["protocol"] = resp.Proto
	if sv := resp.Header.Get("Server"); sv != "" {
		r.Info["server"] = sv
	}
	if resp.TLS != nil {
		TLSDetails(&r, *resp.TLS)
		if v, ok := r.Metrics["days_left"]; ok { // keep the card's cert info, but not as a chart
			r.Set("cert_days", v)
			delete(r.Metrics, "days_left")
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		r.Fail(fmt.Errorf("HTTP %d", resp.StatusCode))
	}
	return r
}
