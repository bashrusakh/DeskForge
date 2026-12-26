package service

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func newLoginAuditServiceEnv(t *testing.T) *orgUsersServiceEnv {
	t.Helper()
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	env := newOrgUsersFileEnv(t)
	env.cfg.App.OrganizationsEnabled = true
	env.cfg.App.TokenExpire = time.Hour
	global.Config.App.OrganizationsEnabled = true
	previousJwt := Jwt
	Jwt = jwt.NewJwt("login-audit-service-test", time.Hour)
	t.Cleanup(func() { Jwt = previousJwt })
	if err := env.db.AutoMigrate(&model.LoginLog{}, &model.AuditConn{}, &model.AuditFile{}); err != nil {
		t.Fatalf("migrate login/audit tables: %v", err)
	}
	AllService.LoginLogService = &LoginLogService{}
	AllService.AuditService = &AuditService{}
	return env
}

func setTestOrgDisabled(t *testing.T, env *orgUsersServiceEnv, orgID uint) {
	t.Helper()
	if err := env.db.Model(&model.Organization{}).Where("id = ?", orgID).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}
}

func TestLoginLogOrganizationAttribution(t *testing.T) {
	env := newLoginAuditServiceEnv(t)
	orgA := env.createOrg("Alpha", 0)
	orgB := env.createOrg("Beta", 0)
	orgDisabled := env.createOrg("Gamma", 0)
	setTestOrgDisabled(t, env, orgDisabled.Id)

	memberA := env.createUser("member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	memberB := env.createUser("member-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	admin := env.createUser("admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	staffInOrg := env.createUser("staff-in-org", model.RoleAdmin, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	invalidRole := env.createUser("invalid-role", model.RoleSelfService, orgA.Id, "", model.COMMON_STATUS_ENABLE)
	disabledMember := env.createUser("disabled-member", model.RoleSelfService, orgDisabled.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	us := AllService.UserService
	login := func(u *model.User, injected uint) (*model.UserToken, error) {
		token, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{
			Client: model.LoginLogClientApp, Type: model.LoginLogTypeAccount,
			Ip: "192.0.2.10", OrganizationId: injected,
		})
		if err == nil && challenge != "" {
			t.Fatalf("unexpected MFA challenge during login attribution test")
		}
		return token, err
	}
	for _, tc := range []struct {
		name     string
		user     *model.User
		injected uint
		wantOrg  uint
	}{
		{"org member", memberA, orgB.Id, orgA.Id},
		{"other org member", memberB, orgA.Id, orgB.Id},
		{"global admin", admin, orgA.Id, 0},
		{"global staff with injected org", staffInOrg, orgA.Id, 0},
		{"invalid org role", invalidRole, orgB.Id, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, err := login(tc.user, tc.injected)
			if err != nil || token == nil {
				t.Fatalf("login = %v, %v", token, err)
			}
			var log model.LoginLog
			if err := env.db.Where("user_id = ?", tc.user.Id).Order("id desc").First(&log).Error; err != nil {
				t.Fatalf("load login log: %v", err)
			}
			if log.OrganizationId != tc.wantOrg {
				t.Fatalf("login log organization = %d, want %d", log.OrganizationId, tc.wantOrg)
			}
		})
	}

	if token, err := login(disabledMember, orgA.Id); !errors.Is(err, ErrOrganizationDisabled) || token != nil {
		t.Fatalf("disabled organization login = %v, %v; want ErrOrganizationDisabled", token, err)
	}
	var disabledLogs int64
	if err := env.db.Model(&model.LoginLog{}).Where("user_id = ?", disabledMember.Id).Count(&disabledLogs).Error; err != nil || disabledLogs != 0 {
		t.Fatalf("disabled login logs = %d err=%v, want none", disabledLogs, err)
	}

	// MFA completion writes the same attribution through issueSession.
	mfaUser := env.createUser("mfa-member", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "DeskForge", AccountName: mfaUser.Username})
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := utils.EncryptSecret(key.Secret())
	if err != nil {
		t.Fatal(err)
	}
	if err := env.db.Model(&model.User{}).Where("id = ?", mfaUser.Id).Update("mfa_secret", encrypted).Error; err != nil {
		t.Fatal(err)
	}
	token, challenge, err := us.BeginLogin(us.InfoById(mfaUser.Id), &model.LoginLog{
		Client: model.LoginLogClientWeb, Type: model.LoginLogTypeAccount, OrganizationId: orgB.Id,
	})
	if err != nil || token != nil || challenge == "" {
		t.Fatalf("MFA first factor = %v, %q, %v", token, challenge, err)
	}
	code, err := totp.GenerateCode(key.Secret(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, token, err = us.FinishLogin(challenge, code); err != nil || token == nil {
		t.Fatalf("MFA finish login = %v, %v", token, err)
	}
	var log model.LoginLog
	if err := env.db.Where("user_id = ?", mfaUser.Id).Order("id desc").First(&log).Error; err != nil {
		t.Fatalf("load MFA login log: %v", err)
	}
	if log.OrganizationId != orgA.Id {
		t.Fatalf("MFA login log organization = %d, want %d", log.OrganizationId, orgA.Id)
	}
}

func TestLoginLogScopedHelpers(t *testing.T) {
	env := newLoginAuditServiceEnv(t)
	orgA := env.createOrg("Alpha", 0)
	orgB := env.createOrg("Beta", 0)
	orgDisabled := env.createOrg("Gamma", 0)
	setTestOrgDisabled(t, env, orgDisabled.Id)
	mk := func(orgID uint, userID uint) *model.LoginLog {
		row := &model.LoginLog{
			OrganizationId: orgID, UserId: userID, Client: model.LoginLogClientApp,
			Ip: "192.0.2.1", Type: model.LoginLogTypeAccount,
		}
		if err := env.db.Create(row).Error; err != nil {
			t.Fatalf("create login log: %v", err)
		}
		return row
	}
	a1, a2, a3 := mk(orgA.Id, 11), mk(orgA.Id, 12), mk(orgA.Id, 13)
	b := mk(orgB.Id, 21)
	zero := mk(0, 31)
	disabled := mk(orgDisabled.Id, 41)
	svc := &LoginLogService{}
	scopeA := Scope{OrgId: orgA.Id}

	list, err := svc.ListCheckedInScope(scopeA, 1, 10, nil)
	if err != nil || list.Total != 3 || len(list.LoginLogs) != 3 {
		t.Fatalf("scope A login list = %+v err=%v", list, err)
	}
	for _, row := range list.LoginLogs {
		if row.OrganizationId != orgA.Id {
			t.Fatalf("scope A leaked login log %+v", row)
		}
	}
	globalList, err := svc.ListCheckedInScope(GlobalScope(), 1, 20, nil)
	if err != nil || globalList.Total != 6 {
		t.Fatalf("global login list = %+v err=%v, want 6", globalList, err)
	}
	if _, err := svc.ListCheckedInScope(Scope{OrgId: orgDisabled.Id}, 1, 10, nil); !errors.Is(err, ErrOrgContextDenied) {
		t.Fatalf("disabled org login list error = %v, want ErrOrgContextDenied", err)
	}
	if legacy := svc.InfoById(b.Id); legacy.Id != b.Id {
		t.Fatalf("legacy InfoById = %+v, want foreign row", legacy)
	}

	if row, err := svc.InfoByIdInScope(scopeA, a1.Id); err != nil || row.Id != a1.Id {
		t.Fatalf("own login info = %+v err=%v", row, err)
	}
	for _, id := range []uint{b.Id, zero.Id, 999999} {
		if _, err := svc.InfoByIdInScope(scopeA, id); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("foreign/missing login info(%d) error = %v, want ErrRecordNotFound", id, err)
		}
	}
	if err := svc.DeleteInScope(scopeA, b.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign login delete error = %v, want ErrRecordNotFound", err)
	}
	if legacy := svc.InfoById(b.Id); legacy.Id != b.Id {
		t.Fatal("foreign login delete removed the foreign row")
	}
	if err := svc.DeleteInScope(scopeA, a3.Id); err != nil {
		t.Fatalf("own login delete: %v", err)
	}
	if legacy := svc.InfoById(a3.Id); legacy.Id != 0 {
		t.Fatal("own login delete left the row")
	}
	if err := svc.BatchDeleteInScope(scopeA, []uint{a1.Id, b.Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("mixed login batch delete error = %v, want ErrRecordNotFound", err)
	}
	if legacy := svc.InfoById(a1.Id); legacy.Id != a1.Id {
		t.Fatal("mixed login batch deleted an own row")
	}
	if err := svc.BatchDeleteInScope(scopeA, []uint{a1.Id, a2.Id, a1.Id}); err != nil {
		t.Fatalf("own login batch delete: %v", err)
	}
	var remaining int64
	if err := env.db.Model(&model.LoginLog{}).Where("id IN ?", []uint{a1.Id, a2.Id}).Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatalf("own login batch remaining = %d err=%v", remaining, err)
	}
	if err := svc.BatchDeleteInScope(GlobalScope(), []uint{b.Id, zero.Id}); err != nil {
		t.Fatalf("global login batch delete: %v", err)
	}
	if legacy := svc.InfoById(disabled.Id); legacy.Id != disabled.Id {
		t.Fatalf("global batch deleted unrelated disabled-org row")
	}
}

func TestFlagOffLoginAndAuditAttributionPreserved(t *testing.T) {
	env := newLoginAuditServiceEnv(t)
	env.cfg.App.OrganizationsEnabled = false
	global.Config.App.OrganizationsEnabled = false
	org := env.createOrg("Alpha", 0)
	user := env.createUser("flagoff-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	guid := fmt.Sprintf("%032x", 0xabc)
	if err := env.db.Create(&model.Peer{
		Id: "flagoff-peer", Guid: &guid, MatchState: model.PeerMatchStateMatched,
		UserId: user.Id, AssignmentState: model.PeerAssignmentStateVerified,
	}).Error; err != nil {
		t.Fatal(err)
	}

	us := AllService.UserService
	for _, injected := range []uint{0, 4242} {
		token, challenge, err := us.BeginLogin(us.InfoById(user.Id), &model.LoginLog{
			Client: model.LoginLogClientApp, Type: model.LoginLogTypeAccount,
			Ip: "192.0.2.1", OrganizationId: injected,
		})
		if err != nil || token == nil || challenge != "" {
			t.Fatalf("flag-off login injected=%d token=%v challenge=%q err=%v", injected, token, challenge, err)
		}
		var log model.LoginLog
		if err := env.db.Where("user_id = ?", user.Id).Order("id desc").First(&log).Error; err != nil {
			t.Fatal(err)
		}
		if log.OrganizationId != injected {
			t.Fatalf("flag-off login organization = %d, want preserved %d", log.OrganizationId, injected)
		}
	}

	audits := &AuditService{}
	conn := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 1, PeerId: "flagoff-peer",
		Uuid: projectionBase64Uuid(0x11), RegistrationGuid: &guid, Nonce: "flagoff-conn",
	}
	if err := audits.RecordAuditConn(conn); err != nil {
		t.Fatalf("flag-off audit conn: %v", err)
	}
	var storedConn model.AuditConn
	if err := env.db.First(&storedConn, conn.Id).Error; err != nil {
		t.Fatal(err)
	}
	if storedConn.OrganizationId != 0 {
		t.Fatalf("flag-off audit conn organization = %d, want 0", storedConn.OrganizationId)
	}
	file := &model.AuditFile{
		PeerId: "flagoff-peer", Uuid: "uuid-file", ConnId: 1, Nonce: "flagoff-file",
		Path: "/x", Info: "{}", RegistrationGuid: &guid, OrganizationId: 4242,
	}
	if err := audits.RecordAuditFile(file); err != nil {
		t.Fatalf("flag-off audit file: %v", err)
	}
	var storedFile model.AuditFile
	if err := env.db.First(&storedFile, file.Id).Error; err != nil {
		t.Fatal(err)
	}
	if storedFile.OrganizationId != 4242 {
		t.Fatalf("flag-off audit file organization = %d, want preserved 4242", storedFile.OrganizationId)
	}
}

func TestAuditOrganizationAttribution(t *testing.T) {
	env := newLoginAuditServiceEnv(t)
	orgA := env.createOrg("Alpha", 0)
	orgB := env.createOrg("Beta", 0)
	orgDisabled := env.createOrg("Gamma", 0)
	setTestOrgDisabled(t, env, orgDisabled.Id)
	memberA := env.createUser("member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	memberB := env.createUser("member-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	staffInOrg := env.createUser("staff-in-org", model.RoleAdmin, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	disabledMember := env.createUser("disabled-member", model.RoleSelfService, orgDisabled.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	dgA := &model.DeviceGroup{OrganizationId: orgA.Id, Name: "A devices"}
	dgB := &model.DeviceGroup{OrganizationId: orgB.Id, Name: "B devices"}
	for _, dg := range []*model.DeviceGroup{dgA, dgB} {
		if err := env.db.Create(dg).Error; err != nil {
			t.Fatal(err)
		}
	}
	peerSeq := 0
	addPeer := func(id string, ownerID, groupID uint, assignment, matchState int) string {
		peerSeq++
		guid := fmt.Sprintf("%032x", 0xA100+peerSeq)
		mustCreatePeer(t, env.db, &model.Peer{
			Id: id, Guid: &guid, MatchState: matchState,
			UserId: ownerID, GroupId: groupID, AssignmentState: assignment,
		})
		return guid
	}
	verified := model.PeerAssignmentStateVerified
	guidA := addPeer("reporter-a", memberA.Id, 0, verified, model.PeerMatchStateMatched)
	_ = addPeer("reporter-b", memberB.Id, 0, verified, model.PeerMatchStateMatched)
	guidGlobal := addPeer("reporter-global", staffInOrg.Id, dgA.Id, verified, model.PeerMatchStateMatched)
	guidGroupB := addPeer("reporter-group-b", 0, dgB.Id, model.PeerAssignmentStateNone, model.PeerMatchStateMatched)
	guidDisabled := addPeer("reporter-disabled", disabledMember.Id, 0, verified, model.PeerMatchStateMatched)
	guidGone := addPeer("reporter-gone", memberA.Id, 0, verified, model.PeerMatchStateRegistrationGone)
	addPeer("source-a", memberA.Id, 0, verified, model.PeerMatchStateMatched)
	addPeer("source-b", memberB.Id, 0, verified, model.PeerMatchStateMatched)
	addPeer("source-group-a", 0, dgA.Id, model.PeerAssignmentStateNone, model.PeerMatchStateMatched)
	addPeer("source-group-b", 0, dgB.Id, model.PeerAssignmentStateNone, model.PeerMatchStateMatched)
	addPeer("source-unowned", 0, 0, model.PeerAssignmentStateNone, model.PeerMatchStateMatched)
	addPeer("source-disabled", disabledMember.Id, 0, verified, model.PeerMatchStateMatched)
	addPeer("source-dup", memberA.Id, 0, verified, model.PeerMatchStateMatched)
	addPeer("source-dup", memberB.Id, 0, verified, model.PeerMatchStateMatched)

	audits := &AuditService{}
	events := []struct {
		name    string
		guid    string
		from    string
		wantOrg uint
	}{
		{"same org empty source", guidA, "", orgA.Id},
		{"same org group source", guidA, "source-group-a", orgA.Id},
		{"cross org source", guidA, "source-b", 0},
		{"unknown source", guidA, "missing-source", 0},
		{"unowned source", guidA, "source-unowned", 0},
		{"disabled source org", guidA, "source-disabled", 0},
		{"ambiguous source", guidA, "source-dup", 0},
		{"global staff reporter", guidGlobal, "source-a", 0},
		{"global staff empty source", guidGlobal, "", 0},
		{"group reporter same org source", guidGroupB, "source-group-b", orgB.Id},
		{"group reporter foreign source", guidGroupB, "source-group-a", 0},
		{"disabled reporter org", guidDisabled, "", 0},
		{"missing reporter", "ffffffffffffffffffffffffffffffff", "source-a", 0},
		{"gone reporter", guidGone, "source-a", 0},
	}
	connIDs := make(map[string]uint)
	connUUID := projectionBase64Uuid(0x71)
	for i, tc := range events {
		injected := orgB.Id
		if tc.wantOrg == orgB.Id {
			injected = orgA.Id
		}
		event := &model.AuditConn{
			Action: model.AuditActionNew, ConnId: int64(100 + i), PeerId: "target",
			Uuid: connUUID, FromPeer: tc.from, Nonce: fmt.Sprintf("conn-%d", i+1),
			RegistrationGuid: &tc.guid, Source: model.AuditSourceClient, OrganizationId: injected,
		}
		if err := audits.RecordAuditConn(event); err != nil {
			t.Fatalf("%s: record audit conn: %v", tc.name, err)
		}
		var stored model.AuditConn
		if err := env.db.First(&stored, event.Id).Error; err != nil {
			t.Fatalf("%s: load audit conn: %v", tc.name, err)
		}
		if stored.OrganizationId != tc.wantOrg {
			t.Fatalf("%s: organization = %d, want %d", tc.name, stored.OrganizationId, tc.wantOrg)
		}
		connIDs[tc.name] = stored.Id
	}
	sameOrgID := connIDs["same org empty source"]

	// A duplicate new event is an idempotent no-op and does not alter the row.
	duplicate := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 100, PeerId: "another", Uuid: connUUID,
		FromPeer: "source-b", Nonce: "conn-1", RegistrationGuid: &guidA,
		Source: model.AuditSourceClient, OrganizationId: orgB.Id,
	}
	if err := audits.RecordAuditConn(duplicate); err != nil {
		t.Fatalf("duplicate new audit conn: %v", err)
	}
	var count int64
	if err := env.db.Model(&model.AuditConn{}).
		Where("registration_guid = ? AND conn_id = ? AND nonce = ?", guidA, 100, "conn-1").
		Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("duplicate new rows = %d err=%v, want 1", count, err)
	}
	var storedSame model.AuditConn
	if err := env.db.First(&storedSame, sameOrgID).Error; err != nil || storedSame.OrganizationId != orgA.Id || storedSame.FromPeer != "" {
		t.Fatalf("duplicate changed row: %+v err=%v", storedSame, err)
	}

	// An update without a source preserves the stored organization, and a
	// same-organization source keeps it as well.
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 100, Uuid: connUUID, FromName: "renamed",
		RegistrationGuid: &guidA, OrganizationId: orgB.Id,
	}); err != nil {
		t.Fatalf("update audit conn without source: %v", err)
	}
	if err := env.db.First(&storedSame, sameOrgID).Error; err != nil {
		t.Fatal(err)
	}
	if storedSame.OrganizationId != orgA.Id || storedSame.FromPeer != "" || storedSame.FromName != "renamed" {
		t.Fatalf("source-less updated row = %+v, want org A preserved and name updated", storedSame)
	}
	sameSourceUpdate := &model.AuditConn{
		Action: "", ConnId: 100, Uuid: connUUID, FromPeer: "source-a", FromName: "same-source",
		RegistrationGuid: &guidA, OrganizationId: orgB.Id,
	}
	if err := audits.RecordAuditConn(sameSourceUpdate); err != nil {
		t.Fatalf("update audit conn same-org source: %v", err)
	}
	if err := env.db.First(&storedSame, sameOrgID).Error; err != nil {
		t.Fatal(err)
	}
	if storedSame.OrganizationId != orgA.Id || storedSame.FromPeer != "source-a" || storedSame.FromName != "same-source" {
		t.Fatalf("same-org source updated row = %+v, want org A preserved and fields updated", storedSame)
	}
	if err := audits.RecordAuditConn(sameSourceUpdate); err != nil {
		t.Fatalf("repeat same-org update: %v", err)
	}
	if err := env.db.First(&storedSame, sameOrgID).Error; err != nil || storedSame.OrganizationId != orgA.Id {
		t.Fatalf("repeated same-org update row = %+v err=%v", storedSame, err)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: model.AuditActionClose, ConnId: 100, Uuid: connUUID,
		RegistrationGuid: &guidA, OrganizationId: orgB.Id,
	}); err != nil {
		t.Fatalf("close audit conn: %v", err)
	}
	if err := env.db.First(&storedSame, sameOrgID).Error; err != nil || storedSame.OrganizationId != orgA.Id || storedSame.CloseTime == 0 {
		t.Fatalf("closed row = %+v err=%v, want org A preserved", storedSame, err)
	}

	// Updating an organization-A row with a foreign, unknown, ambiguous or
	// disabled-org source degrades the stored organization to 0 in the same
	// guarded update. A stored 0 is never promoted back.
	foreignSources := []struct {
		name   string
		source string
	}{
		{"cross org", "source-b"},
		{"unknown", "missing-source"},
		{"ambiguous", "source-dup"},
		{"disabled", "source-disabled"},
	}
	var degradedID uint
	for i, tc := range foreignSources {
		connId := int64(110 + i)
		event := &model.AuditConn{
			Action: model.AuditActionNew, ConnId: connId, PeerId: "target", Uuid: connUUID,
			Nonce: fmt.Sprintf("degrade-%d", i), RegistrationGuid: &guidA,
			Source: model.AuditSourceClient, OrganizationId: orgB.Id,
		}
		if err := audits.RecordAuditConn(event); err != nil {
			t.Fatalf("%s: create empty-source row: %v", tc.name, err)
		}
		if err := env.db.First(event, event.Id).Error; err != nil || event.OrganizationId != orgA.Id {
			t.Fatalf("%s: new row = %+v err=%v, want org A", tc.name, event, err)
		}
		if err := audits.RecordAuditConn(&model.AuditConn{
			Action: "", ConnId: connId, Uuid: connUUID, FromPeer: tc.source, FromName: "degraded",
			RegistrationGuid: &guidA, OrganizationId: orgB.Id,
		}); err != nil {
			t.Fatalf("%s: degrade update: %v", tc.name, err)
		}
		var stored model.AuditConn
		if err := env.db.First(&stored, event.Id).Error; err != nil ||
			stored.OrganizationId != 0 || stored.FromPeer != tc.source || stored.FromName != "degraded" {
			t.Fatalf("%s: degraded row = %+v err=%v, want org 0 and fields updated", tc.name, stored, err)
		}
		if i == 0 {
			degradedID = event.Id
		}
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 110, Uuid: connUUID, FromPeer: "source-a", FromName: "no-promote",
		RegistrationGuid: &guidA, OrganizationId: orgA.Id,
	}); err != nil {
		t.Fatalf("update degraded row with same-org source: %v", err)
	}
	var degraded model.AuditConn
	if err := env.db.First(&degraded, degradedID).Error; err != nil ||
		degraded.OrganizationId != 0 || degraded.FromPeer != "source-a" || degraded.FromName != "no-promote" {
		t.Fatalf("degraded row after same-org source = %+v err=%v, want org 0 unchanged", degraded, err)
	}
	crossID := connIDs["cross org source"]
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 102, Uuid: connUUID, FromName: "cross-updated",
		RegistrationGuid: &guidA, OrganizationId: orgB.Id,
	}); err != nil {
		t.Fatalf("update cross-org row: %v", err)
	}
	var cross model.AuditConn
	if err := env.db.First(&cross, crossID).Error; err != nil || cross.OrganizationId != 0 || cross.FromName != "cross-updated" {
		t.Fatalf("cross-org row after update = %+v err=%v, want org 0 preserved", cross, err)
	}

	fileEvents := []struct {
		name    string
		guid    string
		from    string
		wantOrg uint
	}{
		{"same org file", guidA, "source-group-a", orgA.Id},
		{"same org empty source file", guidA, "", orgA.Id},
		{"cross org file", guidA, "source-b", 0},
		{"unknown source file", guidA, "missing-source", 0},
		{"disabled source file", guidA, "source-disabled", 0},
		{"group reporter file", guidGroupB, "source-group-b", orgB.Id},
	}
	var firstFile *model.AuditFile
	for i, tc := range fileEvents {
		injected := orgB.Id
		if tc.wantOrg == orgB.Id {
			injected = orgA.Id
		}
		event := &model.AuditFile{
			PeerId: "target", FromPeer: tc.from, Path: "/tmp/file", Info: "{}",
			Uuid: "uuid-file", ConnId: int64(200 + i), Nonce: fmt.Sprintf("file-%d", i+1),
			RegistrationGuid: &tc.guid, Source: model.AuditSourceClient, OrganizationId: injected,
		}
		if err := audits.RecordAuditFile(event); err != nil {
			t.Fatalf("%s: record audit file: %v", tc.name, err)
		}
		var stored model.AuditFile
		if err := env.db.First(&stored, event.Id).Error; err != nil {
			t.Fatalf("%s: load audit file: %v", tc.name, err)
		}
		if stored.OrganizationId != tc.wantOrg {
			t.Fatalf("%s: organization = %d, want %d", tc.name, stored.OrganizationId, tc.wantOrg)
		}
		if firstFile == nil {
			firstFile = &stored
		}
	}
	if err := audits.RecordAuditFile(&model.AuditFile{
		PeerId: "target", FromPeer: "source-b", Path: "/tmp/file", Info: "{}",
		Uuid: "uuid-file", ConnId: 200, Nonce: "file-1",
		RegistrationGuid: &guidA, Source: model.AuditSourceClient, OrganizationId: orgB.Id,
	}); err != nil {
		t.Fatalf("duplicate file event: %v", err)
	}
	var fileDuplicate model.AuditFile
	if err := env.db.First(&fileDuplicate, firstFile.Id).Error; err != nil ||
		fileDuplicate.OrganizationId != orgA.Id || fileDuplicate.FromPeer != "source-group-a" {
		t.Fatalf("duplicate file changed row: %+v err=%v", fileDuplicate, err)
	}
}

