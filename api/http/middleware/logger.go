package middleware

import (
	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
)

// Logger
func Logger() gin.HandlerFunc {
	return func(c *gin.Context) {
		global.Logger.Debug("Request", "uri", c.Request.URL, "ip", c.ClientIP(), "method", c.Request.Method)
		c.Next()
	}
}
