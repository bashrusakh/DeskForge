package middleware

import (
	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
)

// Logger
func Logger() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Route templates retain useful diagnostics without logging query
		// credentials (OAuth state, codes) or secret path parameters.
		route := c.FullPath()
		if route == "" {
			route = "(unmatched)"
		}
		global.Logger.Debug("Request", "uri", route, "ip", c.ClientIP(), "method", c.Request.Method)
		c.Next()
	}
}
