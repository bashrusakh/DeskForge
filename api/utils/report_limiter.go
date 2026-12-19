package utils

import (
	"math"
	"sync"
	"time"
)

// LimiterClass selects one independent pre-login report budget.
type LimiterClass string

const (
	// LimiterClassHeartbeat covers POST /api/heartbeat.
	LimiterClassHeartbeat LimiterClass = "heartbeat"
	// LimiterClassReport covers the unauthenticated POST /api/sysinfo,
	// /api/audit/conn and /api/audit/file reports.
	LimiterClassReport LimiterClass = "report"
	// LimiterClassSwitchGrant covers the unauthenticated POST
	// /api/switch-grant registration, which performs a loopback HBBS lookup
	// before it can verify the signature.
	LimiterClassSwitchGrant LimiterClass = "switch_grant"
)

const (
	// DefaultHeartbeatRatePerMinute is the per-IP heartbeat budget. The stock
	// client heartbeats about every 15 s idle and 3 s active (the idle interval
	// is configurable up to 300 s), so one active device costs about 20/min.
	// 1200/min covers a shared NAT with dozens of active or hundreds of idle
	// devices. These are deployment defaults from documented client intervals,
	// not measured throughput facts; operators tune them by environment.
	DefaultHeartbeatRatePerMinute = 1200
	// DefaultReportRatePerMinute is the per-IP sysinfo/audit budget. Those
	// reports are far rarer than heartbeats; a separate, lower budget keeps a
	// heartbeat flood from starving them while still covering a large NAT.
	DefaultReportRatePerMinute = 300
	// DefaultSwitchGrantRatePerMinute is the per-IP switch-grant budget. One
	// device registers a grant only when it starts a switch session, so a
	// modest budget covers a large NAT while bounding the HBBS lookups a
	// source address can trigger.
	DefaultSwitchGrantRatePerMinute = 60
	// DefaultReportLimiterMaxKeys hard-caps tracked IPs per class, so the map
	// cannot grow with the source-address cardinality of a flood.
	DefaultReportLimiterMaxKeys = 10000
	// ReportLimiterWindow is the token-bucket refill window (one minute).
	ReportLimiterWindow = time.Minute
)

// TokenBucketLimiterConfig configures one bounded token-bucket limiter.
type TokenBucketLimiterConfig struct {
	// RatePerWindow is both the bucket capacity and the tokens refilled per
	// Window. The limiter denies every request while it is not positive.
	// Deployment configuration never supplies a non-positive resolved budget:
	// an absent setting resolves to its documented default and an explicit
	// non-positive value stops the API at startup (config.ValidateReportRates).
	RatePerWindow int
	// Window is the refill window; zero selects ReportLimiterWindow.
	Window time.Duration
	// MaxKeys hard-caps tracked keys; zero selects DefaultReportLimiterMaxKeys.
	MaxKeys int
	// Now is the clock; nil selects time.Now.
	Now func() time.Time
}

type tokenBucket struct {
	tokens     float64
	lastRefill time.Time
	lastSeen   time.Time
}

// TokenBucketLimiter is a mutex-guarded, lazily refilled token bucket per key
// with a hard key cap. A fully refilled bucket is indistinguishable from an
// absent one, so cap cleanup drops only such buckets after a window of
// inactivity; an exhausted active bucket is never evicted.
type TokenBucketLimiter struct {
	mu          sync.Mutex
	capacity    float64
	perNano     float64
	window      time.Duration
	maxKeys     int
	now         func() time.Time
	buckets     map[string]*tokenBucket
	lastCleanup time.Time
}

