package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// fakeMustLogin is the HBBS MUST_LOGIN seam for the access tests.
type fakeMustLogin struct {
	value bool
	err   error
	calls int
}

func (f *fakeMustLogin) MustLogin() (bool, error) {
	f.calls++
	return f.value, f.err
}

// newAccessAdminTestDB is the access evaluation database plus every table the
// admin surface, the audit entries and the lifecycle cleanup touch.
func newAccessAdminTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newAccessTestDB(t)
	if err := db.AutoMigrate(
		&model.Group{}, &model.DeviceGroup{}, &model.UserToken{}, &model.MFAChallenge{},
		&model.UserThird{}, &model.AddressBook{}, &model.AddressBookCollection{},
		&model.AddressBookCollectionRule{}, &model.ServerAudit{},
	); err != nil {
		t.Fatalf("migrate access admin tables: %v", err)
	}
	AllService = &Service{
		AccessService: &AccessService{},
		GroupService:  &GroupService{},
		UserService:   &UserService{},
	}
	return db
}

func mustLoadAccessPolicy(t *testing.T, db *gorm.DB) model.AccessPolicy {
	t.Helper()
	var policy model.AccessPolicy
	if err := db.Where("id = ?", model.AccessPolicyID).First(&policy).Error; err != nil {
		t.Fatalf("load access policy: %v", err)
	}
	return policy
}

func loadAccessAuditRows(t *testing.T, db *gorm.DB) []model.ServerAudit {
	t.Helper()
	var rows []model.ServerAudit
	if err := db.Order("id asc").Find(&rows).Error; err != nil {
		t.Fatalf("load access audit rows: %v", err)
	}
	return rows
}

func accessOperator() *model.User {
	return &model.User{IdModel: model.IdModel{Id: 7}, Username: "operator"}
}

// TestEnsureAccessPolicyInitialized pins the MUST_LOGIN mirror: Y stores
// logged_in, N stores any (never login-required by default), an unreachable
// HBBS leaves the row uninitialized, and a valid stored mode is never
// overwritten or even re-read.
func TestEnsureAccessPolicyInitialized(t *testing.T) {
	unreachable := errors.New("hbbs unreachable")
	cases := []struct {
		name         string
		seed         func(t *testing.T, db *gorm.DB)
		reader       *fakeMustLogin
		wantMode     string
		wantErr      bool
		wantNoChange bool
	}{
		{
			name:     "must-login Y stores logged_in",
			reader:   &fakeMustLogin{value: true},
			wantMode: model.AccessUnassignedLoggedIn,
		},
		{
			name:     "must-login N stores any",
			reader:   &fakeMustLogin{value: false},
			wantMode: model.AccessUnassignedAny,
		},
		{
			name:    "unreachable leaves the policy uninitialized",
			reader:  &fakeMustLogin{err: unreachable},
			wantErr: true,
		},
		{
			name: "an unknown stored value is replaced",
			seed: func(t *testing.T, db *gorm.DB) {
				if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: "bogus"}).Error; err != nil {
					t.Fatalf("seed policy: %v", err)
				}
			},
			reader:   &fakeMustLogin{value: false},
			wantMode: model.AccessUnassignedAny,
		},
		{
			name: "an empty stored value is replaced",
			seed: func(t *testing.T, db *gorm.DB) {
				if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID}).Error; err != nil {
					t.Fatalf("seed policy: %v", err)
				}
			},
			reader:   &fakeMustLogin{value: true},
			wantMode: model.AccessUnassignedLoggedIn,
		},
		{
			name: "a valid stored value is never overwritten",
			seed: func(t *testing.T, db *gorm.DB) {
				if err := db.Create(&model.AccessPolicy{
					Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAdminOnly,
				}).Error; err != nil {
					t.Fatalf("seed policy: %v", err)
				}
			},
			reader:       &fakeMustLogin{value: false},
			wantMode:     model.AccessUnassignedAdminOnly,
			wantNoChange: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newAccessAdminTestDB(t)
			if tc.seed != nil {
				tc.seed(t, db)
			}
			changed, err := EnsureAccessPolicyInitialized(db, tc.reader)
			if tc.wantErr {
				if !errors.Is(err, tc.reader.err) {
					t.Fatalf("EnsureAccessPolicyInitialized() error = %v, want %v", err, tc.reader.err)
				}
				if changed {
					t.Fatal("unreachable HBBS reported a change")
				}
				var count int64
				if err := db.Model(&model.AccessPolicy{}).Count(&count).Error; err != nil {
					t.Fatalf("count policies: %v", err)
				}
				if count != 0 {
					t.Fatalf("policies = %d, want none after an unreachable HBBS", count)
				}
				return
			}
			if err != nil {
				t.Fatalf("EnsureAccessPolicyInitialized() error = %v", err)
			}
			if tc.wantNoChange {
				if changed {
					t.Fatal("initialization reported a change over a valid stored mode")
				}
				if tc.reader.calls != 0 {
					t.Fatalf("MUST_LOGIN read %d times for a valid stored mode", tc.reader.calls)
				}
			} else if !changed {
				t.Fatal("initialization reported no change")
			}
			if got := mustLoadAccessPolicy(t, db).Unassigned; got != tc.wantMode {
				t.Fatalf("stored mode = %q, want %q", got, tc.wantMode)
			}
		})
	}
}

