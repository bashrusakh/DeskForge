package utils

import (
	"sync"
	"time"
)

// RateClass names an endpoint class with its own independent per-source limit.
type RateClass string

const (
	// RateClassPublic covers unauthenticated native/public API entry points.
	RateClassPublic RateClass = "public"
	// RateClassUser covers authenticated user API traffic.
	RateClassUser RateClass = "user"
	// RateClassAdmin covers privileged administrator API traffic.
	RateClassAdmin RateClass = "admin"
	// RateClassSensitive covers expensive or abuse-prone operations (audit
	// writes, file upload, server-command send, GitHub provider calls).
	RateClassSensitive RateClass = "sensitive"
)

// RateScope names the budget dimension that decided a request.
type RateScope string

const (
	// RateScopeIP is the per-source-address budget applied to every request.
	RateScopeIP RateScope = "ip"
	// RateScopeUser is the per-authenticated-account budget, independent of
	// the address the account connects from.
	RateScopeUser RateScope = "user"
	// RateScopeGlobal is the single process-wide budget of a class.
	RateScopeGlobal RateScope = "global"
)

// globalWindowKey is the only key the process-wide window ever tracks.
const globalWindowKey = "global"

// Protective starting values, not final commercial quotas.
const (
	DefaultRateLimitWindow = time.Minute
	// DefaultRateLimitMaxEntries caps distinct keys per window. It applies to
	// each per-IP class window and to each per-user class window; the
	// process-wide windows track a single key.
	DefaultRateLimitMaxEntries = 10000
	// DefaultRateLimitPublic is sized for NAT aggregates: a RustDesk client
	// heartbeats roughly every 40s (1.5/min), so 2000 devices behind one NAT
	// produce ~3000 requests/min before logins, audit writes or panel traffic.
	DefaultRateLimitPublic = 6000
	// DefaultRateLimitUser leaves room for several hundred devices or admin
	// panel sessions behind one NAT.
	DefaultRateLimitUser = 3000
	// DefaultRateLimitAdmin covers the privileged admin surface only.
	DefaultRateLimitAdmin = 600
	// DefaultRateLimitSensitive is deliberately stricter: these endpoints
	// write rows, accept uploads, drive server commands or call providers.
	DefaultRateLimitSensitive = 120

	// Per-user limits add an account-keyed budget on top of the per-IP one for
	// authenticated traffic. One account is one identity whatever address it
	// appears from, so these bound a single account across an address pool.
	// 1200/min (20/s) leaves room for dozens of devices plus panel polling;
	// privileged and sensitive work is operator-driven or expensive, so they
	// are stricter.
	DefaultRateLimitUserPerUser      = 1200
	DefaultRateLimitAdminPerUser     = 300
	DefaultRateLimitSensitivePerUser = 60

	// Process-wide caps bound each class for the whole API process regardless
	// of how many addresses or accounts participate, so address spraying or a
	// distributed flood cannot multiply the per-IP budget without bound. Each
	// is ten times one saturated per-IP budget: a legitimate large
	// self-hosted fleet spread over several NAT aggregates stays below them,
	// while a spray is still capped at what ten saturated aggregates imply.
	// Protective starting values; confirm with load tests before tightening.
	DefaultRateLimitGlobalPublic    = 60000
	DefaultRateLimitGlobalUser      = 30000
	DefaultRateLimitGlobalAdmin     = 6000
	DefaultRateLimitGlobalSensitive = 1200
)

// RateLimitConfig configures the endpoint-class limiter. Zero values select
// the defaults above; Disable turns the limiter off entirely.
type RateLimitConfig struct {
	Disable    bool
	Window     time.Duration
	MaxEntries int
	Public     int
	User       int
	Admin      int
	Sensitive  int

	// Per-user budgets, consumed in addition to the per-IP window by
	// authenticated requests in that class.
	UserPerUser      int
	AdminPerUser     int
	SensitivePerUser int

	// Process-wide caps, one window per class shared by every request.
	GlobalPublic    int
	GlobalUser      int
	GlobalAdmin     int
	GlobalSensitive int
}

