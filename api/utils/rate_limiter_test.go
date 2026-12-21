package utils

import (
	"testing"
	"time"
)

func newTestWindow(limit int, maxEntries int, start time.Time) (*SlidingWindow, *time.Time) {
	now := start
	w := NewSlidingWindow(limit, time.Minute, maxEntries)
	w.now = func() time.Time { return now }
	return w, &now
}

func TestSlidingWindowWindow(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	w, now := newTestWindow(3, 100, start)

	for i := 0; i < 3; i++ {
		if allowed, _ := w.Allow("1.2.3.4"); !allowed {
			t.Fatalf("request %d: want allowed", i+1)
		}
	}
	allowed, retry := w.Allow("1.2.3.4")
	if allowed {
		t.Fatal("fourth request in the window must be denied")
	}
	if retry <= 0 || retry > 2*time.Minute {
		t.Fatalf("retryAfter = %v, want within (0, 2m]", retry)
	}

	// The current fixed window does not decay before it rolls.
	*now = start.Add(30 * time.Second)
	if allowed, _ := w.Allow("1.2.3.4"); allowed {
		t.Fatal("request before the window rolls must be denied")
	}

	// At the roll the previous window still weighs fully.
	*now = start.Add(time.Minute)
	if allowed, _ := w.Allow("1.2.3.4"); allowed {
		t.Fatal("request at full previous-window weight must be denied")
	}

	// Half a window into the new one the previous count is weighted at 0.5.
	*now = start.Add(time.Minute + 30*time.Second)
	if allowed, _ := w.Allow("1.2.3.4"); !allowed {
		t.Fatal("request after partial decay should be allowed")
	}

	// Two windows after the start the original entry has fully aged out.
	*now = start.Add(2 * time.Minute)
	if allowed, _ := w.Allow("1.2.3.4"); !allowed {
		t.Fatal("request after two windows should be allowed")
	}
}

func TestSlidingWindowKeysAreIndependent(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	w, _ := newTestWindow(1, 10, start)

	if allowed, _ := w.Allow("a"); !allowed {
		t.Fatal("first key should be allowed")
	}
	if allowed, _ := w.Allow("a"); allowed {
		t.Fatal("first key should be exhausted")
	}
	if allowed, _ := w.Allow("b"); !allowed {
		t.Fatal("second key must not share the first key's window")
	}
}

func TestSlidingWindowEntryCap(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	w, now := newTestWindow(5, 2, start)

	if allowed, _ := w.Allow("a"); !allowed {
		t.Fatal("a should be allowed")
	}
	if allowed, _ := w.Allow("b"); !allowed {
		t.Fatal("b should be allowed")
	}
	allowed, retry := w.Allow("c")
	if allowed {
		t.Fatal("new key over the entry cap must be rejected")
	}
	if retry <= 0 {
		t.Fatalf("retryAfter = %v, want > 0", retry)
	}

	// After both windows pass, cleanup frees the tracked keys.
	*now = start.Add(2*time.Minute + time.Second)
	w.Cleanup()
	if got := w.Len(); got != 0 {
		t.Fatalf("tracked keys after cleanup = %d, want 0", got)
	}
	if allowed, _ := w.Allow("c"); !allowed {
		t.Fatal("c should be allowed after cleanup")
	}
}

func TestSlidingWindowCleanupKeepsLiveKeys(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	w, now := newTestWindow(5, 10, start)
	w.Allow("old")
	*now = start.Add(time.Minute)
	w.Allow("new")

	*now = start.Add(2*time.Minute + time.Second)
	w.Cleanup()
	if got := w.Len(); got != 1 {
		t.Fatalf("tracked keys = %d, want 1 (only the live key)", got)
	}
}

func TestSlidingWindowClockBackwards(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	w, now := newTestWindow(2, 10, start)
	w.Allow("a")
	w.Allow("a")
	*now = start.Add(-time.Hour)
	if allowed, _ := w.Allow("a"); !allowed {
		t.Fatal("backwards clock must reset the entry, not deny forever")
	}
}