// TestEnsureAccessPolicyInitializedRetriesAndIsIdempotent covers the retry
// after a failed HBBS read and the no-overwrite guarantee on later runs.
func TestEnsureAccessPolicyInitializedRetriesAndIsIdempotent(t *testing.T) {
	db := newAccessAdminTestDB(t)
	reader := &fakeMustLogin{err: errors.New("hbbs down")}
	if changed, err := EnsureAccessPolicyInitialized(db, reader); err == nil || changed {
		t.Fatalf("first run = %v, %v; want an error and no change", changed, err)
	}

	reader.err = nil
	reader.value = true
	if changed, err := EnsureAccessPolicyInitialized(db, reader); err != nil || !changed {
		t.Fatalf("retry = %v, %v; want initialized", changed, err)
	}
	if got := mustLoadAccessPolicy(t, db).Unassigned; got != model.AccessUnassignedLoggedIn {
		t.Fatalf("stored mode = %q, want logged_in", got)
	}

	reader.value = false
	if changed, err := EnsureAccessPolicyInitialized(db, reader); err != nil || changed {
		t.Fatalf("re-run = %v, %v; want an unchanged no-op", changed, err)
	}
	if got := mustLoadAccessPolicy(t, db).Unassigned; got != model.AccessUnassignedLoggedIn {
		t.Fatalf("stored mode after re-run = %q, want logged_in", got)
	}
	var count int64
	if err := db.Model(&model.AccessPolicy{}).Count(&count).Error; err != nil {
		t.Fatalf("count policies: %v", err)
	}
	if count != 1 {
		t.Fatalf("policies = %d, want one singleton row", count)
	}
}

// TestAccessPolicyAdmin pins the read/update surface: only the unassigned mode
// is written, switch_bypass is preserved, an invalid mode is rejected, and one
// audit entry is recorded per actual change.
func TestAccessPolicyAdmin(t *testing.T) {
	db := newAccessAdminTestDB(t)
	operator := accessOperator()

	view, err := AllService.AccessService.Policy()
	if err != nil {
		t.Fatalf("read absent policy: %v", err)
	}
	if view != (AccessPolicyView{}) {
		t.Fatalf("absent policy view = %+v, want the zero view", view)
	}

	if err := AllService.AccessService.UpdateUnassigned("nope", operator); !errors.Is(err, ErrAccessPolicyModeInvalid) {
		t.Fatalf("invalid mode error = %v, want ErrAccessPolicyModeInvalid", err)
	}
	var count int64
	if err := db.Model(&model.AccessPolicy{}).Count(&count).Error; err != nil {
		t.Fatalf("count policies: %v", err)
	}
	if count != 0 {
		t.Fatalf("policies = %d, want none after an invalid mode", count)
	}

	if err := AllService.AccessService.UpdateUnassigned(model.AccessUnassignedLoggedIn, operator); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	if policy := mustLoadAccessPolicy(t, db); policy.Unassigned != model.AccessUnassignedLoggedIn || policy.SwitchBypass {
		t.Fatalf("policy = %+v, want logged_in with bypass off", policy)
	}

	// A stored bypass is not an editable field: an unassigned update keeps it.
	if err := db.Model(&model.AccessPolicy{}).Where("id = ?", model.AccessPolicyID).
		Update("switch_bypass", true).Error; err != nil {
		t.Fatalf("seed switch bypass: %v", err)
	}
	if err := AllService.AccessService.UpdateUnassigned(model.AccessUnassignedAny, operator); err != nil {
		t.Fatalf("update policy: %v", err)
	}
	if policy := mustLoadAccessPolicy(t, db); policy.Unassigned != model.AccessUnassignedAny || !policy.SwitchBypass {
		t.Fatalf("policy = %+v, want any with bypass preserved", policy)
	}
	view, err = AllService.AccessService.Policy()
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}
	if view.Unassigned != model.AccessUnassignedAny || !view.SwitchBypass || !view.Configured {
		t.Fatalf("policy view = %+v", view)
	}

	// A no-op request writes no second audit entry.
	if err := AllService.AccessService.UpdateUnassigned(model.AccessUnassignedAny, operator); err != nil {
		t.Fatalf("no-op update: %v", err)
	}
	rows := loadAccessAuditRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("audit rows = %d, want one per actual change", len(rows))
	}
	if rows[0].Action != model.ServerAuditActionAccessPolicyUpdate ||
		rows[0].Result != model.ServerAuditResultSuccess ||
		rows[0].OperatorUserId != operator.Id || rows[0].OperatorName != operator.Username ||
		rows[0].ObjectId != fmt.Sprint(model.AccessPolicyID) ||
		rows[0].Context != "unassigned=->logged_in" {
		t.Fatalf("first audit row = %+v", rows[0])
	}
	if rows[1].Context != "unassigned=logged_in->any" {
		t.Fatalf("second audit row = %+v", rows[1])
	}
}

