package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

type stage6RaceResult struct {
	index int
	err   error
}

// runStage6Race starts every operation on one barrier and waits for all of
// them within a bounded deadline so a lock regression fails instead of hanging.
func runStage6Race(t *testing.T, timeout time.Duration, fns ...func() error) []error {
	t.Helper()
	start := make(chan struct{})
	results := make(chan stage6RaceResult, len(fns))
	for i, fn := range fns {
		i, fn := i, fn
		go func() {
			<-start
			results <- stage6RaceResult{index: i, err: fn()}
		}()
	}
	close(start)
	out := make([]error, len(fns))
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for received := 0; received < len(fns); received++ {
		select {
		case result := <-results:
			out[result.index] = result.err
		case <-deadline.C:
			t.Fatalf("concurrent operations did not finish within %s", timeout)
		}
	}
	return out
}

func stage6ActiveOrgAdmins(t *testing.T, db *gorm.DB, orgID uint) int64 {
	t.Helper()
	return orgUsersCountRows(t, db, &model.User{},
		"organization_id = ? AND role = ? AND org_role = ? AND status = ?",
		orgID, model.RoleSelfService, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
}

func TestStage6TwoOrgAdminRacesAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			enabled := model.COMMON_STATUS_ENABLE

			type adminPair struct {
				org  *model.Organization
				a, b *model.User
			}
			newPair := func(name string) adminPair {
				t.Helper()
				org := env.createOrg("S6 Two Admin "+name, 0)
				a := env.createUser("s6-race-"+name+"-a", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
				b := env.createUser("s6-race-"+name+"-b", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
				env.addToken(a, "s6-race-"+name+"-a-token")
				env.addToken(b, "s6-race-"+name+"-b-token")
				return adminPair{org: org, a: a, b: b}
			}

			runPairRace := func(name, action string, wantDenied error, contextWants []string,
				op func(p adminPair, actorID, targetID uint) error,
				verify func(p adminPair, winner, loser *model.User)) {
				t.Helper()
				p := newPair(name)
				errs := runStage6Race(t, 15*time.Second,
					func() error { return op(p, p.a.Id, p.b.Id) },
					func() error { return op(p, p.b.Id, p.a.Id) },
				)
				success := -1
				for i, err := range errs {
					if err == nil {
						if success != -1 {
							t.Fatalf("%s: both org admins succeeded: %v", name, errs)
						}
						success = i
						continue
					}
					if !errors.Is(err, wantDenied) {
						t.Fatalf("%s: denied actor error = %v, want %v", name, err, wantDenied)
					}
				}
				if success == -1 {
					t.Fatalf("%s: both org admins were denied: %v", name, errs)
				}
				winner, loser := p.a, p.b
				if success == 1 {
					winner, loser = p.b, p.a
				}
				if got := stage6ActiveOrgAdmins(t, db, p.org.Id); got != 1 {
					t.Fatalf("%s: active org admins = %d, want 1", name, got)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, "user_id = ?", winner.Id); got != 1 {
					t.Fatalf("%s: winner tokens = %d, want preserved", name, got)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, "user_id = ?", loser.Id); got != 0 {
					t.Fatalf("%s: loser tokens = %d, want revoked", name, got)
				}
				audits := env.auditRows(p.org.Id, action)
				if len(audits) != 1 || audits[0].OperatorUserId != winner.Id ||
					audits[0].ObjectId != uintString(loser.Id) ||
					audits[0].Result != model.ServerAuditResultSuccess {
					t.Fatalf("%s: audits = %+v, want one winner audit", name, audits)
				}
				for _, want := range contextWants {
					if !strings.Contains(audits[0].Context, want) {
						t.Fatalf("%s: audit context %q missing %q", name, audits[0].Context, want)
					}
				}
				if all := env.auditRows(p.org.Id, ""); len(all) != 1 {
					t.Fatalf("%s: audit rows = %+v, want only the winner audit", name, all)
				}
				verify(p, winner, loser)
			}

			t.Run("demote", func(t *testing.T) {
				runPairRace("demote", model.ServerAuditActionOrganizationUserUpdate, ErrOrgPermissionDenied,
					[]string{"org_role=org_admin->org_member", "revoked_sessions=1"},
					func(p adminPair, actorID, targetID uint) error {
						_, err := UpdateOrgUserAudited(db, actorID, env.scope(p.org.Id), OrgUserUpdateInput{
							Id: targetID, OrgRole: strPtr(model.OrgRoleMember),
						})
						return err
					},
					func(p adminPair, winner, loser *model.User) {
						storedWinner := loadUser(t, db, winner.Id)
						storedLoser := loadUser(t, db, loser.Id)
						if storedWinner.OrgRole != model.OrgRoleAdmin || storedWinner.Status != model.COMMON_STATUS_ENABLE {
							t.Fatalf("winner = %+v", storedWinner)
						}
						if storedLoser.OrgRole != model.OrgRoleMember || storedLoser.Status != model.COMMON_STATUS_ENABLE {
							t.Fatalf("loser = %+v", storedLoser)
						}
					})
			})

			t.Run("disable", func(t *testing.T) {
				runPairRace("disable", model.ServerAuditActionOrganizationUserStatus, ErrOrgContextDenied,
					[]string{"status=enabled->disabled", "revoked_sessions=1"},
					func(p adminPair, actorID, targetID uint) error {
						_, err := UpdateOrgUserStatusAudited(db, actorID, env.scope(p.org.Id), OrgUserStatusInput{
							Id: targetID, Status: model.COMMON_STATUS_DISABLED,
						})
						return err
					},
					func(p adminPair, winner, loser *model.User) {
						storedWinner := loadUser(t, db, winner.Id)
						storedLoser := loadUser(t, db, loser.Id)
						if storedWinner.OrgRole != model.OrgRoleAdmin || storedWinner.Status != model.COMMON_STATUS_ENABLE {
							t.Fatalf("winner = %+v", storedWinner)
						}
						if storedLoser.OrgRole != model.OrgRoleAdmin || storedLoser.Status != model.COMMON_STATUS_DISABLED {
							t.Fatalf("loser = %+v", storedLoser)
						}
					})
			})

			t.Run("permanent delete", func(t *testing.T) {
				runPairRace("delete", model.ServerAuditActionOrganizationUserDelete, ErrOrgContextDenied,
					[]string{"mode=delete", "revoked_sessions=1"},
					func(p adminPair, actorID, targetID uint) error {
						return DeleteOrgUserAudited(db, actorID, env.scope(p.org.Id), OrgUserDeleteInput{
							Id: targetID, Permanent: true,
						})
					},
					func(p adminPair, winner, loser *model.User) {
						storedWinner := loadUser(t, db, winner.Id)
						if storedWinner.OrgRole != model.OrgRoleAdmin || storedWinner.Status != model.COMMON_STATUS_ENABLE {
							t.Fatalf("winner = %+v", storedWinner)
						}
						if err := db.First(&model.User{}, loser.Id).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
							t.Fatalf("deleted loser lookup error = %v, want record not found", err)
						}
					})
			})
		})
	}
}

func TestStage6OrgDisableUserMutationRaceAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			enabled := model.COMMON_STATUS_ENABLE
			disabled := model.COMMON_STATUS_DISABLED
			globalAdmin := env.createUser("s6-race-global-admin", model.RoleAdmin, 0, "", enabled)
			env.addToken(globalAdmin, "s6-race-global-admin-token")

			t.Run("disable vs create", func(t *testing.T) {
				org := env.createOrg("S6 Disable Create", 0)
				actor := env.createUser("s6-dc-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
				env.addToken(actor, "s6-dc-actor-token")
				errs := runStage6Race(t, 15*time.Second,
					func() error {
						_, _, err := DisableOrganizationAudited(db, globalAdmin, org.Id)
						return err
					},
					func() error {
						_, err := CreateOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "s6-dc-created"})
						return err
					},
				)
				disableErr, createErr := errs[0], errs[1]
				if disableErr != nil {
					t.Fatalf("disable error = %v", disableErr)
				}
				if createErr != nil && !errors.Is(createErr, ErrOrganizationDisabled) {
					t.Fatalf("create error = %v, want nil or ErrOrganizationDisabled", createErr)
				}
				storedOrg := loadOrganization(t, db, org.Id)
				if storedOrg.Status != model.OrganizationStatusDisabled {
					t.Fatalf("org status = %d, want disabled", storedOrg.Status)
				}
				createdCount := env.userCount("s6-dc-created")
				wantCreated := int64(0)
				if createErr == nil {
					wantCreated = 1
				}
				if createdCount != wantCreated {
					t.Fatalf("created users = %d, want %d", createdCount, wantCreated)
				}
				if got := len(env.auditRows(org.Id, model.ServerAuditActionOrganizationDisable)); got != 1 {
					t.Fatalf("disable audits = %d, want 1", got)
				}
				if got := len(env.auditRows(org.Id, model.ServerAuditActionOrganizationUserCreate)); int64(got) != wantCreated {
					t.Fatalf("create audits = %d, want %d", got, wantCreated)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", "s6-dc-actor-token"); got != 0 {
					t.Fatalf("actor token rows = %d, want revoked by disable", got)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", "s6-race-global-admin-token"); got != 1 {
					t.Fatalf("global admin token rows = %d, want preserved", got)
				}
			})

			t.Run("disable vs update", func(t *testing.T) {
				org := env.createOrg("S6 Disable Update", 0)
				actor := env.createUser("s6-du-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
				target := env.createUser("s6-du-target", model.RoleSelfService, org.Id, model.OrgRoleMember, enabled)
				env.addToken(target, "s6-du-target-token")
				errs := runStage6Race(t, 15*time.Second,
					func() error {
						_, _, err := DisableOrganizationAudited(db, globalAdmin, org.Id)
						return err
					},
					func() error {
						_, err := UpdateOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserUpdateInput{
							Id: target.Id, Email: strPtr("s6-du-updated@example.com"),
						})
						return err
					},
				)
				disableErr, updateErr := errs[0], errs[1]
				if disableErr != nil {
					t.Fatalf("disable error = %v", disableErr)
				}
				if updateErr != nil && !errors.Is(updateErr, ErrOrganizationDisabled) {
					t.Fatalf("update error = %v, want nil or ErrOrganizationDisabled", updateErr)
				}
				storedOrg := loadOrganization(t, db, org.Id)
				if storedOrg.Status != model.OrganizationStatusDisabled {
					t.Fatalf("org status = %d, want disabled", storedOrg.Status)
				}
				storedTarget := loadUser(t, db, target.Id)
				wantEmail := ""
				wantUpdateAudits := 0
				if updateErr == nil {
					wantEmail = "s6-du-updated@example.com"
					wantUpdateAudits = 1
				}
				if storedTarget.Email != wantEmail || storedTarget.Status != enabled || storedTarget.OrgRole != model.OrgRoleMember {
					t.Fatalf("target = %+v, want email %q", storedTarget, wantEmail)
				}
				if got := len(env.auditRows(org.Id, model.ServerAuditActionOrganizationUserUpdate)); got != wantUpdateAudits {
					t.Fatalf("update audits = %d, want %d", got, wantUpdateAudits)
				}
				if got := len(env.auditRows(org.Id, model.ServerAuditActionOrganizationDisable)); got != 1 {
					t.Fatalf("disable audits = %d, want 1", got)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", "s6-du-target-token"); got != 0 {
					t.Fatalf("target token rows = %d, want revoked by disable", got)
				}
			})

			t.Run("update disable vs status", func(t *testing.T) {
				org := env.createOrg("S6 Update Status", 0)
				actor := env.createUser("s6-us-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
				target := env.createUser("s6-us-target", model.RoleSelfService, org.Id, model.OrgRoleMember, enabled)
				env.addToken(target, "s6-us-target-token")
				statusDisabled := model.OrganizationStatusDisabled
				errs := runStage6Race(t, 15*time.Second,
					func() error {
						_, err := UpdateOrganizationAudited(db, globalAdmin, OrganizationUpdateInput{
							Id: org.Id, Status: &statusDisabled,
						})
						return err
					},
					func() error {
						_, err := UpdateOrgUserStatusAudited(db, actor.Id, env.scope(org.Id), OrgUserStatusInput{
							Id: target.Id, Status: disabled,
						})
						return err
					},
				)
				updateErr, statusErr := errs[0], errs[1]
				if updateErr != nil {
					t.Fatalf("org update error = %v", updateErr)
				}
				if statusErr != nil && !errors.Is(statusErr, ErrOrganizationDisabled) {
					t.Fatalf("status error = %v, want nil or ErrOrganizationDisabled", statusErr)
				}
				storedOrg := loadOrganization(t, db, org.Id)
				if storedOrg.Status != model.OrganizationStatusDisabled {
					t.Fatalf("org status = %d, want disabled", storedOrg.Status)
				}
				storedTarget := loadUser(t, db, target.Id)
				wantStatus := enabled
				wantStatusAudits := 0
				if statusErr == nil {
					wantStatus = disabled
					wantStatusAudits = 1
				}
				if storedTarget.Status != wantStatus {
					t.Fatalf("target status = %d, want %d", storedTarget.Status, wantStatus)
				}
				if got := len(env.auditRows(org.Id, model.ServerAuditActionOrganizationUserStatus)); got != wantStatusAudits {
					t.Fatalf("status audits = %d, want %d", got, wantStatusAudits)
				}
				if got := len(env.auditRows(org.Id, model.ServerAuditActionOrganizationUpdate)); got != 1 {
					t.Fatalf("org update audits = %d, want 1", got)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", "s6-us-target-token"); got != 0 {
					t.Fatalf("target token rows = %d, want revoked", got)
				}
			})

			t.Run("name update vs create", func(t *testing.T) {
				org := env.createOrg("S6 Name Create", 0)
				actor := env.createUser("s6-nc-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
				env.addToken(actor, "s6-nc-actor-token")
				errs := runStage6Race(t, 15*time.Second,
					func() error {
						_, err := UpdateOrganizationAudited(db, globalAdmin, OrganizationUpdateInput{
							Id: org.Id, Name: strPtr("S6 Name Create Renamed"),
						})
						return err
					},
					func() error {
						_, err := CreateOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "s6-nc-created"})
						return err
					},
				)
				if errs[0] != nil || errs[1] != nil {
					t.Fatalf("name/create race errors = %v", errs)
				}
				storedOrg := loadOrganization(t, db, org.Id)
				if storedOrg.Name != "S6 Name Create Renamed" || storedOrg.Status != model.OrganizationStatusEnabled {
					t.Fatalf("org = %+v", storedOrg)
				}
				if env.userCount("s6-nc-created") != 1 {
					t.Fatal("create did not persist user")
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", "s6-nc-actor-token"); got != 1 {
					t.Fatalf("actor token rows = %d, want preserved", got)
				}
				if got := len(env.auditRows(org.Id, "")); got != 2 {
					t.Fatalf("audit rows = %d, want 2", got)
				}
			})

			t.Run("re-enable vs create", func(t *testing.T) {
				org := env.createOrg("S6 Reenable Create", 0)
				actor := env.createUser("s6-rec-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
				if _, _, err := DisableOrganizationAudited(db, globalAdmin, org.Id); err != nil {
					t.Fatalf("baseline disable: %v", err)
				}
				env.addToken(actor, "s6-rec-actor-token")
				baselineAudits := len(env.auditRows(org.Id, ""))
				statusEnabled := model.OrganizationStatusEnabled
				errs := runStage6Race(t, 15*time.Second,
					func() error {
						_, err := UpdateOrganizationAudited(db, globalAdmin, OrganizationUpdateInput{
							Id: org.Id, Status: &statusEnabled, Name: strPtr("S6 Reenabled"),
						})
						return err
					},
					func() error {
						_, err := CreateOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "s6-rec-created"})
						return err
					},
				)
				updateErr, createErr := errs[0], errs[1]
				if updateErr != nil {
					t.Fatalf("re-enable error = %v", updateErr)
				}
				if createErr != nil && !errors.Is(createErr, ErrOrganizationDisabled) {
					t.Fatalf("create error = %v, want nil or ErrOrganizationDisabled", createErr)
				}
				storedOrg := loadOrganization(t, db, org.Id)
				if storedOrg.Status != model.OrganizationStatusEnabled || storedOrg.Name != "S6 Reenabled" {
					t.Fatalf("org = %+v", storedOrg)
				}
				wantCreated := int64(0)
				wantAuditDelta := 1
				if createErr == nil {
					wantCreated = 1
					wantAuditDelta = 2
				}
				if got := env.userCount("s6-rec-created"); got != wantCreated {
					t.Fatalf("created users = %d, want %d", got, wantCreated)
				}
				if got := len(env.auditRows(org.Id, "")); got != baselineAudits+wantAuditDelta {
					t.Fatalf("audit rows = %d, want %d", got, baselineAudits+wantAuditDelta)
				}
				updates := env.auditRows(org.Id, model.ServerAuditActionOrganizationUpdate)
				lastUpdate := updates[len(updates)-1]
				if !strings.Contains(lastUpdate.Context, "status=disabled->enabled") ||
					!strings.Contains(lastUpdate.Context, "name_changed=1") {
					t.Fatalf("re-enable context = %q", lastUpdate.Context)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", "s6-rec-actor-token"); got != 1 {
					t.Fatalf("actor token rows = %d, want preserved by re-enable", got)
				}
			})

			t.Run("seat limit vs create", func(t *testing.T) {
				org := env.createOrg("S6 Seat Create", 2)
				actor := env.createUser("s6-sc-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
				errs := runStage6Race(t, 15*time.Second,
					func() error {
						_, err := UpdateOrganizationAudited(db, globalAdmin, OrganizationUpdateInput{
							Id: org.Id, SeatLimit: intPtr(1),
						})
						return err
					},
					func() error {
						_, err := CreateOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "s6-sc-created"})
						return err
					},
				)
				updateErr, createErr := errs[0], errs[1]
				if updateErr != nil {
					t.Fatalf("seat limit update error = %v", updateErr)
				}
				if createErr != nil && !errors.Is(createErr, ErrOrgSeatLimitExceeded) {
					t.Fatalf("create error = %v, want nil or ErrOrgSeatLimitExceeded", createErr)
				}
				seats, err := countOrgSeats(db, org.Id)
				if err != nil {
					t.Fatal(err)
				}
				wantSeats := int64(1)
				wantCreateAudits := 0
				if createErr == nil {
					wantSeats = 2
					wantCreateAudits = 1
				}
				storedOrg := loadOrganization(t, db, org.Id)
				if storedOrg.SeatLimit != 1 || storedOrg.Status != model.OrganizationStatusEnabled {
					t.Fatalf("org = %+v", storedOrg)
				}
				if seats != wantSeats {
					t.Fatalf("persisted seats = %d, want %d", seats, wantSeats)
				}
				if got := env.userCount("s6-sc-created"); got != int64(wantCreateAudits) {
					t.Fatalf("created users = %d, want %d", got, wantCreateAudits)
				}
				if got := len(env.auditRows(org.Id, model.ServerAuditActionOrganizationUserCreate)); got != wantCreateAudits {
					t.Fatalf("create audits = %d, want %d", got, wantCreateAudits)
				}
				updates := env.auditRows(org.Id, model.ServerAuditActionOrganizationUpdate)
				if len(updates) != 1 || !strings.Contains(updates[0].Context, "seat_limit=2->1") {
					t.Fatalf("seat update audits = %+v", updates)
				}
				status, err := OrgLicenseStatusForScope(db, env.scope(org.Id))
				if err != nil || status.SeatsUsed != uint64(wantSeats) || status.SeatLimit != 1 {
					t.Fatalf("license projection seats = %+v err=%v", status, err)
				}
			})

			t.Run("seat limit vs enable", func(t *testing.T) {
				org := env.createOrg("S6 Seat Enable", 2)
				enabledMember := env.createUser("s6-se-enabled", model.RoleSelfService, org.Id, model.OrgRoleMember, enabled)
				disabledMember := env.createUser("s6-se-disabled", model.RoleSelfService, org.Id, model.OrgRoleMember, disabled)
				errs := runStage6Race(t, 15*time.Second,
					func() error {
						_, err := UpdateOrganizationAudited(db, globalAdmin, OrganizationUpdateInput{
							Id: org.Id, SeatLimit: intPtr(1),
						})
						return err
					},
					func() error {
						_, err := UpdateOrgUserStatusAudited(db, globalAdmin.Id, env.scope(org.Id), OrgUserStatusInput{
							Id: disabledMember.Id, Status: enabled,
						})
						return err
					},
				)
				updateErr, enableErr := errs[0], errs[1]
				if updateErr != nil {
					t.Fatalf("seat limit update error = %v", updateErr)
				}
				if enableErr != nil && !errors.Is(enableErr, ErrOrgSeatLimitExceeded) {
					t.Fatalf("enable error = %v, want nil or ErrOrgSeatLimitExceeded", enableErr)
				}
				seats, err := countOrgSeats(db, org.Id)
				if err != nil {
					t.Fatal(err)
				}
				wantSeats := int64(1)
				wantStatus := disabled
				if enableErr == nil {
					wantSeats = 2
					wantStatus = enabled
				}
				storedEnabled := loadUser(t, db, enabledMember.Id)
				if storedEnabled.Status != enabled {
					t.Fatalf("enabled member status = %d, want enabled", storedEnabled.Status)
				}
				stored := loadUser(t, db, disabledMember.Id)
				if stored.Status != wantStatus {
					t.Fatalf("target status = %d, want %d", stored.Status, wantStatus)
				}
				if seats != wantSeats {
					t.Fatalf("persisted seats = %d, want %d", seats, wantSeats)
				}
				storedOrg := loadOrganization(t, db, org.Id)
				if storedOrg.SeatLimit != 1 || storedOrg.Status != model.OrganizationStatusEnabled {
					t.Fatalf("org = %+v", storedOrg)
				}
				if got := len(env.auditRows(org.Id, model.ServerAuditActionOrganizationUserStatus)); (enableErr == nil) != (got == 1) {
					t.Fatalf("status audits = %d with enableErr=%v", got, enableErr)
				}
				if got := len(env.auditRows(org.Id, model.ServerAuditActionOrganizationUpdate)); got != 1 {
					t.Fatalf("seat update audits = %d, want 1", got)
				}
			})
		})
	}
}

