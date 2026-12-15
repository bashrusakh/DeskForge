package middleware

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/http/response"
)

// The pre-auth write endpoints are reachable without credentials, so their
// per-IP budget is deliberately generous enough for many clients behind one
// NAT address while still bounding unauthenticated write floods.
const (
	defaultPreAuthWriteLimit  = 300
	defaultPreAuthWriteWindow = time.Minute
	// Hard bound on tracked IPs: after expiring stale windows a new IP is
	// denied at the cap, so the map never grows past it.
	defaultPreAuthMaxTrackedIPs = 4096
	// Heartbeat is a separate budget: stock clients tick roughly every 3s
	// while active (~20/min per device), so 1200/min/IP covers about 60
	// active devices behind a single NAT address while still bounding
	// floods, and heartbeat traffic cannot starve sysinfo/audit.
	defaultHeartbeatLimit  = 1200
	defaultHeartbeatWindow = time.Minute
)

type preAuthWindow struct {
	start time.Time
	count int
}

type preAuthLimiter struct {
	mu           sync.Mutex
	limit        int
	window       time.Duration
	maxTracked   int
	scanInterval time.Duration
	lastScan     time.Time
	scanCount    int
	hits         map[string]*preAuthWindow
	now          func() time.Time
}

func newPreAuthLimiter(limit int, window time.Duration) *preAuthLimiter {
	if limit <= 0 {
		limit = defaultPreAuthWriteLimit
	}
	if window <= 0 {
		window = defaultPreAuthWriteWindow
	}
	return &preAuthLimiter{
		limit:        limit,
		window:       window,
		maxTracked:   defaultPreAuthMaxTrackedIPs,
		scanInterval: window / 10,
		hits:         make(map[string]*preAuthWindow),
		now:          time.Now,
	}
}

func PreAuthWriteLimiter() gin.HandlerFunc {
	return newPreAuthLimiter(defaultPreAuthWriteLimit, defaultPreAuthWriteWindow).handler()
}

func HeartbeatLimiter() gin.HandlerFunc {
	return newPreAuthLimiter(defaultHeartbeatLimit, defaultHeartbeatWindow).handler()
}

func (l *preAuthLimiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if window, ok := l.hits[ip]; ok && now.Sub(window.start) < l.window {
		if window.count >= l.limit {
			return false
		}
		window.count++
		return true
	}
	if _, exists := l.hits[ip]; !exists && len(l.hits) >= l.maxTracked {
		// At the cap: expire stale windows with one bounded scan (at
		// most maxTracked entries), throttled to once per scanInterval
		// so a distinct-IP flood cannot force repeated scans under the
		// mutex. While throttled, new IPs are denied immediately; the
		// hard cap holds either way. Tracked IPs never reach this path.
		if !l.lastScan.IsZero() && now.Sub(l.lastScan) < l.scanInterval {
			return false
		}
		l.lastScan = now
		l.scanCount++
		for key, window := range l.hits {
			if now.Sub(window.start) >= l.window {
				delete(l.hits, key)
			}
		}
		if len(l.hits) >= l.maxTracked {
			return false
		}
	}
	l.hits[ip] = &preAuthWindow{start: now, count: 1}
	return true
}

func (l *preAuthLimiter) handler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !l.allow(c.ClientIP()) {
			c.Header("Retry-After", strconv.Itoa(int(l.window.Seconds())))
			response.FailStatus(c, http.StatusTooManyRequests, http.StatusTooManyRequests, "Too many requests")
			c.Abort()
			return
		}
		c.Next()
	}
}