// TestResetUnassignedToMustLogin pins the explicit reset-to-inheritance path:
// the mode is re-derived from the CURRENT MUST_LOGIN, the reset is audited, an
// unreadable HBBS writes nothing, and the one-way startup initialization does
// not overwrite the result afterwards.
func TestResetUnassignedToMustLogin(t *testing.T) {
	db := newAccessAdminTestDB(t)
	operator := accessOperator()
	reader := &fakeMustLogin{value: true}
	AllService.AccessService.MustLogin = reader

	if mode, err := AllService.AccessService.ResetUnassignedToMustLogin(operator); err != nil ||
		mode != model.AccessUnassignedLoggedIn {
		t.Fatalf("reset = %q, %v; want logged_in", mode, err)
	}
	if policy := mustLoadAccessPolicy(t, db); policy.Unassigned != model.AccessUnassignedLoggedIn {
		t.Fatalf("stored mode = %q, want logged_in", policy.Unassigned)
	}

	reader.value = false
	if mode, err := AllService.AccessService.ResetUnassignedToMustLogin(operator); err != nil ||
		mode != model.AccessUnassignedAny {
		t.Fatalf("reset = %q, %v; want any", mode, err)
	}
	if policy := mustLoadAccessPolicy(t, db); policy.Unassigned != model.AccessUnassignedAny {
		t.Fatalf("stored mode = %q, want any", policy.Unassigned)
	}

	// A failed MUST_LOGIN read changes nothing and writes no audit entry.
	audits := len(loadAccessAuditRows(t, db))
	reader.err = errors.New("hbbs unreachable")
	if _, err := AllService.AccessService.ResetUnassignedToMustLogin(operator); !errors.Is(err, ErrMustLoginUnavailable) {
		t.Fatalf("reset error = %v, want ErrMustLoginUnavailable", err)
	}
	if policy := mustLoadAccessPolicy(t, db); policy.Unassigned != model.AccessUnassignedAny {
		t.Fatalf("stored mode = %q after a failed read, want any", policy.Unassigned)
	}
	if got := len(loadAccessAuditRows(t, db)); got != audits {
		t.Fatalf("audit rows = %d after a failed read, want %d", got, audits)
	}

	// Startup initialization stays one-way: it never overwrites the stored mode.
	reader.err = nil
	reader.value = true
	changed, err := EnsureAccessPolicyInitialized(db, reader)
	if changed || err != nil {
		t.Fatalf("EnsureAccessPolicyInitialized = %v, %v; want no change", changed, err)
	}
	if policy := mustLoadAccessPolicy(t, db); policy.Unassigned != model.AccessUnassignedAny {
		t.Fatalf("stored mode = %q, want any kept by one-way initialization", policy.Unassigned)
	}
}

// TestAccessPolicyAdminRequireDeployment pins the deployment gate as an
// optional editable field of the same policy update: an omitted value
// preserves it, a present one changes it, and the audit names the boolean
// transition without noise for unchanged fields.
func TestAccessPolicyAdminRequireDeployment(t *testing.T) {
	db := newAccessAdminTestDB(t)
	operator := accessOperator()

	if err := AllService.AccessService.UpdatePolicy(model.AccessUnassignedAny, boolPtr(true), operator); err != nil {
		t.Fatalf("enable deployment gate: %v", err)
	}
	policy := mustLoadAccessPolicy(t, db)
	if policy.Unassigned != model.AccessUnassignedAny || !policy.RequireDeployment || policy.SwitchBypass {
		t.Fatalf("policy = %+v, want any with the deployment gate on", policy)
	}
	view, err := AllService.AccessService.Policy()
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}
	if view.Unassigned != model.AccessUnassignedAny || !view.RequireDeployment || !view.Configured {
		t.Fatalf("policy view = %+v", view)
	}

	// An omitted require_deployment preserves the stored value.
	if err := AllService.AccessService.UpdateUnassigned(model.AccessUnassignedLoggedIn, operator); err != nil {
		t.Fatalf("update mode: %v", err)
	}
	policy = mustLoadAccessPolicy(t, db)
	if policy.Unassigned != model.AccessUnassignedLoggedIn || !policy.RequireDeployment {
		t.Fatalf("policy = %+v, want logged_in with the gate preserved", policy)
	}

	// A no-op request writes no second entry.
	if err := AllService.AccessService.UpdatePolicy(
		model.AccessUnassignedLoggedIn, boolPtr(true), operator,
	); err != nil {
		t.Fatalf("no-op update: %v", err)
	}
	rows := loadAccessAuditRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("audit rows = %d, want one per actual change", len(rows))
	}
	if rows[0].Context != "unassigned=->any require_deployment=false->true" {
		t.Fatalf("first audit context = %q", rows[0].Context)
	}
	if rows[1].Context != "unassigned=any->logged_in" {
		t.Fatalf("second audit context = %q", rows[1].Context)
	}

	// Disabling the gate is a transition too.
	if err := AllService.AccessService.UpdatePolicy(
		model.AccessUnassignedLoggedIn, boolPtr(false), operator,
	); err != nil {
		t.Fatalf("disable deployment gate: %v", err)
	}
	rows = loadAccessAuditRows(t, db)
	if len(rows) != 3 || rows[2].Context != "require_deployment=true->false" {
		t.Fatalf("third audit row = %+v", rows[2])
	}
	if policy := mustLoadAccessPolicy(t, db); policy.RequireDeployment {
		t.Fatalf("policy = %+v, want the gate off", policy)
	}
}

