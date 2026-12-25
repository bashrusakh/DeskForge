package service

import (
	"errors"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

func openScopeTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Group{}, &model.User{}, &model.Organization{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func TestScopeValidationNeverMatchesAll(t *testing.T) {
	if err := (Scope{}).Validate(); !errors.Is(err, ErrOrgScopeRequired) {
		t.Fatalf("zero scope error = %v, want ErrOrgScopeRequired", err)
	}
	if err := (Scope{Global: true, OrgId: 1}).Validate(); !errors.Is(err, ErrScopeInvalid) {
		t.Fatalf("mixed scope error = %v, want ErrScopeInvalid", err)
	}
	if err := (Scope{Global: true}).Validate(); err != nil {
		t.Fatalf("global scope: %v", err)
	}
	if _, err := OrgScope(0); !errors.Is(err, ErrOrgScopeRequired) {
		t.Fatalf("OrgScope(0) error = %v", err)
	}
	scope, err := OrgScope(2)
	if err != nil || scope.OrgId != 2 || scope.Global {
		t.Fatalf("OrgScope(2) = %+v, %v", scope, err)
	}
	if (Scope{}).Kind() != ScopeKindInvalid || (Scope{Global: true}).Kind() != ScopeKindGlobal || scope.Kind() != ScopeKindOrg {
		t.Fatalf("scope kinds: zero=%q global=%q org=%q", (Scope{}).Kind(), GlobalScope().Kind(), scope.Kind())
	}
	if _, err := ScopeQuery(nil, GlobalScope()); err == nil {
		t.Fatal("nil db must fail")
	}
	db := openScopeTestDB(t)
	if _, err := ScopeQuery(db, Scope{}); !errors.Is(err, ErrOrgScopeRequired) {
		t.Fatalf("ScopeQuery zero error = %v", err)
	}
	if err := FirstInScope(db, Scope{}, &model.Group{}, ""); !errors.Is(err, ErrOrgScopeRequired) {
		t.Fatalf("FirstInScope zero error = %v", err)
	}
	if err := AllInScope(db, Scope{}, &[]model.Group{}, ""); !errors.Is(err, ErrOrgScopeRequired) {
		t.Fatalf("AllInScope zero error = %v", err)
	}
}

func TestScopeQueryFirstAndAllInScope(t *testing.T) {
	db := openScopeTestDB(t)
	groups := []model.Group{
		{Name: "org1-a", OrganizationId: 1, Type: model.GroupTypeDefault},
		{Name: "org2-a", OrganizationId: 2, Type: model.GroupTypeDefault},
		{Name: "server", OrganizationId: 0, Type: 3},
	}
	for i := range groups {
		if err := db.Create(&groups[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	scoped, err := ScopeQuery(db.Model(&model.Group{}), Scope{OrgId: 1})
	if err != nil {
		t.Fatal(err)
	}
	var rows []model.Group
	if err := scoped.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].OrganizationId != 1 {
		t.Fatalf("org1 rows = %+v, want only org1", rows)
	}
	var all []model.Group
	if err := AllInScope(db, GlobalScope(), &all, ""); err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("global rows = %d, want 3", len(all))
	}
	var allScoped []model.Group
	if err := AllInScope(db, Scope{OrgId: 2}, &allScoped, ""); err != nil {
		t.Fatal(err)
	}
	if len(allScoped) != 1 || allScoped[0].OrganizationId != 2 {
		t.Fatalf("org2 rows = %+v", allScoped)
	}

	var owned model.Group
	if err := FirstInScope(db, Scope{OrgId: 1}, &owned, "id = ?", groups[0].Id); err != nil {
		t.Fatalf("own row: %v", err)
	}
	if owned.Id != groups[0].Id {
		t.Fatalf("own row id = %d", owned.Id)
	}
	var foreign model.Group
	if err := FirstInScope(db, Scope{OrgId: 1}, &foreign, "id = ?", groups[1].Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign row error = %v, want record not found", err)
	}
	var absent model.Group
	if err := FirstInScope(db, Scope{OrgId: 1}, &absent, "id = ?", 9999); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("absent row error = %v, want record not found", err)
	}
}

func TestScopeBatchRejectsWholeMixedBatch(t *testing.T) {
	db := openScopeTestDB(t)
	groups := []model.Group{
		{Name: "a", OrganizationId: 1, Type: model.GroupTypeDefault},
		{Name: "b", OrganizationId: 1, Type: model.GroupTypeDefault},
		{Name: "c", OrganizationId: 2, Type: model.GroupTypeDefault},
	}
	for i := range groups {
		if err := db.Create(&groups[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows, err := AllByIDsInScope[model.Group](db, Scope{OrgId: 1}, []uint{groups[0].Id, groups[1].Id, groups[0].Id})
	if err != nil {
		t.Fatalf("own batch: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("own batch rows = %d, want 2", len(rows))
	}
	rows, err = AllByIDsInScope[model.Group](db, Scope{OrgId: 1}, []uint{groups[0].Id, groups[2].Id})
	if !errors.Is(err, gorm.ErrRecordNotFound) || rows != nil {
		t.Fatalf("mixed batch = %v, %v; want record not found and no rows", rows, err)
	}
	rows, err = AllByIDsInScope[model.Group](db, Scope{OrgId: 1}, []uint{groups[0].Id, 9999})
	if !errors.Is(err, gorm.ErrRecordNotFound) || rows != nil {
		t.Fatalf("missing batch = %v, %v; want record not found and no rows", rows, err)
	}
	rows, err = AllByIDsInScope[model.Group](db, Scope{OrgId: 1}, nil)
	if err != nil || len(rows) != 0 {
		t.Fatalf("empty batch = %v, %v", rows, err)
	}
	if _, err := AllByIDsInScope[model.Group](db, Scope{}, []uint{groups[0].Id}); !errors.Is(err, ErrOrgScopeRequired) {
		t.Fatalf("invalid scope batch error = %v", err)
	}
}
