package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/model"
)

func TestOrgUserConcurrencyAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			t.Run("seat race two creates", func(t *testing.T) {
				org := env.createOrg("Race Seat", 1)
				admin := env.createUser("race-seat-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				start := make(chan struct{})
				results := make(chan error, 2)
				var wg sync.WaitGroup
				for _, name := range []string{"race-seat-1", "race-seat-2"} {
					name := name
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						_, err := CreateOrgUserAudited(db, admin.Id, env.scope(org.Id), OrgUserCreateInput{Username: name})
						results <- err
					}()
				}
				close(start)
				wg.Wait()
				close(results)
				success, rejected := 0, 0
				for err := range results {
					switch {
					case err == nil:
						success++
					case errors.Is(err, ErrOrgSeatLimitExceeded):
						rejected++
					default:
						t.Fatalf("unexpected seat race error: %v", err)
					}
				}
				if success != 1 || rejected != 1 {
					t.Fatalf("seat race success=%d rejected=%d, want 1/1", success, rejected)
				}
				if seats := countOrgSeatsMust(t, db, org.Id); seats != 1 {
					t.Fatalf("seat race seats = %d, want 1", seats)
				}
			})

			t.Run("concurrent enable and create", func(t *testing.T) {
				org := env.createOrg("Enable Race", 2)
				admin := env.createUser("enable-race-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				env.createUser("enable-race-existing", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
				disabled := env.createUser("enable-race-disabled", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
				start := make(chan struct{})
				results := make(chan error, 2)
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					_, err := UpdateOrgUserStatusAudited(db, admin.Id, env.scope(org.Id), OrgUserStatusInput{
						Id: disabled.Id, Status: model.COMMON_STATUS_ENABLE,
					})
					results <- err
				}()
				go func() {
					defer wg.Done()
					<-start
					_, err := CreateOrgUserAudited(db, admin.Id, env.scope(org.Id), OrgUserCreateInput{Username: "enable-race-created"})
					results <- err
				}()
				close(start)
				wg.Wait()
				close(results)
				success, rejected := 0, 0
				for err := range results {
					switch {
					case err == nil:
						success++
					case errors.Is(err, ErrOrgSeatLimitExceeded):
						rejected++
					default:
						t.Fatalf("unexpected enable/create error: %v", err)
					}
				}
				if success != 1 || rejected != 1 || countOrgSeatsMust(t, db, org.Id) != 2 {
					t.Fatalf("enable/create success=%d rejected=%d seats=%d", success, rejected, countOrgSeatsMust(t, db, org.Id))
				}
			})

			t.Run("seat race with disable", func(t *testing.T) {
				org := env.createOrg("Disable Race", 1)
				admin := env.createUser("disable-race-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				enabled := env.createUser("disable-race-enabled", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				start := make(chan struct{})
				var wg sync.WaitGroup
				wg.Add(2)
				var disableErr, createErr error
				go func() {
					defer wg.Done()
					<-start
					_, disableErr = UpdateOrgUserStatusAudited(db, admin.Id, env.scope(org.Id), OrgUserStatusInput{
						Id: enabled.Id, Status: model.COMMON_STATUS_DISABLED,
					})
				}()
				go func() {
					defer wg.Done()
					<-start
					_, createErr = CreateOrgUserAudited(db, admin.Id, env.scope(org.Id), OrgUserCreateInput{Username: "disable-race-new"})
				}()
				close(start)
				wg.Wait()
				if disableErr != nil {
					t.Fatalf("disable in seat race failed: %v", disableErr)
				}
				var stored model.User
				if err := db.First(&stored, enabled.Id).Error; err != nil || stored.Status != model.COMMON_STATUS_DISABLED {
					t.Fatalf("disabled race target = %+v err=%v", stored, err)
				}
				if seats := countOrgSeatsMust(t, db, org.Id); seats > 1 {
					t.Fatalf("seat race with disable left %d seats, want at most 1", seats)
				}
				if createErr != nil && !errors.Is(createErr, ErrOrgSeatLimitExceeded) {
					t.Fatalf("seat race create error = %v", createErr)
				}
				if createErr == nil && env.userCount("disable-race-new") != 1 {
					t.Fatal("seat race create reported success without row")
				}
			})

			t.Run("last admin demote race", func(t *testing.T) {
				org := env.createOrg("Admin Race", 0)
				admin := env.createUser("admin-race-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				a := env.createUser("admin-race-a", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
				b := env.createUser("admin-race-b", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
				start := make(chan struct{})
				results := make(chan error, 2)
				var wg sync.WaitGroup
				for _, id := range []uint{a.Id, b.Id} {
					id := id
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						_, err := UpdateOrgUserAudited(db, admin.Id, env.scope(org.Id), OrgUserUpdateInput{
							Id: id, OrgRole: strPtr(model.OrgRoleMember),
						})
						results <- err
					}()
				}
				close(start)
				wg.Wait()
				close(results)
				success, rejected := 0, 0
				for err := range results {
					switch {
					case err == nil:
						success++
					case errors.Is(err, ErrOrgUserLastAdmin):
						rejected++
					default:
						t.Fatalf("unexpected last-admin demote error: %v", err)
					}
				}
				var active int64
				if err := db.Model(&model.User{}).
					Where("organization_id = ? AND role = ? AND org_role = ? AND status = ?",
						org.Id, model.RoleSelfService, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE).
					Count(&active).Error; err != nil {
					t.Fatal(err)
				}
				if success != 1 || rejected != 1 || active != 1 {
					t.Fatalf("demote race success=%d rejected=%d active=%d, want 1/1/1", success, rejected, active)
				}
			})

			t.Run("last admin disable delete race", func(t *testing.T) {
				org := env.createOrg("Admin Disable Race", 0)
				admin := env.createUser("admin-disable-race-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				a := env.createUser("admin-disable-race-a", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
				b := env.createUser("admin-disable-race-b", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
				start := make(chan struct{})
				results := make(chan error, 2)
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					_, err := UpdateOrgUserStatusAudited(db, admin.Id, env.scope(org.Id), OrgUserStatusInput{
						Id: a.Id, Status: model.COMMON_STATUS_DISABLED,
					})
					results <- err
				}()
				go func() {
					defer wg.Done()
					<-start
					err := DeleteOrgUserAudited(db, admin.Id, env.scope(org.Id), OrgUserDeleteInput{Id: b.Id})
					results <- err
				}()
				close(start)
				wg.Wait()
				close(results)
				success, rejected := 0, 0
				for err := range results {
					switch {
					case err == nil:
						success++
					case errors.Is(err, ErrOrgUserLastAdmin):
						rejected++
					default:
						t.Fatalf("unexpected disable/delete race error: %v", err)
					}
				}
				var active int64
				if err := db.Model(&model.User{}).
					Where("organization_id = ? AND role = ? AND org_role = ? AND status = ?",
						org.Id, model.RoleSelfService, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE).
					Count(&active).Error; err != nil {
					t.Fatal(err)
				}
				if success != 1 || rejected != 1 || active != 1 {
					t.Fatalf("disable/delete race success=%d rejected=%d active=%d, want 1/1/1", success, rejected, active)
				}
			})

			t.Run("transaction aware global users quota", func(t *testing.T) {
				org := env.createOrg("Quota Race", 0)
				admin := env.createUser("quota-race-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				env.createUser("quota-race-disabled", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
				total := uint64(countAllOrgUsers(t, db))
				env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: total + 1}
				if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
					t.Fatal(err)
				}
				defer func() {
					env.cfg.License.FreeQuotas = nil
					_ = env.svc.SetProfile(model.LicenseProfileOff, true)
				}()
				start := make(chan struct{})
				results := make(chan error, 2)
				var wg sync.WaitGroup
				for _, name := range []string{"quota-race-1", "quota-race-2"} {
					name := name
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						_, err := CreateOrgUserAudited(db, admin.Id, env.scope(org.Id), OrgUserCreateInput{Username: name})
						results <- err
					}()
				}
				close(start)
				wg.Wait()
				close(results)
				success, rejected := 0, 0
				for err := range results {
					switch {
					case err == nil:
						success++
					case errors.Is(err, ErrOrgUsersQuotaExceeded):
						rejected++
					default:
						t.Fatalf("unexpected quota race error: %v", err)
					}
				}
				if success != 1 || rejected != 1 {
					t.Fatalf("quota race success=%d rejected=%d, want 1/1", success, rejected)
				}
				if got := uint64(countAllOrgUsers(t, db)); got != total+1 {
					t.Fatalf("quota race users = %d, want %d", got, total+1)
				}
			})

			t.Run("token revocation rollback on audit failure", func(t *testing.T) {
				org := env.createOrg("Rollback Race", 0)
				admin := env.createUser("rollback-race-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				target := env.createUser("rollback-race-target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				env.addToken(target, "rollback-race-token")
				const callbackName = "test:org_user_rollback_audit"
				if err := db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
					if tx.Statement.Table == "server_audits" {
						tx.AddError(errors.New("audit unavailable"))
					}
				}); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Callback().Create().Remove(callbackName) }()
				if _, err := UpdateOrgUserStatusAudited(db, admin.Id, env.scope(org.Id), OrgUserStatusInput{
					Id: target.Id, Status: model.COMMON_STATUS_DISABLED,
				}); err == nil {
					t.Fatal("status disable succeeded despite audit failure")
				}
				if err := DeleteOrgUserAudited(db, admin.Id, env.scope(org.Id), OrgUserDeleteInput{Id: target.Id}); err == nil {
					t.Fatal("delete succeeded despite audit failure")
				}
				if _, err := ResetOrgUserPasswordAudited(db, admin.Id, env.scope(org.Id), OrgUserPasswordInput{
					Id: target.Id, Password: "rollback-password",
				}); err == nil {
					t.Fatal("password reset succeeded despite audit failure")
				}
				var stored model.User
				if err := db.First(&stored, target.Id).Error; err != nil || stored.Status != model.COMMON_STATUS_ENABLE {
					t.Fatalf("rollback target = %+v err=%v", stored, err)
				}
				if orgUsersCountRows(t, db, &model.UserToken{}, "token = ?", "rollback-race-token") != 1 {
					t.Fatal("audit failure did not roll back token revocation")
				}
				if len(env.auditRows(org.Id, "")) != 0 {
					t.Fatal("audit failure persisted audit rows")
				}
			})

			t.Run("login versus organization disable", func(t *testing.T) {
				if err := db.AutoMigrate(&model.LoginLog{}); err != nil {
					t.Fatalf("migrate login logs: %v", err)
				}
				previousJwt := Jwt
				Jwt = jwt.NewJwt("stage4-login-race", time.Hour)
				t.Cleanup(func() { Jwt = previousJwt })
				org := env.createOrg("Login Disable Race "+spec.name, 0)
				admin := env.createUser("login-disable-admin-"+spec.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				member := env.createUser("login-disable-member-"+spec.name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

				entered := make(chan struct{})
				releaseCh := make(chan struct{})
				var enteredOnce, releaseOnce sync.Once
				unlock := func() { releaseOnce.Do(func() { close(releaseCh) }) }
				defer unlock()
				const callbackName = "test:stage4_pause_login_token_insert"
				err := db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
					table := tx.Statement.Table
					if tx.Statement.Schema != nil {
						table = tx.Statement.Schema.Table
					}
					if table != "user_tokens" {
						return
					}
					enteredOnce.Do(func() {
						close(entered)
						<-releaseCh
					})
				})
				if err != nil {
					t.Fatalf("register login pause callback: %v", err)
				}
				t.Cleanup(func() { _ = db.Callback().Create().Remove(callbackName) })

				type loginOutcome struct {
					token *model.UserToken
					err   error
				}
				loginDone := make(chan loginOutcome, 1)
				go func() {
					token, challenge, err := AllService.UserService.BeginLogin(member, &model.LoginLog{
						Client: model.LoginLogClientApp, Type: model.LoginLogTypeAccount,
					})
					if err == nil && challenge != "" {
						err = errors.New("unexpected MFA challenge")
					}
					loginDone <- loginOutcome{token: token, err: err}
				}()
				waitRaceClosed(t, entered, "login token insert pause")

				disableDone := make(chan error, 1)
				go func() {
					_, _, err := DisableOrganizationAudited(db, admin, org.Id)
					disableDone <- err
				}()
				assertRaceDidNotComplete(t, disableDone, "organization disable")

				unlock()
				var login loginOutcome
				select {
				case login = <-loginDone:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for login")
				}
				if login.err != nil {
					t.Fatalf("login during disable failed: %v", login.err)
				}
				if login.token == nil || login.token.Id == 0 {
					t.Fatalf("login during disable returned no token: %+v", login.token)
				}
				if err := waitRaceDone(t, disableDone, "organization disable"); err != nil {
					t.Fatalf("disable racing login failed: %v", err)
				}
				var storedOrg model.Organization
				if err := db.First(&storedOrg, org.Id).Error; err != nil ||
					storedOrg.Status != model.OrganizationStatusDisabled {
					t.Fatalf("organization after login race = %+v err=%v, want disabled", storedOrg, err)
				}
				var tokenCount int64
				if err := db.Model(&model.UserToken{}).Where("user_id = ?", member.Id).
					Count(&tokenCount).Error; err != nil || tokenCount != 0 {
					t.Fatalf("member tokens after login/disable race = %d err=%v, want 0", tokenCount, err)
				}
				if _, err := UpdateOrganizationAudited(db, admin, OrganizationUpdateInput{
					Id: org.Id, Status: intPtr(model.OrganizationStatusEnabled),
				}); err != nil {
					t.Fatalf("re-enable organization: %v", err)
				}
				user, ut, err := AllService.UserService.InfoByAccessTokenChecked(
					context.Background(), login.token.Token)
				if err != nil || ut.Id != 0 || user.Id != 0 {
					t.Fatalf("old token after re-enable = user %+v token %+v err=%v, want rejected",
						user, ut, err)
				}
			})
		})
	}
}

