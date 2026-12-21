package router

import (
	"github.com/gin-gonic/gin"
	"rustdesk-server/api/http/controller/admin"
	"rustdesk-server/api/http/controller/admin/my"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func Init(g *gin.Engine) {
	adg := g.Group("/api/admin")
	// Unauthenticated console entry (login, register, captcha) runs at the
	// public class; authenticated console traffic adds the user class below.
	adg.Use(middleware.RateLimit(utils.RateClassPublic))
	LoginBind(adg)
	adg.POST("/user/register", (&admin.User{}).Register)

	ConfigBind(adg)

	// NoCache ПЕРЕД auth — иначе BackendUserAuth/AdminPrivilege могут прервать цепочку
	// через c.Abort() и заголовки не дойдут до клиента.
	adg.Use(middleware.NoCache(), middleware.BackendUserAuth())
	adg.Use(middleware.RateLimit(utils.RateClassUser))
	FileBind(adg)
	DashboardBind(adg)
	MetricsBind(adg)
	UserBind(adg)
	GroupBind(adg)
	TagBind(adg)
	AddressBookBind(adg)
	PeerBind(adg)
	OauthBind(adg)
	LoginLogBind(adg)
	AuditBind(adg)
	ServerAuditBind(adg)
	AddressBookCollectionBind(adg)
	AddressBookCollectionRuleBind(adg)
	UserTokenBind(adg)
	DeviceTokenBind(adg)
	BackupBind(adg)

	ShareRecordBind(adg)
	MyBind(adg)

	RustdeskCmdBind(adg)
	LicenseBind(adg)
	DeviceGroupBind(adg)
	AccessBind(adg)
	CustomBuildBind(adg)
	CustomPresetBind(adg)
	GithubBuildConfigBind(adg)

	// Public (no-auth) эндпоинты custom_build — вынесены из adg, чтобы не наследовать
	// BackendUserAuth. Доступ по download_key (capability URL).
	cbCont := &admin.CustomBuild{}
	g.GET("/api/admin/custom_build/public/detailByKey/:key",
		middleware.RateLimit(utils.RateClassPublic), cbCont.DetailByKey)
	// Packaging/streaming the ZIP is expensive: stricter sensitive class too.
	g.GET("/api/admin/custom_build/public/download/:key",
		middleware.RateLimit(utils.RateClassPublic),
		middleware.RateLimit(utils.RateClassSensitive), cbCont.DownloadByKey)
}

func RustdeskCmdBind(adg *gin.RouterGroup) {
	cont := &admin.Rustdesk{}
	rg := adg.Group("/rustdesk").Use(adminGuard()...)
	// Журналируем мутирующие server-команды (кто/что/когда/результат).
	audit := middleware.ServerCmdAudit()
	rg.POST("/sendCmd", middleware.RateLimit(utils.RateClassSensitive), audit, cont.SendCmd)
	rg.GET("/cmdList", cont.CmdList)
	rg.POST("/cmdDelete", audit, cont.CmdDelete)
	rg.POST("/cmdCreate", audit, cont.CmdCreate)
	rg.POST("/cmdUpdate", audit, cont.CmdUpdate)
	rg.GET("/cmdAuditList", cont.CmdAuditList)
}

// LicenseBind exposes the commercial activation surface. Every route is
// admin-only; the license is never a tariff feature itself, so no feature
// guard runs here.
func LicenseBind(adg *gin.RouterGroup) {
	cont := &admin.License{}
	rg := adg.Group("/license").Use(adminGuard()...)
	rg.GET("/status", cont.Status)
	rg.POST("/import", middleware.RateLimit(utils.RateClassSensitive), cont.Import)
	rg.POST("/profile", middleware.RateLimit(utils.RateClassSensitive), cont.Profile)
	rg.POST("/revoke", middleware.RateLimit(utils.RateClassSensitive), cont.Revoke)
	rg.POST("/reset-clock", middleware.RateLimit(utils.RateClassSensitive), cont.ResetClock)
}

func LoginBind(rg *gin.RouterGroup) {
	cont := &admin.Login{}
	rg.POST("/login", cont.Login)
	rg.POST("/login/2fa", cont.VerifyMFA)
	rg.GET("/captcha", cont.Captcha)
	// Logout needs BackendUserAuth here because LoginBind is registered before
	// the authenticated admin group middleware. This keeps login public while
	// ensuring the supplied api-token is placed in the request context for
	// revocation.
	rg.POST("/logout", middleware.BackendUserAuth(), cont.Logout)
	rg.GET("/login-options", cont.LoginOptions)
	rg.POST("/oidc/auth", cont.OidcAuth)
	rg.GET("/oidc/auth-query", cont.OidcAuthQuery)
}

func FileBind(rg *gin.RouterGroup) {
	aR := rg.Group("/file")
	{
		cont := &admin.File{}
		aR.POST("/upload", middleware.RateLimit(utils.RateClassSensitive), cont.Upload)
	}
}

func UserBind(rg *gin.RouterGroup) {
	aR := rg.Group("/user")
	{
		cont := &admin.User{}
		aR.GET("/current", cont.Current)
		mfa := &admin.MFA{}
		aR.GET("/2fa", mfa.Status)
		aR.POST("/2fa/setup", mfa.Setup)
		aR.POST("/2fa/enable", mfa.Enable)
		aR.POST("/2fa/disable", mfa.Disable)
		aR.POST("/2fa/recovery", mfa.RegenerateRecovery)
		aR.POST("/changeCurPwd", cont.ChangeCurPwd)
		aR.POST("/updateCurrent", cont.UpdateCurrent)
		aR.POST("/myOauth", cont.MyOauth)
	}
	// Directory administration is the multi-user feature.
	aRP := rg.Group("/user").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureMultiUser))
	{
		cont := &admin.User{}
		aRP.GET("/list", cont.List)
		aRP.GET("/detail/:id", cont.Detail)
		aRP.POST("/create", cont.Create)
		aRP.POST("/update", cont.Update)
		aRP.POST("/status", cont.UpdateStatus)
		aRP.POST("/delete", cont.Delete)
		aRP.POST("/changePwd", cont.UpdatePassword)
		aRP.POST("/groupUsers", cont.GroupUsers)
	}
}

