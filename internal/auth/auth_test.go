package auth

import (
	"testing"
	"time"
)

func TestPasswordRoundTrip(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckHash(h); err != nil {
		t.Fatalf("CheckHash: %v", err)
	}
	if !VerifyPassword("correct horse battery", h) {
		t.Fatal("right password rejected")
	}
	if VerifyPassword("wrong horse battery", h) {
		t.Fatal("wrong password accepted")
	}
}

func TestLimiterLocksOnSixthAttempt(t *testing.T) {
	l := NewLimiter(5, 15*time.Minute, 15*time.Minute)
	now := time.Now()
	for i := 1; i <= 5; i++ {
		if !l.Attempt("1.2.3.4", now) {
			t.Fatalf("attempt %d blocked", i)
		}
	}
	if l.Attempt("1.2.3.4", now) {
		t.Fatal("6th attempt allowed")
	}
	if l.Attempt("1.2.3.4", now.Add(14*time.Minute)) {
		t.Fatal("allowed during lockout")
	}
	if !l.Attempt("1.2.3.4", now.Add(16*time.Minute)) {
		t.Fatal("still locked after 15 minutes")
	}
	if !l.Attempt("5.6.7.8", now) {
		t.Fatal("other IP affected")
	}
}

func TestSessionExpiry(t *testing.T) {
	s := NewSessions(time.Millisecond)
	sess, _ := s.Create("ip")
	time.Sleep(5 * time.Millisecond)
	if _, ok := s.Get(sess.Token); ok {
		t.Fatal("expired session still valid")
	}
}
