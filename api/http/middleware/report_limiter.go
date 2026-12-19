package middleware

import (
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/utils"
)

// PreLoginReportLimiter bounds one class of unauthenticated report traffic by
// client IP. It runs before the handler, so a limited request performs no HBBS
// lookup and no database write; it answers 429 with Retry-After instead.
func PreLoginReportLimiter(class utils.LimiterClass) gin.HandlerFunc {
	return func(c *gin.Context) {
		limiter := global.ReportLimiter
		if limiter == nil {
			// The server installs a limiter before serving routes; only tests or
			// maintenance entry points reach this without one.
			c.Next()
			return
		}
		allowed, retryAfter := limiter.Allow(class, c.ClientIP())
		if !allowed {
			c.Header("Retry-After", strconv.Itoa(retryAfterSeconds(retryAfter)))
			c.AbortWithStatus(http.StatusTooManyRequests)
			return
		}
		c.Next()
	}
}

func retryAfterSeconds(d time.Duration) int {
	seconds := int(math.Ceil(d.Seconds()))
	if seconds < 1 {
		return 1
	}
	return seconds
}