func GroupBind(rg *gin.RouterGroup) {
	aR := rg.Group("/group").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureDeviceGroups))
	{
		cont := &admin.Group{}
		aR.GET("/list", cont.List)
		aR.GET("/detail/:id", cont.Detail)
		aR.POST("/create", cont.Create)
		aR.POST("/update", cont.Update)
		aR.POST("/delete", cont.Delete)
	}
}

func DeviceGroupBind(rg *gin.RouterGroup) {
	aR := rg.Group("/device_group").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureDeviceGroups))
	{
		cont := &admin.DeviceGroup{}
		aR.GET("/list", cont.List)
		aR.GET("/detail/:id", cont.Detail)
		aR.POST("/create", cont.Create)
		aR.POST("/update", cont.Update)
		aR.POST("/delete", cont.Delete)
	}
}

// AccessBind exposes the access-control administration. Every route is
// administrator-only, including the read-only policy and report views.
func AccessBind(rg *gin.RouterGroup) {
	aR := rg.Group("/access").Use(adminGuard()...)
	{
		cont := &admin.Access{}
		aR.GET("/policy", cont.Policy)
		aR.POST("/policy", cont.UpdatePolicy)
		aR.POST("/policy/reset", cont.ResetPolicy)
		aR.GET("/user_group_rule/list", cont.UserGroupRuleList)
		aR.POST("/user_group_rule/create", cont.UserGroupRuleCreate)
		aR.POST("/user_group_rule/delete", cont.UserGroupRuleDelete)
		aR.GET("/device_group_grant/list", cont.DeviceGroupGrantList)
		aR.POST("/device_group_grant/create", cont.DeviceGroupGrantCreate)
		aR.POST("/device_group_grant/delete", cont.DeviceGroupGrantDelete)
		aR.GET("/report", cont.Report)
	}
}

func TagBind(rg *gin.RouterGroup) {
	aR := rg.Group("/tag").Use(adminGuard()...)
	{
		cont := &admin.Tag{}
		aR.GET("/list", cont.List)
		aR.GET("/detail/:id", cont.Detail)
		aR.POST("/create", cont.Create)
		aR.POST("/update", cont.Update)
		aR.POST("/delete", cont.Delete)
	}
}

