package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

type p2OrgResources struct {
	org               *model.Organization
	otherOrg          *model.Organization
	member            *model.User
	staff             *model.User
	other             *model.User
	memberToken       *model.UserToken
	staffToken        *model.UserToken
	otherToken        *model.UserToken
	memberChallenge   *model.MFAChallenge
	otherChallenge    *model.MFAChallenge
	activeDeviceToken *model.DeviceApiToken
	revokedDevice     *model.DeviceApiToken
	otherDeviceToken  *model.DeviceApiToken
	unconsumed        *model.DeviceDeployment
	consumed          *model.DeviceDeployment
	otherDeployment   *model.DeviceDeployment
}

func p2SetupOrgResources(t *testing.T, env *orgUsersServiceEnv, prefix string) p2OrgResources {
	t.Helper()
	res := p2OrgResources{}
	res.org = env.createOrg(prefix+" org", 0)
	res.otherOrg = env.createOrg(prefix+" other org", 0)
	res.member = env.createUser(prefix+"-member", model.RoleSelfService, res.org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	res.staff = env.createUser(prefix+"-staff", model.RoleAdmin, res.org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	res.other = env.createUser(prefix+"-other", model.RoleSelfService, res.otherOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	res.memberToken = env.addToken(res.member, prefix+"-member-token")
	res.staffToken = env.addToken(res.staff, prefix+"-staff-token")
	res.otherToken = env.addToken(res.other, prefix+"-other-token")
	res.memberChallenge = &model.MFAChallenge{UserId: res.member.Id, Digest: mfaDigest(prefix + "-mfa-member"), Fingerprint: "fp", ExpiresAt: 4102444800}
	res.otherChallenge = &model.MFAChallenge{UserId: res.other.Id, Digest: mfaDigest(prefix + "-mfa-other"), Fingerprint: "fp", ExpiresAt: 4102444800}
	if err := env.db.Create(res.memberChallenge).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(res.otherChallenge).Error; err != nil {
		t.Fatal(err)
	}
	res.activeDeviceToken = &model.DeviceApiToken{OrganizationId: res.org.Id, Name: prefix + "-active", TokenHash: mfaDigest(prefix + "-dev-active"), Scopes: model.DeviceTokenScopeDevicesWrite, ExpiresAt: 4102444800}
	res.revokedDevice = &model.DeviceApiToken{OrganizationId: res.org.Id, Name: prefix + "-revoked", TokenHash: mfaDigest(prefix + "-dev-revoked"), Scopes: model.DeviceTokenScopeDevicesWrite, ExpiresAt: 4102444800, RevokedAt: 12345}
	res.otherDeviceToken = &model.DeviceApiToken{OrganizationId: res.otherOrg.Id, Name: prefix + "-other", TokenHash: mfaDigest(prefix + "-dev-other"), Scopes: model.DeviceTokenScopeDevicesWrite, ExpiresAt: 4102444800}
	for _, token := range []*model.DeviceApiToken{res.activeDeviceToken, res.revokedDevice, res.otherDeviceToken} {
		if err := env.db.Create(token).Error; err != nil {
			t.Fatal(err)
		}
	}
	res.unconsumed = &model.DeviceDeployment{OrganizationId: res.org.Id, Id: prefix + "-deploy-unconsumed", TokenId: res.activeDeviceToken.Id, ExpiresAt: 4102444800}
	res.consumed = &model.DeviceDeployment{OrganizationId: res.org.Id, Id: prefix + "-deploy-consumed", TokenId: res.activeDeviceToken.Id, ExpiresAt: 4102444800, ConsumedAt: 777}
	res.otherDeployment = &model.DeviceDeployment{OrganizationId: res.otherOrg.Id, Id: prefix + "-deploy-other", TokenId: res.otherDeviceToken.Id, ExpiresAt: 4102444800}
	for _, deployment := range []*model.DeviceDeployment{res.unconsumed, res.consumed, res.otherDeployment} {
		if err := env.db.Create(deployment).Error; err != nil {
			t.Fatal(err)
		}
	}
	return res
}

func p2AssertDisabledOrgResources(t *testing.T, db *gorm.DB, res p2OrgResources) {
	t.Helper()
	if got := orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", res.memberToken.Token); got != 0 {
		t.Fatalf("member token rows = %d, want 0", got)
	}
	if got := orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", res.staffToken.Token); got != 1 {
		t.Fatalf("global staff token rows = %d, want preserved", got)
	}
	if got := orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", res.otherToken.Token); got != 1 {
		t.Fatalf("other org token rows = %d, want preserved", got)
	}
	if got := orgUsersCountRows(t, db, &model.MFAChallenge{}, "user_id = ?", res.member.Id); got != 0 {
		t.Fatalf("member MFA challenges = %d, want 0", got)
	}
	if got := orgUsersCountRows(t, db, &model.MFAChallenge{}, "user_id = ?", res.other.Id); got != 1 {
		t.Fatalf("other org MFA challenges = %d, want preserved", got)
	}
	active := loadDeviceToken(t, db, res.activeDeviceToken.Id)
	if active.RevokedAt == 0 {
		t.Fatalf("active device token was not revoked: %+v", active)
	}
	revoked := loadDeviceToken(t, db, res.revokedDevice.Id)
	if revoked.RevokedAt != 12345 {
		t.Fatalf("already revoked device token changed: %+v", revoked)
	}
	other := loadDeviceToken(t, db, res.otherDeviceToken.Id)
	if other.RevokedAt != 0 {
		t.Fatalf("other org device token revoked: %+v", other)
	}
	if got := orgUsersCountRows(t, db, &model.DeviceDeployment{}, "id = ?", res.unconsumed.Id); got != 0 {
		t.Fatalf("unconsumed deployment rows = %d, want 0", got)
	}
	if got := orgUsersCountRows(t, db, &model.DeviceDeployment{}, "id = ?", res.consumed.Id); got != 1 {
		t.Fatalf("consumed deployment rows = %d, want preserved", got)
	}
	if got := orgUsersCountRows(t, db, &model.DeviceDeployment{}, "id = ?", res.otherDeployment.Id); got != 1 {
		t.Fatalf("other org deployment rows = %d, want preserved", got)
	}
}

