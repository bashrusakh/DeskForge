package router

import (
	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/controller/admin"
	"rustdesk-server/api/http/controller/admin/my"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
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

	// NoCache ПЕРЕД auth — иначе BackendUserAuth/role guard могут прервать цепочку
	// через c.Abort() и заголовки не дойдут до клиента.
	adg.Use(middleware.NoCache(), middleware.BackendUserAuth(), middleware.PrincipalScope())
	adg.Use(middleware.RateLimit(utils.RateClassUser))
	adg.Use(middleware.OrgShadow())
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
	if global.Config.App.OrganizationsEnabled {
		OrganizationBind(adg)
		OrgPortalBind(adg)
	}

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
	rg.POST("/logout", middleware.BackendUserAuth(), middleware.OrgShadow(), cont.Logout)
	rg.GET("/login-options", cont.LoginOptions)
	rg.POST("/oidc/auth", cont.OidcAuth)
	rg.GET("/oidc/auth-query", cont.OidcAuthQuery)
}

func FileBind(rg *gin.RouterGroup) {
	// The only consumer is the administrator-only Custom Client Builder page,
	// and the upload writes into the public upload directory.
	aR := rg.Group("/file").Use(adminGuard()...)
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
	// Directory administration is the multi-user feature. The read-only
	// account directory is available to every privileged console role; the
	// group/user picker is admin/operator and every account mutation below
	// stays administrator-only.
	aRR := rg.Group("/user").Use(privilegedGuard()...).Use(featureGuard(model.LicenseFeatureMultiUser))
	{
		cont := &admin.User{}
		aRR.GET("/list", cont.List)
	}
	aRO := rg.Group("/user").Use(operatorGuard()...).Use(featureGuard(model.LicenseFeatureMultiUser))
	{
		cont := &admin.User{}
		aRO.POST("/groupUsers", cont.GroupUsers)
	}
	aRP := rg.Group("/user").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureMultiUser))
	{
		cont := &admin.User{}
		aRP.GET("/detail/:id", cont.Detail)
		aRP.POST("/create", cont.Create)
		aRP.POST("/update", cont.Update)
		aRP.POST("/status", cont.UpdateStatus)
		aRP.POST("/delete", cont.Delete)
		aRP.POST("/changePwd", cont.UpdatePassword)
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
	cont := &admin.DeviceGroup{}
	guards := dualRoleGuard(model.RoleAdmin, model.RoleOperator)
	aR := rg.Group("/device_group").Use(guards...).Use(featureGuard(model.LicenseFeatureDeviceGroups))
	{
		aR.GET("/list", cont.List)
		aR.GET("/detail/:id", cont.Detail)
		aR.POST("/update", cont.Update)
		aR.POST("/delete", cont.Delete)
	}
	// Flag-on creation checks the expired-license gate before the commercial
	// feature guard so an enforced expired license is reported as
	// license_expired; flag-off keeps the exact original middleware chain.
	create := rg.Group("/device_group").Use(guards...)
	create.Use(orgExpiredLicenseGate())
	create.Use(featureGuard(model.LicenseFeatureDeviceGroups))
	create.POST("/create", cont.Create)
}

