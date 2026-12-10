package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiter_Allow(t *testing.T) {
	rl := newRateLimiter(3, 60_000_000_000)
	key := "192.168.1.1"
	for i := 0; i < 3; i++ {
		if !rl.allow(key) {
			t.Errorf("request %d should be allowed", i+1)
		}
	}
	if rl.allow(key) {
		t.Error("4th request should be denied")
	}
}

func TestRateLimiter_DifferentKeys(t *testing.T) {
	rl := newRateLimiter(1, 60_000_000_000)
	if !rl.allow("key1") {
		t.Error("first request for key1 should be allowed")
	}
	if !rl.allow("key2") {
		t.Error("first request for key2 should be allowed")
	}
	if rl.allow("key1") {
		t.Error("second request for key1 should be denied")
	}
}

func TestRateLimit_Middleware(t *testing.T) {
	handler := RateLimit(2)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest("GET", "/api/v1/test", nil)
		req.RemoteAddr = "1.2.3.4:1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("request %d: expected 200, got %d", i+1, rec.Code)
		}
	}
	req := httptest.NewRequest("GET", "/api/v1/test", nil)
	req.RemoteAddr = "1.2.3.4:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("expected 429, got %d", rec.Code)
	}
}

func TestRateLimit_XForwardedFor(t *testing.T) {
	handler := RateLimit(1)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest("GET", "/api/v1/test", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-For", "10.0.0.1")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("first request: expected 200, got %d", rec.Code)
	}

	req = httptest.NewRequest("GET", "/api/v1/test", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-For", "10.0.0.1")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("second request: expected 429, got %d", rec.Code)
	}
}

// gc is what keeps the limiter from being a memory leak: without it, every IP
// that ever hit the server stays in the map forever.
func TestRateLimiter_GCEvictsStaleKeysAndKeepsFresh(t *testing.T) {
	// Built directly rather than via newRateLimiter so no gcLoop goroutine
	// races with the assertions below.
	rl := &rateLimiter{
		requests: make(map[string][]time.Time),
		limit:    5,
		window:   time.Minute,
	}
	now := time.Now()
	rl.requests["stale"] = []time.Time{now.Add(-2 * time.Minute)}
	rl.requests["mixed"] = []time.Time{now.Add(-2 * time.Minute), now.Add(-time.Second)}

	rl.gc()

	if _, present := rl.requests["stale"]; present {
		t.Error("a key whose every timestamp aged out should be deleted entirely")
	}
	if got := len(rl.requests["mixed"]); got != 1 {
		t.Errorf("mixed key kept %d timestamps, want 1 (only the fresh one)", got)
	}
}

// The background loop has to actually call gc on each tick.
func TestRateLimiter_GCLoopRunsOnTick(t *testing.T) {
	rl := newRateLimiter(5, 20*time.Millisecond)
	rl.mu.Lock()
	rl.requests["old"] = []time.Time{time.Now().Add(-time.Hour)}
	rl.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rl.mu.Lock()
		_, present := rl.requests["old"]
		rl.mu.Unlock()
		if !present {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Error("gcLoop never swept the stale key")
}
