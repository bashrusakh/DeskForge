package service

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func p2SeedGuard(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Where("name = ?", model.MutationGuardGlobal).
		FirstOrCreate(&model.MutationGuard{Name: model.MutationGuardGlobal}).Error; err != nil {
		t.Fatalf("seed global mutation guard: %v", err)
	}
}

func p2SetEnforcedProfile(t *testing.T, env *orgUsersServiceEnv, quotas map[string]uint64) {
	t.Helper()
	env.cfg.License.FreeQuotas = quotas
	if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatalf("enable enforced profile: %v", err)
	}
	t.Cleanup(func() {
		env.cfg.License.FreeQuotas = nil
		_ = env.svc.SetProfile(model.LicenseProfileOff, true)
	})
}

func p2CountUsers(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.User{}).Count(&count).Error; err != nil {
		t.Fatalf("count users: %v", err)
	}
	return count
}

func p2CountAddressBooks(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.AddressBook{}).Count(&count).Error; err != nil {
		t.Fatalf("count address books: %v", err)
	}
	return count
}

func p2CountAudits(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.ServerAudit{}).Count(&count).Error; err != nil {
		t.Fatalf("count server audits: %v", err)
	}
	return count
}

func p2WaitBlockedByGuard(t *testing.T, tx *gorm.DB, run func() error) {
	t.Helper()
	defer func() { _ = tx.Rollback() }()
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		close(started)
		result <- run()
	}()
	<-started
	time.Sleep(200 * time.Millisecond)
	select {
	case err := <-result:
		t.Fatalf("operation completed while the global guard row was held FOR UPDATE: %v", err)
	default:
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("release global guard: %v", err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("guarded operation after guard release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("guarded operation did not resume after guard release")
	}
}

func TestP2MutationGuardOverlockingAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)

			t.Run("profile off does not require the global guard row", func(t *testing.T) {
				if err := db.Where("name = ?", model.MutationGuardGlobal).Delete(&model.MutationGuard{}).Error; err != nil {
					t.Fatalf("delete global guard row: %v", err)
				}
				defer p2SeedGuard(t, db)

				if err := AllService.UserService.Create(&model.User{Username: "p2-off-user"}); err != nil {
					t.Fatalf("unenforced user create required the global guard: %v", err)
				}
				if err := AllService.AddressBookService.Create(&model.AddressBook{Id: "p2-off-ab", UserId: 1}); err != nil {
					t.Fatalf("unenforced address book create required the global guard: %v", err)
				}
			})

			t.Run("enforced mutation fails closed when the guard row is absent", func(t *testing.T) {
				p2SetEnforcedProfile(t, env, map[string]uint64{
					model.LicenseQuotaUsers:              100,
					model.LicenseQuotaAddressBookEntries: 100,
				})
				if err := db.Where("name = ?", model.MutationGuardGlobal).Delete(&model.MutationGuard{}).Error; err != nil {
					t.Fatalf("delete global guard row: %v", err)
				}
				defer p2SeedGuard(t, db)
				before := p2CountUsers(t, db)
				err := AllService.UserService.Create(&model.User{Username: "p2-missing-row-user"})
				if !errors.Is(err, ErrMutationGuardUnavailable) {
					t.Fatalf("enforced create with missing guard row error = %v, want ErrMutationGuardUnavailable", err)
				}
				if p2CountUsers(t, db) != before {
					t.Fatal("missing guard row still created a user")
				}
				abBefore := p2CountAddressBooks(t, db)
				err = AllService.AddressBookService.Create(&model.AddressBook{Id: "p2-missing-row-ab", UserId: 1})
				if !errors.Is(err, ErrMutationGuardUnavailable) {
					t.Fatalf("enforced address book create with missing guard row error = %v, want ErrMutationGuardUnavailable", err)
				}
				if p2CountAddressBooks(t, db) != abBefore {
					t.Fatal("missing guard row still created an address book entry")
				}
			})

			t.Run("enforced mutation fails closed when the guard table is absent", func(t *testing.T) {
				p2SetEnforcedProfile(t, env, map[string]uint64{model.LicenseQuotaUsers: 100})
				if err := db.Migrator().DropTable(&model.MutationGuard{}); err != nil {
					t.Fatalf("drop mutation_guards: %v", err)
				}
				t.Cleanup(func() {
					if err := db.AutoMigrate(&model.MutationGuard{}); err != nil {
						t.Errorf("restore mutation_guards: %v", err)
					}
					p2SeedGuard(t, db)
				})
				before := p2CountUsers(t, db)
				err := AllService.UserService.Create(&model.User{Username: "p2-missing-table-user"})
				if !errors.Is(err, ErrMutationGuardUnavailable) {
					t.Fatalf("enforced create with missing guard table error = %v, want ErrMutationGuardUnavailable", err)
				}
				if p2CountUsers(t, db) != before {
					t.Fatal("missing guard table still created a user")
				}
			})

			t.Run("row-locking engines serialize on the guard only when enforced", func(t *testing.T) {
				if spec.name == "sqlite" {
					t.Skip("SQLite ignores row-level locking; missing row/table checks cover fail-closed behavior")
				}
				// Unenforced mutation does not wait on the held guard row.
				tx := db.Begin()
				if tx.Error != nil {
					t.Fatalf("begin guard lock: %v", tx.Error)
				}
				if err := LockMutationGuardGlobal(tx); err != nil {
					t.Fatalf("lock global guard: %v", err)
				}
				done := make(chan error, 1)
				go func() {
					done <- AllService.UserService.Create(&model.User{Username: "p2-concurrent-off"})
				}()
				select {
				case err := <-done:
					if err != nil {
						t.Fatalf("unenforced create while guard held: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("unenforced create blocked on the globally held guard row")
				}
				if err := tx.Rollback().Error; err != nil {
					t.Fatalf("rollback guard lock: %v", err)
				}

				// Enforced mutation waits on the held guard row and completes after release.
				p2SetEnforcedProfile(t, env, map[string]uint64{model.LicenseQuotaUsers: 100})
				tx = db.Begin()
				if tx.Error != nil {
					t.Fatalf("begin guard lock: %v", tx.Error)
				}
				if err := LockMutationGuardGlobal(tx); err != nil {
					t.Fatalf("lock global guard: %v", err)
				}
				p2WaitBlockedByGuard(t, tx, func() error {
					return AllService.UserService.Create(&model.User{Username: "p2-concurrent-on"})
				})
			})
		})
	}
}

func TestP2OrganizationGuardHelpersAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			org := env.createOrg("P2 Guard Org", 0)

			if err := db.Transaction(func(tx *gorm.DB) error {
				got, err := LockOrganizationForUpdate(tx, org.Id)
				if err != nil || got.Id != org.Id || got.Status != model.OrganizationStatusEnabled {
					return fmt.Errorf("update lock org=%+v err=%v", got, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Transaction(func(tx *gorm.DB) error {
				if _, err := LockOrganizationForUpdate(tx, 999999); !errors.Is(err, gorm.ErrRecordNotFound) {
					return fmt.Errorf("missing update lock error = %v, want not found", err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Transaction(func(tx *gorm.DB) error {
				got, err := LockOrganizationForShare(tx, org.Id)
				if err != nil || got.Id != org.Id {
					return fmt.Errorf("share lock org=%+v err=%v", got, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Transaction(func(tx *gorm.DB) error {
				if _, err := LockOrganizationForShare(tx, 999999); !errors.Is(err, ErrOrgContextDenied) {
					return fmt.Errorf("missing share lock error = %v, want ErrOrgContextDenied", err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			// SHARE re-checks the actual row and fails closed when disabled.
			if err := db.Model(&model.Organization{}).Where("id = ?", org.Id).
				Update("status", model.OrganizationStatusDisabled).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Transaction(func(tx *gorm.DB) error {
				if _, err := LockOrganizationForShare(tx, org.Id); !errors.Is(err, ErrOrganizationDisabled) {
					return fmt.Errorf("disabled share lock error = %v, want ErrOrganizationDisabled", err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			// SHARE operations serialize with an organization UPDATE (disable).
			if err := db.Model(&model.Organization{}).Where("id = ?", org.Id).
				Update("status", model.OrganizationStatusEnabled).Error; err != nil {
				t.Fatal(err)
			}
			locked := make(chan struct{})
			release := make(chan struct{})
			holder := make(chan error, 1)
			go func() {
				holder <- db.Transaction(func(tx *gorm.DB) error {
					if _, err := LockOrganizationForUpdate(tx, org.Id); err != nil {
						return err
					}
					close(locked)
					<-release
					return nil
				})
			}()
			<-locked
			acquired := make(chan error, 1)
			go func() {
				acquired <- db.Transaction(func(tx *gorm.DB) error {
					_, err := LockOrganizationForShare(tx, org.Id)
					return err
				})
			}()
			time.Sleep(200 * time.Millisecond)
			select {
			case err := <-acquired:
				close(release)
				<-holder
				t.Fatalf("organization SHARE completed while UPDATE held the row: %v", err)
			default:
			}
			close(release)
			if err := <-holder; err != nil {
				t.Fatalf("release organization lock: %v", err)
			}
			select {
			case err := <-acquired:
				if err != nil {
					t.Fatalf("organization SHARE after release: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("organization SHARE did not resume after release")
			}
		})
	}
}

func TestP2QuotaRacesAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true

			t.Run("global users quota race", func(t *testing.T) {
				before := p2CountUsers(t, db)
				p2SetEnforcedProfile(t, env, map[string]uint64{model.LicenseQuotaUsers: uint64(before) + 1})
				start := make(chan struct{})
				results := make(chan error, 2)
				var wg sync.WaitGroup
				for _, name := range []string{"p2-quota-user-1", "p2-quota-user-2"} {
					name := name
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						results <- AllService.UserService.Create(&model.User{Username: name, Role: model.RoleOperator})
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
					case IsEntitlementError(err):
						rejected++
					default:
						t.Fatalf("unexpected users quota race error: %v", err)
					}
				}
				if success != 1 || rejected != 1 || p2CountUsers(t, db) != before+1 {
					t.Fatalf("users quota race success=%d rejected=%d users=%d want %d", success, rejected, p2CountUsers(t, db), before+1)
				}
			})

			t.Run("address book batch quota all or nothing", func(t *testing.T) {
				before := p2CountAddressBooks(t, db)
				p2SetEnforcedProfile(t, env, map[string]uint64{model.LicenseQuotaAddressBookEntries: uint64(before) + 1})
				_, _, err := AllService.AddressBookService.CreateBatch([]*model.AddressBook{
					{Id: "p2-batch-over-1", UserId: 1},
					{Id: "p2-batch-over-2", UserId: 1},
				})
				if !IsEntitlementError(err) {
					t.Fatalf("over-quota batch error = %v, want quota rejection", err)
				}
				if p2CountAddressBooks(t, db) != before {
					t.Fatalf("over-quota batch wrote %d rows, want none", p2CountAddressBooks(t, db)-before)
				}

				start := make(chan struct{})
				results := make(chan error, 2)
				var wg sync.WaitGroup
				for i := 0; i < 2; i++ {
					i := i
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						_, _, err := AllService.AddressBookService.CreateBatch([]*model.AddressBook{
							{Id: fmt.Sprintf("p2-batch-race-%d", i), UserId: 1},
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
					case IsEntitlementError(err):
						rejected++
					default:
						t.Fatalf("unexpected batch quota race error: %v", err)
					}
				}
				if success != 1 || rejected != 1 || p2CountAddressBooks(t, db) != before+1 {
					t.Fatalf("batch quota race success=%d rejected=%d count=%d want %d", success, rejected, p2CountAddressBooks(t, db), before+1)
				}
			})

			t.Run("organization seat race", func(t *testing.T) {
				org := env.createOrg("P2 Seat Race", 1)
				admin := env.createUser("p2-seat-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				start := make(chan struct{})
				results := make(chan error, 2)
				var wg sync.WaitGroup
				for _, name := range []string{"p2-seat-1", "p2-seat-2"} {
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
				if success != 1 || rejected != 1 || countOrgSeatsMust(t, db, org.Id) != 1 {
					t.Fatalf("seat race success=%d rejected=%d seats=%d", success, rejected, countOrgSeatsMust(t, db, org.Id))
				}
			})
		})
	}
}

func TestP2SingleConnectionNoDeadlock(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	env.cfg.App.OrganizationsEnabled = true
	env.createUser("p2-single-existing", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	before := p2CountUsers(t, env.db)
	env.cfg.License.FreeQuotas = map[string]uint64{
		model.LicenseQuotaUsers:              uint64(before),
		model.LicenseQuotaAddressBookEntries: 1,
	}
	if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		env.cfg.License.FreeQuotas = nil
		_ = env.svc.SetProfile(model.LicenseProfileOff, true)
	})

	runWithTimeout := func(name string, run func() error) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- run() }()
		select {
		case err := <-done:
			if !IsEntitlementError(err) {
				t.Fatalf("%s error = %v, want quota rejection", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s deadlocked on a single-connection SQLite pool", name)
		}
	}
	runWithTimeout("legacy user create", func() error {
		return AllService.UserService.Create(&model.User{Username: "p2-single-user", Role: model.RoleOperator})
	})
	runWithTimeout("address book batch", func() error {
		_, _, err := AllService.AddressBookService.CreateBatch([]*model.AddressBook{
			{Id: "p2-single-ab-1", UserId: 1},
			{Id: "p2-single-ab-2", UserId: 1},
		})
		return err
	})
	if p2CountAddressBooks(t, env.db) != 0 {
		t.Fatal("over-quota single-connection batch wrote rows")
	}
}

func TestP2AdminInvariantAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true

			t.Run("global last admin concurrent demotions", func(t *testing.T) {
				a := env.createUser("p2-global-admin-a", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				b := env.createUser("p2-global-admin-b", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				empty := ""
				start := make(chan struct{})
				results := make(chan error, 2)
				var wg sync.WaitGroup
				for _, id := range []uint{a.Id, b.Id} {
					id := id
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						results <- AllService.UserService.UpdateAdmin(
							&model.User{IdModel: model.IdModel{Id: id}, Role: model.RoleSelfService}, &empty, &empty, &empty)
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
					case strings.Contains(err.Error(), "last active admin"):
						rejected++
					default:
						t.Fatalf("unexpected global last-admin error: %v", err)
					}
				}
				var active int64
				if err := db.Model(&model.User{}).Where("role = ? AND status = ?", model.RoleAdmin, model.COMMON_STATUS_ENABLE).Count(&active).Error; err != nil {
					t.Fatal(err)
				}
				if success != 1 || rejected != 1 || active != 1 {
					t.Fatalf("global last-admin race success=%d rejected=%d active=%d", success, rejected, active)
				}
			})

			t.Run("no all-row FOR UPDATE admin enumeration", func(t *testing.T) {
				a := env.createUser("p2-enum-admin-a", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				env.createUser("p2-enum-admin-b", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				var lockingUsersSQL []string
				const cbName = "test:p2_record_admin_locking_queries"
				if err := db.Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
					if tx.Statement == nil || tx.Statement.Table != "users" {
						return
					}
					if _, ok := tx.Statement.Clauses["FOR"]; ok {
						lockingUsersSQL = append(lockingUsersSQL, strings.ToLower(tx.Statement.SQL.String()))
					}
				}); err != nil {
					t.Fatal(err)
				}
				if err := AllService.UserService.UpdateStatus(a.Id, model.COMMON_STATUS_DISABLED); err != nil {
					_ = db.Callback().Query().Remove(cbName)
					t.Fatalf("disable admin: %v", err)
				}
				if err := db.Callback().Query().Remove(cbName); err != nil {
					t.Fatal(err)
				}
				if len(lockingUsersSQL) == 0 {
					t.Fatal("expected a single-row target FOR UPDATE lock on users")
				}
				for _, sql := range lockingUsersSQL {
					if strings.Contains(sql, "role =") {
						t.Fatalf("administrator mutation enumerated locked rows: %s", sql)
					}
				}
			})

			t.Run("global guard only for admin invariant changes", func(t *testing.T) {
				admin := env.createUser("p2-guard-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				env.createUser("p2-guard-second", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				if err := db.Where("name = ?", model.MutationGuardGlobal).Delete(&model.MutationGuard{}).Error; err != nil {
					t.Fatal(err)
				}
				defer p2SeedGuard(t, db)
				empty := ""
				if err := AllService.UserService.UpdateAdmin(&model.User{IdModel: admin.IdModel, Nickname: "metadata"}, &empty, &empty, nil); err != nil {
					t.Fatalf("ordinary admin metadata update required the global guard: %v", err)
				}
				if err := AllService.UserService.UpdatePassword(&model.User{IdModel: admin.IdModel}, "new-password"); err != nil {
					t.Fatalf("ordinary admin password update required the global guard: %v", err)
				}
				if err := AllService.UserService.UpdateStatus(admin.Id, model.COMMON_STATUS_DISABLED); !errors.Is(err, ErrMutationGuardUnavailable) {
					t.Fatalf("admin status change with missing guard row error = %v, want ErrMutationGuardUnavailable", err)
				}
				var stored model.User
				if err := db.First(&stored, admin.Id).Error; err != nil || stored.Status != model.COMMON_STATUS_ENABLE {
					t.Fatalf("failed guarded status change altered admin: %+v err=%v", stored, err)
				}
			})

			t.Run("legacy admin update status delete lock org-owned target", func(t *testing.T) {
				org := env.createOrg("P2 Legacy Lock Org", 0)
				cases := []struct {
					name string
					run  func(target *model.User) error
					done func(target *model.User) bool
				}{
					{
						name: "update",
						run: func(target *model.User) error {
							empty := ""
							nickname := "locked-update"
							return AllService.UserService.UpdateAdmin(
								&model.User{IdModel: target.IdModel, Nickname: nickname}, &empty, &nickname, nil)
						},
						done: func(target *model.User) bool {
							return loadUser(t, db, target.Id).Nickname == "locked-update"
						},
					},
					{
						name: "status",
						run: func(target *model.User) error {
							return AllService.UserService.UpdateStatus(target.Id, model.COMMON_STATUS_DISABLED)
						},
						done: func(target *model.User) bool {
							return loadUser(t, db, target.Id).Status == model.COMMON_STATUS_DISABLED
						},
					},
					{
						name: "delete",
						run: func(target *model.User) error {
							return AllService.UserService.Delete(&model.User{IdModel: target.IdModel, Username: target.Username}, nil)
						},
						done: func(target *model.User) bool {
							var count int64
							if err := db.Model(&model.User{}).Where("id = ?", target.Id).Count(&count).Error; err != nil {
								t.Fatal(err)
							}
							return count == 0
						},
					},
				}
				for i, tc := range cases {
					tc := tc
					t.Run(tc.name, func(t *testing.T) {
						target := env.createUser(fmt.Sprintf("p2-legacy-target-%d", i), model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
						locked := make(chan struct{})
						release := make(chan struct{})
						holder := make(chan error, 1)
						go func() {
							holder <- db.Transaction(func(tx *gorm.DB) error {
								if _, err := LockOrganizationForUpdate(tx, org.Id); err != nil {
									return err
								}
								close(locked)
								<-release
								return nil
							})
						}()
						<-locked
						started := make(chan struct{})
						result := make(chan error, 1)
						go func() {
							close(started)
							result <- tc.run(target)
						}()
						<-started
						time.Sleep(200 * time.Millisecond)
						completedEarly := false
						var earlyErr error
						select {
						case earlyErr = <-result:
							completedEarly = true
						default:
						}
						close(release)
						if err := <-holder; err != nil {
							t.Fatalf("release org lock: %v", err)
						}
						if completedEarly {
							t.Fatalf("legacy admin %s completed while organization UPDATE was held: %v", tc.name, earlyErr)
						}
						select {
						case err := <-result:
							if err != nil {
								t.Fatalf("legacy admin %s after release: %v", tc.name, err)
							}
						case <-time.After(5 * time.Second):
							t.Fatalf("legacy admin %s did not resume after org lock release", tc.name)
						}
						if !tc.done(target) {
							t.Fatalf("legacy admin %s did not apply after lock release", tc.name)
						}
					})
				}
			})
		})
	}
}

func loadUser(t *testing.T, db *gorm.DB, id uint) model.User {
	t.Helper()
	var user model.User
	if err := db.First(&user, id).Error; err != nil {
		t.Fatalf("load user %d: %v", id, err)
	}
	return user
}