func TestAuditScopedHelpers(t *testing.T) {
	env := newLoginAuditServiceEnv(t)
	orgA := env.createOrg("Alpha", 0)
	orgB := env.createOrg("Beta", 0)
	mkConn := func(orgID uint) *model.AuditConn {
		row := &model.AuditConn{
			OrganizationId: orgID, Action: model.AuditActionNew, ConnId: 1,
			PeerId: "peer", FromPeer: "from", Uuid: "uuid", Source: model.AuditSourceClient,
		}
		if err := env.db.Create(row).Error; err != nil {
			t.Fatalf("create audit conn: %v", err)
		}
		return row
	}
	mkFile := func(orgID uint) *model.AuditFile {
		row := &model.AuditFile{
			OrganizationId: orgID, PeerId: "peer", FromPeer: "from", Path: "/tmp/f",
			Info: "{}", Uuid: "uuid", Source: model.AuditSourceClient,
		}
		if err := env.db.Create(row).Error; err != nil {
			t.Fatalf("create audit file: %v", err)
		}
		return row
	}
	connA1, connA2, connB, conn0 := mkConn(orgA.Id), mkConn(orgA.Id), mkConn(orgB.Id), mkConn(0)
	fileA1, fileA2, fileB, file0 := mkFile(orgA.Id), mkFile(orgA.Id), mkFile(orgB.Id), mkFile(0)
	scopeA := Scope{OrgId: orgA.Id}
	audits := &AuditService{}

	connList, err := audits.AuditConnListCheckedInScope(scopeA, 1, 10, nil)
	if err != nil || connList.Total != 2 || len(connList.AuditConns) != 2 {
		t.Fatalf("scope A conn list = %+v err=%v", connList, err)
	}
	for _, row := range connList.AuditConns {
		if row.OrganizationId != orgA.Id {
			t.Fatalf("scope A conn list leaked %+v", row)
		}
	}
	if global, err := audits.AuditConnListCheckedInScope(GlobalScope(), 1, 20, nil); err != nil || global.Total != 4 {
		t.Fatalf("global conn list = %+v err=%v, want 4", global, err)
	}
	if row, err := audits.ConnInfoByIdInScope(scopeA, connA1.Id); err != nil || row.Id != connA1.Id {
		t.Fatalf("own conn info = %+v err=%v", row, err)
	}
	for _, id := range []uint{connB.Id, conn0.Id, 999999} {
		if _, err := audits.ConnInfoByIdInScope(scopeA, id); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("foreign/missing conn info(%d) error = %v", id, err)
		}
	}
	if err := audits.DeleteAuditConnInScope(scopeA, connB.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign conn delete error = %v", err)
	}
	if legacy := audits.ConnInfoById(connB.Id); legacy.Id != connB.Id {
		t.Fatal("foreign conn delete removed the row")
	}
	if err := audits.DeleteAuditConnInScope(scopeA, connA2.Id); err != nil {
		t.Fatalf("own conn delete: %v", err)
	}
	if err := audits.BatchDeleteAuditConnInScope(scopeA, []uint{connA1.Id, connB.Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("mixed conn batch delete error = %v", err)
	}
	if legacy := audits.ConnInfoById(connA1.Id); legacy.Id != connA1.Id {
		t.Fatal("mixed conn batch deleted an own row")
	}
	if err := audits.BatchDeleteAuditConnInScope(scopeA, []uint{connA1.Id}); err != nil {
		t.Fatalf("own conn batch delete: %v", err)
	}
	if err := audits.BatchDeleteAuditConnInScope(GlobalScope(), []uint{connB.Id, conn0.Id}); err != nil {
		t.Fatalf("global conn batch delete: %v", err)
	}

	fileList, err := audits.AuditFileListCheckedInScope(scopeA, 1, 10, nil)
	if err != nil || fileList.Total != 2 || len(fileList.AuditFiles) != 2 {
		t.Fatalf("scope A file list = %+v err=%v", fileList, err)
	}
	for _, row := range fileList.AuditFiles {
		if row.OrganizationId != orgA.Id {
			t.Fatalf("scope A file list leaked %+v", row)
		}
	}
	if global, err := audits.AuditFileListCheckedInScope(GlobalScope(), 1, 20, nil); err != nil || global.Total != 4 {
		t.Fatalf("global file list = %+v err=%v, want 4", global, err)
	}
	if row, err := audits.FileInfoByIdInScope(scopeA, fileA1.Id); err != nil || row.Id != fileA1.Id {
		t.Fatalf("own file info = %+v err=%v", row, err)
	}
	for _, id := range []uint{fileB.Id, file0.Id, 999999} {
		if _, err := audits.FileInfoByIdInScope(scopeA, id); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("foreign/missing file info(%d) error = %v", id, err)
		}
	}
	if err := audits.DeleteAuditFileInScope(scopeA, fileB.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign file delete error = %v", err)
	}
	if legacy := audits.FileInfoById(fileB.Id); legacy.Id != fileB.Id {
		t.Fatal("foreign file delete removed the row")
	}
	if err := audits.DeleteAuditFileInScope(scopeA, fileA2.Id); err != nil {
		t.Fatalf("own file delete: %v", err)
	}
	if err := audits.BatchDeleteAuditFileInScope(scopeA, []uint{fileA1.Id, fileB.Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("mixed file batch delete error = %v", err)
	}
	if legacy := audits.FileInfoById(fileA1.Id); legacy.Id != fileA1.Id {
		t.Fatal("mixed file batch deleted an own row")
	}
	if err := audits.BatchDeleteAuditFileInScope(scopeA, []uint{fileA1.Id}); err != nil {
		t.Fatalf("own file batch delete: %v", err)
	}
	if err := audits.BatchDeleteAuditFileInScope(GlobalScope(), []uint{fileB.Id, file0.Id}); err != nil {
		t.Fatalf("global file batch delete: %v", err)
	}
}