// orgExpiredLicenseGate applies the organization mutation expired-license gate
// only while organizations are enabled.
func orgExpiredLicenseGate() gin.HandlerFunc {
	gate := middleware.RequireOrgMutationEntitlement()
	return func(c *gin.Context) {
		if !service.OrganizationsFeatureEnabled() {
			c.Next()
			return
		}
		gate(c)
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
	aR := rg.Group("/tag").Use(operatorGuard()...)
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

		arp := aR.Use(operatorGuard()...)
		arp.GET("/list", cont.List)
		arp.POST("/create", cont.Create)
		arp.POST("/update", cont.Update)
		arp.POST("/delete", cont.Delete)
		arp.POST("/batchCreate", cont.BatchCreate)
		arp.POST("/batchCreateFromPeers", cont.BatchCreateFromPeers)

	}
}
func PeerBind(rg *gin.RouterGroup) {
	cont := &admin.Peer{}
	rg.POST("/peer/simpleData", cont.SimpleData)
	// Registration import and the legacy create alias are global-staff only
	// (operatorGuard is unchanged under the organization flag); the remaining
	// peer administration routes admit an organization administrator for its
	// own organization while preserving the original operator guard flag-off.
	staff := rg.Group("/peer").Use(operatorGuard()...)
	{
		staff.POST("/create", cont.Create)
		staff.POST("/import", cont.Import)
	}
	scoped := rg.Group("/peer").Use(dualRoleGuard(model.RoleAdmin, model.RoleOperator)...)
	{
		scoped.GET("/list", cont.List)
		scoped.GET("/detail/:id", cont.Detail)
		scoped.POST("/update", cont.Update)
		scoped.POST("/assign", cont.Assign)
		scoped.POST("/status", cont.Status)
		scoped.POST("/delete", cont.Delete)
		scoped.POST("/batchDelete", cont.BatchDelete)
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
	read := rg.Group("/login_log").Use(dualRoleGuard(model.RoleAdmin, model.RoleOperator, model.RoleAuditor)...)
	read.GET("/list", cont.List)
	write := rg.Group("/login_log").Use(adminGuard()...)
	write.POST("/delete", cont.Delete)
	write.POST("/batchDelete", cont.BatchDelete)
}
func AuditBind(rg *gin.RouterGroup) {
	cont := &admin.Audit{}
	connRead := rg.Group("/audit_conn").Use(dualRoleGuard(model.RoleAdmin, model.RoleAuditor)...).Use(featureGuard(model.LicenseFeatureAudit))
	connRead.GET("/list", cont.ConnList)
	connWrite := rg.Group("/audit_conn").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureAudit))
	connWrite.POST("/delete", cont.ConnDelete)
	connWrite.POST("/batchDelete", cont.BatchConnDelete)
	fileRead := rg.Group("/audit_file").Use(dualRoleGuard(model.RoleAdmin, model.RoleAuditor)...).Use(featureGuard(model.LicenseFeatureAudit))
	fileRead.GET("/list", cont.FileList)
	fileWrite := rg.Group("/audit_file").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureAudit))
	fileWrite.POST("/delete", cont.FileDelete)
	fileWrite.POST("/batchDelete", cont.BatchFileDelete)
}