func (c RateLimitConfig) normalized() RateLimitConfig {
	if c.Window <= 0 {
		c.Window = DefaultRateLimitWindow
	}
	if c.MaxEntries <= 0 {
		c.MaxEntries = DefaultRateLimitMaxEntries
	}
	if c.Public <= 0 {
		c.Public = DefaultRateLimitPublic
	}
	if c.User <= 0 {
		c.User = DefaultRateLimitUser
	}
	if c.Admin <= 0 {
		c.Admin = DefaultRateLimitAdmin
	}
	if c.Sensitive <= 0 {
		c.Sensitive = DefaultRateLimitSensitive
	}
	if c.UserPerUser <= 0 {
		c.UserPerUser = DefaultRateLimitUserPerUser
	}
	if c.AdminPerUser <= 0 {
		c.AdminPerUser = DefaultRateLimitAdminPerUser
	}
	if c.SensitivePerUser <= 0 {
		c.SensitivePerUser = DefaultRateLimitSensitivePerUser
	}
	if c.GlobalPublic <= 0 {
		c.GlobalPublic = DefaultRateLimitGlobalPublic
	}
	if c.GlobalUser <= 0 {
		c.GlobalUser = DefaultRateLimitGlobalUser
	}
	if c.GlobalAdmin <= 0 {
		c.GlobalAdmin = DefaultRateLimitGlobalAdmin
	}
	if c.GlobalSensitive <= 0 {
		c.GlobalSensitive = DefaultRateLimitGlobalSensitive
	}
	return c
}

// LimitDecision reports the outcome of one limiter check.
type LimitDecision struct {
	Allowed bool
	// Scope identifies the budget that rejected the request; empty when the
	// request was allowed.
	Scope RateScope
	// RetryAfter is a conservative wait before the next attempt.
	RetryAfter time.Duration
}

// RateLimiter holds bounded sliding windows per endpoint class and budget
// dimension: per source IP, per authenticated account and process-wide.
type RateLimiter struct {
	disabled bool
	ip       map[RateClass]*SlidingWindow
	user     map[RateClass]*SlidingWindow
	global   map[RateClass]*SlidingWindow
	stop     chan struct{}
	stopOnce sync.Once
}

// NewRateLimiter builds the limiter and starts its background cleanup.
// Call Stop when the limiter is no longer needed (tests, shutdown).
func NewRateLimiter(cfg RateLimitConfig) *RateLimiter {
	cfg = cfg.normalized()
	rl := &RateLimiter{
		disabled: cfg.Disable,
		ip:       make(map[RateClass]*SlidingWindow, 4),
		user:     make(map[RateClass]*SlidingWindow, 3),
		global:   make(map[RateClass]*SlidingWindow, 4),
		stop:     make(chan struct{}),
	}
	if cfg.Disable {
		return rl
	}
	rl.ip[RateClassPublic] = NewSlidingWindow(cfg.Public, cfg.Window, cfg.MaxEntries)
	rl.ip[RateClassUser] = NewSlidingWindow(cfg.User, cfg.Window, cfg.MaxEntries)
	rl.ip[RateClassAdmin] = NewSlidingWindow(cfg.Admin, cfg.Window, cfg.MaxEntries)
	rl.ip[RateClassSensitive] = NewSlidingWindow(cfg.Sensitive, cfg.Window, cfg.MaxEntries)
	// Same bounded window for accounts; public traffic is anonymous, so only
	// the classes that can carry an authenticated identity get a user window.
	rl.user[RateClassUser] = NewSlidingWindow(cfg.UserPerUser, cfg.Window, cfg.MaxEntries)
	rl.user[RateClassAdmin] = NewSlidingWindow(cfg.AdminPerUser, cfg.Window, cfg.MaxEntries)
	rl.user[RateClassSensitive] = NewSlidingWindow(cfg.SensitivePerUser, cfg.Window, cfg.MaxEntries)
	// One key per process-wide window, so one entry is the whole bound.
	rl.global[RateClassPublic] = NewSlidingWindow(cfg.GlobalPublic, cfg.Window, 1)
	rl.global[RateClassUser] = NewSlidingWindow(cfg.GlobalUser, cfg.Window, 1)
	rl.global[RateClassAdmin] = NewSlidingWindow(cfg.GlobalAdmin, cfg.Window, 1)
	rl.global[RateClassSensitive] = NewSlidingWindow(cfg.GlobalSensitive, cfg.Window, 1)
	go rl.cleanupRoutine(cfg.Window)
	return rl
}

