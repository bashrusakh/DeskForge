package service

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

func TestCheckedRecipientScope(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.Group{}, &model.User{}); err != nil {
		t.Fatal(err)
	}
	previousDB, previousServices := DB, AllService
	DB = db
	us := &UserService{}
	AllService = &Service{UserService: us, GroupService: &GroupService{}}
	t.Cleanup(func() { DB, AllService = previousDB, previousServices })
	shared := &model.Group{Name: "shared", Type: model.GroupTypeShare}
	private := &model.Group{Name: "private", Type: model.GroupTypeDefault}
	for _, group := range []*model.Group{shared, private} {
		if err := db.Create(group).Error; err != nil {
			t.Fatal(err)
		}
	}
	current := &model.User{Username: "current", GroupId: shared.Id, Role: model.RoleSelfService}
	other := &model.User{Username: "other", GroupId: shared.Id, Role: model.RoleSelfService}
	foreign := &model.User{Username: "foreign", GroupId: private.Id, Role: model.RoleSelfService}
	for _, user := range []*model.User{current, other, foreign} {
		if err := db.Create(user).Error; err != nil {
			t.Fatal(err)
		}
	}
	groups, users, err := us.GroupUsersForShareChecked(current)
	if err != nil || len(groups) != 1 || groups[0].Id != shared.Id || len(users) != 2 {
		t.Fatalf("unexpected shared-group scope: %v", err)
	}
	for _, user := range users {
		if user.GroupId != shared.Id {
			t.Fatal("foreign user leaked")
		}
	}
	groups, users, err = us.GroupUsersForShareChecked(foreign)
	if err != nil || len(groups) != 1 || groups[0].Id != private.Id || len(users) != 1 || users[0].Id != foreign.Id {
		t.Fatalf("unexpected private-group scope: %v", err)
	}
	groups, users, err = us.GroupUsersChecked()
	if err != nil || len(groups) != 2 || len(users) != 3 {
		t.Fatalf("unexpected administrative scope: %v", err)
	}
	if err := db.Migrator().DropTable(&model.User{}); err != nil {
		t.Fatal(err)
	}
	groups, users, err = us.GroupUsersChecked()
	if err == nil || groups != nil || users != nil {
		t.Fatal("partial administrative recipient directory returned")
	}
	groups, users, err = us.GroupUsersForShareChecked(current)
	if err == nil || groups != nil || users != nil {
		t.Fatal("partial personal recipient directory returned")
	}
}
