package router

import (
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/routeclass"
)

func buildRouteMatrixEngine(t *testing.T, organizations bool) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	t.Chdir("../..")
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })
	global.Config = config.Config{
		App: config.App{WebClient: 1, ShowSwagger: 1, OrganizationsEnabled: organizations},
		Gin: config.Gin{ResourcesPath: t.TempDir()},
	}
	g := gin.New()
	WebInit(g)
	Init(g)
	ApiInit(g)
	return g
}

func TestRouteMatrixClassifiesEveryRegisteredRoute(t *testing.T) {
	g := buildRouteMatrixEngine(t, true)
	seen := map[string]bool{}
	classes := map[routeclass.Class]int{}
	for _, route := range g.Routes() {
		key := route.Method + " " + route.Path
		if seen[key] {
			continue
		}
		seen[key] = true
		class, ok := routeclass.Classify(route.Method, route.Path)
		if !ok {
			t.Errorf("unclassified registered route %s", key)
			continue
		}
		if class == routeclass.ClassUnclassified {
			t.Errorf("route %s classified as unclassified", key)
		}
		classes[class]++
	}
	for _, class := range []routeclass.Class{
		routeclass.ClassPublic, routeclass.ClassPersonal, routeclass.ClassGlobalAdmin,
		routeclass.ClassOrg, routeclass.ClassDeviceToken, routeclass.ClassCapability,
	} {
		if classes[class] == 0 {
			t.Errorf("route class %s has no registered routes", class)
		}
	}
	for route, want := range map[string]routeclass.Class{
		"GET /api/admin/org/current":             routeclass.ClassOrg,
		"GET /api/admin/org/license":             routeclass.ClassOrg,
		"GET /api/admin/org/users":               routeclass.ClassOrg,
		"GET /api/admin/org/dashboard":           routeclass.ClassOrg,
		"GET /api/admin/organization/list":       routeclass.ClassGlobalAdmin,
		"POST /api/admin/organization/create":    routeclass.ClassGlobalAdmin,
		"GET /api/admin/organization/detail/:id": routeclass.ClassGlobalAdmin,
		"POST /api/admin/organization/update":    routeclass.ClassGlobalAdmin,
		"POST /api/admin/organization/disable":   routeclass.ClassGlobalAdmin,
		"POST /api/devices/deploy":               routeclass.ClassDeviceToken,
		"POST /api/shared-peer":                  routeclass.ClassCapability,
		"POST /api/admin/login":                  routeclass.ClassPublic,
		"GET /api/admin/user/current":            routeclass.ClassPersonal,
		"GET /api/admin/user/list":               routeclass.ClassGlobalAdmin,
	} {
		method, path, found := strings.Cut(route, " ")
		if !found {
			t.Fatalf("invalid test route %q", route)
		}
		class, ok := routeclass.Classify(method, path)
		if !ok || class != want {
			t.Errorf("%s class = %q ok=%v, want %q", route, class, ok, want)
		}
	}
	// No prefix catch-all: fabricated routes inside known families stay
	// unclassified until the explicit inventory names them.
	for _, route := range []string{
		"GET /api/admin/org/unknown",
		"POST /api/admin/organization/unknown",
		"GET /api/admin/new_family/list",
		"GET /api/unknown",
	} {
		method, path, _ := strings.Cut(route, " ")
		if class, ok := routeclass.Classify(method, path); ok || class != routeclass.ClassUnclassified {
			t.Errorf("%s classified as %q ok=%v, want unclassified", route, class, ok)
		}
	}
}

func TestRouteMatrixFlagOffOmitsStage2Routes(t *testing.T) {
	g := buildRouteMatrixEngine(t, false)
	routes := map[string]bool{}
	for _, route := range g.Routes() {
		routes[route.Method+" "+route.Path] = true
	}
	for _, absent := range []string{
		"GET /api/admin/org/current", "GET /api/admin/org/license",
		"GET /api/admin/org/users", "GET /api/admin/org/dashboard",
		"GET /api/admin/organization/list", "POST /api/admin/organization/create",
		"GET /api/admin/organization/detail/:id", "POST /api/admin/organization/update",
		"POST /api/admin/organization/disable",
	} {
		if routes[absent] {
			t.Errorf("flag-off engine registered %s", absent)
		}
	}
}
