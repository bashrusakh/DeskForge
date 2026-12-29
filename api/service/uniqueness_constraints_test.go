package service

import (
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func requireNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requireDuplicateKey(t *testing.T, err error, label string) {
	t.Helper()
	if !isDuplicateKeyError(err) {
		t.Fatalf("%s error = %v, want unique violation", label, err)
	}
}

func TestUniquenessConstraintsRejectDuplicateWrites(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	db := newSecretPersistenceDB(t, &model.AddressBookCollectionRule{}, &model.UserToken{}, &model.ShareRecord{}, &model.User{})
	for _, id := range []uint{1, 9} {
		if err := db.Create(&model.User{IdModel: model.IdModel{Id: id}, Username: fmt.Sprintf("rule-owner-%d", id)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	rules := &AddressBookService{}
	rule := &model.AddressBookCollectionRule{
		UserId: 1, CollectionId: 2, ToId: 3,
		Type: model.ShareAddressBookRuleTypePersonal, Rule: model.ShareAddressBookRuleRuleRead,
	}
	requireNoError(t, rules.CreateRule(rule))
	duplicate := *rule
	duplicate.Id, duplicate.UserId, duplicate.Rule = 0, 9, model.ShareAddressBookRuleRuleFullControl
	requireDuplicateKey(t, rules.CreateRule(&duplicate), "duplicate rule create")
	other := &model.AddressBookCollectionRule{
		UserId: 1, CollectionId: 2, ToId: 4,
		Type: model.ShareAddressBookRuleTypePersonal, Rule: model.ShareAddressBookRuleRuleRead,
	}
	requireNoError(t, rules.CreateRule(other))
	other.ToId = 3
	requireDuplicateKey(t, rules.UpdateRule(other), "duplicate rule update")
	assertRowCount(t, db, &model.AddressBookCollectionRule{}, 2)

	requireNoError(t, db.Create(&model.UserToken{UserId: 1, Token: "duplicate-token"}).Error)
	requireDuplicateKey(t, db.Create(&model.UserToken{UserId: 2, Token: "duplicate-token"}).Error, "duplicate token")
	shares := &ShareRecordService{}
	requireNoError(t, shares.Create(&model.ShareRecord{UserId: 1, PeerId: "p", ShareToken: "share-token", Password: "one"}))
	duplicateShare := shares.Create(&model.ShareRecord{
		UserId: 2, PeerId: "q", ShareToken: "share-token", Password: "two",
	})
	requireDuplicateKey(t, duplicateShare, "duplicate share")
	if duplicateShare.Error() != "failed to create share record" || strings.Contains(duplicateShare.Error(), "share-token") {
		t.Fatalf("duplicate share error leaked detail: %q", duplicateShare.Error())
	}
	assertRowCount(t, db, &model.ShareRecord{}, 1)
}

func TestPersistCmdConflictSafeStateWrites(t *testing.T) {
	db := newSecretPersistenceDB(t, &model.ServerCmdState{})
	svc := &ServerCmdService{}
	idTarget := model.ServerCmdTargetIdServer
	for i := 0; i < 2; i++ {
		requireNoError(t, svc.PersistCmd(idTarget, "custom-add", "value"))
	}
	var added []model.ServerCmdState
	if err := db.Where("target = ? AND cmd = ? AND option = ?", idTarget, "custom-add", "value").Find(&added).Error; err != nil || len(added) != 1 {
		t.Fatalf("duplicate add rows = %d (%v), want 1", len(added), err)
	}
	if added[0].IdentityKey == nil || *added[0].IdentityKey != model.ServerCmdStateIdentityKey(idTarget, "custom-add", "value") {
		t.Fatal("persisted add has no canonical identity key")
	}
	requireNoError(t, db.Model(&model.ServerCmdState{}).
		Where("target = ? AND cmd = ? AND option = ?", idTarget, "custom-add", "value").
		UpdateColumn("identity_key", nil).Error)
	requireNoError(t, svc.PersistCmd(idTarget, "custom-add", "value"))
	if err := db.Where("target = ? AND cmd = ? AND option = ?", idTarget, "custom-add", "value").Find(&added).Error; err != nil || len(added) != 1 {
		t.Fatalf("legacy null-key add rows = %d (%v), want 1", len(added), err)
	}

	for _, option := range []string{"Y", "N"} {
		requireNoError(t, svc.PersistCmd(idTarget, "ml", option))
	}
	var ml []model.ServerCmdState
	if err := db.Where("target = ? AND cmd = ?", idTarget, "ml").Find(&ml).Error; err != nil ||
		len(ml) != 1 || ml[0].Option != "N" {
		t.Fatalf("replace ml rows = %+v (%v), want one row with option N", ml, err)
	}
	for _, command := range []struct{ cmd, option string }{{"relay-servers", "a.example"}, {"rs", "b.example"}} {
		requireNoError(t, svc.PersistCmd(idTarget, command.cmd, command.option))
	}
	var relayRows []model.ServerCmdState
	if err := db.Where("target = ? AND cmd IN ?", idTarget, []string{"rs", "relay-servers"}).Find(&relayRows).Error; err != nil {
		t.Fatal(err)
	}
	if len(relayRows) != 1 || relayRows[0].Cmd != "rs" || relayRows[0].Option != "b.example" {
		t.Fatalf("relay replace rows = %+v, want one canonical rs row with last value", relayRows)
	}
}

func TestPersistRelayListDiffPreservesCanonicalRows(t *testing.T) {
	db := newSecretPersistenceDB(t, &model.ServerCmdState{})
	svc := &ServerCmdService{}
	target := model.ServerCmdTargetRelayServer
	seed := []*model.ServerCmdState{
		{Target: target, Cmd: "blocklist-add", Option: "192.0.2.1"},
		{Target: target, Cmd: "blocklist-add", Option: "192.0.2.2"},
		{Target: target, Cmd: "blacklist-add", Option: "198.51.100.1"},
	}
	ids := map[string]uint{}
	for _, row := range seed {
		requireNoError(t, db.Create(row).Error)
		ids[row.Option] = row.Id
	}
	writes := 0
	requireNoError(t, db.Callback().Create().Before("gorm:create").Register("test:count_create", func(*gorm.DB) { writes++ }))
	requireNoError(t, db.Callback().Update().Before("gorm:update").Register("test:count_update", func(*gorm.DB) { writes++ }))
	requireNoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:count_delete", func(*gorm.DB) { writes++ }))
	persist := func(cmd, option string, wantWrites int) {
		t.Helper()
		writes = 0
		requireNoError(t, svc.PersistCmd(target, cmd, option))
		if writes != wantWrites {
			t.Fatalf("%s %q wrote %d times, want %d", cmd, option, writes, wantWrites)
		}
	}
	checkIDs := func(want ...string) {
		t.Helper()
		for _, option := range want {
			var row model.ServerCmdState
			requireNoError(t, db.First(&row, "target = ? AND cmd = ? AND option = ?", target, "blocklist-add", option).Error)
			if row.Id != ids[option] {
				t.Fatalf("canonical row %q id = %d, want preserved %d", option, row.Id, ids[option])
			}
		}
	}
	countBlocklist := func() int64 {
		var n int64
		requireNoError(t, db.Model(&model.ServerCmdState{}).Where("target = ? AND cmd = ?", target, "blocklist-add").Count(&n).Error)
		return n
	}
	persist("Ba", "192.0.2.1", 0)
	persist("Br", "192.0.2.9", 0)
	persist("Ba", "192.0.2.3", 1)
	var added model.ServerCmdState
	requireNoError(t, db.First(&added, "target = ? AND cmd = ? AND option = ?", target, "blocklist-add", "192.0.2.3").Error)
	ids["192.0.2.3"] = added.Id
	checkIDs("192.0.2.1", "192.0.2.2", "192.0.2.3")
	if got := countBlocklist(); got != 3 {
		t.Fatalf("blocklist rows = %d, want 3", got)
	}
	persist("Br", "192.0.2.2", 1)
	checkIDs("192.0.2.1", "192.0.2.3")
	persist("blocklist-remove", "all", 1)
	if got := countBlocklist(); got != 0 {
		t.Fatalf("blocklist rows after clear = %d, want 0", got)
	}
	requireNoError(t, db.First(&model.ServerCmdState{}, "id = ?", seed[2].Id).Error)
	persist("Ba", "192.0.2.4|192.0.2.5", 1)
	var batchCount, nullKeys int64
	requireNoError(t, db.Model(&model.ServerCmdState{}).
		Where("target = ? AND cmd = ? AND option IN ?", target, "blocklist-add", []string{"192.0.2.4", "192.0.2.5"}).
		Count(&batchCount).Error)
	requireNoError(t, db.Model(&model.ServerCmdState{}).
		Where("target = ? AND cmd = ? AND option IN ? AND identity_key IS NULL", target, "blocklist-add", []string{"192.0.2.4", "192.0.2.5"}).
		Count(&nullKeys).Error)
	if batchCount != 2 || nullKeys != 0 {
		t.Fatalf("batch-created rows = %d with %d missing identity keys, want 2/0", batchCount, nullKeys)
	}
}
