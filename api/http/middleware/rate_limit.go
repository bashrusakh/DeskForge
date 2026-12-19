package middleware

import (
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

// RateLimit rejects requests once a sliding window of class is full. Classes
// are layered by route boundary: a request that crosses several boundaries
// (public -> user -> admin/sensitive) must fit in each bucket. Within a class
// the request must fit the per-source-IP window, the per-user window (when it
// carries an authenticated identity) and the process-wide cap.
func RateLimit(class utils.RateClass) gin.HandlerFunc {
	return func(c *gin.Context) {
		limiter := global.RateLimiter
		if limiter == nil {
			c.Next()
			return
		}
		ip := clientKey(c)
		user := authenticatedUserKey(c)
		decision := limiter.Allow(class, ip, user)
		if decision.Allowed {
			c.Next()
			return
		}
		utils.RecordRateLimitDenial(class, decision.Scope)
		seconds := int(decision.RetryAfter / time.Second)
		if seconds < 1 {
			seconds = 1
		}
		c.Header("Retry-After", strconv.Itoa(seconds))
		response.FailStatus(c, http.StatusTooManyRequests, http.StatusTooManyRequests,
			localizedMessage(c, "TooManyRequests", "too many requests"))
		logRateLimited(class, decision.Scope, ip, user, requestPath(c))
		c.Abort()
	}
}

// authenticatedUserKey returns the stable id of the authenticated account, or
// "" for anonymous requests. The auth middleware (RustAuth, BackendUserAuth,
// JwtAuth) stores *model.User under "curUser", so RateLimit sees an identity
// only when it runs after authentication; before auth the request keeps only
// the per-IP and process-wide budgets.
func authenticatedUserKey(c *gin.Context) string {
	value, ok := c.Get("curUser")
	if !ok {
		return ""
	}
	user, ok := value.(*model.User)
	if !ok || user == nil || user.Id == 0 {
		return ""
	}
	return strconv.FormatUint(uint64(user.Id), 10)
}

// clientKey normalizes the resolved source address. It relies on the trusted
// proxy policy in http.ApiInit: forwarding headers only count when the
// immediate peer is an explicitly trusted proxy.
func clientKey(c *gin.Context) string {
	ip := c.ClientIP()
	if parsed := net.ParseIP(ip); parsed != nil {
		return parsed.String()
	}
	if ip == "" {
		return "unknown"
	}
	return ip
}

func requestPath(c *gin.Context) string {
	if path := c.FullPath(); path != "" {
		return path
	}
	return c.Request.URL.Path
}

const logThrottleInterval = time.Second

// throttledLogState throttles rejection logging so a flood of rejected
// requests cannot flood the log. The map is cleared at a fixed cap.
var throttledLogState struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// logThrottled emits at most one warning per key per interval. Callers pass
// request metadata only, never request bodies or credentials.
func logThrottled(key, format string, args ...any) {
	if global.Logger == nil {
		return
	}
	now := time.Now()
	throttledLogState.mu.Lock()
	if throttledLogState.last == nil {
		throttledLogState.last = make(map[string]time.Time)
	}
	if len(throttledLogState.last) > 2048 {
		throttledLogState.last = make(map[string]time.Time)
	}
	if last, ok := throttledLogState.last[key]; ok && now.Sub(last) < logThrottleInterval {
		throttledLogState.mu.Unlock()
		return
	}
	throttledLogState.last[key] = now
	throttledLogState.mu.Unlock()
	global.Logger.Warn(fmt.Sprintf(format, args...))
}

func logRateLimited(class utils.RateClass, scope utils.RateScope, ip, user, path string) {
	if user == "" {
		user = "-"
	}
	// reason distinguishes an address-based, account-based or process-wide
	// rejection so operators can tell a NAT aggregate from one abusive
	// account from a distributed flood.
	logThrottled(string(class)+"|"+string(scope)+"|"+ip+"|"+user,
		"rate limited: class=%s reason=%s ip=%s user=%s path=%s", class, scope, ip, user, path)
}
