package router

import (
	"github.com/gin-gonic/gin"
	_ "rustdesk-server/api/docs/api"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/controller/api"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/model"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
	"net/http"
	"rustdesk-server/api/utils"
)

func ApiInit(g *gin.Engine) {

	//g.Use(middleware.Cors())
	//swagger
	if global.Config.App.ShowSwagger == 1 {
		g.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler, ginSwagger.InstanceName("api")))
	}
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
		// OIDC is a login entry, never a tariff feature: auth, auth-query and
		// the provider callback exchange must work at every profile/license
		// state so an SSO-only deployment can always sign in. Only SSO
		// administration is gated (see FeatureGatePolicy).
		oidc := frg.Group("/oidc")
		// [method:POST] [uri:/api/oidc/auth]
		oidc.POST("/auth", o.OidcAuth)
		// [method:GET] [uri:/api/oidc/auth-query?code=abc&id=xxxxx&uuid=xxxxx]
		oidc.GET("/auth-query", o.OidcAuthQuery)
		oidc.GET("/callback", o.OauthCallback)
		oidc.GET("/login", o.OauthCallback)
		oidc.GET("/msg", o.Message)

		//api/oauth/callback
		frg.GET("/oauth/callback", o.OauthCallback)
		frg.GET("/oauth/login", o.OauthCallback)
		frg.GET("/oauth/msg", o.Message)
	}
	{
		pe := &api.Peer{}

		frg.POST("/sysinfo", pe.SysInfo)
		frg.POST("/sysinfo_ver", pe.SysInfoVer)
	}

	if global.Config.App.WebClient == 1 {
		WebClientRoutes(frg)
	}

	{
		au := &api.Audit{}
		//[method:POST] [uri:/api/audit/conn]
		// Audit writes are unauthenticated DB inserts: strict sensitive class.
		frg.POST("/audit/conn", middleware.RateLimit(utils.RateClassSensitive), au.AuditConn)
		//[method:POST] [uri:/api/audit/file]
		frg.POST("/audit/file", middleware.RateLimit(utils.RateClassSensitive), au.AuditFile)
	}

	frg.Use(middleware.RustAuth())
	frg.Use(middleware.RateLimit(utils.RateClassUser))
	{
		u := &api.User{}
		frg.GET("/user/info", u.Info)
		frg.POST("/currentUser", u.Info)
	}
	{
		l := &api.Login{}
		frg.POST("/logout", l.Logout)
	}
	{
		gr := &api.Group{}
		frg.GET("/users", gr.Users)
		frg.GET("/peers", gr.Peers)
		// /api/device-group/accessible?current=1&pageSize=100
		frg.GET("/device-group/accessible", gr.Device)
	}

	{
		ab := &api.Ab{}

		frg.GET("/ab", ab.Ab)

		frg.POST("/ab", ab.UpAb)
	}

	PersonalRoutes(frg)

	g.StaticFS("/upload", http.Dir(global.Config.Gin.ResourcesPath+"/public/upload"))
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
	{
		// Registered before the group-wide RustAuth/user class below, so the
		// authenticated class is attached explicitly here.
		wc.POST("/server-config", middleware.RustAuth(), middleware.RateLimit(utils.RateClassUser), w.ServerConfig)
		wc.POST("/server-config-v2", middleware.RustAuth(), middleware.RateLimit(utils.RateClassUser), w.ServerConfigV2)
	}

}