func TestServerAuditScopedHelpers(t *testing.T) {
	env := newLoginAuditServiceEnv(t)
	orgA := env.createOrg("Alpha", 0)
	orgB := env.createOrg("Beta", 0)
	orgDisabled := env.createOrg("Gamma", 0)
	setTestOrgDisabled(t, env, orgDisabled.Id)
	mk := func(orgID uint, action string) *model.ServerAudit {
		row := &model.ServerAudit{
			OrganizationId: orgID, Action: action, ObjectId: "obj",
			Result: model.ServerAuditResultSuccess, Context: "k=v",
		}
		if err := env.db.Create(row).Error; err != nil {
			t.Fatalf("create server audit: %v", err)
		}
		return row
	}
	a1 := mk(orgA.Id, model.ServerAuditActionPeerStatus)
	a2 := mk(orgA.Id, model.ServerAuditActionPeerStatus)
	b := mk(orgB.Id, model.ServerAuditActionPeerStatus)
	zero := mk(0, model.ServerAuditActionAccessPolicyUpdate)
	svc := &ServerAuditService{}
	scopeA := Scope{OrgId: orgA.Id}

	list, err := svc.ListCheckedInScope(scopeA, 1, 10, ServerAuditFilter{})
	if err != nil || list.Total != 2 || len(list.ServerAudits) != 2 {
		t.Fatalf("scope A server audit list = %+v err=%v", list, err)
	}
	for _, row := range list.ServerAudits {
		if row.OrganizationId != orgA.Id {
			t.Fatalf("scope A server audit leaked %+v", row)
		}
	}
	if filtered, err := svc.ListCheckedInScope(scopeA, 1, 10, ServerAuditFilter{Action: model.ServerAuditActionPeerStatus}); err != nil || filtered.Total != 2 {
		t.Fatalf("filtered server audit list = %+v err=%v", filtered, err)
	}
	if global, err := svc.ListCheckedInScope(GlobalScope(), 1, 20, ServerAuditFilter{}); err != nil || global.Total != 4 {
		t.Fatalf("global server audit list = %+v err=%v, want 4", global, err)
	}
	if legacy, err := svc.ListChecked(1, 20, ServerAuditFilter{}); err != nil || legacy.Total != 4 {
		t.Fatalf("legacy server audit list = %+v err=%v, want 4", legacy, err)
	}
	if _, err := svc.ListCheckedInScope(Scope{OrgId: orgDisabled.Id}, 1, 10, ServerAuditFilter{}); !errors.Is(err, ErrOrgContextDenied) {
		t.Fatalf("disabled org server audit list error = %v, want ErrOrgContextDenied", err)
	}
	if err := svc.DeleteInScope(scopeA, b.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign server audit delete error = %v", err)
	}
	if err := svc.DeleteInScope(scopeA, zero.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("org-zero server audit delete error = %v", err)
	}
	if err := svc.DeleteInScope(scopeA, a2.Id); err != nil {
		t.Fatalf("own server audit delete: %v", err)
	}
	if err := svc.BatchDeleteInScope(scopeA, []uint{a1.Id, b.Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("mixed server audit batch delete error = %v", err)
	}
	var count int64
	if err := env.db.Model(&model.ServerAudit{}).Where("id IN ?", []uint{a1.Id, b.Id}).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("mixed server audit batch remaining = %d err=%v, want 2", count, err)
	}
	if err := svc.BatchDeleteInScope(scopeA, []uint{a1.Id}); err != nil {
		t.Fatalf("own server audit batch delete: %v", err)
	}
	if err := svc.BatchDeleteInScope(GlobalScope(), []uint{b.Id, zero.Id}); err != nil {
		t.Fatalf("global server audit batch delete: %v", err)
	}
	if legacy, err := svc.ListChecked(1, 10, ServerAuditFilter{}); err != nil || legacy.Total != 0 {
		t.Fatalf("server audit rows remaining after deletes = %+v err=%v", legacy, err)
	}
}