func AddressBookBind(rg *gin.RouterGroup) {
	aR := rg.Group("/address_book")
	{
		cont := &admin.AddressBook{}
		// Sharing a peer through the web client is part of that commercial
		// feature; the ordinary address-book routes below are separate.
		aR.POST("/shareByWebClient", featureGuard(model.LicenseFeatureWebClient), cont.ShareByWebClient)

		arp := aR.Use(adminGuard()...)
		arp.GET("/list", cont.List)
		arp.POST("/create", cont.Create)
		arp.POST("/update", cont.Update)
		arp.POST("/delete", cont.Delete)
		arp.POST("/batchCreate", cont.BatchCreate)
		arp.POST("/batchCreateFromPeers", cont.BatchCreateFromPeers)

	}
}
func PeerBind(rg *gin.RouterGroup) {
	aR := rg.Group("/peer")
	aR.POST("/simpleData", (&admin.Peer{}).SimpleData)
	aR.Use(adminGuard()...)
	{
		cont := &admin.Peer{}
		aR.GET("/list", cont.List)
		aR.GET("/detail/:id", cont.Detail)
		aR.POST("/create", cont.Create)
		aR.POST("/update", cont.Update)
		aR.POST("/assign", cont.Assign)
		aR.POST("/import", cont.Import)
		aR.POST("/status", cont.Status)
		aR.POST("/delete", cont.Delete)
		aR.POST("/batchDelete", cont.BatchDelete)
	}
}

func OauthBind(rg *gin.RouterGroup) {
	aR := rg.Group("/oauth")
	{
		cont := &admin.Oauth{}
		aR.POST("/confirm", cont.Confirm)
		aR.POST("/bind", cont.ToBind)
		aR.POST("/bindConfirm", cont.BindConfirm)
		aR.POST("/unbind", cont.Unbind)
		aR.GET("/info", cont.Info)
	}
	arp := aR.Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureSSO))
	{
		cont := &admin.Oauth{}
		arp.GET("/list", cont.List)
		arp.GET("/detail/:id", cont.Detail)
		arp.POST("/create", cont.Create)
		arp.POST("/update", cont.Update)
		arp.POST("/delete", cont.Delete)

	}

}
func LoginLogBind(rg *gin.RouterGroup) {
	cont := &admin.LoginLog{}
	aR := rg.Group("/login_log").Use(adminGuard()...)
	aR.GET("/list", cont.List)
	aR.POST("/delete", cont.Delete)
	aR.POST("/batchDelete", cont.BatchDelete)
}
func AuditBind(rg *gin.RouterGroup) {
	cont := &admin.Audit{}
	aR := rg.Group("/audit_conn").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureAudit))
	aR.GET("/list", cont.ConnList)
	aR.POST("/delete", cont.ConnDelete)
	aR.POST("/batchDelete", cont.BatchConnDelete)
	afR := rg.Group("/audit_file").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureAudit))
	afR.GET("/list", cont.FileList)
	afR.POST("/delete", cont.FileDelete)
	afR.POST("/batchDelete", cont.BatchFileDelete)
}

// ServerAuditBind exposes the server-observed audit history to administrators
// only. There is no personal route: deleting rows is the retention mechanism.
func ServerAuditBind(rg *gin.RouterGroup) {
	cont := &admin.ServerAudit{}
	aR := rg.Group("/server_audit").Use(adminGuard()...)
	aR.GET("/list", cont.List)
	aR.POST("/delete", cont.Delete)
	aR.POST("/batchDelete", cont.BatchDelete)
}
func AddressBookCollectionBind(rg *gin.RouterGroup) {
	aR := rg.Group("/address_book_collection").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureAddressBook))
	{
		cont := &admin.AddressBookCollection{}
		aR.GET("/list", cont.List)
		aR.GET("/detail/:id", cont.Detail)
		aR.POST("/create", cont.Create)
		aR.POST("/update", cont.Update)
		aR.POST("/delete", cont.Delete)
	}

}
func AddressBookCollectionRuleBind(rg *gin.RouterGroup) {
	aR := rg.Group("/address_book_collection_rule").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureAddressBook))
	{
		cont := &admin.AddressBookCollectionRule{}
		aR.GET("/list", cont.List)
		aR.GET("/detail/:id", cont.Detail)
		aR.POST("/create", cont.Create)
		aR.POST("/update", cont.Update)
		aR.POST("/delete", cont.Delete)
	}
}
func UserTokenBind(rg *gin.RouterGroup) {
	aR := rg.Group("/user_token").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureAPITokens))
	cont := &admin.UserToken{}
	aR.GET("/list", cont.List)
	aR.POST("/delete", cont.Delete)
	aR.POST("/batchDelete", cont.BatchDelete)
}