// TestAccessPolicyUpdateGuardsAgainstConcurrentWriter pins the guarded
// read-modify-write: when a concurrent update changes the singleton between the
// read and the write, this request must not audit a transition from the stale
// value. The guarded UPDATE loses, the re-check sees the winner's value and the
// request becomes an idempotent success without a second success entry.
func TestAccessPolicyUpdateGuardsAgainstConcurrentWriter(t *testing.T) {
	db := newAccessAdminTestDB(t)
	operator := accessOperator()
	if err := db.Create(&model.AccessPolicy{
		Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny,
	}).Error; err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	injected := false
	callback := "test:concurrent_access_policy_update"
	if err := db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if injected || tx.Statement.Table != "access_policies" {
			return
		}
		injected = true
		// The winner's update becomes visible to the guarded write, as a
		// concurrently committed transaction would.
		if err := tx.Exec(
			"UPDATE access_policies SET unassigned = ? WHERE id = ?",
			model.AccessUnassignedLoggedIn, model.AccessPolicyID,
		).Error; err != nil {
			t.Errorf("inject concurrent policy update: %v", err)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callback) })

	if err := AllService.AccessService.UpdatePolicy(model.AccessUnassignedLoggedIn, nil, operator); err != nil {
		t.Fatalf("update policy: %v", err)
	}
	if !injected {
		t.Fatal("the concurrent update was not injected; the guard was not exercised")
	}
	if policy := mustLoadAccessPolicy(t, db); policy.Unassigned != model.AccessUnassignedLoggedIn {
		t.Fatalf("policy = %+v, want the winner's mode", policy)
	}
	if rows := loadAccessAuditRows(t, db); len(rows) != 0 {
		t.Fatalf("audit rows = %+v, want no success entry from the stale read", rows)
	}
}

// TestUserGroupRuleAdmin covers create/list/delete, uniqueness, existence
// checks, the allowed self pair, and the audit entries.
func TestUserGroupRuleAdmin(t *testing.T) {
	db := newAccessAdminTestDB(t)
	operator := accessOperator()
	first := &model.Group{Name: "first"}
	second := &model.Group{Name: "second"}
	for _, group := range []*model.Group{first, second} {
		if err := db.Create(group).Error; err != nil {
			t.Fatalf("create group: %v", err)
		}
	}

	intra, err := AllService.AccessService.CreateUserGroupRule(first.Id, first.Id, operator)
	if err != nil {
		t.Fatalf("create intra-group rule: %v", err)
	}
	cross, err := AllService.AccessService.CreateUserGroupRule(first.Id, second.Id, operator)
	if err != nil {
		t.Fatalf("create cross-group rule: %v", err)
	}
	if _, err := AllService.AccessService.CreateUserGroupRule(first.Id, second.Id, operator); !errors.Is(err, ErrAccessUserGroupRuleExists) {
		t.Fatalf("duplicate error = %v, want ErrAccessUserGroupRuleExists", err)
	}
	if _, err := AllService.AccessService.CreateUserGroupRule(first.Id, 9999, operator); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing group error = %v, want gorm.ErrRecordNotFound", err)
	}

	list, err := AllService.AccessService.ListUserGroupRules(1, 10, first.Id, 0)
	if err != nil {
		t.Fatalf("list by from: %v", err)
	}
	if list.Total != 2 || len(list.UserGroupRules) != 2 {
		t.Fatalf("from list = %+v, want both rules", list)
	}
	list, err = AllService.AccessService.ListUserGroupRules(1, 10, 0, second.Id)
	if err != nil {
		t.Fatalf("list by to: %v", err)
	}
	if list.Total != 1 || list.UserGroupRules[0].Id != cross.Id {
		t.Fatalf("to list = %+v, want the cross rule", list)
	}
	list, err = AllService.AccessService.ListUserGroupRules(2, 1, 0, 0)
	if err != nil {
		t.Fatalf("list page: %v", err)
	}
	if list.Total != 2 || len(list.UserGroupRules) != 1 {
		t.Fatalf("second page = %+v, want one of two rows", list)
	}
	// The echoed page is the effective one: page 0 is served as page 1 and the
	// size is capped like the report.
	list, err = AllService.AccessService.ListUserGroupRules(0, 1000, 0, 0)
	if err != nil {
		t.Fatalf("list capped page: %v", err)
	}
	if list.Page != 1 || list.PageSize != int64(AccessReportMaxPageSize) {
		t.Fatalf("capped page = %d/%d, want 1/%d", list.Page, list.PageSize, AccessReportMaxPageSize)
	}
	list, err = AllService.AccessService.ListUserGroupRules(0, 0, 0, 0)
	if err != nil {
		t.Fatalf("list default page: %v", err)
	}
	if list.Page != 1 || list.PageSize != int64(accessListDefaultPageSize) {
		t.Fatalf("default page = %d/%d, want 1/%d", list.Page, list.PageSize, accessListDefaultPageSize)
	}

	if err := AllService.AccessService.DeleteUserGroupRule(cross.Id, operator); err != nil {
		t.Fatalf("delete rule: %v", err)
	}
	if err := AllService.AccessService.DeleteUserGroupRule(cross.Id, operator); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("second delete error = %v, want gorm.ErrRecordNotFound", err)
	}

	rows := loadAccessAuditRows(t, db)
	if len(rows) != 3 {
		t.Fatalf("audit rows = %d, want create, create, delete", len(rows))
	}
	if rows[0].Action != model.ServerAuditActionUserGroupRuleCreate ||
		rows[0].ObjectId != fmt.Sprint(intra.Id) ||
		rows[0].Context != fmt.Sprintf("from_group_id=%d to_group_id=%d", first.Id, first.Id) ||
		rows[0].OperatorUserId != operator.Id {
		t.Fatalf("intra audit row = %+v", rows[0])
	}
	if rows[2].Action != model.ServerAuditActionUserGroupRuleDelete ||
		rows[2].ObjectId != fmt.Sprint(cross.Id) ||
		rows[2].Context != fmt.Sprintf("from_group_id=%d to_group_id=%d", first.Id, second.Id) {
		t.Fatalf("delete audit row = %+v", rows[2])
	}
}

