package router

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/swaggo/swag"
	_ "rustdesk-server/api/docs/admin"
	_ "rustdesk-server/api/docs/api"
)

// Gin's /admin/*filepath static route owns the entire admin URL subtree.
// Handle its reserved Swagger prefix before serving the admin SPA files.
func registerSwagger(g *gin.Engine, resources string, enabled bool) {
	assets := filepath.Join(resources, "swagger")
	if enabled {
		g.GET("/swagger/*any", func(c *gin.Context) {
			serveSwagger(c, assets, "api", "/swagger", c.Param("any"))
		})
	}

	admin := g.Group("/admin")
	admin.Use(func(c *gin.Context) {
		name, found := strings.CutPrefix(c.Param("filepath"), "/swagger")
		if !found || (name != "" && !strings.HasPrefix(name, "/")) {
			c.Next()
			return
		}
		c.Abort()
		if !enabled {
			c.Status(http.StatusNotFound)
			return
		}
		serveSwagger(c, assets, "admin", "/admin/swagger", name)
	})
	admin.StaticFS("/", http.Dir(filepath.Join(resources, "admin")))
}

func serveSwagger(c *gin.Context, assets, instance, prefix, name string) {
	c.Header("Cache-Control", "no-cache")
	switch name {
	case "", "/":
		c.Redirect(http.StatusMovedPermanently, prefix+"/index.html")
	case "/doc.json":
		doc, err := swag.ReadDoc(instance)
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Data(http.StatusOK, "application/json; charset=utf-8", []byte(doc))
	case "/index.html", "/index.css", "/swagger-initializer.js",
		"/swagger-ui.css", "/swagger-ui-bundle.js", "/swagger-ui-standalone-preset.js",
		"/oauth2-redirect.html", "/oauth2-redirect.js", "/favicon-16x16.png", "/favicon-32x32.png":
		// ServeContent keeps the existing index.html URL (ServeFile redirects it).
		filename := strings.TrimPrefix(name, "/")
		file, err := os.Open(filepath.Join(assets, filename))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			c.Status(http.StatusNotFound)
			return
		}
		http.ServeContent(c.Writer, c.Request, filename, info.ModTime(), file)
	default:
		c.Status(http.StatusNotFound)
	}
}