// ServerAuditBind exposes the server-observed audit history to administrators
// and to the read-only auditor role. Deleting rows is administrator-only:
// there is no personal route; explicit deletion and the bounded retention pass
// are the retention mechanisms.
func ServerAuditBind(rg *gin.RouterGroup) {
	cont := &admin.ServerAudit{}
	read := rg.Group("/server_audit").Use(dualRoleGuard(model.RoleAdmin, model.RoleAuditor)...)
	read.GET("/list", cont.List)
	write := rg.Group("/server_audit").Use(adminGuard()...)
	write.POST("/delete", cont.Delete)
	write.POST("/batchDelete", cont.BatchDelete)
}
func AddressBookCollectionBind(rg *gin.RouterGroup) {
	aR := rg.Group("/address_book_collection").Use(operatorGuard()...).Use(featureGuard(model.LicenseFeatureAddressBook))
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
	aR := rg.Group("/address_book_collection_rule").Use(operatorGuard()...).Use(featureGuard(model.LicenseFeatureAddressBook))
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
// available to administrators and operators, separately from user sessions.
func DeviceTokenBind(rg *gin.RouterGroup) {
	aR := rg.Group("/device_token").Use(dualRoleGuard(model.RoleAdmin, model.RoleOperator)...)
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
	// только админ-панели — потому дополнительно защищён adminGuard().
	aR.Use(middleware.BackendUserAuth())
	aR.Use(middleware.OrgShadow())
	aR.Use(middleware.RateLimit(utils.RateClassUser))
	aR.GET("/server", rs.ServerConfig)
	aR.GET("/app", rs.AppConfig)

	aR.Use(adminGuard()...)
	aR.GET("/all", rs.AllConfig)
	aR.GET("/product_settings", middleware.NoCache(), rs.ProductSettings)
	aR.GET("/connection_diagnostics", middleware.NoCache(), rs.ConnectionDiagnostics)
	// The upgrade doctor is a read-only report of the running deployment.
	aR.GET("/doctor", middleware.NoCache(), rs.Doctor)
	// The update check is an explicit administrator action that reads the
	// published release manifest: it is the only outbound request of the
	// upgrade discovery surface, so it runs in the sensitive request class.
	aR.POST("/update_check", middleware.NoCache(), middleware.RateLimit(utils.RateClassSensitive), rs.UpdateCheck)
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
	dashboard := rg.Group("/dashboard").Use(privilegedGuard()...)
	dashboard.GET("/stats", cont.Stats)
	dashboard.GET("/health", cont.Health)
}

// MetricsBind exposes the observability snapshot at /api/admin/metrics. It is
// available to the three privileged roles, matching the dashboard group.
func MetricsBind(rg *gin.RouterGroup) {
	cont := &admin.Metrics{}
	metrics := rg.Group("/metrics").Use(privilegedGuard()...)
	metrics.GET("", cont.Metrics)
}

func ShareRecordBind(rg *gin.RouterGroup) {
	cont := &admin.ShareRecord{}
	read := rg.Group("/share_record").Use(auditorGuard()...)
	read.GET("/list", cont.List)
	write := rg.Group("/share_record").Use(adminGuard()...)
	write.POST("/delete", cont.Delete)
	write.POST("/batchDelete", cont.BatchDelete)
}

func CustomBuildBind(rg *gin.RouterGroup) {
	cont := &admin.CustomBuild{}
	releaseCont := &admin.SoftwareRelease{}
	aR := rg.Group("/custom_build").Use(adminGuard()...).Use(featureGuard(model.LicenseFeatureCustomClientBuilder))
	aR.GET("/list", cont.List)
	aR.GET("/manifest/:id", cont.Manifest)
	aR.GET("/download/:id", cont.DownloadByID)
	// /detail/:id intentionally not exposed: never had a UI consumer.
	aR.POST("/create", cont.Create)
	aR.POST("/delete", cont.Delete)
	aR.GET("/versions", cont.Versions)
	// Release approval is the only way a version becomes advertised. Approval
	// reads the full published output, so it runs at the sensitive rate class.
	aR.GET("/releases", releaseCont.List)
	aR.POST("/release/approve", middleware.RateLimit(utils.RateClassSensitive), releaseCont.Approve)
	aR.POST("/release/revoke", releaseCont.Revoke)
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

// OrganizationBind exposes global organization administration. Every route
// requires the persisted global administrator role; organization roles never
// pass RequireRoles.
func OrganizationBind(rg *gin.RouterGroup) {
	cont := &admin.Organization{}
	aR := rg.Group("/organization").Use(adminGuard()...)
	aR.GET("/list", cont.List)
	aR.POST("/create", cont.Create)
	aR.GET("/detail/:id", cont.Detail)
	aR.POST("/update", cont.Update)
	aR.POST("/disable", cont.Disable)
	aR.POST("/delete", cont.Delete)
}

// OrgPortalBind exposes the organization portal. OrgGuard resolves the
// persisted organization context (or a global administrator's validated
// org_id query selection), then every route applies RequireOrgPermission with
// the permission mapped to its operation before any expiry or feature
// gate. The five user mutation routes reject an enforced expired license
// before requiring the multi_user feature; the read directory and user detail
// stay available without either. The read-only group directory carries the
// same device_groups feature gate as the global /admin/group/* routes and
// exposes no mutation paths. Peer routes are ungated and scoped like the
// existing peer services; device-group routes use the device_groups feature,
// and device-group creation checks the enforced-expiry gate before the feature
// guard. The four organization audit reads are GET-only and scope-filtered;
// connection and file audit carry the audit feature gate while login history
// and server audit stay ungated like their legacy reads.
func OrgPortalBind(rg *gin.RouterGroup) {
	cont := &admin.OrgPortal{}
	org := rg.Group("/org")
	org.Use(middleware.OrgGuard(), middleware.RateLimit(utils.RateClassAdmin))
	org.GET("/current", middleware.RequireOrgPermission(model.OrgPermissionRead), cont.Current)
	org.GET("/license", middleware.RequireOrgPermission(model.OrgPermissionLicenseRead), cont.License)
	org.GET("/users", middleware.RequireOrgPermission(model.OrgPermissionUsersRead), cont.Users)
	org.GET("/users/detail/:id", middleware.RequireOrgPermission(model.OrgPermissionUsersRead), cont.UserDetail)
	org.GET("/dashboard", middleware.RequireOrgPermission(model.OrgPermissionRead), cont.Dashboard)
	org.GET("/peer/list", middleware.RequireOrgPermission(model.OrgPermissionDevicesRead), cont.PeerList)
	org.GET("/peer/detail/:id", middleware.RequireOrgPermission(model.OrgPermissionDevicesRead), cont.PeerDetail)
	org.POST("/peer/status", middleware.RequireOrgPermission(model.OrgPermissionDevicesUpdate), cont.PeerStatus)
	org.POST("/peer/assign", middleware.RequireOrgPermission(model.OrgPermissionDevicesAssign), cont.PeerAssign)
	org.POST("/peer/delete", middleware.RequireOrgPermission(model.OrgPermissionDevicesDelete), cont.PeerDelete)
	org.GET("/login_log/list", middleware.RequireOrgPermission(model.OrgPermissionAuditRead), cont.LoginLogList)
	org.GET("/server_audit/list", middleware.RequireOrgPermission(model.OrgPermissionAuditRead), cont.ServerAuditList)
	org.GET("/audit_conn/list", middleware.RequireOrgPermission(model.OrgPermissionAuditRead), featureGuard(model.LicenseFeatureAudit), cont.AuditConnList)
	org.GET("/audit_file/list", middleware.RequireOrgPermission(model.OrgPermissionAuditRead), featureGuard(model.LicenseFeatureAudit), cont.AuditFileList)
	org.GET("/group/list", middleware.RequireOrgPermission(model.OrgPermissionGroupsRead), featureGuard(model.LicenseFeatureDeviceGroups), cont.GroupList)
	org.GET("/device_group/list", middleware.RequireOrgPermission(model.OrgPermissionGroupsRead), featureGuard(model.LicenseFeatureDeviceGroups), cont.DeviceGroupList)
	org.GET("/device_group/detail/:id", middleware.RequireOrgPermission(model.OrgPermissionGroupsRead), featureGuard(model.LicenseFeatureDeviceGroups), cont.DeviceGroupDetail)
	org.POST("/device_group/update", middleware.RequireOrgPermission(model.OrgPermissionGroupsManage), featureGuard(model.LicenseFeatureDeviceGroups), cont.DeviceGroupUpdate)
	org.POST("/device_group/delete", middleware.RequireOrgPermission(model.OrgPermissionGroupsManage), featureGuard(model.LicenseFeatureDeviceGroups), cont.DeviceGroupDelete)
	org.POST("/device_group/create", middleware.RequireOrgPermission(model.OrgPermissionGroupsManage), orgExpiredLicenseGate(), featureGuard(model.LicenseFeatureDeviceGroups), cont.DeviceGroupCreate)
	org.POST("/users/create", middleware.RequireOrgPermission(model.OrgPermissionUsersCreate), middleware.RequireOrgMutationEntitlement(), featureGuard(model.LicenseFeatureMultiUser), cont.CreateUser)
	org.POST("/users/update", middleware.RequireOrgPermission(model.OrgPermissionUsersUpdate), middleware.RequireOrgMutationEntitlement(), featureGuard(model.LicenseFeatureMultiUser), cont.UpdateUser)
	org.POST("/users/status", middleware.RequireOrgPermission(model.OrgPermissionUsersUpdate), middleware.RequireOrgMutationEntitlement(), featureGuard(model.LicenseFeatureMultiUser), cont.StatusUser)
	org.POST("/users/delete", middleware.RequireOrgPermission(model.OrgPermissionUsersDelete), middleware.RequireOrgMutationEntitlement(), featureGuard(model.LicenseFeatureMultiUser), cont.DeleteUser)
	org.POST("/users/changePwd", middleware.RequireOrgPermission(model.OrgPermissionUsersPasswordReset), middleware.RequireOrgMutationEntitlement(), featureGuard(model.LicenseFeatureMultiUser), cont.ChangePwdUser)
}

// adminGuard enforces administrator privilege and then the privileged-admin
// request class. Use as .Use(adminGuard()...).
func adminGuard() []gin.HandlerFunc {
	return roleGuard(model.RoleAdmin)
}

// operatorGuard allows administrators and operators.
func operatorGuard() []gin.HandlerFunc {
	return roleGuard(model.RoleAdmin, model.RoleOperator)
}

// auditorGuard allows administrators and the read-only auditor role.
func auditorGuard() []gin.HandlerFunc {
	return roleGuard(model.RoleAdmin, model.RoleAuditor)
}

// privilegedGuard allows the three privileged console roles: admin, operator
// and auditor.
func privilegedGuard() []gin.HandlerFunc {
	return roleGuard(model.RoleAdmin, model.RoleOperator, model.RoleAuditor)
}

// roleGuard enforces the role set and then the privileged-admin request class.
func roleGuard(roles ...model.Role) []gin.HandlerFunc {
	return guardWith(middleware.RequireRoles(roles...))
}

// dualRoleGuard composes the dual-role guard with the same admin rate class so
// P5/P6 routes keep flag-off role-guard behavior and rate limiter composition.
func dualRoleGuard(roles ...model.Role) []gin.HandlerFunc {
	return guardWith(middleware.RequireRolesOrOrgAdmin(roles...))
}

func guardWith(guard gin.HandlerFunc) []gin.HandlerFunc {
	return []gin.HandlerFunc{
		guard,
		middleware.RateLimit(utils.RateClassAdmin),
	}
}
