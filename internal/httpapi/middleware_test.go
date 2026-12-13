package httpapi

import (
	"testing"
	"time"
)

func TestRateLimiterBurstRefillAndIsolation(t *testing.T) {
	limiter := newRateLimiter(2, 3)
	now := time.Unix(0, 0)

	for i := 0; i < 3; i++ {
		if !limiter.allow("client-a", now) {
			t.Fatalf("burst request %d was rejected", i)
		}
	}
	if limiter.allow("client-a", now) {
		t.Fatal("request beyond burst must be rejected")
	}
	if !limiter.allow("client-b", now) {
		t.Fatal("another client must have its own bucket")
	}
	if !limiter.allow("client-a", now.Add(500*time.Millisecond)) {
		t.Fatal("500ms at 2 rps should refill one token")
	}
	if limiter.allow("client-a", now.Add(500*time.Millisecond)) {
		t.Fatal("only one token should have been refilled")
	}
	if limiter.retryAfterSeconds() < 1 {
		t.Fatalf("retryAfterSeconds = %d", limiter.retryAfterSeconds())
	}
}
