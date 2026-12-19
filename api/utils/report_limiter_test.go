package utils

import (
	"sync"
	"testing"
	"time"
)

// fakeClock is a mutex-guarded manual clock shared with the limiter under test.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Unix(1_700_000_000, 0)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newTestLimiter(clock *fakeClock, rate, maxKeys int) *TokenBucketLimiter {
	return NewTokenBucketLimiter(TokenBucketLimiterConfig{
		RatePerWindow: rate,
		Window:        time.Minute,
		MaxKeys:       maxKeys,
		Now:           clock.Now,
	})
}

func TestTokenBucketLimiterAllowsBudgetThenDenies(t *testing.T) {
	clock := newFakeClock()
	l := newTestLimiter(clock, 5, 10)
	for i := 0; i < 5; i++ {
		if ok, _ := l.Allow("192.0.2.1"); !ok {
			t.Fatalf("request %d denied within budget", i+1)
		}
	}
	ok, retry := l.Allow("192.0.2.1")
	if ok {
		t.Fatal("request above budget allowed")
	}
	if retry <= 0 || retry > time.Minute {
		t.Fatalf("retry after %v, want (0, 1m]", retry)
	}
}

func TestTokenBucketLimiterRefillsAfterWindow(t *testing.T) {
	clock := newFakeClock()
	l := newTestLimiter(clock, 4, 10)
	for i := 0; i < 4; i++ {
		l.Allow("192.0.2.1")
	}
	if ok, _ := l.Allow("192.0.2.1"); ok {
		t.Fatal("empty bucket allowed")
	}
	clock.Advance(15 * time.Second) // 4/min => exactly one token
	if ok, _ := l.Allow("192.0.2.1"); !ok {
		t.Fatal("refilled token not usable")
	}
	if ok, _ := l.Allow("192.0.2.1"); ok {
		t.Fatal("second token granted before refill")
	}
	clock.Advance(time.Minute) // full bucket
	for i := 0; i < 4; i++ {
		if ok, _ := l.Allow("192.0.2.1"); !ok {
			t.Fatalf("full window did not refill bucket (request %d)", i+1)
		}
	}
}