// TestDeviceGroupGrantAdmin covers create/list/delete, grantee validation,
// existence checks, uniqueness and the audit entries.
func TestDeviceGroupGrantAdmin(t *testing.T) {
	db := newAccessAdminTestDB(t)
	operator := accessOperator()
	deviceGroup := &model.DeviceGroup{Name: "devices"}
	user := &model.User{Username: "grantee", Status: model.COMMON_STATUS_ENABLE}
	group := &model.Group{Name: "grantees"}
	for _, row := range []any{deviceGroup, user, group} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("create grantee object: %v", err)
		}
	}

	userGrant, err := AllService.AccessService.CreateDeviceGroupGrant(
		deviceGroup.Id, model.GranteeTypeUser, user.Id, operator,
	)
	if err != nil {
		t.Fatalf("create user grant: %v", err)
	}
	groupGrant, err := AllService.AccessService.CreateDeviceGroupGrant(
		deviceGroup.Id, model.GranteeTypeGroup, group.Id, operator,
	)
	if err != nil {
		t.Fatalf("create group grant: %v", err)
	}
	if _, err := AllService.AccessService.CreateDeviceGroupGrant(
		deviceGroup.Id, model.GranteeTypeUser, user.Id, operator,
	); !errors.Is(err, ErrAccessDeviceGroupGrantExists) {
		t.Fatalf("duplicate error = %v, want ErrAccessDeviceGroupGrantExists", err)
	}
	if _, err := AllService.AccessService.CreateDeviceGroupGrant(
		deviceGroup.Id, "everyone", user.Id, operator,
	); !errors.Is(err, ErrAccessGranteeTypeInvalid) {
		t.Fatalf("grantee type error = %v, want ErrAccessGranteeTypeInvalid", err)
	}
	if _, err := AllService.AccessService.CreateDeviceGroupGrant(
		9999, model.GranteeTypeUser, user.Id, operator,
	); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing device group error = %v, want gorm.ErrRecordNotFound", err)
	}
	if _, err := AllService.AccessService.CreateDeviceGroupGrant(
		deviceGroup.Id, model.GranteeTypeUser, 9999, operator,
	); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing user grantee error = %v, want gorm.ErrRecordNotFound", err)
	}

	list, err := AllService.AccessService.ListDeviceGroupGrants(1, 10, deviceGroup.Id, "", 0)
	if err != nil {
		t.Fatalf("list by device group: %v", err)
	}
	if list.Total != 2 {
		t.Fatalf("device group list total = %d, want 2", list.Total)
	}
	list, err = AllService.AccessService.ListDeviceGroupGrants(1, 10, 0, string(model.GranteeTypeGroup), 0)
	if err != nil {
		t.Fatalf("list by grantee type: %v", err)
	}
	if list.Total != 1 || list.DeviceGroupGrants[0].Id != groupGrant.Id {
		t.Fatalf("grantee type list = %+v", list)
	}
	list, err = AllService.AccessService.ListDeviceGroupGrants(1, 10, 0, string(model.GranteeTypeUser), user.Id)
	if err != nil {
		t.Fatalf("list by grantee id: %v", err)
	}
	if list.Total != 1 || list.DeviceGroupGrants[0].Id != userGrant.Id {
		t.Fatalf("grantee id list = %+v", list)
	}
	if _, err := AllService.AccessService.ListDeviceGroupGrants(1, 10, 0, "everyone", 0); !errors.Is(err, ErrAccessGranteeTypeInvalid) {
		t.Fatalf("invalid list filter error = %v, want ErrAccessGranteeTypeInvalid", err)
	}
	list, err = AllService.AccessService.ListDeviceGroupGrants(0, 1000, 0, "", 0)
	if err != nil {
		t.Fatalf("list capped page: %v", err)
	}
	if list.Page != 1 || list.PageSize != int64(AccessReportMaxPageSize) {
		t.Fatalf("capped page = %d/%d, want 1/%d", list.Page, list.PageSize, AccessReportMaxPageSize)
	}

	if err := AllService.AccessService.DeleteDeviceGroupGrant(userGrant.Id, operator); err != nil {
		t.Fatalf("delete grant: %v", err)
	}
	if err := AllService.AccessService.DeleteDeviceGroupGrant(userGrant.Id, operator); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("second delete error = %v, want gorm.ErrRecordNotFound", err)
	}

	rows := loadAccessAuditRows(t, db)
	if len(rows) != 3 {
		t.Fatalf("audit rows = %d, want create, create, delete", len(rows))
	}
	wantContext := fmt.Sprintf("device_group_id=%d grantee_type=user grantee_id=%d", deviceGroup.Id, user.Id)
	if rows[0].Action != model.ServerAuditActionDeviceGroupGrantCreate ||
		rows[0].ObjectId != fmt.Sprint(userGrant.Id) || rows[0].Context != wantContext {
		t.Fatalf("user grant audit row = %+v", rows[0])
	}
	if rows[2].Action != model.ServerAuditActionDeviceGroupGrantDelete ||
		rows[2].ObjectId != fmt.Sprint(userGrant.Id) || rows[2].Context != wantContext {
		t.Fatalf("delete audit row = %+v", rows[2])
	}
}