func TestStage6OrgUserProfileRaceAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			org := env.createOrg("S6 Profile Race", 0)
			actor := env.createUser("s6-profile-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
			target := env.createUser("s6-profile-target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			env.addToken(target, "s6-profile-target-token")
			var shareGroup model.Group
			if err := db.Where("organization_id = ? AND type = ?", org.Id, model.GroupTypeShare).
				First(&shareGroup).Error; err != nil {
				t.Fatal(err)
			}
			scope := env.scope(org.Id)
			errs := runStage6Race(t, 15*time.Second,
				func() error {
					_, err := UpdateOrgUserAudited(db, actor.Id, scope, OrgUserUpdateInput{
						Id: target.Id, Nickname: strPtr("S6 Race Nick"), Remark: strPtr("S6 race remark"),
						GroupId: uintPtr(shareGroup.Id),
					})
					return err
				},
				func() error {
					_, err := UpdateOrgUserAudited(db, actor.Id, scope, OrgUserUpdateInput{
						Id: target.Id, Email: strPtr("s6-profile-race@example.com"),
					})
					return err
				},
			)
			if errs[0] != nil || errs[1] != nil {
				t.Fatalf("profile race errors = %v", errs)
			}
			stored := loadUser(t, db, target.Id)
			if stored.Nickname != "S6 Race Nick" || stored.Remark != "S6 race remark" ||
				stored.Email != "s6-profile-race@example.com" || stored.GroupId != shareGroup.Id {
				t.Fatalf("stored target lost concurrent fields: %+v", stored)
			}
			if stored.OrganizationId != org.Id || stored.OrgRole != model.OrgRoleMember ||
				stored.Role != model.RoleSelfService || stored.Status != model.COMMON_STATUS_ENABLE {
				t.Fatalf("stored target identity changed: %+v", stored)
			}
			audits := env.auditRows(org.Id, model.ServerAuditActionOrganizationUserUpdate)
			if len(audits) != 2 {
				t.Fatalf("update audits = %d, want 2", len(audits))
			}
			seenNickname, seenEmail := false, false
			for _, row := range audits {
				if row.ObjectId != uintString(target.Id) || row.OperatorUserId != actor.Id ||
					row.Result != model.ServerAuditResultSuccess {
					t.Fatalf("update audit = %+v", row)
				}
				if strings.Contains(row.Context, "nickname_changed=1") &&
					strings.Contains(row.Context, "remark_changed=1") &&
					strings.Contains(row.Context, "group_id=") {
					seenNickname = true
				}
				if strings.Contains(row.Context, "email_changed=1") {
					seenEmail = true
				}
			}
			if !seenNickname || !seenEmail {
				t.Fatalf("update audits missing distinct markers: %+v", audits)
			}
			if got := orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", "s6-profile-target-token"); got != 1 {
				t.Fatalf("target token rows = %d, want preserved", got)
			}
			if got := orgUsersCountRows(t, db, &model.User{}, "email = ?", "s6-profile-race@example.com"); got != 1 {
				t.Fatalf("email rows = %d, want unique 1", got)
			}
		})
	}
}

func TestStage6OrgPermissionRevocationRaceAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			enabled := model.COMMON_STATUS_ENABLE

			assertRevoked := func(t *testing.T, actor *model.User, org *model.Organization, newRole string,
				perm model.OrgPermission, retry func() error, checkState func()) {
				t.Helper()
				ctx, err := ResolveOrgContext(db, actor.Id, "", false)
				if err != nil || ctx.OrgRole != newRole || ctx.Scope.OrgId != org.Id || ctx.GlobalAdmin {
					t.Fatalf("resolved context = %+v err=%v, want role %q", ctx, err, newRole)
				}
				principal, err := ResolvePrincipal(db, actor.Id)
				if err != nil || principal.OrgRole != newRole || principal.Scope.OrgId != org.Id ||
					principal.GlobalStaff {
					t.Fatalf("resolved principal = %+v err=%v, want role %q", principal, err, newRole)
				}
				if model.HasOrgPermission(ctx.OrgRole, perm) {
					t.Fatalf("role %q unexpectedly holds %q", newRole, perm)
				}
				if err := retry(); !errors.Is(err, ErrOrgPermissionDenied) {
					t.Fatalf("next call error = %v, want ErrOrgPermissionDenied", err)
				}
				if audits := env.auditRows(org.Id, ""); len(audits) != 0 {
					t.Fatalf("queued denied request wrote audits: %+v", audits)
				}
				checkState()
			}

			t.Run("org admin demoted before create", func(t *testing.T) {
				org := env.createOrg("S6 Revoke Create", 0)
				actor := env.createUser("s6-rc-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
				newRole := model.OrgRoleMember
				scope := env.scope(org.Id)
				run := func() error {
					_, err := CreateOrgUserAudited(db, actor.Id, scope, OrgUserCreateInput{Username: "s6-rc-created"})
					return err
				}
				if err := queuedOrgRoleChange(t, env, actor, org, newRole, run); !errors.Is(err, ErrOrgPermissionDenied) {
					t.Fatalf("queued create error = %v, want ErrOrgPermissionDenied", err)
				}
				assertRevoked(t, actor, org, newRole, model.OrgPermissionUsersCreate, run, func() {
					if env.userCount("s6-rc-created") != 0 {
						t.Fatal("denied create wrote user")
					}
				})
			})

			t.Run("org admin demoted before delete", func(t *testing.T) {
				org := env.createOrg("S6 Revoke Delete", 0)
				actor := env.createUser("s6-rd-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
				target := env.createUser("s6-rd-target", model.RoleSelfService, org.Id, model.OrgRoleMember, enabled)
				newRole := model.OrgRoleMember
				scope := env.scope(org.Id)
				run := func() error {
					return DeleteOrgUserAudited(db, actor.Id, scope, OrgUserDeleteInput{Id: target.Id})
				}
				if err := queuedOrgRoleChange(t, env, actor, org, newRole, run); !errors.Is(err, ErrOrgPermissionDenied) {
					t.Fatalf("queued delete error = %v, want ErrOrgPermissionDenied", err)
				}
				assertRevoked(t, actor, org, newRole, model.OrgPermissionUsersDelete, run, func() {
					stored := loadUser(t, db, target.Id)
					if stored.Status != enabled || stored.OrganizationId != org.Id {
						t.Fatalf("denied delete changed target: %+v", stored)
					}
				})
			})

			t.Run("operator demoted before device group create", func(t *testing.T) {
				org := env.createOrg("S6 Revoke Group Create", 0)
				actor := env.createUser("s6-rgc-actor", model.RoleSelfService, org.Id, model.OrgRoleOperator, enabled)
				newRole := model.OrgRoleAuditor
				scope := env.scope(org.Id)
				run := func() error {
					return AllService.GroupService.DeviceGroupCreateInScope(scope, org.Id,
						&model.DeviceGroup{Name: "s6-rgc-group"}, actor)
				}
				if err := queuedOrgRoleChange(t, env, actor, org, newRole, run); !errors.Is(err, ErrOrgPermissionDenied) {
					t.Fatalf("queued device group create error = %v, want ErrOrgPermissionDenied", err)
				}
				assertRevoked(t, actor, org, newRole, model.OrgPermissionGroupsManage, run, func() {
					if got := orgUsersCountRows(t, db, &model.DeviceGroup{}, "name = ?", "s6-rgc-group"); got != 0 {
						t.Fatalf("denied device group create wrote %d rows", got)
					}
				})
			})

			t.Run("operator demoted before device group update", func(t *testing.T) {
				org := env.createOrg("S6 Revoke Group Update", 0)
				actor := env.createUser("s6-rgu-actor", model.RoleSelfService, org.Id, model.OrgRoleOperator, enabled)
				target := &model.DeviceGroup{OrganizationId: org.Id, Name: "s6-rgu-before"}
				if err := db.Create(target).Error; err != nil {
					t.Fatal(err)
				}
				newRole := model.OrgRoleAuditor
				scope := env.scope(org.Id)
				run := func() error {
					return AllService.GroupService.DeviceGroupUpdateInScope(scope,
						&model.DeviceGroup{IdModel: target.IdModel, Name: "s6-rgu-after"}, actor)
				}
				if err := queuedOrgRoleChange(t, env, actor, org, newRole, run); !errors.Is(err, ErrOrgPermissionDenied) {
					t.Fatalf("queued device group update error = %v, want ErrOrgPermissionDenied", err)
				}
				assertRevoked(t, actor, org, newRole, model.OrgPermissionGroupsManage, run, func() {
					var stored model.DeviceGroup
					if err := db.First(&stored, target.Id).Error; err != nil || stored.Name != "s6-rgu-before" {
						t.Fatalf("denied update changed target: %+v err=%v", stored, err)
					}
				})
			})

			t.Run("operator demoted before device group delete", func(t *testing.T) {
				org := env.createOrg("S6 Revoke Group Delete", 0)
				actor := env.createUser("s6-rgd-actor", model.RoleSelfService, org.Id, model.OrgRoleOperator, enabled)
				target := &model.DeviceGroup{OrganizationId: org.Id, Name: "s6-rgd-before"}
				if err := db.Create(target).Error; err != nil {
					t.Fatal(err)
				}
				newRole := model.OrgRoleAuditor
				scope := env.scope(org.Id)
				run := func() error {
					return AllService.GroupService.DeviceGroupDeleteInScope(scope, target.Id, actor)
				}
				if err := queuedOrgRoleChange(t, env, actor, org, newRole, run); !errors.Is(err, ErrOrgPermissionDenied) {
					t.Fatalf("queued device group delete error = %v, want ErrOrgPermissionDenied", err)
				}
				assertRevoked(t, actor, org, newRole, model.OrgPermissionGroupsManage, run, func() {
					if err := db.First(&model.DeviceGroup{}, target.Id).Error; err != nil {
						t.Fatalf("denied delete removed target: %v", err)
					}
				})
			})

			t.Run("operator demoted before peer assign", func(t *testing.T) {
				org := env.createOrg("S6 Revoke Peer Assign", 0)
				actor := env.createUser("s6-rpa-actor", model.RoleSelfService, org.Id, model.OrgRoleOperator, enabled)
				member := env.createUser("s6-rpa-member", model.RoleSelfService, org.Id, model.OrgRoleMember, enabled)
				guid := "s6-rpa-guid"
				peer := &model.Peer{
					Id: "s6-rpa-peer", Uuid: "s6-rpa-uuid", Guid: &guid, OrganizationId: org.Id,
					MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateNone,
				}
				if err := db.Create(peer).Error; err != nil {
					t.Fatal(err)
				}
				newRole := model.OrgRoleAuditor
				scope := env.scope(org.Id)
				run := func() error {
					_, err := AllService.PeerService.AssignDeviceInScope(scope, peer.RowId, &member.Id, nil, actor)
					return err
				}
				if err := queuedOrgRoleChange(t, env, actor, org, newRole, run); !errors.Is(err, ErrOrgPermissionDenied) {
					t.Fatalf("queued peer assign error = %v, want ErrOrgPermissionDenied", err)
				}
				assertRevoked(t, actor, org, newRole, model.OrgPermissionDevicesAssign, run, func() {
					stored := loadPeer(t, db, peer.RowId)
					if stored.UserId != 0 || stored.AssignmentState != model.PeerAssignmentStateNone {
						t.Fatalf("denied peer assign changed row: %+v", stored)
					}
				})
			})
		})
	}
}

