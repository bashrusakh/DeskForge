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
)

type preAuthWindow struct {
	start time.Time
	count int
}

type preAuthLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string]*preAuthWindow
	now    func() time.Time
}

func newPreAuthLimiter(limit int, window time.Duration) *preAuthLimiter {
	if limit <= 0 {
		limit = defaultPreAuthWriteLimit
	}
	if window <= 0 {
		window = defaultPreAuthWriteWindow
	}
	return &preAuthLimiter{limit: limit, window: window, hits: make(map[string]*preAuthWindow), now: time.Now}
}

func PreAuthWriteLimiter() gin.HandlerFunc {
	return newPreAuthLimiter(defaultPreAuthWriteLimit, defaultPreAuthWriteWindow).handler()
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
	if len(l.hits) >= 4096 {
		for key, window := range l.hits {
			if now.Sub(window.start) >= l.window {
				delete(l.hits, key)
			}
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