// TestAccessCleanupOnDeletion pins the lifecycle cleanup: a deleted user group
// drops its directional rules in both directions, a deleted device group drops
// its grants, and a deleted user drops its user-grantee rows.
func TestAccessCleanupOnDeletion(t *testing.T) {
	db := newAccessAdminTestDB(t)
	operator := accessOperator()
	first := &model.Group{Name: "first"}
	second := &model.Group{Name: "second"}
	for _, group := range []*model.Group{first, second} {
		if err := db.Create(group).Error; err != nil {
			t.Fatalf("create group: %v", err)
		}
	}
	deviceGroup := &model.DeviceGroup{Name: "devices"}
	if err := db.Create(deviceGroup).Error; err != nil {
		t.Fatalf("create device group: %v", err)
	}
	target := &model.User{Username: "target", Status: model.COMMON_STATUS_ENABLE, GroupId: first.Id}
	if err := db.Create(target).Error; err != nil {
		t.Fatalf("create target user: %v", err)
	}
	for _, rule := range []model.UserGroupRule{
		{FromGroupId: first.Id, ToGroupId: second.Id},
		{FromGroupId: second.Id, ToGroupId: first.Id},
		{FromGroupId: second.Id, ToGroupId: second.Id},
	} {
		rule := rule
		if err := db.Create(&rule).Error; err != nil {
			t.Fatalf("create rule: %v", err)
		}
	}
	if err := db.Create(&model.DeviceGroupGrant{
		DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeUser, GranteeId: target.Id,
	}).Error; err != nil {
		t.Fatalf("create grant: %v", err)
	}

	if err := AllService.GroupService.Delete(first, operator); err != nil {
		t.Fatalf("delete user group: %v", err)
	}
	var rules []model.UserGroupRule
	if err := db.Find(&rules).Error; err != nil {
		t.Fatalf("load rules: %v", err)
	}
	if len(rules) != 1 || rules[0].FromGroupId != second.Id || rules[0].ToGroupId != second.Id {
		t.Fatalf("rules after group delete = %+v, want only second->second", rules)
	}
	if got := AllService.UserService.InfoById(target.Id); got.GroupId != 0 {
		t.Fatalf("target group = %d, want cleared", got.GroupId)
	}

	if err := AllService.GroupService.DeviceGroupDelete(deviceGroup, operator); err != nil {
		t.Fatalf("delete device group: %v", err)
	}
	var grants int64
	if err := db.Model(&model.DeviceGroupGrant{}).Count(&grants).Error; err != nil {
		t.Fatalf("count grants: %v", err)
	}
	if grants != 0 {
		t.Fatalf("grants after device group delete = %d, want 0", grants)
	}

	otherGroup := &model.DeviceGroup{Name: "other"}
	if err := db.Create(otherGroup).Error; err != nil {
		t.Fatalf("create other device group: %v", err)
	}
	third := &model.Group{Name: "third"}
	if err := db.Create(third).Error; err != nil {
		t.Fatalf("create third group: %v", err)
	}
	for _, grant := range []model.DeviceGroupGrant{
		{DeviceGroupId: otherGroup.Id, GranteeType: model.GranteeTypeUser, GranteeId: target.Id},
		{DeviceGroupId: otherGroup.Id, GranteeType: model.GranteeTypeGroup, GranteeId: second.Id},
		{DeviceGroupId: otherGroup.Id, GranteeType: model.GranteeTypeGroup, GranteeId: third.Id},
	} {
		grant := grant
		if err := db.Create(&grant).Error; err != nil {
			t.Fatalf("create grant: %v", err)
		}
	}
	if err := AllService.UserService.Delete(target, operator); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	var remaining []model.DeviceGroupGrant
	if err := db.Find(&remaining).Error; err != nil {
		t.Fatalf("load grants: %v", err)
	}
	if len(remaining) != 2 {
		t.Fatalf("grants after user delete = %+v, want the two group grantees", remaining)
	}
	for _, grant := range remaining {
		if grant.GranteeType != model.GranteeTypeGroup {
			t.Fatalf("grants after user delete = %+v, want only group grantees", remaining)
		}
	}

	// A deleted user group is a dangling group grantee: its grants go too,
	// while grants to another group stay.
	if err := AllService.GroupService.Delete(second, operator); err != nil {
		t.Fatalf("delete grantee group: %v", err)
	}
	remaining = nil
	if err := db.Find(&remaining).Error; err != nil {
		t.Fatalf("load grants: %v", err)
	}
	if len(remaining) != 1 || remaining[0].GranteeType != model.GranteeTypeGroup || remaining[0].GranteeId != third.Id {
		t.Fatalf("grants after group-grantee delete = %+v, want only the grant to %d", remaining, third.Id)
	}
}