func TestRateLimiterClassIsolation(t *testing.T) {
	limiter := NewRateLimiter(RateLimitConfig{
		Window: time.Minute, MaxEntries: 10,
		Public: 2, User: 2, Admin: 1, Sensitive: 1,
	})
	t.Cleanup(limiter.Stop)

	for i := 0; i < 2; i++ {
		if d := limiter.Allow(RateClassPublic, "ip", ""); !d.Allowed {
			t.Fatalf("public request %d should be allowed", i+1)
		}
	}
	if d := limiter.Allow(RateClassPublic, "ip", ""); d.Allowed {
		t.Fatal("public class should be exhausted")
	}
	if d := limiter.Allow(RateClassUser, "ip", ""); !d.Allowed {
		t.Fatal("user class must have an independent window")
	}
	if d := limiter.Allow(RateClassAdmin, "ip", ""); !d.Allowed {
		t.Fatal("admin class must have an independent window")
	}
	if d := limiter.Allow(RateClassAdmin, "ip", ""); d.Allowed {
		t.Fatal("admin class limit should be exhausted")
	}
	if d := limiter.Allow(RateClassSensitive, "ip", ""); !d.Allowed {
		t.Fatal("sensitive class must have an independent window")
	}
}

// TestRateLimiterPerUserIsolation: two accounts behind one address must not
// share each other's account budget.
func TestRateLimiterPerUserIsolation(t *testing.T) {
	limiter := NewRateLimiter(RateLimitConfig{
		Window: time.Minute, MaxEntries: 10,
		User: 100, UserPerUser: 1,
	})
	t.Cleanup(limiter.Stop)

	const ip = "192.0.2.10"
	if d := limiter.Allow(RateClassUser, ip, "1"); !d.Allowed {
		t.Fatal("first request for user 1 should be allowed")
	}
	if d := limiter.Allow(RateClassUser, ip, "1"); d.Allowed || d.Scope != RateScopeUser {
		t.Fatalf("second request for user 1 = %+v, want rejected by the user budget", d)
	}
	// User 2 from the same address still has their own untouched budget.
	if d := limiter.Allow(RateClassUser, ip, "2"); !d.Allowed {
		t.Fatalf("first request for user 2 = %+v, want allowed", d)
	}
}

// TestRateLimiterPerUserAcrossIPs: one account must not escape its budget by
// rotating source addresses.
func TestRateLimiterPerUserAcrossIPs(t *testing.T) {
	limiter := NewRateLimiter(RateLimitConfig{
		Window: time.Minute, MaxEntries: 10,
		User: 100, UserPerUser: 2,
	})
	t.Cleanup(limiter.Stop)

	if d := limiter.Allow(RateClassUser, "192.0.2.1", "7"); !d.Allowed {
		t.Fatal("first request should be allowed")
	}
	if d := limiter.Allow(RateClassUser, "192.0.2.2", "7"); !d.Allowed {
		t.Fatal("second request from another address should be allowed")
	}
	d := limiter.Allow(RateClassUser, "192.0.2.3", "7")
	if d.Allowed || d.Scope != RateScopeUser {
		t.Fatalf("third request from a third address = %+v, want rejected by the user budget", d)
	}
}

// TestRateLimiterGlobalCapAcrossIPs: the process-wide window bounds a spray
// that stays under every per-IP budget.
func TestRateLimiterGlobalCapAcrossIPs(t *testing.T) {
	limiter := NewRateLimiter(RateLimitConfig{
		Window: time.Minute, MaxEntries: 10,
		Public: 100, GlobalPublic: 2,
	})
	t.Cleanup(limiter.Stop)

	for _, ip := range []string{"192.0.2.1", "192.0.2.2"} {
		if d := limiter.Allow(RateClassPublic, ip, ""); !d.Allowed {
			t.Fatalf("request from %s should be allowed", ip)
		}
	}
	d := limiter.Allow(RateClassPublic, "192.0.2.3", "")
	if d.Allowed || d.Scope != RateScopeGlobal {
		t.Fatalf("third address = %+v, want rejected by the global cap", d)
	}
}

// TestRateLimiterAnonymousSkipsUserBudget: anonymous requests neither consume
// nor are blocked by account budgets.
func TestRateLimiterAnonymousSkipsUserBudget(t *testing.T) {
	limiter := NewRateLimiter(RateLimitConfig{
		Window: time.Minute, MaxEntries: 10,
		User: 100, UserPerUser: 1,
	})
	t.Cleanup(limiter.Stop)

	if d := limiter.Allow(RateClassUser, "192.0.2.1", "5"); !d.Allowed {
		t.Fatal("user 5 first request should be allowed")
	}
	if d := limiter.Allow(RateClassUser, "192.0.2.1", "5"); d.Allowed {
		t.Fatal("user 5 budget should be exhausted")
	}
	if d := limiter.Allow(RateClassUser, "192.0.2.2", ""); !d.Allowed {
		t.Fatal("anonymous request must not be charged to a user budget")
	}
	if got := limiter.user[RateClassUser].Len(); got != 1 {
		t.Fatalf("tracked user keys = %d, want 1 (anonymous request added none)", got)
	}
}