// DeviceTokenBind exposes device API token administration. The tokens are the
// separate credential of the device management endpoints, so managing them is
// administrator-only and separate from user sessions.
func DeviceTokenBind(rg *gin.RouterGroup) {
	aR := rg.Group("/device_token").Use(adminGuard()...)
	cont := &admin.DeviceToken{}
	aR.GET("/list", cont.List)
	aR.POST("/create", cont.Create)
	aR.POST("/revoke", cont.Revoke)
}
func ConfigBind(rg *gin.RouterGroup) {
	aR := rg.Group("/config")
	rs := &admin.Config{}

	aR.GET("/admin", rs.AdminConfig)

	// /server и /app нужны всем авторизованным юзерам: web-client при
	// логине сохраняет id_server/key/api-server в localStorage и читает
	// флаг web_client для отображения раздела в UI. /all отдаёт
	// супермножество (включая register, ws_host, show_swagger) и нужен
	// только админ-панели — потому защищён AdminPrivilege дополнительно.
	aR.Use(middleware.BackendUserAuth())
	aR.Use(middleware.RateLimit(utils.RateClassUser))
	aR.GET("/server", rs.ServerConfig)
	aR.GET("/app", rs.AppConfig)

	aR.Use(adminGuard()...)
	aR.GET("/all", rs.AllConfig)
	aR.GET("/product_settings", middleware.NoCache(), rs.ProductSettings)
	aR.GET("/connection_diagnostics", middleware.NoCache(), rs.ConnectionDiagnostics)
	aR.POST("/product_settings/save", middleware.NoCache(), rs.SaveProductSetting)
	aR.POST("/product_settings/reset", middleware.NoCache(), rs.ResetProductSetting)
	aR.POST("/product_settings/apply", middleware.NoCache(), rs.ApplyProductSettings)
	// Server-side interface enumeration for the Custom Builder address prefill
	// (issue #82). Admin-only: reports the server's own interface addresses.
	aR.GET("/server_addresses", rs.ServerAddresses)
}

func MyBind(rg *gin.RouterGroup) {
	{
		// Personal Address Book share rules need to list groups+users
		// for the picker without exposing the full admin directory.
		cont := &admin.User{}
		rg.POST("/my/groupUsers", cont.GroupUsersForShare)
	}

	{
		cont := &my.ShareRecord{}
		rg.GET("/my/share_record/list", cont.List)
		rg.POST("/my/share_record/delete", cont.Delete)
		rg.POST("/my/share_record/batchDelete", cont.BatchDelete)
	}

	{
		cont := &my.AddressBook{}
		rg.GET("/my/address_book/list", cont.List)
		rg.POST("/my/address_book/create", cont.Create)
		rg.POST("/my/address_book/update", cont.Update)
		rg.POST("/my/address_book/delete", cont.Delete)
		rg.POST("/my/address_book/batchCreateFromPeers", cont.BatchCreateFromPeers)
		rg.POST("/my/address_book/batchUpdateTags", cont.BatchUpdateTags)
	}

	{
		cont := &my.Tag{}
		rg.GET("/my/tag/list", cont.List)
		rg.POST("/my/tag/create", cont.Create)
		rg.POST("/my/tag/update", cont.Update)
		rg.POST("/my/tag/delete", cont.Delete)
	}

	{
		cont := &my.AddressBookCollection{}
		myCollection := rg.Group("/my/address_book_collection").Use(featureGuard(model.LicenseFeatureAddressBook))
		myCollection.GET("/list", cont.List)
		myCollection.POST("/create", cont.Create)
		myCollection.POST("/update", cont.Update)
		myCollection.POST("/delete", cont.Delete)
	}

	{
		cont := &my.AddressBookCollectionRule{}
		myRule := rg.Group("/my/address_book_collection_rule").Use(featureGuard(model.LicenseFeatureAddressBook))
		myRule.GET("/list", cont.List)
		myRule.POST("/create", cont.Create)
		myRule.POST("/update", cont.Update)
		myRule.POST("/delete", cont.Delete)
	}

	{
		cont := &my.Peer{}
		rg.GET("/my/peer/list", cont.List)
		rg.POST("/my/peer/delete", cont.Delete)
		rg.POST("/my/peer/batchDelete", cont.BatchDelete)

	}

	{
		cont := &my.LoginLog{}
		rg.GET("/my/login_log/list", cont.List)
		rg.POST("/my/login_log/delete", cont.Delete)
		rg.POST("/my/login_log/batchDelete", cont.BatchDelete)
	}
}