// TestGroupDeletionAuditsAccessCleanup pins one audit entry per deleted group:
// the real operator, the group id, the observed result and the affected row
// counts, all written in the deletion transaction.
func TestGroupDeletionAuditsAccessCleanup(t *testing.T) {
	db := newAccessAdminTestDB(t)
	operator := accessOperator()
	group := &model.Group{Name: "audited"}
	other := &model.Group{Name: "other"}
	for _, g := range []*model.Group{group, other} {
		if err := db.Create(g).Error; err != nil {
			t.Fatalf("create group: %v", err)
		}
	}
	member := &model.User{Username: "member", Status: model.COMMON_STATUS_ENABLE, GroupId: group.Id}
	if err := db.Create(member).Error; err != nil {
		t.Fatalf("create member: %v", err)
	}
	for _, rule := range []model.UserGroupRule{
		{FromGroupId: group.Id, ToGroupId: other.Id},
		{FromGroupId: other.Id, ToGroupId: group.Id},
		{FromGroupId: other.Id, ToGroupId: other.Id},
	} {
		rule := rule
		if err := db.Create(&rule).Error; err != nil {
			t.Fatalf("create rule: %v", err)
		}
	}
	deviceGroup := &model.DeviceGroup{Name: "audited-devices"}
	if err := db.Create(deviceGroup).Error; err != nil {
		t.Fatalf("create device group: %v", err)
	}
	if err := db.Create(&model.Peer{Id: "device-a", GroupId: deviceGroup.Id}).Error; err != nil {
		t.Fatalf("create peer: %v", err)
	}
	for _, grant := range []model.DeviceGroupGrant{
		{DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeGroup, GranteeId: group.Id},
		{DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeUser, GranteeId: member.Id},
	} {
		grant := grant
		if err := db.Create(&grant).Error; err != nil {
			t.Fatalf("create grant: %v", err)
		}
	}

	if err := AllService.GroupService.Delete(group, operator); err != nil {
		t.Fatalf("delete user group: %v", err)
	}
	if err := AllService.GroupService.DeviceGroupDelete(deviceGroup, operator); err != nil {
		t.Fatalf("delete device group: %v", err)
	}

	rows := loadAccessAuditRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("audit rows = %d, want one per deleted group", len(rows))
	}
	userGroup := rows[0]
	if userGroup.Action != model.ServerAuditActionAccessGroupDelete ||
		userGroup.ObjectId != fmt.Sprint(group.Id) ||
		userGroup.OperatorUserId != operator.Id || userGroup.OperatorName != operator.Username ||
		userGroup.Result != model.ServerAuditResultSuccess ||
		userGroup.Context != "cleared_users=1 removed_rules=2 removed_grants=1" {
		t.Fatalf("user group delete audit = %+v", userGroup)
	}
	device := rows[1]
	if device.Action != model.ServerAuditActionDeviceGroupDelete ||
		device.ObjectId != fmt.Sprint(deviceGroup.Id) ||
		device.OperatorUserId != operator.Id || device.OperatorName != operator.Username ||
		device.Result != model.ServerAuditResultSuccess ||
		device.Context != "cleared_peers=1 removed_grants=1" {
		t.Fatalf("device group delete audit = %+v", device)
	}
}

