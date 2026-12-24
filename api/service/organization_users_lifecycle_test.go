package service

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func orgUsersCountRows(t *testing.T, db *gorm.DB, modelValue any, query string, args ...any) int64 {
	t.Helper()
	var count int64
	tx := db.Model(modelValue)
	if query != "" {
		tx = tx.Where(query, args...)
	}
	if err := tx.Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func TestOrgUserDeleteModesTokensAndAuditRollback(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	org := env.createOrg("Delete Org", 10)
	actor := env.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	other := env.createUser("other-user", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	target := env.createUser("target-user", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	env.addToken(other, "other-token")
	env.addToken(target, "target-token-1")
	env.addToken(target, "target-token-2")
	if err := env.db.Create(&model.MFAChallenge{UserId: target.Id, Digest: "digest", Fingerprint: "fp", ExpiresAt: 4102444800}).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&model.UserThird{UserId: target.Id, Op: "github", OauthUser: model.OauthUser{OpenId: "open-target"}}).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&model.AddressBook{Id: "peer-ab", UserId: target.Id, Password: "x", Hash: "y"}).Error; err != nil {
		t.Fatal(err)
	}
	collection := &model.AddressBookCollection{UserId: target.Id, Name: "Personal"}
	if err := env.db.Create(collection).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&model.AddressBookCollectionRule{UserId: target.Id, CollectionId: collection.Id, Rule: 1, Type: 1, ToId: 9}).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&model.DeviceGroupGrant{DeviceGroupId: 1, GranteeType: model.GranteeTypeUser, GranteeId: target.Id}).Error; err != nil {
		t.Fatal(err)
	}
	verified := &model.Peer{Id: "verified", Uuid: "uuid-verified", UserId: target.Id, AssignmentState: model.PeerAssignmentStateVerified}
	unverified := &model.Peer{Id: "unverified", Uuid: "uuid-unverified", UserId: target.Id, AssignmentState: model.PeerAssignmentStateUnverified}
	none := &model.Peer{Id: "none", Uuid: "uuid-none", UserId: target.Id, AssignmentState: model.PeerAssignmentStateNone}
	otherPeer := &model.Peer{Id: "other", Uuid: "uuid-other", UserId: other.Id, AssignmentState: model.PeerAssignmentStateVerified}
	for _, peer := range []*model.Peer{verified, unverified, none, otherPeer} {
		if err := env.db.Create(peer).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: target.Id}); err != nil {
		t.Fatalf("default delete: %v", err)
	}
	var stored model.User
	if err := env.db.First(&stored, target.Id).Error; err != nil || stored.Status != model.COMMON_STATUS_DISABLED {
		t.Fatalf("default delete target = %+v err=%v", stored, err)
	}
	if orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", target.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", other.Id) != 1 {
		t.Fatal("default delete token revocation matrix failed")
	}
	for _, owned := range []struct {
		name  string
		value any
		query string
		args  []any
	}{
		{"mfa", &model.MFAChallenge{}, "user_id = ?", []any{target.Id}},
		{"third", &model.UserThird{}, "user_id = ?", []any{target.Id}},
		{"address book", &model.AddressBook{}, "user_id = ?", []any{target.Id}},
		{"collection", &model.AddressBookCollection{}, "user_id = ?", []any{target.Id}},
		{"rule", &model.AddressBookCollectionRule{}, "user_id = ?", []any{target.Id}},
		{"grant", &model.DeviceGroupGrant{}, "grantee_type = ? AND grantee_id = ?", []any{model.GranteeTypeUser, target.Id}},
	} {
		if orgUsersCountRows(t, env.db, owned.value, owned.query, owned.args...) != 1 {
			t.Fatalf("default delete removed owned %s", owned.name)
		}
	}
	var storedVerified model.Peer
	if err := env.db.First(&storedVerified, "id = ?", "verified").Error; err != nil || storedVerified.UserId != target.Id {
		t.Fatalf("default delete changed verified peer: %+v err=%v", storedVerified, err)
	}
	deleteAudits := env.auditRows(org.Id, model.ServerAuditActionOrganizationUserDelete)
	if len(deleteAudits) != 1 || deleteAudits[0].OperatorUserId != actor.Id ||
		deleteAudits[0].OrganizationId != org.Id || deleteAudits[0].ObjectId != uintString(target.Id) {
		t.Fatalf("default delete audit = %+v", deleteAudits)
	}
	if ctx := deleteAudits[0].Context; !strings.Contains(ctx, "mode=disable") ||
		!strings.Contains(ctx, "status=enabled->disabled") ||
		!strings.Contains(ctx, "revoked_sessions=2") ||
		strings.Contains(ctx, "target-token") || strings.Contains(ctx, "target-user") {
		t.Fatalf("default delete audit context = %q", ctx)
	}

	env.addToken(target, "target-token-3")
	if err := DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: target.Id, Permanent: true}); !errors.Is(err, ErrOrgUserVerifiedAssignment) {
		t.Fatalf("permanent delete with verified assignment error = %v", err)
	}
	if orgUsersCountRows(t, env.db, &model.User{}, "id = ?", target.Id) != 1 ||
		orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", target.Id) != 1 ||
		orgUsersCountRows(t, env.db, &model.Peer{}, "id = ? AND user_id = ?", "unverified", target.Id) != 1 {
		t.Fatal("rejected permanent delete changed state")
	}
	if len(env.auditRows(org.Id, model.ServerAuditActionOrganizationUserDelete)) != 1 {
		t.Fatal("rejected permanent delete wrote audit")
	}
	if err := env.db.Delete(&model.Peer{}, "id = ?", "verified").Error; err != nil {
		t.Fatal(err)
	}
	if err := DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: target.Id, Permanent: true}); err != nil {
		t.Fatalf("permanent delete after removing verified peer: %v", err)
	}
	if orgUsersCountRows(t, env.db, &model.User{}, "id = ?", target.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", target.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.MFAChallenge{}, "user_id = ?", target.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.UserThird{}, "user_id = ?", target.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.AddressBook{}, "user_id = ?", target.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.AddressBookCollection{}, "user_id = ?", target.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.AddressBookCollectionRule{}, "user_id = ?", target.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.DeviceGroupGrant{}, "grantee_type = ? AND grantee_id = ?", model.GranteeTypeUser, target.Id) != 0 {
		t.Fatal("permanent delete left owned rows")
	}
	for _, peer := range []struct {
		id     string
		state  int
		userId uint
	}{
		{"unverified", model.PeerAssignmentStateUnverified, 0},
		{"none", model.PeerAssignmentStateNone, 0},
	} {
		var saved model.Peer
		if err := env.db.First(&saved, "id = ?", peer.id).Error; err != nil || saved.UserId != peer.userId || saved.AssignmentState != peer.state {
			t.Fatalf("cleared peer %s = %+v err=%v", peer.id, saved, err)
		}
	}
	var savedOther model.Peer
	if err := env.db.First(&savedOther, "id = ?", "other").Error; err != nil || savedOther.UserId != other.Id || savedOther.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("other peer = %+v err=%v", savedOther, err)
	}
	if orgUsersCountRows(t, env.db, &model.UserToken{}, "token = ?", "other-token") != 1 {
		t.Fatal("permanent delete touched another user's token")
	}
	deleteAudits = env.auditRows(org.Id, model.ServerAuditActionOrganizationUserDelete)
	if len(deleteAudits) != 2 {
		t.Fatalf("delete audit rows = %d, want 2", len(deleteAudits))
	}
	if ctx := deleteAudits[1].Context; !strings.Contains(ctx, "mode=delete") ||
		!strings.Contains(ctx, "revoked_sessions=1") ||
		!strings.Contains(ctx, "cleared_assignments=2") ||
		strings.Contains(ctx, "target-token") {
		t.Fatalf("permanent delete audit context = %q", ctx)
	}

	oldHash, err := utils.EncryptPassword("old-password")
	if err != nil {
		t.Fatal(err)
	}
	pwUser := env.createUser("pw-user", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	if err := env.db.Model(pwUser).Update("password", oldHash).Error; err != nil {
		t.Fatal(err)
	}
	env.addToken(pwUser, "pw-token-1")
	env.addToken(pwUser, "pw-token-2")
	if _, err := ResetOrgUserPasswordAudited(env.db, actor.Id, env.scope(org.Id), OrgUserPasswordInput{
		Id: pwUser.Id, Password: "abc",
	}); !errors.Is(err, ErrOrgUserPasswordInvalid) {
		t.Fatalf("short password reset error = %v", err)
	}
	if orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", pwUser.Id) != 2 {
		t.Fatal("invalid password reset revoked tokens")
	}
	revoked, err := ResetOrgUserPasswordAudited(env.db, actor.Id, env.scope(org.Id), OrgUserPasswordInput{
		Id: pwUser.Id, Password: "new-password",
	})
	if err != nil || revoked != 2 {
		t.Fatalf("password reset revoked=%d err=%v", revoked, err)
	}
	var reloaded model.User
	if err := env.db.First(&reloaded, pwUser.Id).Error; err != nil {
		t.Fatal(err)
	}
	if ok, _, err := utils.VerifyPassword(reloaded.Password, "new-password"); err != nil || !ok {
		t.Fatalf("new password hash not stored: ok=%v err=%v", ok, err)
	}
	if ok, _, _ := utils.VerifyPassword(reloaded.Password, "old-password"); ok {
		t.Fatal("old password still verifies")
	}
	if orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", pwUser.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.UserToken{}, "token = ?", "other-token") != 1 {
		t.Fatal("password reset token revocation matrix failed")
	}
	pwAudits := env.auditRows(org.Id, model.ServerAuditActionOrganizationUserPasswordReset)
	if len(pwAudits) != 1 || !strings.Contains(pwAudits[0].Context, "revoked_sessions=2") ||
		strings.Contains(pwAudits[0].Context, "new-password") || strings.Contains(pwAudits[0].Context, "old-password") {
		t.Fatalf("password reset audit = %+v", pwAudits)
	}

	disabled := env.createUser("status-user", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
	env.addToken(disabled, "status-token")
	if _, err := UpdateOrgUserStatusAudited(env.db, actor.Id, env.scope(org.Id), OrgUserStatusInput{
		Id: disabled.Id, Status: model.COMMON_STATUS_ENABLE,
	}); err != nil {
		t.Fatalf("enable disabled user: %v", err)
	}
	if orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", disabled.Id) != 1 {
		t.Fatal("status enable revoked tokens")
	}
	stored = model.User{}
	if err := env.db.First(&stored, disabled.Id).Error; err != nil || stored.Status != model.COMMON_STATUS_ENABLE {
		t.Fatalf("enabled user = %+v err=%v", stored, err)
	}
	statusAudits := env.auditRows(org.Id, model.ServerAuditActionOrganizationUserStatus)
	if len(statusAudits) != 1 || !strings.Contains(statusAudits[0].Context, "status=disabled->enabled") ||
		strings.Contains(statusAudits[0].Context, "revoked_sessions") {
		t.Fatalf("enable status audit = %+v", statusAudits)
	}

	// Failed audit writes roll the mutation and token changes back.
	if err := env.db.Callback().Create().Before("gorm:create").Register("test:org_user_audit_failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "server_audits" {
			tx.AddError(errors.New("audit unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.db.Callback().Create().Remove("test:org_user_audit_failure") })
	rollbackUser := env.createUser("rollback-user", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	env.addToken(rollbackUser, "rollback-token")
	if _, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "rollback-new"}); err == nil {
		t.Fatal("create succeeded despite audit failure")
	}
	if env.userCount("rollback-new") != 0 {
		t.Fatal("audit-failed create left a user")
	}
	if _, err := UpdateOrgUserStatusAudited(env.db, actor.Id, env.scope(org.Id), OrgUserStatusInput{
		Id: rollbackUser.Id, Status: model.COMMON_STATUS_DISABLED,
	}); err == nil {
		t.Fatal("status disable succeeded despite audit failure")
	}
	stored = model.User{}
	if err := env.db.First(&stored, rollbackUser.Id).Error; err != nil || stored.Status != model.COMMON_STATUS_ENABLE {
		t.Fatalf("audit-failed status changed user: %+v err=%v", stored, err)
	}
	if orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", rollbackUser.Id) != 1 {
		t.Fatal("audit-failed status lost tokens")
	}
	if _, err := UpdateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserUpdateInput{
		Id: rollbackUser.Id, OrgRole: strPtr(model.OrgRoleAdmin),
	}); err == nil {
		t.Fatal("role change succeeded despite audit failure")
	}
	stored = model.User{}
	if err := env.db.First(&stored, rollbackUser.Id).Error; err != nil || stored.OrgRole != model.OrgRoleMember {
		t.Fatalf("audit-failed role update changed user: %+v err=%v", stored, err)
	}
	if orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", rollbackUser.Id) != 1 {
		t.Fatal("audit-failed role update revoked tokens")
	}
	if _, err := ResetOrgUserPasswordAudited(env.db, actor.Id, env.scope(org.Id), OrgUserPasswordInput{
		Id: rollbackUser.Id, Password: "rollback-password",
	}); err == nil {
		t.Fatal("password reset succeeded despite audit failure")
	}
	if orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", rollbackUser.Id) != 1 {
		t.Fatal("audit-failed password reset revoked tokens")
	}
	if err := DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: rollbackUser.Id}); err == nil {
		t.Fatal("default delete succeeded despite audit failure")
	}
	stored = model.User{}
	if err := env.db.First(&stored, rollbackUser.Id).Error; err != nil || stored.Status != model.COMMON_STATUS_ENABLE {
		t.Fatalf("audit-failed delete changed user: %+v err=%v", stored, err)
	}
	if orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", rollbackUser.Id) != 1 {
		t.Fatal("audit-failed delete revoked tokens")
	}
	if err := DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{
		Id: rollbackUser.Id, Permanent: true,
	}); err == nil {
		t.Fatal("permanent delete succeeded despite audit failure")
	}
	if orgUsersCountRows(t, env.db, &model.User{}, "id = ?", rollbackUser.Id) != 1 ||
		orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", rollbackUser.Id) != 1 {
		t.Fatal("audit-failed permanent delete changed rows")
	}
}