// TestRateLimiterUserWindowsBounded: the account windows reuse the bounded
// sliding window, so a flood of distinct user ids cannot grow memory without
// bound.
func TestRateLimiterUserWindowsBounded(t *testing.T) {
	limiter := NewRateLimiter(RateLimitConfig{
		Window: time.Minute, MaxEntries: 2,
		User: 100, UserPerUser: 5,
	})
	t.Cleanup(limiter.Stop)

	if d := limiter.Allow(RateClassUser, "192.0.2.1", "1"); !d.Allowed {
		t.Fatal("user 1 should be allowed")
	}
	if d := limiter.Allow(RateClassUser, "192.0.2.1", "2"); !d.Allowed {
		t.Fatal("user 2 should be allowed")
	}
	d := limiter.Allow(RateClassUser, "192.0.2.1", "3")
	if d.Allowed || d.Scope != RateScopeUser {
		t.Fatalf("user 3 over the entry cap = %+v, want rejected by the user budget", d)
	}
	if got := limiter.user[RateClassUser].Len(); got != 2 {
		t.Fatalf("tracked user keys = %d, want the 2-entry cap", got)
	}
}

func TestRateLimiterDisabled(t *testing.T) {
	limiter := NewRateLimiter(RateLimitConfig{Disable: true, Public: 1})
	t.Cleanup(limiter.Stop)
	for i := 0; i < 5; i++ {
		if d := limiter.Allow(RateClassPublic, "ip", ""); !d.Allowed {
			t.Fatal("disabled limiter must always allow")
		}
	}
	var nilLimiter *RateLimiter
	if d := nilLimiter.Allow(RateClassPublic, "ip", ""); !d.Allowed {
		t.Fatal("nil limiter must allow (uninitialized deployments/tests)")
	}
}

func TestRateLimitConfigDefaults(t *testing.T) {
	cfg := RateLimitConfig{}.normalized()
	if cfg.Window != DefaultRateLimitWindow ||
		cfg.MaxEntries != DefaultRateLimitMaxEntries ||
		cfg.Public != DefaultRateLimitPublic ||
		cfg.User != DefaultRateLimitUser ||
		cfg.Admin != DefaultRateLimitAdmin ||
		cfg.Sensitive != DefaultRateLimitSensitive ||
		cfg.UserPerUser != DefaultRateLimitUserPerUser ||
		cfg.AdminPerUser != DefaultRateLimitAdminPerUser ||
		cfg.SensitivePerUser != DefaultRateLimitSensitivePerUser ||
		cfg.GlobalPublic != DefaultRateLimitGlobalPublic ||
		cfg.GlobalUser != DefaultRateLimitGlobalUser ||
		cfg.GlobalAdmin != DefaultRateLimitGlobalAdmin ||
		cfg.GlobalSensitive != DefaultRateLimitGlobalSensitive {
		t.Fatalf("unexpected normalized defaults: %+v", cfg)
	}
	if !(cfg.Sensitive < cfg.Admin && cfg.Admin < cfg.User && cfg.User < cfg.Public) {
		t.Fatalf("classes must stay ordered public > user > admin > sensitive: %+v", cfg)
	}
	// Account budgets stay below the matching per-IP budget, and each
	// process-wide cap stays above one saturated per-IP budget.
	if !(cfg.SensitivePerUser < cfg.Sensitive && cfg.AdminPerUser < cfg.Admin && cfg.UserPerUser < cfg.User) {
		t.Fatalf("per-user budgets must stay below their per-IP budgets: %+v", cfg)
	}
	if !(cfg.GlobalPublic > cfg.Public && cfg.GlobalUser > cfg.User &&
		cfg.GlobalAdmin > cfg.Admin && cfg.GlobalSensitive > cfg.Sensitive) {
		t.Fatalf("global caps must exceed one saturated per-IP budget: %+v", cfg)
	}
}