func DashboardBind(rg *gin.RouterGroup) {
	cont := &admin.Dashboard{}
	dashboard := rg.Group("/dashboard").Use(adminGuard()...)
	dashboard.GET("/stats", cont.Stats)
	dashboard.GET("/health", cont.Health)
}

// MetricsBind exposes the observability snapshot at /api/admin/metrics. It is
// admin-only (AdminPrivilege), matching the dashboard group.
func MetricsBind(rg *gin.RouterGroup) {
	cont := &admin.Metrics{}
	metrics := rg.Group("/metrics").Use(adminGuard()...)
	metrics.GET("", cont.Metrics)
}

func ShareRecordBind(rg *gin.RouterGroup) {
	aR := rg.Group("/share_record").Use(adminGuard()...)
	{
		cont := &admin.ShareRecord{}
		aR.GET("/list", cont.List)
		aR.POST("/delete", cont.Delete)
		aR.POST("/batchDelete", cont.BatchDelete)
	}

}

func CustomBuildBind(rg *gin.RouterGroup) {
	cont := &admin.CustomBuild{}
	aR := rg.Group("/custom_build").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureCustomClientBuilder))
	aR.GET("/list", cont.List)
	aR.GET("/manifest/:id", cont.Manifest)
	aR.GET("/download/:id", cont.DownloadByID)
	// /detail/:id intentionally not exposed: never had a UI consumer.
	aR.POST("/create", cont.Create)
	aR.POST("/delete", cont.Delete)
	aR.GET("/versions", cont.Versions)
}

func CustomPresetBind(rg *gin.RouterGroup) {
	cont := &admin.CustomPreset{}
	aR := rg.Group("/custom_preset").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureCustomClientBuilder))
	aR.GET("/list", cont.List)
	aR.GET("/detail/:id", cont.Detail)
	aR.POST("/create", cont.Create)
	aR.POST("/update", cont.Update)
	aR.POST("/delete", cont.Delete)
}

func GithubBuildConfigBind(rg *gin.RouterGroup) {
	cont := &admin.GithubBuildConfig{}
	aR := rg.Group("/github_build_config").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureCustomClientBuilder))
	// Outbound GitHub provider calls are expensive and credential-bearing.
	aR.Use(middleware.RateLimit(utils.RateClassSensitive))
	aR.GET("/get", cont.Get)
	aR.POST("/save", cont.Save)
	aR.GET("/workflow_tags", cont.WorkflowTags)
	aR.POST("/approve_workflow_ref", cont.ApproveWorkflowRef)
	aR.POST("/generate_key", cont.GenerateKey)
	aR.POST("/test", cont.Test)
	aR.POST("/sync_secret", cont.SyncSecret)
	aR.POST("/dispatch_test", cont.DispatchTest)
}

// BackupBind exposes the administrator backup export. Both routes are
// admin-only and run in the sensitive request class: one archive reads every
// data volume and the database.
func BackupBind(rg *gin.RouterGroup) {
	cont := &admin.Backup{}
	aR := rg.Group("/backup").Use(adminGuard()...).Use(middleware.RateLimit(utils.RateClassSensitive))
	aR.GET("", cont.Download)
	aR.POST("", cont.DownloadEncrypted)
}

// adminGuard enforces administrator privilege and then the privileged-admin
// request class. Use as .Use(adminGuard()...).
func adminGuard() []gin.HandlerFunc {
	return []gin.HandlerFunc{
		middleware.AdminPrivilege(),
		middleware.RateLimit(utils.RateClassAdmin),
	}
}
