package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/model"
)

func TestOrgUserLicenseExpiryGraceAndTransactionCheck(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	env.now = base
	org := env.createOrg("License Org", 0)
	actor := env.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	expires := base.Add(24 * time.Hour)
	env.configureLicense(model.LicenseFeatureIDs(), nil, base.Add(-48*time.Hour), expires)
	if state := env.svc.Entitlements().State; state != model.LicenseStateValid {
		t.Fatalf("initial license state = %q", state)
	}

	// Grace still permits all five mutations.
	env.now = expires.Add(2 * 24 * time.Hour)
	if state := env.svc.Entitlements().State; state != model.LicenseStateGrace {
		t.Fatalf("grace license state = %q", state)
	}
	graceUser, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "grace-user"})
	if err != nil {
		t.Fatalf("grace create: %v", err)
	}
	if _, err := UpdateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserUpdateInput{
		Id: graceUser.Id, Email: strPtr("grace@example.com"),
	}); err != nil {
		t.Fatalf("grace update: %v", err)
	}
	if _, err := UpdateOrgUserStatusAudited(env.db, actor.Id, env.scope(org.Id), OrgUserStatusInput{
		Id: graceUser.Id, Status: model.COMMON_STATUS_DISABLED,
	}); err != nil {
		t.Fatalf("grace status: %v", err)
	}
	if _, err := ResetOrgUserPasswordAudited(env.db, actor.Id, env.scope(org.Id), OrgUserPasswordInput{
		Id: graceUser.Id, Password: "grace-password",
	}); err != nil {
		t.Fatalf("grace password: %v", err)
	}
	if err := DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: graceUser.Id}); err != nil {
		t.Fatalf("grace delete: %v", err)
	}
	provisioned, err := ProvisionDefaultOrgUser(env.db, DefaultOrgUserProvisionInput{Username: "grace-provisioned"})
	if err != nil || provisioned.OrganizationId != org.Id {
		t.Fatalf("grace provisioning = %+v err=%v", provisioned, err)
	}

	// After grace every mutation is rejected atomically with license_expired.
	env.now = expires.Add(LicenseGracePeriod + time.Hour)
	target := env.createUser("expired-target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	env.addToken(target, "expired-token-1")
	env.addToken(target, "expired-token-2")
	other := env.createUser("other-user", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	env.addToken(other, "other-token")
	var stored model.User
	if err := env.db.First(&stored, target.Id).Error; err != nil {
		t.Fatal(err)
	}
	usersBefore := countAllOrgUsers(t, env.db)
	auditsBefore := len(env.auditRows(0, ""))
	tokensBefore := orgUsersCountRows(t, env.db, &model.UserToken{}, "")
	mutations := []struct {
		name string
		run  func() error
	}{
		{"create", func() error {
			_, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "expired-new"})
			return err
		}},
		{"update", func() error {
			_, err := UpdateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserUpdateInput{
				Id: target.Id, Email: strPtr("blocked@example.com"),
			})
			return err
		}},
		{"status", func() error {
			_, err := UpdateOrgUserStatusAudited(env.db, actor.Id, env.scope(org.Id), OrgUserStatusInput{
				Id: target.Id, Status: model.COMMON_STATUS_DISABLED,
			})
			return err
		}},
		{"delete", func() error {
			return DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: target.Id})
		}},
		{"password", func() error {
			_, err := ResetOrgUserPasswordAudited(env.db, actor.Id, env.scope(org.Id), OrgUserPasswordInput{
				Id: target.Id, Password: "expired-password",
			})
			return err
		}},
	}
	for _, tc := range mutations {
		t.Run("expired "+tc.name, func(t *testing.T) {
			err := tc.run()
			if !errors.Is(err, ErrOrgLicenseExpired) {
				t.Fatalf("error = %v, want ErrOrgLicenseExpired", err)
			}
			if code := orgUserErrorCode(err); code != EntitlementCodeLicenseExpired {
				t.Fatalf("entitlement code = %q, want %q", code, EntitlementCodeLicenseExpired)
			}
			if err.Error() != "license expired" || strings.Contains(err.Error(), target.Username) {
				t.Fatalf("bounded message = %q", err.Error())
			}
		})
	}
	if countAllOrgUsers(t, env.db) != usersBefore || env.userCount("expired-new") != 0 {
		t.Fatal("expired mutation changed user count")
	}
	if len(env.auditRows(0, "")) != auditsBefore {
		t.Fatal("expired mutation wrote audit")
	}
	if orgUsersCountRows(t, env.db, &model.UserToken{}, "") != tokensBefore {
		t.Fatal("expired mutation revoked sessions")
	}
	var after model.User
	if err := env.db.First(&after, target.Id).Error; err != nil || after.Status != stored.Status ||
		after.Email != stored.Email || after.Password != stored.Password || after.OrgRole != stored.OrgRole {
		t.Fatalf("expired mutation changed target: %+v err=%v", after, err)
	}
	if _, err := ProvisionDefaultOrgUser(env.db, DefaultOrgUserProvisionInput{Username: "expired-provision"}); !errors.Is(err, ErrOrgLicenseExpired) {
		t.Fatalf("expired provisioning error = %v", err)
	}
	if env.userCount("expired-provision") != 0 {
		t.Fatal("expired provisioning created a user")
	}
	readStatus, err := OrgLicenseStatusForScope(env.db, env.scope(org.Id))
	if err != nil || readStatus.State != model.LicenseStateExpired || readStatus.SeatsUsed == 0 {
		t.Fatalf("read license status after expiry = %+v err=%v", readStatus, err)
	}

	// Expiry that happens between the quota pre-check and the transaction is
	// rejected inside the locked transaction.
	env2 := newOrgUsersMemoryEnv(t)
	env2.now = base
	org2 := env2.createOrg("Race Expiry", 0)
	actor2 := env2.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	expires2 := base.Add(24 * time.Hour)
	env2.configureLicense(model.LicenseFeatureIDs(), nil, base.Add(-time.Hour), expires2)
	clockBefore := expires2.Add(-time.Hour)
	clockAfter := expires2.Add(LicenseGracePeriod + time.Hour)
	calls := 0
	env2.svc.Now = func() time.Time {
		calls++
		if calls == 1 {
			return clockBefore
		}
		return clockAfter
	}
	_, err = CreateOrgUserAudited(env2.db, actor2.Id, env2.scope(org2.Id), OrgUserCreateInput{Username: "race-expiry"})
	if !errors.Is(err, ErrOrgLicenseExpired) {
		t.Fatalf("pre-check-to-transaction expiry error = %v", err)
	}
	if calls < 2 || env2.userCount("race-expiry") != 0 || len(env2.auditRows(org2.Id, model.ServerAuditActionOrganizationUserCreate)) != 0 {
		t.Fatalf("transaction expiry check calls=%d users=%d audits=%d", calls, env2.userCount("race-expiry"), len(env2.auditRows(org2.Id, model.ServerAuditActionOrganizationUserCreate)))
	}
}