// TestAccessReport pins the pre-activation report: the live MUST_LOGIN value,
// the stored or would-be unassigned mode, the independent matched-device
// counts and the bounded unverified list that never presents the stored owner
// as a permission.
func TestAccessReport(t *testing.T) {
	db := newAccessAdminTestDB(t)
	owner := mustCreateAccessUser(t, db, "owner", accessGroupA, model.COMMON_STATUS_ENABLE)
	second := mustCreateAccessUser(t, db, "second", accessGroupA, model.COMMON_STATUS_ENABLE)

	verified := mustCreateAccessPeer(t, db, projectionGuid(0xd1), func(peer *model.Peer) {
		peer.UserId = owner.Id
		peer.AssignmentState = model.PeerAssignmentStateVerified
	})
	unverified := mustCreateAccessPeer(t, db, projectionGuid(0xd2), func(peer *model.Peer) {
		peer.UserId = second.Id
		peer.AssignmentState = model.PeerAssignmentStateUnverified
	})
	inconsistent := mustCreateAccessPeer(t, db, projectionGuid(0xd3), func(peer *model.Peer) {
		peer.UserId = second.Id
		peer.AssignmentState = model.PeerAssignmentStateNone
	})
	mustCreateAccessPeer(t, db, projectionGuid(0xd4), func(peer *model.Peer) {
		peer.GroupId = accessDeviceGroup
	})
	mustCreateAccessPeer(t, db, projectionGuid(0xd5), nil)
	disabled := mustCreateAccessPeer(t, db, projectionGuid(0xd6), func(peer *model.Peer) {
		peer.UserId = owner.Id
		peer.AssignmentState = model.PeerAssignmentStateVerified
		peer.HbbsStatus = statusPtr(1)
	})
	mustCreateAccessPeer(t, db, projectionGuid(0xd7), func(peer *model.Peer) {
		peer.MatchState = model.PeerMatchStateQuarantined
		peer.UserId = second.Id
		peer.AssignmentState = model.PeerAssignmentStateUnverified
	})

	reader := &fakeMustLogin{value: true}
	AllService.AccessService.MustLogin = reader
	report, err := AllService.AccessService.Report(0, 1000)
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if !report.MustLogin {
		t.Fatal("report MUST_LOGIN = false, want true")
	}
	if report.Configured {
		t.Fatal("report claimed a configured policy without a row")
	}
	if report.Unassigned != model.AccessUnassignedLoggedIn {
		t.Fatalf("would-be mode = %q, want logged_in for MUST_LOGIN=Y", report.Unassigned)
	}
	want := AccessReportCounts{
		Total: 6, AssignedVerified: 2, AssignedUnverified: 2,
		GroupAssigned: 1, Unassigned: 1, HbbsDisabled: 1,
	}
	if report.Counts != want {
		t.Fatalf("counts = %+v, want %+v", report.Counts, want)
	}
	if report.Unverified.Total != 2 || len(report.Unverified.Devices) != 2 {
		t.Fatalf("unverified list = %+v, want two rows", report.Unverified)
	}
	if report.Unverified.PageSize != int64(AccessReportMaxPageSize) {
		t.Fatalf("page size = %d, want the hard cap %d", report.Unverified.PageSize, AccessReportMaxPageSize)
	}
	if report.Unverified.Page != 1 {
		t.Fatalf("page = %d, want the effective page 1 for a page-0 request", report.Unverified.Page)
	}
	for i, peer := range []*model.Peer{unverified, inconsistent} {
		item := report.Unverified.Devices[i]
		if item.RowId != peer.RowId || item.Id != peer.Id || item.UserId != second.Id ||
			item.Guid == nil || *item.Guid != *peer.Guid {
			t.Fatalf("unverified item %d = %+v, want peer %+v", i, item, peer)
		}
		if item.Before != AccessUnverifiedBefore || item.After != AccessUnverifiedAfter {
			t.Fatalf("unverified item %d consequence = %q/%q", i, item.Before, item.After)
		}
	}
	if report.Unverified.Devices[0].RowId == verified.RowId || report.Unverified.Devices[0].RowId == disabled.RowId {
		t.Fatal("a verified assignment was listed as unverified")
	}

	// A stored valid mode is reported instead of the would-be value.
	if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny}).Error; err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	report, err = AllService.AccessService.Report(1, 10)
	if err != nil {
		t.Fatalf("report with policy: %v", err)
	}
	if !report.Configured || report.Unassigned != model.AccessUnassignedAny {
		t.Fatalf("configured report = %+v, want stored any", report)
	}

	// MUST_LOGIN=N must never be reported as login-required.
	if err := db.Where("id = ?", model.AccessPolicyID).Delete(&model.AccessPolicy{}).Error; err != nil {
		t.Fatalf("clear policy: %v", err)
	}
	reader.value = false
	report, err = AllService.AccessService.Report(1, 10)
	if err != nil {
		t.Fatalf("report with N: %v", err)
	}
	if report.MustLogin || report.Unassigned != model.AccessUnassignedAny {
		t.Fatalf("MUST_LOGIN=N report = %+v, want any", report)
	}

	// An unreachable HBBS is an error, never a zero-filled report.
	reader.err = errors.New("hbbs unreachable")
	report, err = AllService.AccessService.Report(1, 10)
	if report != nil || !errors.Is(err, ErrMustLoginUnavailable) {
		t.Fatalf("unreachable report = %+v, %v; want the HBBS error", report, err)
	}
}

func TestAccessReportPropagatesCountAndListErrors(t *testing.T) {
	t.Run("matched counts", func(t *testing.T) {
		db := newAccessAdminTestDB(t)
		AllService.AccessService.MustLogin = &fakeMustLogin{value: true}
		if err := db.Migrator().DropTable(&model.Peer{}); err != nil {
			t.Fatal(err)
		}
		if report, err := AllService.AccessService.Report(1, 10); report != nil || err == nil || !strings.Contains(err.Error(), "access report: count total") {
			t.Fatalf("report = %+v, error = %v; want count failure", report, err)
		}
	})
	t.Run("unverified list", func(t *testing.T) {
		db := newAccessAdminTestDB(t)
		AllService.AccessService.MustLogin = &fakeMustLogin{value: true}
		callbackName := "test:access_report_list_fail"
		if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]model.Peer); ok {
				_ = tx.AddError(errors.New("list failed"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
		if report, err := AllService.AccessService.Report(1, 10); report != nil || err == nil || !strings.Contains(err.Error(), "access report: list unverified assignments") {
			t.Fatalf("report = %+v, error = %v; want list failure", report, err)
		}
	})
}