func TestOrgUserTargetPromotionRaceAcrossEngines(t *testing.T) {
	forEachExternalOrgUsersEngine(t, "SQLite serializes writers; row-lock deadlock race requires MySQL/PostgreSQL", func(t *testing.T, name string, db *gorm.DB) {
		sqlDB, err := db.DB()
		testNoErr(t, err, "promotion race db handle")
		sqlDB.SetMaxOpenConns(2)
		env := newOrgUsersServiceEnv(t, db)
		env.cfg.App.OrganizationsEnabled = true
		org := env.createOrg("Promotion Race "+name, 0)
		target := env.createUser("promotion-race-target-"+name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		actor := env.createUser("promotion-race-actor-"+name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		testRequire(t, target.Id < actor.Id, "fixture ids target=%d must be below actor=%d", target.Id, actor.Id)
		precheckPause := pauseOrgUserTargetPrecheck(t, db, target.Id)
		adminRowsPause := pauseAbQuery(t, db, "test:promotion_race_admin_rows_pause", func(tx *gorm.DB) uint {
			if lockTestTable(tx) == "users" && lockTestLocksUpdate(tx) && len(tx.Statement.Vars) == 3 && fmt.Sprint(tx.Statement.Vars[0]) == fmt.Sprint(org.Id) {
				return org.Id
			}
			return 0
		})
		t.Cleanup(func() { precheckPause.release(); adminRowsPause.release() })
		deleteDone := make(chan error, 1)
		go func() {
			deleteDone <- DeleteOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: target.Id})
		}()
		waitAbPause(t, precheckPause, deleteDone, "organization target precheck")
		empty := ""
		testNoErr(t, AllService.UserService.UpdateAdmin(&model.User{IdModel: target.IdModel, Role: model.RoleAdmin}, &empty, &empty, &empty), "promote target")
		precheckPause.release()
		waitAbPause(t, adminRowsPause, deleteDone, "organization admin rows lock")
		holderDone := make(chan error, 1)
		go func() {
			holderDone <- AllService.UserService.UpdateAdmin(&model.User{IdModel: target.IdModel, Role: model.RoleAdmin}, &empty, &empty, &empty)
		}()
		assertRaceDidNotComplete(t, holderDone, "parallel lockAccountMutation")
		adminRowsPause.release()
		mutationErr := waitRaceDone(t, deleteDone, "organization mutation")
		testRequire(t, errors.Is(mutationErr, gorm.ErrRecordNotFound), "promotion race mutation error = %v, want gorm.ErrRecordNotFound", mutationErr)
		testNoErr(t, waitRaceDone(t, holderDone, "parallel lockAccountMutation"), "parallel lockAccountMutation")
	})
}

func TestOrgUserProvisioningConcurrencyAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			defaultOrg := env.createOrg("Provisioning Default", 1)

			start := make(chan struct{})
			results := make(chan error, 2)
			var wg sync.WaitGroup
			for _, name := range []string{"provision-race-1", "provision-race-2"} {
				name := name
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, err := ProvisionDefaultOrgUser(db, DefaultOrgUserProvisionInput{Username: name})
					results <- err
				}()
			}
			close(start)
			wg.Wait()
			close(results)
			success, rejected := 0, 0
			for err := range results {
				switch {
				case err == nil:
					success++
				case errors.Is(err, ErrOrgSeatLimitExceeded):
					rejected++
				default:
					t.Fatalf("unexpected provisioning seat race error: %v", err)
				}
			}
			if success != 1 || rejected != 1 || countOrgSeatsMust(t, db, defaultOrg.Id) != 1 {
				t.Fatalf("provisioning seat race success=%d rejected=%d seats=%d", success, rejected, countOrgSeatsMust(t, db, defaultOrg.Id))
			}

			if err := db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).Update("seat_limit", 0).Error; err != nil {
				t.Fatal(err)
			}
			total := uint64(countAllOrgUsers(t, db))
			env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: total + 1}
			if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
				t.Fatal(err)
			}
			defer func() {
				env.cfg.License.FreeQuotas = nil
				_ = env.svc.SetProfile(model.LicenseProfileOff, true)
			}()
			start = make(chan struct{})
			results = make(chan error, 2)
			wg = sync.WaitGroup{}
			for _, name := range []string{"provision-quota-1", "provision-quota-2"} {
				name := name
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, err := ProvisionDefaultOrgUser(db, DefaultOrgUserProvisionInput{Username: name})
					results <- err
				}()
			}
			close(start)
			wg.Wait()
			close(results)
			success, rejected = 0, 0
			for err := range results {
				switch {
				case err == nil:
					success++
				case errors.Is(err, ErrOrgUsersQuotaExceeded):
					rejected++
				default:
					t.Fatalf("unexpected provisioning quota race error: %v", err)
				}
			}
			if success != 1 || rejected != 1 || uint64(countAllOrgUsers(t, db)) != total+1 {
				t.Fatalf("provisioning quota race success=%d rejected=%d users=%d want %d", success, rejected, countAllOrgUsers(t, db), total+1)
			}
		})
	}
}

