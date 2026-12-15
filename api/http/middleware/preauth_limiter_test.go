package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestPreAuthLimiterPerIPWindow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(1_700_000_000, 0)
	limiter := newPreAuthLimiter(2, time.Minute)
	limiter.now = func() time.Time { return now }
	handler := limiter.handler()
	calls := 0
	call := func(remoteAddr string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/sysinfo", nil)
		c.Request.RemoteAddr = remoteAddr
		handler(c)
		if !c.IsAborted() {
			calls++
		}
		return rec
	}
	wantStatus := func(rec *httptest.ResponseRecorder, want int, label string) {
		if rec.Code != want {
			t.Fatalf("%s: status = %d, want %d (%s)", label, rec.Code, want, rec.Body.String())
		}
	}
	wantStatus(call("203.0.113.9:1234"), http.StatusOK, "first request")
	wantStatus(call("203.0.113.9:1234"), http.StatusOK, "second request")
	rec := call("203.0.113.9:1234")
	wantStatus(rec, http.StatusTooManyRequests, "third request")
	if calls != 2 {
		t.Fatalf("next handler calls = %d, want 2", calls)
	}
	wantStatus(call("203.0.113.10:1234"), http.StatusOK, "different IP")
	now = now.Add(time.Minute)
	wantStatus(call("203.0.113.9:1234"), http.StatusOK, "request after window")
}

func TestPreAuthLimiterHardCap(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newPreAuthLimiter(100, time.Minute)
	limiter.maxTracked = 3
	limiter.now = func() time.Time { return now }
	for _, ip := range []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"} {
		if !limiter.allow(ip) {
			t.Fatalf("allow(%s) = false below cap", ip)
		}
	}
	if limiter.allow("10.0.0.4") {
		t.Fatal("new IP admitted at cap")
	}
	if len(limiter.hits) != 3 {
		t.Fatalf("tracked IPs = %d, want hard cap 3", len(limiter.hits))
	}
	if limiter.scanCount != 1 {
		t.Fatalf("expiry scans at cap = %d, want 1", limiter.scanCount)
	}
	// Repeat new-IP attempts within the scan throttle interval are denied
	// without rescanning (distinct-IP flood cannot force scans).
	for _, ip := range []string{"10.0.0.5", "10.0.0.6"} {
		if limiter.allow(ip) {
			t.Fatalf("new IP %s admitted at cap while scan-throttled", ip)
		}
	}
	if limiter.scanCount != 1 {
		t.Fatalf("expiry scans within throttle interval = %d, want still 1", limiter.scanCount)
	}
	// An already-tracked IP still refreshes at the cap without growing or scanning.
	if !limiter.allow("10.0.0.1") || len(limiter.hits) != 3 || limiter.scanCount != 1 {
		t.Fatalf("tracked IP at cap: size = %d scans = %d, want 3/1", len(limiter.hits), limiter.scanCount)
	}
	// After the throttle interval the next new-IP attempt rescans exactly once.
	now = now.Add(limiter.scanInterval)
	if limiter.allow("10.0.0.7") {
		t.Fatal("new IP admitted at cap after rescan with no expired windows")
	}
	if limiter.scanCount != 2 {
		t.Fatalf("expiry scans after throttle interval = %d, want 2", limiter.scanCount)
	}
	// Expired windows free slots for new IPs.
	now = now.Add(2 * time.Minute)
	if !limiter.allow("10.0.0.4") {
		t.Fatal("new IP denied after windows expired")
	}
	if len(limiter.hits) > 3 {
		t.Fatalf("tracked IPs = %d exceeds cap 3", len(limiter.hits))
	}
}

func TestHeartbeatLimiterSeparateBudget(t *testing.T) {
	gin.SetMode(gin.TestMode)
	call := func(handler gin.HandlerFunc) bool {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
		c.Request.RemoteAddr = "203.0.113.9:1234"
		handler(c)
		return !c.IsAborted()
	}
	write := PreAuthWriteLimiter()
	heartbeat := HeartbeatLimiter()
	for range defaultPreAuthWriteLimit {
		if !call(write) {
			t.Fatal("pre-auth limiter denied below its limit")
		}
	}
	if call(write) {
		t.Fatal("pre-auth limiter admitted beyond its limit")
	}
	// Exhausting the sysinfo/audit budget leaves heartbeat untouched, and
	// heartbeat admits well past the pre-auth limit (generous per-device tick).
	for range defaultPreAuthWriteLimit + 1 {
		if !call(heartbeat) {
			t.Fatal("heartbeat limiter denied within its separate budget")
		}
	}
}
