package router

import (
	"github.com/gin-gonic/gin"
	"net/http"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/controller/api"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func ApiInit(g *gin.Engine) {

	//  HTML
	g.LoadHTMLGlob("resources/templates/*")

	frg := g.Group("/api")
	// Unauthenticated/public entry class; authenticated routes add the user
	// class below, so each request is bounded at every boundary it crosses.
	frg.Use(middleware.RateLimit(utils.RateClassPublic))

	{
		i := &api.Index{}
		frg.GET("/", i.Index)
		frg.GET("/version", i.Version)

		// No per-IP budget here: the handler only records a bounded in-memory
		// observation (service.HeartbeatPlane) that the admin surfaces overlay.
		frg.POST("/heartbeat", i.Heartbeat)
	}

	{
		l := &api.Login{}
		// oidcoidc
		frg.GET("/login-options", l.LoginOptions)
		frg.POST("/login", l.Login)

	}

	{
		o := &api.Oauth{}
		// [method:POST] [uri:/api/oidc/auth]
		frg.POST("/oidc/auth", o.OidcAuth)
		// [method:GET] [uri:/api/oidc/auth-query?code=abc&id=xxxxx&uuid=xxxxx]
		frg.GET("/oidc/auth-query", o.OidcAuthQuery)
		frg.GET("/oidc/callback", o.OauthCallback)
		frg.GET("/oidc/msg", o.Message)
	}
	{
		pe := &api.Peer{}

		frg.POST("/sysinfo", middleware.PreLoginReportLimiter(utils.LimiterClassReport), pe.SysInfo)
		frg.POST("/sysinfo_ver", pe.SysInfoVer)
	}

	{
		sg := &api.SwitchGrant{}
		//[method:POST] [uri:/api/switch-grant]
		// The unauthenticated registration triggers a loopback HBBS lookup, so
		// the bounded per-IP budget runs first: a limited request answers 429
		// and never reaches the handler.
		frg.POST("/switch-grant", middleware.PreLoginReportLimiter(utils.LimiterClassSwitchGrant), sg.Grant)
	}

	{
		sw := &api.Software{}
		// Public client update surface. The channel key is an opaque bearer
		// capability; only administrator-approved releases are resolvable.
		frg.POST("/software/version/latest", sw.LatestVersion)
		frg.GET("/software/releases/latest", sw.LatestRelease)
		// The tag view performs marker and custom_.txt store reads, so it
		// carries the sensitive class on top of the public group budget.
		frg.GET("/software/releases/tag/:version", middleware.RateLimit(utils.RateClassSensitive), sw.Tag)
		// Downloads reach the artifact store, so they also carry the
		// sensitive class on top of the public group budget.
		frg.GET("/software/download/:channel/:platform/:name", middleware.RateLimit(utils.RateClassSensitive), sw.Download)
		frg.HEAD("/software/download/:channel/:platform/:name", middleware.RateLimit(utils.RateClassSensitive), sw.Download)
	}

	if global.Config.App.WebClient == 1 {
		WebClientRoutes(frg)
	}

	{
		au := &api.Audit{}
		//[method:POST] [uri:/api/audit/conn]
		frg.POST("/audit/conn", middleware.PreLoginReportLimiter(utils.LimiterClassReport), au.AuditConn)
		//[method:POST] [uri:/api/audit/file]
		frg.POST("/audit/file", middleware.PreLoginReportLimiter(utils.LimiterClassReport), au.AuditFile)
	}

	// Device management authenticates with a device API token, not a user
	// session, so it is bound before the user-session middleware.
	DeviceBind(frg)

	frg.Use(middleware.RustAuth())
	frg.Use(middleware.OrgShadow())
	frg.Use(middleware.RateLimit(utils.RateClassUser))
	// Logout stays authenticated at the session boundary but does not require
	// organization scope, so an org-zero or unscoped self-service session can
	// always revoke its own token.
	{
		l := &api.Login{}
		frg.POST("/logout", l.Logout)
	}
	frg.Use(middleware.OrgScopeNative())
	{
		u := &api.User{}
		frg.POST("/currentUser", u.Info)
	}
	{
		gr := &api.Group{}
		frg.GET("/users", gr.Users)
		frg.GET("/peers", gr.Peers)
		// /api/device-group/accessible?current=1&pageSize=100
		frg.GET("/device-group/accessible", gr.Device)
	}

	PersonalRoutes(frg)

	g.StaticFS("/upload", http.Dir(global.Config.Gin.ResourcesPath+"/public/upload"))
}

// DeviceBind exposes the device management API. Its credential is a device API
// token with the devices scope, never a user session; a read token cannot call
// the write routes.
func DeviceBind(frg *gin.RouterGroup) {
	aR := frg.Group("/devices")
	{
		cont := &api.Device{}
		aR.POST("/deploy", middleware.DeviceTokenAuth(model.DeviceTokenScopeDevicesWrite), middleware.OrgShadow(), cont.Deploy)
		aR.POST("/cli", middleware.DeviceTokenAuth(model.DeviceTokenScopeDevicesWrite), middleware.OrgShadow(), cont.Cli)
	}
}

func PersonalRoutes(frg *gin.RouterGroup) {
	{
		ab := &api.Ab{}
		frg.POST("/ab/personal", ab.Personal)
		//[method:POST] [uri:/api/ab/settings] Request
		frg.POST("/ab/settings", ab.Settings)
		// [method:POST] [uri:/api/ab/shared/profiles?current=1&pageSize=100]
		frg.POST("/ab/shared/profiles", ab.SharedProfiles)
		//[method:POST] [uri:/api/ab/peers?current=1&pageSize=100&ab=1]
		frg.POST("/ab/peers", ab.Peers)
		// [method:POST] [uri:/api/ab/tags/1]
		frg.POST("/ab/tags/:guid", ab.PTags)
		//[method:POST] api/ab/peer/add/1
		frg.POST("/ab/peer/add/:guid", ab.PeerAdd)
		//[method:DELETE] [uri:/api/ab/peer/1]
		frg.DELETE("/ab/peer/:guid", ab.PeerDel)
		//[method:PUT] [uri:/api/ab/peer/update/1]
		frg.PUT("/ab/peer/update/:guid", ab.PeerUpdate)
		//[method:POST] [uri:/api/ab/tag/add/1]
		frg.POST("/ab/tag/add/:guid", ab.TagAdd)
		//[method:PUT] [uri:/api/ab/tag/rename/1]
		frg.PUT("/ab/tag/rename/:guid", ab.TagRename)
		//[method:PUT] [uri:/api/ab/tag/update/1]
		frg.PUT("/ab/tag/update/:guid", ab.TagUpdate)
		//[method:DELETE] [uri:/api/ab/tag/1]
		frg.DELETE("/ab/tag/:guid", ab.TagDel)

	}

}

// WebClientRoutes registers the API side of the optional web client. The
// whole group is the commercial web_client feature; the static assets are
// guarded in WebInit.
func WebClientRoutes(frg *gin.RouterGroup) {
	w := &api.WebClient{}
	// Native client routes: a rejection keeps the native {"error": ...} shape.
	wc := frg.Group("").Use(featureGuardNative(model.LicenseFeatureWebClient))
	{
		wc.POST("/shared-peer", w.SharedPeer)
	}
	// /server-config authenticates before it checks the feature: registered
	// outside the guarded group so an unauthenticated request fails as an auth
	// error instead of a license rejection.
	frg.POST("/server-config",
		middleware.RustAuth(), middleware.OrgShadow(), middleware.OrgScopeNative(),
		featureGuardNative(model.LicenseFeatureWebClient), w.ServerConfig)
}
