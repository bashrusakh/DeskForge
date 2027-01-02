package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/lib/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func TestAccountPasswordWorkflow(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.MutationGuard{},
		&model.Group{}, &model.Organization{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Group{
		IdModel: model.IdModel{Id: 1}, Name: "Default Group", Type: model.GroupTypeDefault,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("name = ?", model.MutationGuardGlobal).
		FirstOrCreate(&model.MutationGuard{Name: model.MutationGuardGlobal}).Error; err != nil {
		t.Fatal(err)
	}
	previousDB, previousServices, previousConfig := service.DB, service.AllService, service.Config
	previousValidator, previousGlobalConfig := global.Validator, global.Config
	previousLocalizer, previousLogger := global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config = previousDB, previousServices, previousConfig
		global.Validator, global.Config = previousValidator, previousGlobalConfig
		global.Localizer, global.Logger = previousLocalizer, previousLogger
	})
	service.DB, service.Config = db, &config.Config{}
	service.AllService = &service.Service{UserService: &service.UserService{}, LdapService: &service.LdapService{}}
	global.Config = config.Config{Lang: "en"}
	global.Logger = logger.Discard()
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	global.ApiInitValidator()

	call := func(handler func(*gin.Context), body string, current *model.User, tokens ...string) int {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		if current != nil {
			c.Set("curUser", current)
		}
		if len(tokens) != 0 {
			c.Set("token", tokens[0])
		}
		handler(c)
		var payload struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload.Code
	}

	ct := &User{}
	if code := call(ct.Create, `{"username":"local-account","group_id":1,"status":1,"password":"initial-password"}`, nil); code != 0 {
		t.Fatalf("create with password returned code %d", code)
	}
	local := service.AllService.UserService.InfoByUsername("local-account")
	if ok, _, err := utils.VerifyPassword(local.Password, "initial-password"); err != nil || !ok {
		t.Fatal("account creation did not store the submitted password")
	}
	if code := call(ct.ChangeCurPwd, `{"new_password":"replacement-password"}`, local); code == 0 {
		t.Fatal("existing credential accepted a missing old password")
	}
	if code := call(ct.ChangeCurPwd, `{"old_password":"incorrect","new_password":"replacement-password"}`, local); code == 0 {
		t.Fatal("existing credential accepted an incorrect old password")
	}
	if code := call(ct.ChangeCurPwd, `{"old_password":"initial-password","new_password":"replacement-password"}`, local); code != 0 {
		t.Fatalf("valid credential change returned code %d", code)
	}
	local = service.AllService.UserService.InfoById(local.Id)
	if ok, _, err := utils.VerifyPassword(local.Password, "replacement-password"); err != nil || !ok {
		t.Fatal("changed password was not persisted")
	}

	if code := call(ct.Create, `{"username":"sso-account","group_id":1,"status":1}`, nil); code != 0 {
		t.Fatalf("SSO account provisioning returned code %d", code)
	}
	sso := service.AllService.UserService.InfoByUsername("sso-account")
	if sso.Id == 0 || sso.Password != "" {
		t.Fatal("SSO provisioning created a local credential")
	}
	if code := call(ct.ChangeCurPwd, `{"new_password":"first-password"}`, sso); code == 0 {
		t.Fatal("first password setup accepted a missing session")
	}
	now := time.Now()
	session := &model.UserToken{UserId: sso.Id, Token: "sso-session", ExpiredAt: now.Add(time.Hour).Unix(), AuthenticatedAt: now.Add(-time.Hour).Unix()}
	if err := db.Create(session).Error; err != nil {
		t.Fatal(err)
	}
	if code := call(ct.ChangeCurPwd, `{"new_password":"first-password"}`, sso, session.Token); code == 0 {
		t.Fatal("first password setup accepted a stale session")
	}
	if got := service.AllService.UserService.InfoById(sso.Id); got.Password != "" {
		t.Fatal("rejected password setup changed the account")
	}
	if err := db.Model(session).Update("authenticated_at", now.Unix()).Error; err != nil {
		t.Fatal(err)
	}
	if code := call(ct.ChangeCurPwd, `{"new_password":"first-password"}`, sso, session.Token); code != 0 {
		t.Fatalf("first local password setup returned code %d", code)
	}
	if got, _ := service.AllService.UserService.InfoByAccessToken(session.Token); got.Id != 0 {
		t.Fatal("first password setup did not revoke the session")
	}
	sso = service.AllService.UserService.InfoById(sso.Id)
	if ok, _, err := utils.VerifyPassword(sso.Password, "first-password"); err != nil || !ok {
		t.Fatal("first password was not persisted")
	}

	if code := call(ct.Create, `{"username":"bad-account","group_id":1,"status":1,"password":"abc"}`, nil); code == 0 {
		t.Fatal("invalid password was accepted")
	}
	if got := service.AllService.UserService.InfoByUsername("bad-account"); got.Id != 0 {
		t.Fatal("invalid password left a user record behind")
	}
	actor := &model.User{Username: "actor", Role: model.RoleAdmin, Status: model.COMMON_STATUS_ENABLE, GroupId: 1}
	if err := db.Create(actor).Error; err != nil {
		t.Fatal(err)
	}
	disabledAdmin := &model.User{Username: "disabled-admin", Role: model.RoleAdmin, Status: model.COMMON_STATUS_DISABLED, GroupId: 1}
	if err := db.Create(disabledAdmin).Error; err != nil {
		t.Fatal(err)
	}
	// The service must reject disabling the only enabled admin even if a
	// disabled admin account exists; the controller also rejects self-actions.
	if err := service.AllService.UserService.UpdateStatus(actor.Id, model.COMMON_STATUS_DISABLED); err == nil {
		t.Fatal("disabled administrator was counted as an available administrator")
	}
	if err := service.AllService.UserService.UpdateStatus(disabledAdmin.Id, model.COMMON_STATUS_ENABLE); err != nil {
		t.Fatalf("re-enabling administrator failed: %v", err)
	}
	if err := service.AllService.UserService.UpdateStatus(disabledAdmin.Id, model.COMMON_STATUS_DISABLED); err != nil {
		t.Fatalf("disabling a second administrator failed: %v", err)
	}
	if err := db.Model(sso).Updates(map[string]interface{}{"nickname": "updated elsewhere", "group_id": 9}).Error; err != nil {
		t.Fatal(err)
	}
	body := func(id uint, status int) string {
		b, _ := json.Marshal(map[string]interface{}{"id": id, "status": status, "nickname": "stale", "group_id": 1})
		return string(b)
	}
	if code := call(ct.UpdateStatus, body(sso.Id, 2), actor); code != 0 {
		t.Fatalf("status-only update returned code %d", code)
	}
	got := service.AllService.UserService.InfoById(sso.Id)
	if got.Status != model.COMMON_STATUS_DISABLED || got.Nickname != "updated elsewhere" || got.GroupId != 9 {
		t.Fatalf("status update changed unrelated fields: %+v", got)
	}
	// Admin edits can explicitly clear metadata without changing omitted values
	// or overwriting authentication state from a stale UI payload.
	metadataUser := &model.User{
		Username: "metadata-account", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE,
		GroupId: 1, Email: "before@example.com", Nickname: "before", Remark: "notes",
		Avatar: "avatar", Password: "stored-hash", MFASecret: "stored-secret",
		MFARecovery: "stored-recovery", MFALastStep: 42, MFAFailures: 2, MFABlockedUntil: 12345,
	}
	if err := db.Create(metadataUser).Error; err != nil {
		t.Fatal(err)
	}
	editMetadata := func(fields map[string]interface{}) *model.User {
		t.Helper()
		fields["id"], fields["username"], fields["group_id"], fields["status"] = metadataUser.Id, metadataUser.Username, 1, model.COMMON_STATUS_ENABLE
		b, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if code := call(ct.Update, string(b), actor); code != 0 {
			t.Fatalf("admin metadata update returned code %d", code)
		}
		var saved model.User
		if err := db.First(&saved, metadataUser.Id).Error; err != nil {
			t.Fatal(err)
		}
		if saved.Password != metadataUser.Password || saved.MFASecret != metadataUser.MFASecret ||
			saved.MFARecovery != metadataUser.MFARecovery || saved.MFALastStep != metadataUser.MFALastStep ||
			saved.MFAFailures != metadataUser.MFAFailures || saved.MFABlockedUntil != metadataUser.MFABlockedUntil ||
			saved.Avatar != metadataUser.Avatar || saved.Role != metadataUser.Role {
			t.Fatal("admin metadata edit changed unrelated or authentication fields")
		}
		return &saved
	}
	saved := editMetadata(map[string]interface{}{"email": "new@example.com", "nickname": "new", "remark": "new notes"})
	if saved.Email != "new@example.com" || saved.Nickname != "new" || saved.Remark != "new notes" {
		t.Fatal("non-empty metadata not saved")
	}
	saved = editMetadata(map[string]interface{}{"email": nil})
	if saved.Email != "new@example.com" || saved.Nickname != "new" || saved.Remark != "new notes" {
		t.Fatal("omitted or null metadata was overwritten")
	}
	saved = editMetadata(map[string]interface{}{"email": "", "nickname": "", "remark": "", "password": "injected", "mfa_secret": "injected"})
	if saved.Email != "" || saved.Nickname != "" || saved.Remark != "" {
		t.Fatal("explicitly cleared metadata was not saved")
	}

	for _, req := range []struct {
		id      uint
		status  int
		current *model.User
	}{
		{actor.Id, 2, actor}, {sso.Id, 99, actor}, {sso.Id, 1, local}, {999999, 2, actor},
	} {
		if code := call(ct.UpdateStatus, body(req.id, req.status), req.current); code == 0 {
			t.Fatal("invalid or unauthorized status update succeeded")
		}
	}

	groupUpdateBody := func(id uint, username string, groupID uint, nickname string) string {
		b, err := json.Marshal(map[string]interface{}{
			"id": id, "username": username, "group_id": groupID,
			"status": model.COMMON_STATUS_ENABLE, "nickname": nickname,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// Flag-off rejects nonexistent groups before writing any account field.
	var beforeGroupUpdate model.User
	if err := db.First(&beforeGroupUpdate, metadataUser.Id).Error; err != nil {
		t.Fatal(err)
	}
	if code := call(ct.Update, groupUpdateBody(metadataUser.Id, metadataUser.Username, 999999, "rejected-missing"), actor); code == 0 {
		t.Fatal("legacy admin update accepted a nonexistent group")
	}
	var afterGroupUpdate model.User
	if err := db.First(&afterGroupUpdate, metadataUser.Id).Error; err != nil {
		t.Fatal(err)
	}
	if afterGroupUpdate.GroupId != beforeGroupUpdate.GroupId ||
		afterGroupUpdate.Nickname != beforeGroupUpdate.Nickname ||
		afterGroupUpdate.Email != beforeGroupUpdate.Email {
		t.Fatalf("rejected legacy admin group update changed account: before=%+v after=%+v", beforeGroupUpdate, afterGroupUpdate)
	}
	if code := call(ct.Update, groupUpdateBody(metadataUser.Id, metadataUser.Username, 1, "valid-legacy-group"), actor); code != 0 {
		t.Fatalf("legacy admin update with existing group returned code %d", code)
	}

	// Flag-on rejects foreign-organization groups and accepts own-organization groups.
	service.Config.App.OrganizationsEnabled = true
	orgA, err := service.CreateOrganization(db, &model.Organization{Name: "Controller Group Org A"})
	if err != nil {
		t.Fatal(err)
	}
	orgB, err := service.CreateOrganization(db, &model.Organization{Name: "Controller Group Org B"})
	if err != nil {
		t.Fatal(err)
	}
	var groupsA, groupsB []model.Group
	if err := db.Where("organization_id = ?", orgA.Id).Order("id asc").Find(&groupsA).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("organization_id = ?", orgB.Id).Order("id asc").Find(&groupsB).Error; err != nil {
		t.Fatal(err)
	}
	if len(groupsA) != 2 || len(groupsB) != 2 {
		t.Fatalf("organization groups A=%+v B=%+v", groupsA, groupsB)
	}
	orgMember := &model.User{
		Username: "ctrl-org-member", Role: model.RoleSelfService, OrganizationId: orgA.Id,
		OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE, GroupId: groupsA[0].Id,
	}
	if err := db.Create(orgMember).Error; err != nil {
		t.Fatal(err)
	}
	if code := call(ct.Update, groupUpdateBody(orgMember.Id, orgMember.Username, groupsB[0].Id, "rejected-foreign"), actor); code == 0 {
		t.Fatal("legacy admin update accepted a foreign-organization group")
	}
	var memberAfter model.User
	if err := db.First(&memberAfter, orgMember.Id).Error; err != nil {
		t.Fatal(err)
	}
	if memberAfter.GroupId != groupsA[0].Id || memberAfter.Nickname != "" {
		t.Fatalf("rejected foreign group update changed member: %+v", memberAfter)
	}
	if code := call(ct.Update, groupUpdateBody(orgMember.Id, orgMember.Username, groupsA[1].Id, "accepted-own-org"), actor); code != 0 {
		t.Fatalf("legacy admin update with own-organization group returned code %d", code)
	}
	memberAfter = model.User{}
	if err := db.First(&memberAfter, orgMember.Id).Error; err != nil {
		t.Fatal(err)
	}
	if memberAfter.GroupId != groupsA[1].Id || memberAfter.Nickname != "accepted-own-org" {
		t.Fatalf("accepted own-organization group update stored: %+v", memberAfter)
	}

}