// TestReportLimiterResolvesAbsentRatesToDocumentedDefaults pins the
// constructor contract: a non-positive rate means "not configured" (the config
// boundary rejects an explicit non-positive deployment value) and selects the
// documented default.
func TestReportLimiterResolvesAbsentRatesToDocumentedDefaults(t *testing.T) {
	l := NewReportLimiter(ReportLimiterConfig{})
	for _, tc := range []struct {
		name    string
		limiter *TokenBucketLimiter
		want    int
	}{
		{"heartbeat", l.heartbeat, DefaultHeartbeatRatePerMinute},
		{"report", l.report, DefaultReportRatePerMinute},
		{"switch grant", l.switchGrant, DefaultSwitchGrantRatePerMinute},
	} {
		if got := int(tc.limiter.capacity); got != tc.want {
			t.Fatalf("%s capacity = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestTokenBucketLimiterNonPositiveRateDeniesAll pins the primitive's
// fail-closed state: it is only reachable by constructing the primitive
// directly, because deployment configuration is validated before this point.
func TestTokenBucketLimiterNonPositiveRateDeniesAll(t *testing.T) {
	l := NewTokenBucketLimiter(TokenBucketLimiterConfig{RatePerWindow: 0})
	if ok, retry := l.Allow("192.0.2.1"); ok || retry <= 0 {
		t.Fatalf("Allow = %v, %v; want denied with retry", ok, retry)
	}
}

func TestReportLimiterClassesAreIndependent(t *testing.T) {
	clock := newFakeClock()
	l := NewReportLimiter(ReportLimiterConfig{
		HeartbeatRatePerMinute:   2,
		ReportRatePerMinute:      2,
		SwitchGrantRatePerMinute: 2,
		MaxKeysPerClass:          4,
		Now:                      clock.Now,
	})
	for i := 0; i < 2; i++ {
		if ok, _ := l.Allow(LimiterClassHeartbeat, "192.0.2.1"); !ok {
			t.Fatal("heartbeat within budget denied")
		}
	}
	if ok, _ := l.Allow(LimiterClassHeartbeat, "192.0.2.1"); ok {
		t.Fatal("heartbeat above budget allowed")
	}
	for i := 0; i < 2; i++ {
		if ok, _ := l.Allow(LimiterClassReport, "192.0.2.1"); !ok {
			t.Fatal("report denied by heartbeat exhaustion")
		}
	}
	if ok, _ := l.Allow(LimiterClassReport, "192.0.2.1"); ok {
		t.Fatal("report above budget allowed")
	}
	for i := 0; i < 2; i++ {
		if ok, _ := l.Allow(LimiterClassSwitchGrant, "192.0.2.1"); !ok {
			t.Fatal("switch grant denied by another class")
		}
	}
	if ok, _ := l.Allow(LimiterClassSwitchGrant, "192.0.2.1"); ok {
		t.Fatal("switch grant above budget allowed")
	}
	if ok, _ := l.Allow(LimiterClass("unknown"), "192.0.2.1"); ok {
		t.Fatal("unknown class allowed")
	}
}

func TestTokenBucketLimiterCapDeniesNewKeysWithoutEvictingActive(t *testing.T) {
	clock := newFakeClock()
	l := newTestLimiter(clock, 5, 2)
	l.Allow("active-a")
	for i := 0; i < 5; i++ {
		l.Allow("active-b")
	}
	clock.Advance(10 * time.Second)
	if ok, retry := l.Allow("new"); ok || retry <= 0 {
		t.Fatalf("new key at cap: ok=%v retry=%v, want denied with retry", ok, retry)
	}
	if got := l.TrackedKeys(); got != 2 {
		t.Fatalf("tracked keys = %d, want 2", got)
	}
	if ok, _ := l.Allow("active-b"); ok {
		t.Fatal("exhausted active key was evicted and reset")
	}
	if ok, _ := l.Allow("active-a"); !ok {
		t.Fatal("active key holding tokens was evicted")
	}
}

func TestTokenBucketLimiterCleanupReclaimsIdleKeysOnly(t *testing.T) {
	clock := newFakeClock()
	l := newTestLimiter(clock, 2, 2)
	for i := 0; i < 2; i++ {
		l.Allow("idle")
		l.Allow("active")
	}
	clock.Advance(time.Minute) // both buckets are fully refilled
	for i := 0; i < 2; i++ {
		l.Allow("active") // exhaust it again and mark it recently seen
	}
	if ok, _ := l.Allow("new"); !ok {
		t.Fatal("idle key was not reclaimed at cap")
	}
	if got := l.TrackedKeys(); got != 2 {
		t.Fatalf("tracked keys = %d, want 2 (active + new)", got)
	}
	if ok, _ := l.Allow("active"); ok {
		t.Fatal("active exhausted key was evicted and reset")
	}
}

func TestReportLimiterConcurrentAccess(t *testing.T) {
	clock := newFakeClock()
	l := NewReportLimiter(ReportLimiterConfig{
		HeartbeatRatePerMinute: 100,
		ReportRatePerMinute:    100,
		MaxKeysPerClass:        8,
		Now:                    clock.Now,
	})
	keys := []string{"a", "b", "c", "d"}
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				class := LimiterClassHeartbeat
				if (i+worker)%2 == 0 {
					class = LimiterClassReport
				}
				l.Allow(class, keys[i%len(keys)])
				if i%50 == 0 {
					clock.Advance(time.Millisecond)
				}
			}
		}(worker)
	}
	wg.Wait()
	for _, class := range []LimiterClass{LimiterClassHeartbeat, LimiterClassReport} {
		if got := l.TrackedKeys(class); got > 8 {
			t.Fatalf("%s tracked keys = %d, want <= 8", class, got)
		}
	}
}

func BenchmarkTokenBucketLimiterAllow(b *testing.B) {
	l := NewTokenBucketLimiter(TokenBucketLimiterConfig{RatePerWindow: 1 << 30, Window: time.Minute, MaxKeys: 1})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ok, _ := l.Allow("192.0.2.1"); !ok {
			b.Fatal("unexpected denial")
		}
	}
}

func BenchmarkTokenBucketLimiterSaturated(b *testing.B) {
	frozen := time.Unix(1_700_000_000, 0)
	l := NewTokenBucketLimiter(TokenBucketLimiterConfig{
		RatePerWindow: 1,
		Window:        time.Minute,
		MaxKeys:       1,
		Now:           func() time.Time { return frozen },
	})
	l.Allow("192.0.2.1")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ok, _ := l.Allow("192.0.2.1"); ok {
			b.Fatal("unexpected allow")
		}
	}
}

func BenchmarkTokenBucketLimiterCap(b *testing.B) {
	frozen := time.Unix(1_700_000_000, 0)
	l := NewTokenBucketLimiter(TokenBucketLimiterConfig{
		RatePerWindow: 1 << 30,
		Window:        time.Minute,
		MaxKeys:       8,
		Now:           func() time.Time { return frozen },
	})
	for i := 0; i < 8; i++ {
		l.Allow(string(rune('a' + i)))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ok, _ := l.Allow("denied"); ok {
			b.Fatal("cap not enforced")
		}
	}
	b.StopTimer()
	if got := l.TrackedKeys(); got != 8 {
		b.Fatalf("tracked keys = %d, want 8 (no growth past the cap)", got)
	}
}
