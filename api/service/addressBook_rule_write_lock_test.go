package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

func lockTestTable(tx *gorm.DB) string {
	if tx.Statement.Schema != nil {
		return tx.Statement.Schema.Table
	}
	return tx.Statement.Table
}

func lockTestLocksUpdate(tx *gorm.DB) bool {
	locking, ok := tx.Statement.Clauses["FOR"].Expression.(clause.Locking)
	return ok && locking.Strength == clause.LockingStrengthUpdate
}

func newRuleLockFixture(t *testing.T, enabled bool) (*orgScopeFixture, *model.User, *model.User, *model.User, *model.AddressBookCollection) {
	t.Helper()
	f := newOrgScopeFixture(t, enabled)
	owner := f.createUser("rule-lock-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	target1 := f.createUser("rule-lock-target-1", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	target2 := f.createUser("rule-lock-target-2", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	collection := f.createCollection(owner.Id, "rule-lock-collection")
	return f, owner, target1, target2, collection
}

func TestRuleWritesLockCollectionBeforeRuleMutation(t *testing.T) {
	f, owner, target1, target2, collection := newRuleLockFixture(t, true)
	svc := AllService.AddressBookService
	rule := &model.AddressBookCollectionRule{
		UserId: owner.Id, CollectionId: collection.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: target1.Id,
	}
	if err := svc.CreateRule(rule); err != nil {
		t.Fatalf("seed rule: %v", err)
	}

	var (
		recording              bool
		seq                    int
		collectionQueries      int
		lockedCollectionQuery  int
		firstCollectionLock    int
		firstTagRuleQueryLock  int
		firstRuleMutationEvent int
	)
	reset := func() {
		recording = true
		seq, collectionQueries, lockedCollectionQuery = 0, 0, 0
		firstCollectionLock, firstTagRuleQueryLock, firstRuleMutationEvent = 0, 0, 0
	}
	const (
		queryCallback  = "test:rule_write_lock_query"
		createCallback = "test:rule_write_lock_create"
		updateCallback = "test:rule_write_lock_update"
	)
	if err := f.db.Callback().Query().Before("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
		if !recording {
			return
		}
		switch lockTestTable(tx) {
		case "address_book_collections":
			seq++
			collectionQueries++
			if lockTestLocksUpdate(tx) {
				lockedCollectionQuery++
				if firstCollectionLock == 0 {
					firstCollectionLock = seq
				}
			}
		case "address_book_collection_rules":
			if lockTestLocksUpdate(tx) {
				seq++
				if firstTagRuleQueryLock == 0 {
					firstTagRuleQueryLock = seq
				}
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Callback().Create().Before("gorm:create").Register(createCallback, func(tx *gorm.DB) {
		if recording && lockTestTable(tx) == "address_book_collection_rules" {
			seq++
			if firstRuleMutationEvent == 0 {
				firstRuleMutationEvent = seq
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Callback().Update().Before("gorm:update").Register(updateCallback, func(tx *gorm.DB) {
		if recording && lockTestTable(tx) == "address_book_collection_rules" {
			seq++
			if firstRuleMutationEvent == 0 {
				firstRuleMutationEvent = seq
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = f.db.Callback().Query().Remove(queryCallback)
		_ = f.db.Callback().Create().Remove(createCallback)
		_ = f.db.Callback().Update().Remove(updateCallback)
	})

	t.Run("create", func(t *testing.T) {
		reset()
		created := &model.AddressBookCollectionRule{
			UserId: owner.Id, CollectionId: collection.Id, Rule: model.ShareAddressBookRuleRuleRead,
			Type: model.ShareAddressBookRuleTypePersonal, ToId: target1.Id,
		}
		// Change the target so the unique rule identity does not collide with
		// the seeded rule (type=personal, collection, to_id=target1).
		created.ToId = target2.Id
		err := svc.CreateRule(created)
		recording = false
		if err != nil {
			t.Fatalf("CreateRule: %v", err)
		}
		if collectionQueries == 0 || lockedCollectionQuery != collectionQueries || firstCollectionLock == 0 {
			t.Fatalf("create collection queries=%d locked=%d firstLock=%d, want all locked",
				collectionQueries, lockedCollectionQuery, firstCollectionLock)
		}
		if firstRuleMutationEvent == 0 || firstRuleMutationEvent <= firstCollectionLock {
			t.Fatalf("create rule mutation seq=%d collection lock seq=%d, want collection lock first",
				firstRuleMutationEvent, firstCollectionLock)
		}
	})

	t.Run("update", func(t *testing.T) {
		reset()
		update := *rule
		update.Rule = model.ShareAddressBookRuleRuleReadWrite
		err := svc.UpdateRule(&update)
		recording = false
		if err != nil {
			t.Fatalf("UpdateRule: %v", err)
		}
		if collectionQueries == 0 || lockedCollectionQuery != collectionQueries || firstCollectionLock == 0 {
			t.Fatalf("update collection queries=%d locked=%d firstLock=%d, want all locked",
				collectionQueries, lockedCollectionQuery, firstCollectionLock)
		}
		if firstRuleMutationEvent == 0 || firstRuleMutationEvent <= firstCollectionLock {
			t.Fatalf("update rule mutation seq=%d collection lock seq=%d, want collection lock first",
				firstRuleMutationEvent, firstCollectionLock)
		}
		if firstTagRuleQueryLock != 0 && firstTagRuleQueryLock < firstCollectionLock {
			t.Fatalf("locked rule read seq=%d before collection lock seq=%d",
				firstTagRuleQueryLock, firstCollectionLock)
		}
	})
}

func TestRuleCreateLocksAgainstConcurrentCollectionDelete(t *testing.T) {
	f, owner, target, _, collection := newRuleLockFixture(t, true)
	svc := AllService.AddressBookService

	lastCollectionLocked := false
	const (
		beforeCallback = "test:rule_orphan_query_before"
		afterCallback  = "test:rule_orphan_query_after"
	)
	if err := f.db.Callback().Query().Before("gorm:query").Register(beforeCallback, func(tx *gorm.DB) {
		if lockTestTable(tx) == "address_book_collections" {
			lastCollectionLocked = lockTestLocksUpdate(tx)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Callback().Query().After("gorm:query").Register(afterCallback, func(tx *gorm.DB) {
		if lockTestTable(tx) != "address_book_collections" || lastCollectionLocked {
			return
		}
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
			"DELETE FROM address_book_collections WHERE id = ?", collection.Id); err != nil {
			_ = tx.AddError(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = f.db.Callback().Query().Remove(beforeCallback)
		_ = f.db.Callback().Query().Remove(afterCallback)
	})

	rule := &model.AddressBookCollectionRule{
		UserId: owner.Id, CollectionId: collection.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: target.Id,
	}
	if err := svc.CreateRule(rule); err != nil {
		t.Fatalf("CreateRule with locked collection: %v", err)
	}
	// A locked validation keeps DeleteCollection from interleaving; once the
	// create commits, deleting the collection removes the child rule too.
	if err := svc.DeleteCollection(collection); err != nil {
		t.Fatalf("DeleteCollection after locked create: %v", err)
	}
	var children int64
	if err := f.db.Model(&model.AddressBookCollectionRule{}).
		Where("collection_id = ?", collection.Id).Count(&children).Error; err != nil || children != 0 {
		t.Fatalf("orphan rules after collection delete = %d err=%v", children, err)
	}
}

func TestUpdateRuleVanishedOrReassignedRowReturnsNotFound(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		for _, tc := range []struct {
			name   string
			mutate func(*model.AddressBookCollectionRule)
			sql    string
		}{
			{
				name: "vanished",
				mutate: func(rule *model.AddressBookCollectionRule) {
					rule.Rule = model.ShareAddressBookRuleRuleReadWrite
					rule.ToId = 0 // filled from fixture below
				},
				sql: "DELETE FROM address_book_collection_rules WHERE id = ?",
			},
			{
				name: "vanished no-op",
				mutate: func(rule *model.AddressBookCollectionRule) {
					// Keep every requested field equal to the stored row so a
					// MySQL changed-rows no-op cannot mask the deleted row.
				},
				sql: "DELETE FROM address_book_collection_rules WHERE id = ?",
			},
			{
				name: "owner reassigned",
				mutate: func(rule *model.AddressBookCollectionRule) {
					rule.Rule = model.ShareAddressBookRuleRuleReadWrite
					rule.ToId = 0 // filled from fixture below
				},
				sql: "UPDATE address_book_collection_rules SET user_id = ? WHERE id = ?",
			},
		} {
			t.Run(flagName+"/"+tc.name, func(t *testing.T) {
				f, owner, target1, target2, collection := newRuleLockFixture(t, enabled)
				svc := AllService.AddressBookService
				rule := &model.AddressBookCollectionRule{
					UserId: owner.Id, CollectionId: collection.Id, Rule: model.ShareAddressBookRuleRuleRead,
					Type: model.ShareAddressBookRuleTypePersonal, ToId: target1.Id,
				}
				if err := svc.CreateRule(rule); err != nil {
					t.Fatalf("seed rule: %v", err)
				}
				armed := false
				callbackName := "test:rule_race_" + flagName + "_" + tc.name
				if err := f.db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
					if !armed || lockTestTable(tx) != "address_book_collection_rules" {
						return
					}
					armed = false
					var err error
					if tc.name == "owner reassigned" {
						_, err = tx.Statement.ConnPool.ExecContext(tx.Statement.Context, tc.sql, target2.Id, rule.Id)
					} else {
						_, err = tx.Statement.ConnPool.ExecContext(tx.Statement.Context, tc.sql, rule.Id)
					}
					if err != nil {
						_ = tx.AddError(err)
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = f.db.Callback().Update().Remove(callbackName) })

				update := *rule
				tc.mutate(&update)
				if tc.name != "vanished no-op" {
					update.ToId = target2.Id
				}
				armed = true
				err := svc.UpdateRule(&update)
				if armed {
					t.Fatal("rule race callback did not run")
				}
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("UpdateRule(%s) error = %v, want gorm.ErrRecordNotFound", tc.name, err)
				}
			})
		}
	}
}

func TestUpdateRuleSurvivesMySQLChangedRows(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			f, owner, target1, target2, collection := newRuleLockFixture(t, enabled)
			svc := AllService.AddressBookService
			forceZeroRowsAffectedOnUpdate(t, f.db, "address_book_collection_rules")
			rule := &model.AddressBookCollectionRule{
				UserId: owner.Id, CollectionId: collection.Id, Rule: model.ShareAddressBookRuleRuleRead,
				Type: model.ShareAddressBookRuleTypePersonal, ToId: target1.Id,
			}
			if err := svc.CreateRule(rule); err != nil {
				t.Fatalf("seed rule: %v", err)
			}
			noop := *rule
			if err := svc.UpdateRule(&noop); err != nil {
				t.Fatalf("no-op UpdateRule: %v", err)
			}
			changed := *rule
			changed.Rule = model.ShareAddressBookRuleRuleReadWrite
			changed.ToId = target2.Id
			if err := svc.UpdateRule(&changed); err != nil {
				t.Fatalf("changed UpdateRule: %v", err)
			}
			var stored model.AddressBookCollectionRule
			if err := f.db.First(&stored, rule.Id).Error; err != nil ||
				stored.Rule != model.ShareAddressBookRuleRuleReadWrite || stored.ToId != target2.Id {
				t.Fatalf("stored updated rule = %+v err=%v", stored, err)
			}
			missing := changed
			missing.Id = 999999
			if err := svc.UpdateRule(&missing); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("missing UpdateRule error = %v, want gorm.ErrRecordNotFound", err)
			}
		})
	}
}