func TestOrgUserQueuedActorRevalidation(t *testing.T) {
	env := newOrgUsersFileEnv(t)
	env.cfg.App.OrganizationsEnabled = true
	org := env.createOrg("Actor Check", 0)
	actor := env.createUser("queued-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	otherAdmin := env.createUser("queued-other-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	target := env.createUser("queued-target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

	lockHeld := make(chan struct{})
	release := make(chan struct{})
	released := make(chan struct{})
	go func() {
		defer close(released)
		_ = env.db.Transaction(func(tx *gorm.DB) error {
			var locked model.Organization
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, org.Id).Error; err != nil {
				t.Errorf("lock organization: %v", err)
				return err
			}
			if err := tx.Model(&model.User{}).Where("id = ?", actor.Id).Update("org_role", model.OrgRoleMember).Error; err != nil {
				t.Errorf("demote queued actor: %v", err)
				return err
			}
			close(lockHeld)
			<-release
			return nil
		})
	}()
	<-lockHeld
	result := make(chan error, 1)
	go func() {
		_, err := UpdateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserUpdateInput{
			Id: target.Id, Email: strPtr("blocked@example.com"),
		})
		result <- err
	}()
	time.Sleep(150 * time.Millisecond)
	close(release)
	<-released
	if err := <-result; !errors.Is(err, ErrOrgContextDenied) {
		t.Fatalf("queued actor revalidation error = %v, want ErrOrgContextDenied", err)
	}
	var stored model.User
	if err := env.db.First(&stored, target.Id).Error; err != nil || stored.Email != "" {
		t.Fatalf("queued denied mutation changed target: %+v err=%v", stored, err)
	}
	if len(env.auditRows(org.Id, "")) != 0 {
		t.Fatal("queued denied mutation wrote audit")
	}

	// A disabled actor is similarly rejected even with a fresh valid target.
	actor2 := env.createUser("queued-disabled-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	if err := env.db.Model(&model.User{}).Where("id = ?", actor2.Id).Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateOrgUserAudited(env.db, actor2.Id, env.scope(org.Id), OrgUserUpdateInput{
		Id: target.Id, Email: strPtr("blocked2@example.com"),
	}); !errors.Is(err, ErrOrgContextDenied) {
		t.Fatalf("disabled actor revalidation error = %v", err)
	}
	_ = otherAdmin
}

func TestOrgUserGlobalQuotaSingleConnectionNoDeadlock(t *testing.T) {
	env := newOrgUsersServiceEnv(t, openOrgUsersSQLite(t, ":memory:", 1))
	env.cfg.App.OrganizationsEnabled = true
	org := env.createOrg("Single Conn", 0)
	admin := env.createUser("single-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	before := uint64(countAllOrgUsers(t, env.db))
	env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: before}
	if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := CreateOrgUserAudited(env.db, admin.Id, env.scope(org.Id), OrgUserCreateInput{Username: "single-over"})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrOrgUsersQuotaExceeded) {
			t.Fatalf("single connection quota error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("global quota check deadlocked on single-connection SQLite")
	}
	if err := env.svc.SetProfile(model.LicenseProfileOff, true); err != nil {
		t.Fatal(err)
	}
}