func NewTokenBucketLimiter(cfg TokenBucketLimiterConfig) *TokenBucketLimiter {
	if cfg.Window <= 0 {
		cfg.Window = ReportLimiterWindow
	}
	if cfg.MaxKeys <= 0 {
		cfg.MaxKeys = DefaultReportLimiterMaxKeys
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	l := &TokenBucketLimiter{
		capacity: float64(cfg.RatePerWindow),
		window:   cfg.Window,
		maxKeys:  cfg.MaxKeys,
		now:      cfg.Now,
		buckets:  make(map[string]*tokenBucket),
	}
	if cfg.RatePerWindow > 0 {
		l.perNano = float64(cfg.RatePerWindow) / float64(cfg.Window)
	}
	return l
}

// Allow consumes one token for key. It reports whether the request is allowed
// and, when denied, how long until it should be retried.
func (l *TokenBucketLimiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	b, exists := l.buckets[key]
	if !exists {
		if len(l.buckets) >= l.maxKeys {
			l.cleanupLocked(now)
			if len(l.buckets) >= l.maxKeys {
				return false, l.retryAfterCapLocked(now)
			}
		}
		if l.capacity < 1 {
			return false, l.window
		}
		l.buckets[key] = &tokenBucket{tokens: l.capacity - 1, lastRefill: now, lastSeen: now}
		return true, 0
	}

	l.refillLocked(b, now)
	b.lastSeen = now
	if b.tokens < 1 {
		return false, l.waitLocked(b)
	}
	b.tokens--
	return true, 0
}

func (l *TokenBucketLimiter) refillLocked(b *tokenBucket, now time.Time) {
	if elapsed := now.Sub(b.lastRefill); elapsed > 0 {
		b.tokens = math.Min(l.capacity, b.tokens+float64(elapsed)*l.perNano)
		b.lastRefill = now
	}
}

func (l *TokenBucketLimiter) waitLocked(b *tokenBucket) time.Duration {
	if l.perNano <= 0 {
		return l.window
	}
	wait := time.Duration(math.Ceil((1 - b.tokens) / l.perNano))
	if wait < time.Nanosecond {
		return time.Nanosecond
	}
	if wait > l.window {
		return l.window
	}
	return wait
}

// cleanupLocked runs at most once per window. Callers invoke it only when the
// map is full, so the O(MaxKeys) scan is amortized over at least a window.
func (l *TokenBucketLimiter) cleanupLocked(now time.Time) {
	if !l.lastCleanup.IsZero() && now.Sub(l.lastCleanup) < l.window {
		return
	}
	l.lastCleanup = now
	idleBefore := now.Add(-l.window)
	for key, b := range l.buckets {
		tokens := b.tokens
		if elapsed := now.Sub(b.lastRefill); elapsed > 0 {
			tokens = math.Min(l.capacity, tokens+float64(elapsed)*l.perNano)
		}
		if tokens >= l.capacity && !b.lastSeen.After(idleBefore) {
			delete(l.buckets, key)
		}
	}
}

func (l *TokenBucketLimiter) retryAfterCapLocked(now time.Time) time.Duration {
	retry := l.window
	if !l.lastCleanup.IsZero() {
		if remaining := l.window - now.Sub(l.lastCleanup); remaining > 0 && remaining < retry {
			retry = remaining
		}
	}
	if retry < time.Second {
		retry = time.Second
	}
	return retry
}

// TrackedKeys reports the number of keys currently holding state. It never
// exceeds the configured MaxKeys.
func (l *TokenBucketLimiter) TrackedKeys() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

// ReportLimiterConfig configures the independent pre-login budgets.
// A non-positive rate means "not configured" and selects the documented
// default (heartbeat 1200, report 300, switch grant 60 requests per minute).
// An explicit deployment value must be positive and is validated at startup
// (config.ValidateReportRates); it is never silently replaced by a default.
type ReportLimiterConfig struct {
	HeartbeatRatePerMinute   int
	ReportRatePerMinute      int
	SwitchGrantRatePerMinute int
	MaxKeysPerClass          int
	Window                   time.Duration
	Now                      func() time.Time
}

// ReportLimiter keeps the heartbeat, sysinfo/audit and switch-grant budgets
// independent so one class cannot starve another.
type ReportLimiter struct {
	window      time.Duration
	heartbeat   *TokenBucketLimiter
	report      *TokenBucketLimiter
	switchGrant *TokenBucketLimiter
}

func NewReportLimiter(cfg ReportLimiterConfig) *ReportLimiter {
	if cfg.Window <= 0 {
		cfg.Window = ReportLimiterWindow
	}
	heartbeat := cfg.HeartbeatRatePerMinute
	if heartbeat <= 0 {
		heartbeat = DefaultHeartbeatRatePerMinute
	}
	report := cfg.ReportRatePerMinute
	if report <= 0 {
		report = DefaultReportRatePerMinute
	}
	switchGrant := cfg.SwitchGrantRatePerMinute
	if switchGrant <= 0 {
		switchGrant = DefaultSwitchGrantRatePerMinute
	}
	newClass := func(rate int) *TokenBucketLimiter {
		return NewTokenBucketLimiter(TokenBucketLimiterConfig{
			RatePerWindow: rate,
			Window:        cfg.Window,
			MaxKeys:       cfg.MaxKeysPerClass,
			Now:           cfg.Now,
		})
	}
	return &ReportLimiter{
		window:      cfg.Window,
		heartbeat:   newClass(heartbeat),
		report:      newClass(report),
		switchGrant: newClass(switchGrant),
	}
}

// Allow consumes one token for ip in class. An unknown class is denied.
func (l *ReportLimiter) Allow(class LimiterClass, ip string) (bool, time.Duration) {
	switch class {
	case LimiterClassHeartbeat:
		return l.heartbeat.Allow(ip)
	case LimiterClassReport:
		return l.report.Allow(ip)
	case LimiterClassSwitchGrant:
		return l.switchGrant.Allow(ip)
	default:
		return false, l.window
	}
}

// TrackedKeys reports the tracked keys for one class.
func (l *ReportLimiter) TrackedKeys(class LimiterClass) int {
	switch class {
	case LimiterClassHeartbeat:
		return l.heartbeat.TrackedKeys()
	case LimiterClassReport:
		return l.report.TrackedKeys()
	case LimiterClassSwitchGrant:
		return l.switchGrant.TrackedKeys()
	default:
		return 0
	}
}
