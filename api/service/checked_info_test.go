package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestCheckedLookupHelpersDistinguishAbsentAndDatabaseFailure(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser("checked-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	other := f.createUser("checked-other", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	coll := f.createCollection(owner.Id, "checked collection")
	foreignColl := f.createCollection(other.Id, "foreign collection")
	tag := &model.Tag{UserId: owner.Id, CollectionId: coll.Id, Name: "checked-tag"}
	rule := &model.AddressBookCollectionRule{
		UserId: owner.Id, CollectionId: coll.Id, Rule: 1,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: owner.Id,
	}
	book := &model.AddressBook{Id: "checked-peer", UserId: owner.Id, CollectionId: coll.Id}
	for _, row := range []any{tag, rule, book} {
		if err := f.db.Create(row).Error; err != nil {
			t.Fatalf("seed checked fixture: %v", err)
		}
	}

	if ok, err := AllService.AddressBookService.CheckCollectionOwnerChecked(owner.Id, coll.Id); err != nil || !ok {
		t.Fatalf("owned collection check = %v, %v; want true, nil", ok, err)
	}
	for _, tc := range []struct {
		name string
		uid  uint
		cid  uint
	}{
		{"foreign owner", owner.Id, foreignColl.Id},
		{"missing collection", owner.Id, 999999},
	} {
		if ok, err := AllService.AddressBookService.CheckCollectionOwnerChecked(tc.uid, tc.cid); err != nil || ok {
			t.Fatalf("%s collection check = %v, %v; want false, nil", tc.name, ok, err)
		}
	}

	if user, err := AllService.UserService.InfoByIdChecked(owner.Id); err != nil || user == nil || user.Id != owner.Id {
		t.Fatalf("existing user lookup = %+v, %v", user, err)
	}
	if user, err := AllService.UserService.InfoByIdChecked(999999); err != nil || user != nil {
		t.Fatalf("missing user lookup = %+v, %v; want nil, nil", user, err)
	}
	if group, err := AllService.GroupService.InfoByIdChecked(f.groupA.Id); err != nil || group == nil || group.Id != f.groupA.Id {
		t.Fatalf("existing group lookup = %+v, %v", group, err)
	}
	if group, err := AllService.GroupService.InfoByIdChecked(999999); err != nil || group != nil {
		t.Fatalf("missing group lookup = %+v, %v; want nil, nil", group, err)
	}
	if group, err := AllService.GroupService.InfoByIdInScopeChecked(scopeA(f), f.groupA.Id); err != nil || group == nil {
		t.Fatalf("in-scope group lookup = %+v, %v", group, err)
	}
	for _, tc := range []struct {
		name  string
		scope Scope
		id    uint
	}{
		{"foreign scope", scopeA(f), f.groupB.Id},
		{"missing group", scopeA(f), 999999},
	} {
		if group, err := AllService.GroupService.InfoByIdInScopeChecked(tc.scope, tc.id); err != nil || group != nil {
			t.Fatalf("%s lookup = %+v, %v; want nil, nil", tc.name, group, err)
		}
	}
	if got, err := AllService.TagService.InfoByIdChecked(tag.Id); err != nil || got == nil || got.Id != tag.Id {
		t.Fatalf("existing tag lookup = %+v, %v", got, err)
	}
	if got, err := AllService.TagService.InfoByIdChecked(999999); err != nil || got != nil {
		t.Fatalf("missing tag lookup = %+v, %v; want nil, nil", got, err)
	}
	if got, err := AllService.AddressBookService.RuleInfoByIdChecked(rule.Id); err != nil || got == nil || got.Id != rule.Id {
		t.Fatalf("existing rule lookup = %+v, %v", got, err)
	}
	if got, err := AllService.AddressBookService.RuleInfoByIdChecked(999999); err != nil || got != nil {
		t.Fatalf("missing rule lookup = %+v, %v; want nil, nil", got, err)
	}
	if got, err := AllService.AddressBookService.RuleInfoByToIdAndCidChecked(rule.Type, rule.ToId, rule.CollectionId); err != nil || got == nil || got.Id != rule.Id {
		t.Fatalf("existing duplicate rule lookup = %+v, %v", got, err)
	}
	if got, err := AllService.AddressBookService.RuleInfoByToIdAndCidChecked(rule.Type, 999999, rule.CollectionId); err != nil || got != nil {
		t.Fatalf("missing duplicate rule lookup = %+v, %v; want nil, nil", got, err)
	}
	if got, err := AllService.AddressBookService.CollectionInfoByIdChecked(coll.Id); err != nil || got == nil || got.Id != coll.Id {
		t.Fatalf("existing collection lookup = %+v, %v", got, err)
	}
	if got, err := AllService.AddressBookService.CollectionInfoByIdChecked(999999); err != nil || got != nil {
		t.Fatalf("missing collection lookup = %+v, %v; want nil, nil", got, err)
	}
	if got, err := AllService.AddressBookService.InfoByRowIdChecked(book.RowId); err != nil || got == nil || got.RowId != book.RowId {
		t.Fatalf("existing address book lookup = %+v, %v", got, err)
	}
	if got, err := AllService.AddressBookService.InfoByRowIdChecked(999999); err != nil || got != nil {
		t.Fatalf("missing address book lookup = %+v, %v; want nil, nil", got, err)
	}

	failing := false
	const callbackName = "test:checked_lookup_database_failure"
	if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if failing {
			_ = tx.AddError(errors.New("injected checked query failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })

	checks := []struct {
		name string
		run  func() error
	}{
		{"collection owner", func() error {
			_, err := AllService.AddressBookService.CheckCollectionOwnerChecked(owner.Id, coll.Id)
			return err
		}},
		{"user info", func() error {
			_, err := AllService.UserService.InfoByIdChecked(owner.Id)
			return err
		}},
		{"group info", func() error {
			_, err := AllService.GroupService.InfoByIdChecked(f.groupA.Id)
			return err
		}},
		{"group info in scope", func() error {
			_, err := AllService.GroupService.InfoByIdInScopeChecked(scopeA(f), f.groupA.Id)
			return err
		}},
		{"tag info", func() error {
			_, err := AllService.TagService.InfoByIdChecked(tag.Id)
			return err
		}},
		{"rule info", func() error {
			_, err := AllService.AddressBookService.RuleInfoByIdChecked(rule.Id)
			return err
		}},
		{"rule duplicate info", func() error {
			_, err := AllService.AddressBookService.RuleInfoByToIdAndCidChecked(rule.Type, rule.ToId, rule.CollectionId)
			return err
		}},
		{"collection info", func() error {
			_, err := AllService.AddressBookService.CollectionInfoByIdChecked(coll.Id)
			return err
		}},
		{"address book info", func() error {
			_, err := AllService.AddressBookService.InfoByRowIdChecked(book.RowId)
			return err
		}},
	}
	for _, phase := range []string{"database failure", "nil database"} {
		failing = phase == "database failure"
		if phase == "nil database" {
			DB = nil
		}
		for _, tc := range checks {
			if err := tc.run(); err == nil {
				t.Fatalf("%s: %s swallowed an error", phase, tc.name)
			}
		}
	}
	DB = f.db
	failing = false

	// Legacy wrappers keep collapsing errors into zero values for existing callers.
	failing = true
	if ok := AllService.AddressBookService.CheckCollectionOwner(owner.Id, coll.Id); ok {
		t.Fatal("legacy CheckCollectionOwner unexpectedly reported ownership on query failure")
	}
	if got := AllService.UserService.InfoById(owner.Id); got == nil || got.Id != 0 {
		t.Fatalf("legacy InfoById on failure = %+v, want zero struct", got)
	}
	if got := AllService.GroupService.InfoById(f.groupA.Id); got == nil || got.Id != 0 {
		t.Fatalf("legacy group InfoById on failure = %+v, want zero struct", got)
	}
	if got := AllService.TagService.InfoById(tag.Id); got == nil || got.Id != 0 {
		t.Fatalf("legacy tag InfoById on failure = %+v, want zero struct", got)
	}
	if got := AllService.AddressBookService.RuleInfoById(rule.Id); got == nil || got.Id != 0 {
		t.Fatalf("legacy rule InfoById on failure = %+v, want zero struct", got)
	}
	if got := AllService.AddressBookService.InfoByRowId(book.RowId); got == nil || got.RowId != 0 {
		t.Fatalf("legacy address book InfoByRowId on failure = %+v, want zero struct", got)
	}
	if got := AllService.GroupService.InfoByIdInScope(scopeA(f), f.groupA.Id); got == nil || got.Id != 0 {
		t.Fatalf("legacy InfoByIdInScope on failure = %+v, want zero struct", got)
	}
	failing = false
}
