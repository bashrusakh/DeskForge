package router

import (
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/routeclass"
)

func buildRouteMatrixEngine(t *testing.T, organizations, gateway bool) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	t.Chdir("../..")
	t.Setenv("DESKFORGE_DOMAIN", "")
	t.Setenv("DESKFORGE_WS_PROXY", "")
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })
	global.Config = config.Config{
		App:      config.App{WebClient: 1, ShowSwagger: 1, OrganizationsEnabled: organizations},
		Rustdesk: config.Rustdesk{WsProxy: &gateway},
		Gin:      config.Gin{ResourcesPath: t.TempDir()},
	}
	g := gin.New()
	WebInit(g)
	Init(g)
	ApiInit(g)
	return g
}

func TestRouteMatrixClassifiesEveryRegisteredRoute(t *testing.T) {
	for _, tc := range []struct {
		name    string
		gateway bool
	}{
		{"gateway enabled", true},
		{"gateway disabled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := buildRouteMatrixEngine(t, true, tc.gateway)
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
			for _, route := range []string{"GET /ws/id", "GET /ws/relay"} {
				if seen[route] != tc.gateway {
					t.Errorf("gateway=%v route %s registered=%v, want %v", tc.gateway, route, seen[route], tc.gateway)
				}
			}
			for _, class := range []routeclass.Class{
				routeclass.ClassPublic, routeclass.ClassPersonal, routeclass.ClassGlobalAdmin,
				routeclass.ClassOrg, routeclass.ClassDeviceToken, routeclass.ClassCapability,
			} {
				if classes[class] == 0 {
					t.Errorf("route class %s has no registered routes", class)
				}
			}
			if classes[routeclass.ClassOrg] != 25 {
				t.Errorf("org route count = %d, want 25", classes[routeclass.ClassOrg])
			}
			for route, want := range map[string]routeclass.Class{
				"GET /ws/id":                                 routeclass.ClassPublic,
				"GET /ws/relay":                              routeclass.ClassPublic,
				"GET /api/admin/org/audit_conn/list":         routeclass.ClassOrg,
				"GET /api/admin/org/audit_file/list":         routeclass.ClassOrg,
				"GET /api/admin/org/login_log/list":          routeclass.ClassOrg,
				"GET /api/admin/org/server_audit/list":       routeclass.ClassOrg,
				"GET /api/admin/org/current":                 routeclass.ClassOrg,
				"GET /api/admin/org/license":                 routeclass.ClassOrg,
				"GET /api/admin/org/users":                   routeclass.ClassOrg,
				"GET /api/admin/org/users/detail/:id":        routeclass.ClassOrg,
				"GET /api/admin/org/group/list":              routeclass.ClassOrg,
				"GET /api/admin/org/dashboard":               routeclass.ClassOrg,
				"GET /api/admin/org/peer/list":               routeclass.ClassOrg,
				"GET /api/admin/org/peer/detail/:id":         routeclass.ClassOrg,
				"POST /api/admin/org/peer/status":            routeclass.ClassOrg,
				"POST /api/admin/org/peer/assign":            routeclass.ClassOrg,
				"POST /api/admin/org/peer/delete":            routeclass.ClassOrg,
				"GET /api/admin/org/device_group/list":       routeclass.ClassOrg,
				"GET /api/admin/org/device_group/detail/:id": routeclass.ClassOrg,
				"POST /api/admin/org/device_group/create":    routeclass.ClassOrg,
				"POST /api/admin/org/device_group/update":    routeclass.ClassOrg,
				"POST /api/admin/org/device_group/delete":    routeclass.ClassOrg,
				"POST /api/admin/org/users/create":           routeclass.ClassOrg,
				"POST /api/admin/org/users/update":           routeclass.ClassOrg,
				"POST /api/admin/org/users/status":           routeclass.ClassOrg,
				"POST /api/admin/org/users/delete":           routeclass.ClassOrg,
				"POST /api/admin/org/users/changePwd":        routeclass.ClassOrg,
				"GET /api/admin/organization/list":           routeclass.ClassGlobalAdmin,
				"POST /api/admin/organization/create":        routeclass.ClassGlobalAdmin,
				"POST /api/admin/organization/delete":        routeclass.ClassGlobalAdmin,
				"GET /api/admin/organization/detail/:id":     routeclass.ClassGlobalAdmin,
				"POST /api/admin/organization/update":        routeclass.ClassGlobalAdmin,
				"POST /api/admin/organization/disable":       routeclass.ClassGlobalAdmin,
				"POST /api/devices/deploy":                   routeclass.ClassDeviceToken,
				"POST /api/shared-peer":                      routeclass.ClassCapability,
				"POST /api/admin/login":                      routeclass.ClassPublic,
				"GET /api/admin/user/current":                routeclass.ClassPersonal,
				"GET /api/admin/user/list":                   routeclass.ClassGlobalAdmin,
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
		})
	}
}

func TestRouteMatrixFlagOffOmitsStage2Routes(t *testing.T) {
	g := buildRouteMatrixEngine(t, false, false)
	routes := map[string]bool{}
	for _, route := range g.Routes() {
		routes[route.Method+" "+route.Path] = true
	}
	for _, absent := range []string{
		"GET /api/admin/org/current", "GET /api/admin/org/license",
		"GET /api/admin/org/users", "GET /api/admin/org/users/detail/:id",
		"GET /api/admin/org/group/list", "GET /api/admin/org/dashboard",
		"GET /api/admin/org/peer/list", "GET /api/admin/org/peer/detail/:id",
		"POST /api/admin/org/peer/status", "POST /api/admin/org/peer/assign",
		"POST /api/admin/org/peer/delete",
		"GET /api/admin/org/device_group/list", "GET /api/admin/org/device_group/detail/:id",
		"POST /api/admin/org/device_group/create", "POST /api/admin/org/device_group/update",
		"POST /api/admin/org/device_group/delete",
		"GET /api/admin/org/login_log/list", "GET /api/admin/org/audit_conn/list",
		"GET /api/admin/org/audit_file/list", "GET /api/admin/org/server_audit/list",
		"POST /api/admin/org/users/create", "POST /api/admin/org/users/update",
		"POST /api/admin/org/users/status", "POST /api/admin/org/users/delete",
		"POST /api/admin/org/users/changePwd",
		"GET /api/admin/organization/list", "POST /api/admin/organization/create",
		"GET /api/admin/organization/detail/:id", "POST /api/admin/organization/update",
		"POST /api/admin/organization/disable", "POST /api/admin/organization/delete",
	} {
		if routes[absent] {
			t.Errorf("flag-off engine registered %s", absent)
		}
	}
	for _, absent := range []string{"GET /ws/id", "GET /ws/relay"} {
		if routes[absent] {
			t.Errorf("gateway-disabled engine registered %s", absent)
		}
	}
}