func TestOrgUserPermanentDeleteRechecksConcurrentVerifiedAssignment(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	org := env.createOrg("Concurrent Delete", 5)
	actor := env.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	target := env.createUser("target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	env.addToken(target, "target-token")
	if err := env.db.Create(&model.Peer{
		Id: "unverified", Uuid: "uuid-unverified", UserId: target.Id,
		AssignmentState: model.PeerAssignmentStateUnverified,
	}).Error; err != nil {
		t.Fatal(err)
	}
	const callbackName = "test:org_user_concurrent_verified_assignment"
	seeded := false
	if err := env.db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if seeded || tx.Statement.Table != "peers" {
			return
		}
		seeded = true
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
			"INSERT INTO peers (id, uuid, user_id, assignment_state) VALUES (?, ?, ?, ?)",
			"raced", "uuid-raced", target.Id, model.PeerAssignmentStateVerified); err != nil {
			t.Errorf("seed concurrent verified assignment: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.db.Callback().Update().Remove(callbackName) })

	if err := DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{
		Id: target.Id, Permanent: true,
	}); !errors.Is(err, ErrOrgUserVerifiedAssignment) {
		t.Fatalf("concurrent verified delete error = %v", err)
	}
	if orgUsersCountRows(t, env.db, &model.User{}, "id = ?", target.Id) != 1 ||
		orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", target.Id) != 1 ||
		orgUsersCountRows(t, env.db, &model.Peer{}, "id = ?", "raced") != 0 ||
		orgUsersCountRows(t, env.db, &model.Peer{}, "id = ? AND user_id = ?", "unverified", target.Id) != 1 {
		t.Fatal("concurrent verified delete rollback matrix failed")
	}
	if len(env.auditRows(org.Id, model.ServerAuditActionOrganizationUserDelete)) != 0 {
		t.Fatal("failed delete wrote audit")
	}
}
