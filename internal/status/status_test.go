package status

import (
	"errors"
	"testing"
	"time"

	"monitor/internal/model"
)

func eval(e *Evaluator, at time.Time, r model.Result) Status {
	return e.Evaluate(at, []model.Result{r})[0]
}

func TestHTTPRedAfterTwoFailures(t *testing.T) {
	e := NewEvaluator()
	now := time.Now()
	bad := model.NewResult("http:a", model.KindHTTP, "a")
	bad.Fail(errors.New("HTTP 503"))
	if s := eval(e, now, bad); s.Level != model.Yellow {
		t.Fatalf("first failure: %s", s.Level)
	}
	if s := eval(e, now.Add(15*time.Second), bad); s.Level != model.Red {
		t.Fatalf("second failure: %s", s.Level)
	}
	ok := model.NewResult("http:a", model.KindHTTP, "a")
	ok.Set("latency_ms", 20)
	if s := eval(e, now.Add(30*time.Second), ok); s.Level != model.Green || !s.Changed || s.Prev != model.Red {
		t.Fatalf("recovery: %+v", s)
	}
}

func TestDockerRestartsInWindow(t *testing.T) {
	e := NewEvaluator()
	now := time.Now()
	mk := func(n float64) model.Result {
		r := model.NewResult("docker:x", model.KindDocker, "x")
		r.Info["state"] = "running"
		r.Set("restarts", n)
		return r
	}
	if s := eval(e, now, mk(10)); s.Level != model.Green {
		t.Fatalf("baseline: %s", s.Level)
	}
	if s := eval(e, now.Add(time.Minute), mk(12)); s.Level != model.Yellow {
		t.Fatalf("2 restarts: %s", s.Level)
	}
	if s := eval(e, now.Add(2*time.Minute), mk(14)); s.Level != model.Red {
		t.Fatalf("4 restarts: %s", s.Level)
	}
	if s := eval(e, now.Add(13*time.Minute), mk(14)); s.Level != model.Green {
		t.Fatalf("after window: %s %s", s.Level, s.Reason)
	}
}

func TestHostRAMSustained(t *testing.T) {
	e := NewEvaluator()
	now := time.Now()
	mk := func(ram float64) model.Result {
		r := model.NewResult("host", model.KindHost, "host")
		r.Set("ram", ram)
		r.Set("disk", 50)
		return r
	}
	if s := eval(e, now, mk(97)); s.Level != model.Yellow {
		t.Fatalf("brief spike: %s", s.Level)
	}
	if s := eval(e, now.Add(5*time.Minute), mk(97)); s.Level != model.Red {
		t.Fatalf("5 min: %s", s.Level)
	}
	r := mk(50)
	r.Set("disk", 93)
	if s := eval(e, now.Add(6*time.Minute), r); s.Level != model.Red {
		t.Fatalf("disk: %s", s.Level)
	}
}

func TestExitedContainerIsRed(t *testing.T) {
	r := model.NewResult("docker:y", model.KindDocker, "y")
	r.Info["state"] = "exited"
	r.Info["exit_code"] = "1"
	if s := eval(NewEvaluator(), time.Now(), r); s.Level != model.Red {
		t.Fatalf("exited: %s", s.Level)
	}
}