// Allow checks one request against the budgets of class, in order: per-IP,
// per-user (only when user is non-empty, i.e. the request is authenticated)
// and process-wide. A rejected request has already been counted by the
// budgets checked before the rejecting one (there is no rollback) but is not
// charged to the budgets after it.
func (rl *RateLimiter) Allow(class RateClass, ip, user string) LimitDecision {
	if rl == nil || rl.disabled {
		return LimitDecision{Allowed: true}
	}
	if window := rl.ip[class]; window != nil {
		if allowed, retry := window.Allow(ip); !allowed {
			return LimitDecision{Scope: RateScopeIP, RetryAfter: retry}
		}
	}
	if user != "" {
		if window := rl.user[class]; window != nil {
			if allowed, retry := window.Allow(user); !allowed {
				return LimitDecision{Scope: RateScopeUser, RetryAfter: retry}
			}
		}
	}
	if window := rl.global[class]; window != nil {
		if allowed, retry := window.Allow(globalWindowKey); !allowed {
			return LimitDecision{Scope: RateScopeGlobal, RetryAfter: retry}
		}
	}
	return LimitDecision{Allowed: true}
}

// Stop ends the background cleanup goroutine. It is safe to call repeatedly.
func (rl *RateLimiter) Stop() {
	if rl == nil {
		return
	}
	rl.stopOnce.Do(func() { close(rl.stop) })
}

func (rl *RateLimiter) cleanupRoutine(window time.Duration) {
	interval := window
	if interval < 10*time.Second {
		interval = 10 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			for _, windows := range []map[RateClass]*SlidingWindow{rl.ip, rl.user, rl.global} {
				for _, w := range windows {
					w.Cleanup()
				}
			}
		case <-rl.stop:
			return
		}
	}
}

// SlidingWindow is a bounded in-memory sliding-window request counter.
//
// Each key stores two adjacent fixed-window counts (O(1) memory per key) and
// weights the previous window by the fraction still inside the sliding
// interval. This is the standard approximation of an exact timestamp log: it
// never stores attacker-controlled per-key history and caps the total number
// of keys. The approximation can admit up to roughly twice the limit around a
// window boundary; that trade keeps memory bounded under address spraying.
type SlidingWindow struct {
	mu         sync.Mutex
	limit      int
	window     time.Duration
	maxEntries int
	entries    map[string]*windowEntry
	now        func() time.Time
}

type windowEntry struct {
	windowStart time.Time
	previous    int
	current     int
}

// NewSlidingWindow creates a window allowing limit requests per window. When
// maxEntries distinct keys are tracked, new keys are rejected until cleanup
// frees space (fail closed instead of growing without bound).
func NewSlidingWindow(limit int, window time.Duration, maxEntries int) *SlidingWindow {
	if limit <= 0 {
		limit = 1
	}
	if window <= 0 {
		window = DefaultRateLimitWindow
	}
	if maxEntries <= 0 {
		maxEntries = DefaultRateLimitMaxEntries
	}
	return &SlidingWindow{
		limit:      limit,
		window:     window,
		maxEntries: maxEntries,
		entries:    make(map[string]*windowEntry),
		now:        time.Now,
	}
}

// Allow records one request for key when it fits the window.
func (w *SlidingWindow) Allow(key string) (bool, time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.allowLocked(key, w.now())
}

func (w *SlidingWindow) allowLocked(key string, now time.Time) (bool, time.Duration) {
	entry, ok := w.entries[key]
	if !ok {
		if len(w.entries) >= w.maxEntries {
			return false, w.window
		}
		entry = &windowEntry{windowStart: now}
		w.entries[key] = entry
	}

	elapsed := now.Sub(entry.windowStart)
	switch {
	case elapsed < 0:
		// Clock stepped backwards; restart the entry rather than deny forever.
		entry.windowStart = now
		entry.previous, entry.current = 0, 0
		elapsed = 0
	case elapsed >= 2*w.window:
		entry.windowStart = now
		entry.previous, entry.current = 0, 0
		elapsed = 0
	case elapsed >= w.window:
		entry.windowStart = entry.windowStart.Add(w.window)
		entry.previous, entry.current = entry.current, 0
		elapsed = now.Sub(entry.windowStart)
	}

	weight := 1 - float64(elapsed)/float64(w.window)
	if weight < 0 {
		weight = 0
	}
	estimated := float64(entry.previous)*weight + float64(entry.current)
	if estimated >= float64(w.limit) {
		// Conservative: wait for the current window to roll, plus another
		// window when the current count alone is already at the limit.
		retry := w.window - elapsed
		if entry.current >= w.limit {
			retry += w.window
		}
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}
	entry.current++
	return true, 0
}

// Cleanup drops keys whose two windows are fully in the past.
func (w *SlidingWindow) Cleanup() {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	for key, entry := range w.entries {
		if now.Sub(entry.windowStart) >= 2*w.window {
			delete(w.entries, key)
		}
	}
}

// Len reports the number of tracked keys (for tests and diagnostics).
func (w *SlidingWindow) Len() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.entries)
}
