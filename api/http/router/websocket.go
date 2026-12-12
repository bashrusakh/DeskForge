package router

import (
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// Only fixed local WebSocket targets are reachable. RustDesk authenticates
// the protocol itself, as it does on the direct WebSocket ports.
func websocketProxy(port int, trustProxy bool) gin.HandlerFunc {
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(target)
			req.Out.URL.Path = "/"
			req.Out.URL.RawPath = ""
			req.Out.URL.RawQuery = ""
			req.Out.Header.Del("Cookie")
			req.Out.Header.Del("Authorization")
			req.Out.Header.Del("api-token")
			req.Out.Header.Set("X-Real-IP", req.In.Header.Get("X-Real-IP"))
		},
	}
	return func(c *gin.Context) {
		if !strings.EqualFold(c.GetHeader("Upgrade"), "websocket") {
			c.Status(http.StatusUpgradeRequired)
			return
		}
		if origin := c.GetHeader("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !strings.EqualFold(u.Host, c.Request.Host) {
				c.Status(http.StatusForbidden)
				return
			}
		}
		ip, _, _ := net.SplitHostPort(c.Request.RemoteAddr)
		if trustProxy {
			ip = c.ClientIP()
		}
		parsedIP := net.ParseIP(ip)
		if parsedIP == nil {
			c.Status(http.StatusBadRequest)
			return
		}
		c.Request.Header.Set("X-Real-IP", parsedIP.String())
		proxy.ServeHTTP(c.Writer, c.Request)
	}
}