func stage6EnsureUserGroupRuleTable(t *testing.T, db *gorm.DB) {
	t.Helper()
	if db.Migrator().HasTable(&model.UserGroupRule{}) {
		if err := db.Migrator().DropTable(&model.UserGroupRule{}); err != nil {
			t.Fatalf("drop user_group_rules: %v", err)
		}
	}
	if err := db.AutoMigrate(&model.UserGroupRule{}); err != nil {
		t.Fatalf("migrate user_group_rules: %v", err)
	}
}

func TestStage6OrgDeleteRaceAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			stage6EnsureUserGroupRuleTable(t, db)
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			defaultOrg := env.createOrg("S6 Delete Default", 0)
			globalAdmin := env.createUser("s6-del-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			var controlGroup model.Group
			if err := db.Where("organization_id = ? AND type = ?", defaultOrg.Id, model.GroupTypeDefault).
				First(&controlGroup).Error; err != nil {
				t.Fatal(err)
			}

			type deleteFixture struct {
				target    *model.Organization
				groupIDs  []uint
				controlDG *model.DeviceGroup
				rule      *model.UserGroupRule
				grant     *model.DeviceGroupGrant
			}
			seedFixture := func(name string, status int) deleteFixture {
				t.Helper()
				target := env.createOrg("S6 Delete "+name, 0)
				if err := db.Model(&model.Organization{}).Where("id = ?", target.Id).
					Update("status", status).Error; err != nil {
					t.Fatal(err)
				}
				var groups []model.Group
				if err := db.Where("organization_id = ?", target.Id).Order("id asc").Find(&groups).Error; err != nil {
					t.Fatal(err)
				}
				if len(groups) != 2 {
					t.Fatalf("%s target groups = %+v, want 2", name, groups)
				}
				groupIDs := []uint{groups[0].Id, groups[1].Id}
				rule := &model.UserGroupRule{FromGroupId: groups[0].Id, ToGroupId: controlGroup.Id}
				if err := db.Create(rule).Error; err != nil {
					t.Fatal(err)
				}
				dg := &model.DeviceGroup{OrganizationId: defaultOrg.Id, Name: "S6 Delete Control " + name}
				if err := db.Create(dg).Error; err != nil {
					t.Fatal(err)
				}
				grant := &model.DeviceGroupGrant{
					DeviceGroupId: dg.Id, GranteeType: model.GranteeTypeGroup, GranteeId: groups[0].Id,
				}
				if err := db.Create(grant).Error; err != nil {
					t.Fatal(err)
				}
				return deleteFixture{target: target, groupIDs: groupIDs, controlDG: dg, rule: rule, grant: grant}
			}
			assertNoOrphans := func(f deleteFixture) {
				t.Helper()
				if got := orgUsersCountRows(t, db, &model.Group{}, "organization_id = ?", f.target.Id); got != 0 {
					t.Fatalf("orphan groups = %d", got)
				}
				if got := orgUsersCountRows(t, db, &model.UserGroupRule{},
					"from_group_id IN ? OR to_group_id IN ?", f.groupIDs, f.groupIDs); got != 0 {
					t.Fatalf("orphan user group rules = %d", got)
				}
				if got := orgUsersCountRows(t, db, &model.DeviceGroupGrant{},
					"grantee_type = ? AND grantee_id IN ?", model.GranteeTypeGroup, f.groupIDs); got != 0 {
					t.Fatalf("orphan device group grants = %d", got)
				}
				if got := orgUsersCountRows(t, db, &model.Organization{}, "id = ?", defaultOrg.Id); got != 1 {
					t.Fatalf("default org rows = %d, want preserved", got)
				}
				if got := orgUsersCountRows(t, db, &model.Group{}, "id = ?", controlGroup.Id); got != 1 {
					t.Fatalf("control group rows = %d, want preserved", got)
				}
			}
			auditCount := func(f deleteFixture, action string) int64 {
				t.Helper()
				return orgUsersCountRows(t, db, &model.ServerAudit{}, "action = ? AND object_id = ?",
					action, uintString(f.target.Id))
			}

			t.Run("delete vs re-enable", func(t *testing.T) {
				f := seedFixture("Reenable", model.OrganizationStatusDisabled)
				statusEnabled := model.OrganizationStatusEnabled
				errs := runStage6Race(t, 15*time.Second,
					func() error { return DeleteOrganizationAudited(db, globalAdmin, f.target.Id) },
					func() error {
						_, err := UpdateOrganizationAudited(db, globalAdmin, OrganizationUpdateInput{
							Id: f.target.Id, Status: &statusEnabled,
						})
						return err
					},
				)
				deleteErr, updateErr := errs[0], errs[1]
				if deleteErr == nil {
					if !errors.Is(updateErr, gorm.ErrRecordNotFound) {
						t.Fatalf("re-enable after delete error = %v, want record not found", updateErr)
					}
					if got := orgUsersCountRows(t, db, &model.Organization{}, "id = ?", f.target.Id); got != 0 {
						t.Fatalf("org rows = %d, want deleted", got)
					}
					assertNoOrphans(f)
					if got := orgUsersCountRows(t, db, &model.ServerAudit{}, "action = ? AND organization_id = ?",
						model.ServerAuditActionOrganizationDelete, f.target.Id); got != 0 {
						t.Fatalf("delete audit scoped to org = %d, want org 0", got)
					}
					if got := auditCount(f, model.ServerAuditActionOrganizationDelete); got != 1 {
						t.Fatalf("delete audits = %d, want 1", got)
					}
					if got := auditCount(f, model.ServerAuditActionOrganizationUpdate); got != 0 {
						t.Fatalf("update audits = %d, want 0", got)
					}
				} else {
					if !errors.Is(deleteErr, ErrOrganizationDeleteEnabled) || updateErr != nil {
						t.Fatalf("re-enable won: delete=%v update=%v", deleteErr, updateErr)
					}
					storedOrg := loadOrganization(t, db, f.target.Id)
					if storedOrg.Status != model.OrganizationStatusEnabled {
						t.Fatalf("re-enabled org = %+v", storedOrg)
					}
					if got := orgUsersCountRows(t, db, &model.Group{}, "organization_id = ?", f.target.Id); got != 2 {
						t.Fatalf("re-enabled org groups = %d, want 2", got)
					}
					if got := auditCount(f, model.ServerAuditActionOrganizationDelete); got != 0 {
						t.Fatalf("delete audits = %d, want 0", got)
					}
					if got := auditCount(f, model.ServerAuditActionOrganizationUpdate); got != 1 {
						t.Fatalf("update audits = %d, want 1", got)
					}
				}
			})

			t.Run("delete vs create user", func(t *testing.T) {
				f := seedFixture("Create", model.OrganizationStatusDisabled)
				errs := runStage6Race(t, 15*time.Second,
					func() error { return DeleteOrganizationAudited(db, globalAdmin, f.target.Id) },
					func() error {
						_, err := CreateOrgUserAudited(db, globalAdmin.Id, env.scope(f.target.Id),
							OrgUserCreateInput{Username: "s6-del-created"})
						return err
					},
				)
				deleteErr, createErr := errs[0], errs[1]
				if deleteErr != nil {
					t.Fatalf("delete error = %v", deleteErr)
				}
				if !errors.Is(createErr, ErrOrganizationDisabled) && !errors.Is(createErr, ErrOrgContextDenied) {
					t.Fatalf("create error = %v, want disabled or context denial", createErr)
				}
				if got := env.userCount("s6-del-created"); got != 0 {
					t.Fatalf("created users = %d, want 0", got)
				}
				if got := orgUsersCountRows(t, db, &model.Organization{}, "id = ?", f.target.Id); got != 0 {
					t.Fatalf("org rows = %d, want deleted", got)
				}
				assertNoOrphans(f)
				if got := auditCount(f, model.ServerAuditActionOrganizationDelete); got != 1 {
					t.Fatalf("delete audits = %d, want 1", got)
				}
				if got := orgUsersCountRows(t, db, &model.ServerAudit{}, "action = ? AND organization_id = ?",
					model.ServerAuditActionOrganizationUserCreate, f.target.Id); got != 0 {
					t.Fatalf("create audits = %d, want 0", got)
				}
			})

			t.Run("delete vs create user group rule", func(t *testing.T) {
				target := env.createOrg("S6 Delete Rule Create", 0)
				disableOrganizationForDelete(t, db, target.Id)
				groups := organizationDeleteGroups(t, db, target.Id)
				if len(groups) != 2 {
					t.Fatalf("target groups = %+v, want 2", groups)
				}
				groupIDs := []uint{groups[0].Id, groups[1].Id}
				access := &AccessService{}
				errs := runStage6Race(t, 15*time.Second,
					func() error { return DeleteOrganizationAudited(db, globalAdmin, target.Id) },
					func() error {
						_, err := access.CreateUserGroupRule(groups[0].Id, groups[1].Id, globalAdmin)
						return err
					},
				)
				deleteErr, createErr := errs[0], errs[1]
				if deleteErr != nil {
					t.Fatalf("delete error = %v", deleteErr)
				}
				if createErr != nil && !errors.Is(createErr, gorm.ErrRecordNotFound) &&
					!errors.Is(createErr, ErrAccessRuleOrganizationInvalid) {
					t.Fatalf("rule create error = %v, want nil or rejection", createErr)
				}
				if got := orgUsersCountRows(t, db, &model.Organization{}, "id = ?", target.Id); got != 0 {
					t.Fatalf("org rows = %d, want deleted", got)
				}
				if got := orgUsersCountRows(t, db, &model.Group{}, "organization_id = ?", target.Id); got != 0 {
					t.Fatalf("orphan groups = %d", got)
				}
				if got := orgUsersCountRows(t, db, &model.UserGroupRule{},
					"from_group_id IN ? OR to_group_id IN ?", groupIDs, groupIDs); got != 0 {
					t.Fatalf("orphan user group rules = %d", got)
				}
				deleteAudits := orgUsersCountRows(t, db, &model.ServerAudit{},
					"action = ? AND organization_id = ? AND object_id = ?",
					model.ServerAuditActionOrganizationDelete, 0, uintString(target.Id))
				if deleteAudits != 1 {
					t.Fatalf("delete audits = %d, want 1", deleteAudits)
				}
				var deleteAudit model.ServerAudit
				if err := db.Where("action = ? AND organization_id = ? AND object_id = ?",
					model.ServerAuditActionOrganizationDelete, 0, uintString(target.Id)).
					First(&deleteAudit).Error; err != nil {
					t.Fatal(err)
				}
				wantRuleAudits := int64(0)
				wantContext := "cleared_users=0 deleted_groups=2 removed_rules=0 removed_grants=0"
				if createErr == nil {
					wantRuleAudits = 1
					wantContext = "cleared_users=0 deleted_groups=2 removed_rules=1 removed_grants=0"
				}
				if deleteAudit.Result != model.ServerAuditResultSuccess ||
					deleteAudit.Context != wantContext {
					t.Fatalf("delete audit = %+v, want context %q", deleteAudit, wantContext)
				}
				if got := orgUsersCountRows(t, db, &model.ServerAudit{},
					"action = ?", model.ServerAuditActionUserGroupRuleCreate); got != wantRuleAudits {
					t.Fatalf("rule create audits = %d, want %d", got, wantRuleAudits)
				}
				if wantRuleAudits == 1 {
					if got := orgUsersCountRows(t, db, &model.ServerAudit{},
						"action = ? AND organization_id = ?",
						model.ServerAuditActionUserGroupRuleCreate, target.Id); got != 1 {
						t.Fatalf("rule create audits scoped to target = %d, want 1", got)
					}
				}
			})

			t.Run("delete vs disable", func(t *testing.T) {
				f := seedFixture("Disable", model.OrganizationStatusEnabled)
				errs := runStage6Race(t, 15*time.Second,
					func() error {
						_, _, err := DisableOrganizationAudited(db, globalAdmin, f.target.Id)
						return err
					},
					func() error { return DeleteOrganizationAudited(db, globalAdmin, f.target.Id) },
				)
				disableErr, deleteErr := errs[0], errs[1]
				if disableErr != nil {
					t.Fatalf("disable error = %v", disableErr)
				}
				if deleteErr != nil && !errors.Is(deleteErr, ErrOrganizationDeleteEnabled) {
					t.Fatalf("delete error = %v, want nil or ErrOrganizationDeleteEnabled", deleteErr)
				}
				if deleteErr == nil {
					if got := orgUsersCountRows(t, db, &model.Organization{}, "id = ?", f.target.Id); got != 0 {
						t.Fatalf("org rows = %d, want deleted", got)
					}
					assertNoOrphans(f)
				} else {
					storedOrg := loadOrganization(t, db, f.target.Id)
					if storedOrg.Status != model.OrganizationStatusDisabled {
						t.Fatalf("org = %+v, want disabled", storedOrg)
					}
					if got := orgUsersCountRows(t, db, &model.Group{}, "organization_id = ?", f.target.Id); got != 2 {
						t.Fatalf("disabled org groups = %d, want 2", got)
					}
				}
				if got := orgUsersCountRows(t, db, &model.ServerAudit{}, "action = ? AND organization_id = ?",
					model.ServerAuditActionOrganizationDisable, f.target.Id); got != 1 {
					t.Fatalf("disable audits = %d, want 1", got)
				}
				wantDeleteAudits := int64(0)
				if deleteErr == nil {
					wantDeleteAudits = 1
				}
				if got := auditCount(f, model.ServerAuditActionOrganizationDelete); got != wantDeleteAudits {
					t.Fatalf("delete audits = %d, want %d", got, wantDeleteAudits)
				}
			})

			t.Run("concurrent delete", func(t *testing.T) {
				f := seedFixture("Double", model.OrganizationStatusDisabled)
				errs := runStage6Race(t, 15*time.Second,
					func() error { return DeleteOrganizationAudited(db, globalAdmin, f.target.Id) },
					func() error { return DeleteOrganizationAudited(db, globalAdmin, f.target.Id) },
				)
				success := 0
				for _, err := range errs {
					switch {
					case err == nil:
						success++
					case errors.Is(err, gorm.ErrRecordNotFound):
					default:
						t.Fatalf("double delete error = %v, want nil or record not found", err)
					}
				}
				if success != 1 {
					t.Fatalf("double delete successes = %d, want 1 (errors=%v)", success, errs)
				}
				if got := orgUsersCountRows(t, db, &model.Organization{}, "id = ?", f.target.Id); got != 0 {
					t.Fatalf("org rows = %d, want deleted", got)
				}
				assertNoOrphans(f)
				if got := auditCount(f, model.ServerAuditActionOrganizationDelete); got != 1 {
					t.Fatalf("delete audits = %d, want 1", got)
				}
			})
		})
	}
}

func loadOrganization(t *testing.T, db *gorm.DB, id uint) model.Organization {
	t.Helper()
	var org model.Organization
	if err := db.First(&org, id).Error; err != nil {
		t.Fatalf("load organization %d: %v", id, err)
	}
	return org
}
