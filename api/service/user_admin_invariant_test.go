package service

import (
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestAccountAdminInvariant(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "accounts.db")+"?_txlock=immediate&_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	sqlDB.SetMaxOpenConns(4)
	if err := db.AutoMigrate(&model.User{}, &model.MFAChallenge{}, &model.UserThird{}, &model.AddressBook{},
		&model.AddressBookCollection{}, &model.AddressBookCollectionRule{}, &model.Peer{}, &model.ServerAudit{}, &model.DeviceGroupGrant{}, &model.MutationGuard{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("name = ?", model.MutationGuardGlobal).
		FirstOrCreate(&model.MutationGuard{Name: model.MutationGuardGlobal}).Error; err != nil {
		t.Fatal(err)
	}
	previousDB, previousServices := DB, AllService
	DB = db
	svc := &UserService{}
	AllService = &Service{UserService: svc, PeerService: &PeerService{}}
	t.Cleanup(func() { DB, AllService = previousDB, previousServices })

	active := &model.User{Username: "active", Role: model.RoleAdmin, Status: model.COMMON_STATUS_ENABLE}
	disabled := &model.User{Username: "disabled", Role: model.RoleAdmin, Status: model.COMMON_STATUS_DISABLED}
	for _, user := range []*model.User{active, disabled} {
		if err := db.Create(user).Error; err != nil {
			t.Fatal(err)
		}
	}
	stale := *active
	stale.Role = model.RoleSelfService // The stored role, not the caller's stale role, controls deletion.
	for name, mutate := range map[string]func() error{
		"disable via full update": func() error {
			return svc.Update(&model.User{IdModel: active.IdModel, Status: model.COMMON_STATUS_DISABLED})
		},
		"demote via full update": func() error {
			return svc.Update(&model.User{IdModel: active.IdModel, Role: model.RoleSelfService})
		},
		"demote via admin metadata update": func() error {
			empty := ""
			return svc.UpdateAdmin(&model.User{IdModel: active.IdModel, Role: model.RoleSelfService}, &empty, &empty, &empty)
		},
		"disable via status": func() error {
			return svc.UpdateStatus(active.Id, model.COMMON_STATUS_DISABLED)
		},
		"delete with stale role": func() error { return svc.Delete(&stale, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			if err := mutate(); err == nil || !strings.Contains(err.Error(), "last active admin") {
				t.Fatalf("expected last-active-admin rejection, got %v", err)
			}
			var current model.User
			if err := db.First(&current, active.Id).Error; err != nil || !svc.IsAdmin(&current) || current.Status != model.COMMON_STATUS_ENABLE {
				t.Fatalf("active admin changed after rejected mutation: %v", err)
			}
		})
	}
	if err := svc.Update(&model.User{IdModel: active.IdModel, Nickname: "updated"}); err != nil {
		t.Fatalf("metadata-only update rejected: %v", err)
	}
	var saved model.User
	if err := db.First(&saved, active.Id).Error; err != nil || saved.Nickname != "updated" || !svc.IsAdmin(&saved) || saved.Status != model.COMMON_STATUS_ENABLE {
		t.Fatalf("metadata-only update changed availability or failed to persist: %v", err)
	}
	if err := svc.Update(&model.User{IdModel: active.IdModel, Status: 99}); err == nil {
		t.Fatal("unknown status accepted")
	}
	if err := svc.Update(&model.User{IdModel: active.IdModel, Role: model.Role("owner")}); err == nil {
		t.Fatal("unknown role accepted")
	}
	if err := svc.Update(&model.User{IdModel: model.IdModel{Id: 999999}, Nickname: "missing"}); err == nil {
		t.Fatal("missing account update reported success")
	}
	if err := svc.UpdateStatus(disabled.Id, model.COMMON_STATUS_ENABLE); err != nil {
		t.Fatal(err)
	}
	// A second administrator makes the demotion legitimate. Promoting first is
	// the explicit recovery path the invariant error asks the operator to take.
	promoted := &model.User{Username: "promoted", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(promoted).Error; err != nil {
		t.Fatal(err)
	}
	empty := ""
	if err := svc.UpdateAdmin(&model.User{IdModel: promoted.IdModel, Role: model.RoleAdmin}, &empty, &empty, &empty); err != nil {
		t.Fatalf("promoting another admin failed: %v", err)
	}
	if err := svc.UpdateAdmin(&model.User{IdModel: active.IdModel, Role: model.RoleSelfService}, &empty, &empty, &empty); err != nil {
		t.Fatalf("demoting an admin while others remain failed: %v", err)
	}
	if err := svc.UpdateAdmin(&model.User{IdModel: active.IdModel, Role: model.RoleAdmin}, &empty, &empty, &empty); err != nil {
		t.Fatalf("re-promoting the admin failed: %v", err)
	}
	if err := svc.Delete(promoted, nil); err != nil {
		t.Fatalf("deleting an administrator when others are active failed: %v", err)
	}
	var deleted int64
	if err := db.Model(&model.User{}).Where("id = ?", promoted.Id).Count(&deleted).Error; err != nil || deleted != 0 {
		t.Fatalf("permitted deletion did not remove account: %v", err)
	}
	// Both calls would be safe in isolation with two active admins. Only one
	// may succeed when they race, even though they use different write paths.
	start := make(chan struct{})
	results := make(chan error, 2)
	go func() {
		<-start
		results <- svc.Update(&model.User{IdModel: active.IdModel, Role: model.RoleSelfService})
	}()
	go func() {
		<-start
		results <- svc.Delete(disabled, nil)
	}()
	close(start)
	succeeded := 0
	for i := 0; i < 2; i++ {
		if <-results == nil {
			succeeded++
		}
	}
	if succeeded != 1 {
		t.Fatalf("expected exactly one successful mutation, got %d", succeeded)
	}
	var count int64
	if err := db.Model(&model.User{}).Where("role = ? AND status = ?", model.RoleAdmin, model.COMMON_STATUS_ENABLE).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("expected one active administrator, got %d (%v)", count, err)
	}
}