// With the activation profile off commercial enforcement is disabled: an
// expired stored license must not reject organization user mutations or
// default-organization provisioning.
func TestOrgUserProfileOffAllowsMutationsWithExpiredLicense(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	env.now = base
	org := env.createOrg("Profile Off Org", 10)
	actor := env.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	expires := base.Add(24 * time.Hour)
	env.configureLicense(model.LicenseFeatureIDs(), nil, base.Add(-48*time.Hour), expires)
	env.now = expires.Add(LicenseGracePeriod + time.Hour)
	if err := env.svc.SetProfile(model.LicenseProfileOff, true); err != nil {
		t.Fatal(err)
	}
	ent := env.svc.Entitlements()
	if ent.Enforced || ent.State != model.LicenseStateExpired {
		t.Fatalf("profile off expired entitlements = %+v, want unenforced expired", ent)
	}

	created, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserCreateInput{
		Username: "off-created", Email: "created@example.com",
	})
	if err != nil || created.OrganizationId != org.Id || created.Status != model.COMMON_STATUS_ENABLE {
		t.Fatalf("profile off create = %+v err=%v", created, err)
	}
	updated, err := UpdateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserUpdateInput{
		Id: created.Id, Email: strPtr("updated@example.com"),
	})
	if err != nil || updated.Email != "updated@example.com" {
		t.Fatalf("profile off update = %+v err=%v", updated, err)
	}
	env.addToken(created, "profile-off-token")
	revoked, err := ResetOrgUserPasswordAudited(env.db, actor.Id, env.scope(org.Id), OrgUserPasswordInput{
		Id: created.Id, Password: "profile-off-pass",
	})
	if err != nil || revoked != 1 {
		t.Fatalf("profile off password reset revoked=%d err=%v", revoked, err)
	}

	statusTarget, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "off-status"})
	if err != nil {
		t.Fatalf("profile off status target create: %v", err)
	}
	disabled, err := UpdateOrgUserStatusAudited(env.db, actor.Id, env.scope(org.Id), OrgUserStatusInput{
		Id: statusTarget.Id, Status: model.COMMON_STATUS_DISABLED,
	})
	if err != nil || disabled.Status != model.COMMON_STATUS_DISABLED {
		t.Fatalf("profile off status = %+v err=%v", disabled, err)
	}

	deleteTarget, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "off-delete"})
	if err != nil {
		t.Fatalf("profile off delete target create: %v", err)
	}
	if err := DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: deleteTarget.Id}); err != nil {
		t.Fatalf("profile off delete: %v", err)
	}

	provisioned, err := ProvisionDefaultOrgUser(env.db, DefaultOrgUserProvisionInput{Username: "off-provisioned"})
	if err != nil || provisioned.OrganizationId != org.Id || provisioned.OrgRole != model.OrgRoleMember {
		t.Fatalf("profile off provision = %+v err=%v", provisioned, err)
	}
}
