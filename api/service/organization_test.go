package service

import (
	"errors"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"rustdesk-server/api/model"
)

func openOrganizationTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Organization{}, &model.Group{}, &model.User{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	return db
}

func TestDefaultGroupIdForNeverFallsBackToOrg1(t *testing.T) {
	db := openOrganizationTestDB(t)

	if _, err := DefaultGroupIdFor(db, 0); err == nil {
		t.Fatal("org 0 must be rejected")
	}
	if _, err := DefaultGroupIdFor(db, 1); err == nil {
		t.Fatal("missing default group for org 1 must fail closed, not return 1")
	}
	org1, err := CreateOrganization(db, &model.Organization{Name: "Org 1"})
	if err != nil {
		t.Fatalf("create org 1: %v", err)
	}
	if org1.Id != 1 {
		t.Fatalf("first org id = %d, want 1", org1.Id)
	}
	group1, err := DefaultGroupIdFor(db, org1.Id)
	if err != nil {
		t.Fatalf("default group for org 1: %v", err)
	}
	if group1 != 1 {
		t.Fatalf("default group id = %d, want 1", group1)
	}

	// An org with no groups must be an error, never org 1's group.
	if err := db.Create(&model.Organization{Name: "Empty Org"}).Error; err != nil {
		t.Fatalf("create empty org: %v", err)
	}
	if _, err := DefaultGroupIdFor(db, 2); err == nil {
		t.Fatal("org without default group must fail closed, not fall back to org 1")
	}
	if err := EnsureOrganizationGroups(db, 2); err != nil {
		t.Fatalf("ensure groups for org 2: %v", err)
	}
	group2, err := DefaultGroupIdFor(db, 2)
	if err != nil {
		t.Fatalf("default group for org 2: %v", err)
	}
	if group2 == group1 {
		t.Fatalf("org 2 default group = %d, reused org 1 group", group2)
	}
	var groups []model.Group
	if err := db.Where("organization_id = ?", 2).Order("id asc").Find(&groups).Error; err != nil {
		t.Fatalf("read org 2 groups: %v", err)
	}
	if len(groups) != 2 || groups[0].Type != model.GroupTypeDefault || groups[1].Type != model.GroupTypeShare {
		t.Fatalf("org 2 groups = %+v, want default and share groups", groups)
	}
	// EnsureOrganizationGroups is idempotent.
	if err := EnsureOrganizationGroups(db, 2); err != nil {
		t.Fatalf("repeat ensure groups: %v", err)
	}
	var count int64
	if err := db.Model(&model.Group{}).Where("organization_id = ?", 2).Count(&count).Error; err != nil {
		t.Fatalf("count org 2 groups: %v", err)
	}
	if count != 2 {
		t.Fatalf("org 2 group count = %d, want 2 after idempotent retry", count)
	}
}

func TestOrganizationByIdInScope(t *testing.T) {
	db := openOrganizationTestDB(t)
	org1, err := CreateOrganization(db, &model.Organization{Name: "Org One"})
	if err != nil {
		t.Fatalf("create org one: %v", err)
	}
	org2, err := CreateOrganization(db, &model.Organization{Name: "Org Two"})
	if err != nil {
		t.Fatalf("create org two: %v", err)
	}

	for _, tc := range []struct {
		name    string
		scope   Scope
		id      uint
		want    uint
		wantErr error
	}{
		{"global finds first org", GlobalScope(), org1.Id, org1.Id, nil},
		{"global finds second org", GlobalScope(), org2.Id, org2.Id, nil},
		{"org scope finds own org", Scope{OrgId: org1.Id}, org1.Id, org1.Id, nil},
		{"org scope rejects foreign org", Scope{OrgId: org1.Id}, org2.Id, 0, gorm.ErrRecordNotFound},
		{"global absent org", GlobalScope(), 9999, 0, gorm.ErrRecordNotFound},
		{"org scope absent org", Scope{OrgId: org1.Id}, 9999, 0, gorm.ErrRecordNotFound},
		{"zero id", GlobalScope(), 0, 0, gorm.ErrRecordNotFound},
		{"invalid scope", Scope{}, org1.Id, 0, ErrOrgScopeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := OrganizationByIdInScope(db, tc.scope, tc.id)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || got != nil {
					t.Fatalf("OrganizationByIdInScope = %+v, %v; want nil, %v", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got == nil || got.Id != tc.want {
				t.Fatalf("OrganizationByIdInScope = %+v, %v; want org id %d", got, err, tc.want)
			}
		})
	}
}

func TestCreateOrganizationProvisionsGroups(t *testing.T) {
	db := openOrganizationTestDB(t)

	org, err := CreateOrganization(db, &model.Organization{Name: "Acme", SeatLimit: 5})
	if err != nil {
		t.Fatalf("CreateOrganization: %v", err)
	}
	if org.Id == 0 || org.Status != model.OrganizationStatusEnabled || org.SeatLimit != 5 {
		t.Fatalf("created org = %+v, want generated id, enabled status and seat limit 5", org)
	}
	groupID, err := DefaultGroupIdFor(db, org.Id)
	if err != nil {
		t.Fatalf("DefaultGroupIdFor: %v", err)
	}
	var group model.Group
	if err := db.First(&group, groupID).Error; err != nil {
		t.Fatalf("read default group: %v", err)
	}
	if group.OrganizationId != org.Id || group.Type != model.GroupTypeDefault {
		t.Fatalf("default group = %+v, want org %d default group", group, org.Id)
	}
	var share model.Group
	if err := db.Where("organization_id = ? AND type = ?", org.Id, model.GroupTypeShare).First(&share).Error; err != nil {
		t.Fatalf("read share group: %v", err)
	}
	if share.Id == group.Id {
		t.Fatal("share group reuses default group")
	}
	if _, err := CreateOrganization(db, &model.Organization{Name: "  "}); err == nil {
		t.Fatal("empty organization name must be rejected")
	}
	if _, err := CreateOrganization(db, &model.Organization{Id: 42, Name: "Explicit ID"}); err == nil {
		t.Fatal("explicit organization id must be rejected")
	}
}