func loadDeviceToken(t *testing.T, db *gorm.DB, id uint) model.DeviceApiToken {
	t.Helper()
	var token model.DeviceApiToken
	if err := db.First(&token, id).Error; err != nil {
		t.Fatalf("load device token %d: %v", id, err)
	}
	return token
}

func TestP2OrganizationDisableRevocationAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			actor := env.createUser("p2-disable-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)

			t.Run("DisableOrganizationAudited", func(t *testing.T) {
				res := p2SetupOrgResources(t, env, "dis")
				updated, revoked, err := DisableOrganizationAudited(db, actor, res.org.Id)
				if err != nil || updated == nil || updated.Status != model.OrganizationStatusDisabled || revoked != 1 {
					t.Fatalf("disable = %+v revoked=%d err=%v", updated, revoked, err)
				}
				p2AssertDisabledOrgResources(t, db, res)
				audits := env.auditRows(res.org.Id, model.ServerAuditActionOrganizationDisable)
				if len(audits) != 1 || !strings.Contains(audits[0].Context, "status=enabled->disabled") ||
					!strings.Contains(audits[0].Context, "revoked_sessions=1") ||
					!strings.Contains(audits[0].Context, "revoked_mfa_challenges=1") ||
					!strings.Contains(audits[0].Context, "revoked_device_tokens=1") ||
					!strings.Contains(audits[0].Context, "deleted_deployments=1") {
					t.Fatalf("disable audits = %+v", audits)
				}
				revokedAt := loadDeviceToken(t, db, res.activeDeviceToken.Id).RevokedAt

				enabled := model.OrganizationStatusEnabled
				reenabled, err := UpdateOrganizationAudited(db, actor, OrganizationUpdateInput{Id: res.org.Id, Status: &enabled})
				if err != nil || reenabled == nil || reenabled.Status != model.OrganizationStatusEnabled {
					t.Fatalf("re-enable = %+v err=%v", reenabled, err)
				}
				if loadDeviceToken(t, db, res.activeDeviceToken.Id).RevokedAt != revokedAt ||
					orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", res.memberToken.Token) != 0 ||
					orgUsersCountRows(t, db, &model.MFAChallenge{}, "user_id = ?", res.member.Id) != 0 ||
					orgUsersCountRows(t, db, &model.DeviceDeployment{}, "id = ?", res.unconsumed.Id) != 0 ||
					orgUsersCountRows(t, db, &model.DeviceDeployment{}, "id = ?", res.consumed.Id) != 1 {
					t.Fatal("re-enable restored revoked credentials or deployments")
				}
				updates := env.auditRows(res.org.Id, model.ServerAuditActionOrganizationUpdate)
				if len(updates) != 1 || !strings.Contains(updates[0].Context, "status=disabled->enabled") {
					t.Fatalf("re-enable audits = %+v", updates)
				}
			})

			t.Run("UpdateOrganizationAudited disable", func(t *testing.T) {
				res := p2SetupOrgResources(t, env, "upd")
				disabled := model.OrganizationStatusDisabled
				updated, err := UpdateOrganizationAudited(db, actor, OrganizationUpdateInput{Id: res.org.Id, Status: &disabled})
				if err != nil || updated == nil || updated.Status != model.OrganizationStatusDisabled {
					t.Fatalf("update disable = %+v err=%v", updated, err)
				}
				p2AssertDisabledOrgResources(t, db, res)
				audits := env.auditRows(res.org.Id, model.ServerAuditActionOrganizationUpdate)
				if len(audits) != 1 || !strings.Contains(audits[0].Context, "status=enabled->disabled") ||
					!strings.Contains(audits[0].Context, "revoked_sessions=1") {
					t.Fatalf("update disable audits = %+v", audits)
				}
			})

			t.Run("audit failure rolls back every revocation", func(t *testing.T) {
				res := p2SetupOrgResources(t, env, "rb")
				const cbName = "test:p2_disable_audit_failure"
				if err := db.Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
					if tx.Statement.Table == "server_audits" {
						tx.AddError(errors.New("audit unavailable"))
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Callback().Create().Remove(cbName) })
				beforeAudits := len(env.auditRows(res.org.Id, ""))
				if _, _, err := DisableOrganizationAudited(db, actor, res.org.Id); err == nil {
					t.Fatal("disable succeeded despite audit failure")
				}
				var stored model.Organization
				if err := db.First(&stored, res.org.Id).Error; err != nil || stored.Status != model.OrganizationStatusEnabled {
					t.Fatalf("rollback org = %+v err=%v", stored, err)
				}
				if orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", res.memberToken.Token) != 1 ||
					orgUsersCountRows(t, db, &model.MFAChallenge{}, "user_id = ?", res.member.Id) != 1 ||
					orgUsersCountRows(t, db, &model.DeviceDeployment{}, "id = ?", res.unconsumed.Id) != 1 ||
					loadDeviceToken(t, db, res.activeDeviceToken.Id).RevokedAt != 0 ||
					len(env.auditRows(res.org.Id, "")) != beforeAudits {
					t.Fatal("audit failure did not roll back every organization revocation")
				}
			})
		})
	}
}

func TestP2ExpiredLicenseMutationGateAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
			env.now = base
			org := env.createOrg("P2 Expired Org", 0)
			actor := env.createUser("p2-exp-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			target := env.createUser("p2-exp-target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			env.addToken(target, "p2-exp-target-token")
			expires := base.Add(24 * time.Hour)
			env.configureLicense(model.LicenseFeatureIDs(), nil, base.Add(-48*time.Hour), expires)
			env.now = expires.Add(LicenseGracePeriod + time.Hour)
			if ent := env.svc.Entitlements(); !ent.Enforced || ent.State != model.LicenseStateExpired {
				t.Fatalf("entitlements = %+v, want enforced expired", ent)
			}

			guids := "p2-exp-assign-guid"
			assignPeer := &model.Peer{Id: "p2-exp-assign-peer", Uuid: "uuid-p2-exp-assign", Guid: &guids, MatchState: model.PeerMatchStateMatched}
			if err := db.Create(assignPeer).Error; err != nil {
				t.Fatal(err)
			}
			lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
			AllService.PeerService.ClaimLookup = lookup
			cliPeer := seedDeviceCliPeer(t, db, lookup, 0xE1)
			cliUsernameKey := CanonicalIdentityKey(target.Username)
			if err := db.Model(&model.User{}).Where("id = ?", target.Id).
				Update("username_key", *cliUsernameKey).Error; err != nil {
				t.Fatal(err)
			}
			cliToken := &model.DeviceApiToken{
				OrganizationId: org.Id, Name: "p2-exp-cli-token",
				TokenHash: mfaDigest("p2-exp-cli-token"), Scopes: model.DeviceTokenScopeDevicesWrite,
				ExpiresAt: 4102444800,
			}
			if err := db.Create(cliToken).Error; err != nil {
				t.Fatal(err)
			}

			usersBefore := p2CountUsers(t, db)
			tokensBefore := orgUsersCountRows(t, db, &model.UserToken{}, "")
			abBefore := p2CountAddressBooks(t, db)
			auditsBefore := p2CountAudits(t, db)
			peersBefore := orgUsersCountRows(t, db, &model.Peer{}, "")
			storedTarget := loadUser(t, db, target.Id)

			mutations := []struct {
				name string
				run  func() error
			}{
				{"org user create", func() error {
					_, err := CreateOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "p2-exp-org-user"})
					return err
				}},
				{"org user status", func() error {
					_, err := UpdateOrgUserStatusAudited(db, actor.Id, env.scope(org.Id), OrgUserStatusInput{
						Id: target.Id, Status: model.COMMON_STATUS_DISABLED,
					})
					return err
				}},
				{"default org provision", func() error {
					_, err := ProvisionDefaultOrgUser(db, DefaultOrgUserProvisionInput{Username: "p2-exp-prov"})
					return err
				}},
				{"legacy user create", func() error {
					return AllService.UserService.Create(&model.User{Username: "p2-exp-legacy", Role: model.RoleOperator})
				}},
				{"address book create", func() error {
					return AllService.AddressBookService.Create(&model.AddressBook{Id: "p2-exp-ab", UserId: target.Id})
				}},
				{"address book add", func() error {
					return AllService.AddressBookService.AddAddressBook(&model.AddressBook{Id: "p2-exp-ab-add", UserId: target.Id})
				}},
				{"address book batch", func() error {
					_, _, err := AllService.AddressBookService.CreateBatch([]*model.AddressBook{
						{Id: "p2-exp-batch-1", UserId: target.Id},
						{Id: "p2-exp-batch-2", UserId: target.Id},
					})
					return err
				}},
				{"peer create", func() error {
					return AllService.PeerService.Create(&model.Peer{
						Id: "p2-exp-peer", Uuid: "uuid-p2-exp-peer", UserId: target.Id, MatchState: model.PeerMatchStateMatched,
					})
				}},
				{"assign device", func() error {
					_, err := AllService.PeerService.AssignDevice(assignPeer.RowId, &target.Id, nil, actor)
					return err
				}},
			}
			for _, tc := range mutations {
				t.Run(tc.name, func(t *testing.T) {
					err := tc.run()
					if !errors.Is(err, ErrOrgLicenseExpired) || orgUserErrorCode(err) != EntitlementCodeLicenseExpired {
						t.Fatalf("error = %v, want license_expired", err)
					}
					if err.Error() != "license expired" {
						t.Fatalf("bounded message = %q", err.Error())
					}
				})
			}
			if p2CountUsers(t, db) != usersBefore || orgUsersCountRows(t, db, &model.UserToken{}, "") != tokensBefore ||
				p2CountAddressBooks(t, db) != abBefore || p2CountAudits(t, db) != auditsBefore ||
				orgUsersCountRows(t, db, &model.Peer{}, "") != peersBefore {
				t.Fatal("expired-license mutations changed row counts or wrote audit")
			}
			afterTarget := loadUser(t, db, target.Id)
			if afterTarget.Status != storedTarget.Status || afterTarget.Email != storedTarget.Email ||
				afterTarget.Password != storedTarget.Password || afterTarget.OrgRole != storedTarget.OrgRole {
				t.Fatalf("expired-license mutations changed target: %+v", afterTarget)
			}
			if after := loadPeer(t, db, assignPeer.RowId); after.UserId != 0 || after.AssignmentState != model.PeerAssignmentStateNone {
				t.Fatalf("expired-license assign changed peer: %+v", after)
			}

			beforeCLI := loadPeer(t, db, cliPeer.RowId)
			result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
				Id: cliPeer.Id, Uuid: cliPeer.Uuid, UserName: cliString(target.Username),
			}, cliToken.Id)
			assertDeviceCliLines(t, result, []string{"device: license expired", "user_name: aborted"})
			afterCLI := loadPeer(t, db, cliPeer.RowId)
			if afterCLI.UserId != beforeCLI.UserId || afterCLI.AssignmentState != beforeCLI.AssignmentState ||
				afterCLI.OrganizationId != beforeCLI.OrganizationId ||
				afterCLI.Alias != beforeCLI.Alias || afterCLI.Note != beforeCLI.Note || afterCLI.Username != beforeCLI.Username {
				t.Fatalf("expired-license CLI changed peer: %+v", afterCLI)
			}
			cliAudits := env.auditRows(org.Id, model.ServerAuditActionDeviceCli)
			if len(cliAudits) != 1 || cliAudits[0].Result != model.ServerAuditResultFailure ||
				!strings.Contains(cliAudits[0].Context, "cause=license_expired") {
				t.Fatalf("CLI expired audit = %+v", cliAudits)
			}

			status, err := OrgLicenseStatusForScope(db, env.scope(org.Id))
			if err != nil || status.State != model.LicenseStateExpired {
				t.Fatalf("expired read projection = %+v err=%v", status, err)
			}
			list, err := ListOrgUsersChecked(db, env.scope(org.Id), 1, 10, nil)
			if err != nil || list.Total < 1 {
				t.Fatalf("expired read directory = %+v err=%v", list, err)
			}

			if err := env.svc.SetProfile(model.LicenseProfileOff, true); err != nil {
				t.Fatal(err)
			}
			if err := AllService.UserService.Create(&model.User{Username: "p2-exp-off-legacy", Role: model.RoleOperator}); err != nil {
				t.Fatalf("profile off legacy create: %v", err)
			}
			if err := AllService.AddressBookService.Create(&model.AddressBook{Id: "p2-exp-off-ab", UserId: target.Id}); err != nil {
				t.Fatalf("profile off address book create: %v", err)
			}
			if _, err := CreateOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "p2-exp-off-org"}); err != nil {
				t.Fatalf("profile off org user create: %v", err)
			}
		})
	}
}
