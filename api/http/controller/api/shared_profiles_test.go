package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func setupSharedProfilesDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupAbPeersDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}); err != nil {
		t.Fatalf("migrate shared profile tables: %v", err)
	}
	return db
}

// seedSharedProfiles creates the current user's personal collection and two
// collections shared through personal and group rules.
func seedSharedProfiles(t *testing.T, db *gorm.DB) (personalId, groupId uint) {
	t.Helper()
	create := func(value any) {
		t.Helper()
		if err := db.Create(value).Error; err != nil {
			t.Fatalf("seed shared profile %T: %v", value, err)
		}
	}
	create(&model.User{IdModel: model.IdModel{Id: 8}, Username: "alice", GroupId: 2})
	create(&model.AddressBookCollection{IdModel: model.IdModel{Id: 1}, UserId: 7, Name: "mine"})
	personal := &model.AddressBookCollection{UserId: 8, Name: "shared"}
	create(personal)
	group := &model.AddressBookCollection{UserId: 8, Name: "group-shared"}
	create(group)
	create(&model.AddressBookCollectionRule{
		UserId: 8, CollectionId: personal.Id, Rule: model.ShareAddressBookRuleRuleReadWrite,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: 7,
	})
	create(&model.AddressBookCollectionRule{
		UserId: 8, CollectionId: group.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypeGroup, ToId: 1,
	})
	return personal.Id, group.Id
}

func failSharedProfilesFindAfter(t *testing.T, db *gorm.DB, dest any, skip int) {
	t.Helper()
	name := fmt.Sprintf("test:shared_profiles_find_%T_%d", dest, skip)
	want := reflect.TypeOf(dest)
	matches := 0
	if err := db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if reflect.TypeOf(tx.Statement.Dest) != want {
			return
		}
		matches++
		if matches > skip {
			_ = tx.AddError(errors.New("injected query failure"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

func callSharedProfiles(t *testing.T, caller *model.User) (status int, body string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("SharedProfiles panicked: %v", r)
		}
	}()
	return callNativeListHandler(t, (&Ab{}).SharedProfiles, http.MethodPost, "/api/ab/shared/profiles", "", caller)
}

func TestSharedProfilesReportsStoreFailures(t *testing.T) {
	const wantError = "failed to load address book"
	caller := nativeListUser(7, model.RoleSelfService)
	failFind := func(dest any, skip int) func(t *testing.T, db *gorm.DB) {
		return func(t *testing.T, db *gorm.DB) {
			seedSharedProfiles(t, db)
			failSharedProfilesFindAfter(t, db, dest, skip)
		}
	}
	cases := []struct {
		name    string
		prepare func(t *testing.T, db *gorm.DB)
	}{
		{"own collections count", func(t *testing.T, db *gorm.DB) {
			seedSharedProfiles(t, db)
			if err := db.Migrator().DropTable(&model.AddressBookCollection{}); err != nil {
				t.Fatal(err)
			}
		}},
		{"own collections find", failFind((*[]*model.AddressBookCollection)(nil), 0)},
		{"read rules first query", func(t *testing.T, db *gorm.DB) {
			seedSharedProfiles(t, db)
			if err := db.Migrator().DropTable(&model.AddressBookCollectionRule{}); err != nil {
				t.Fatal(err)
			}
		}},
		{"read rules second query", failFind((*[]*model.AddressBookCollectionRule)(nil), 1)},
		{"collections by ids", failFind((*[]*model.AddressBookCollection)(nil), 1)},
		{"users by ids", failFind((*[]*model.User)(nil), 0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := setupSharedProfilesDB(t)
			tc.prepare(t, db)
			status, body := callSharedProfiles(t, caller)
			assertNativeListError(t, status, body, wantError)
		})
	}
}

func TestSharedProfilesPreservesSuccessShape(t *testing.T) {
	db := setupSharedProfilesDB(t)
	caller := nativeListUser(7, model.RoleSelfService)

	status, body := callSharedProfiles(t, caller)
	if status != http.StatusOK {
		t.Fatalf("empty status = %d, want 200; body=%s", status, body)
	}
	var empty struct {
		Total int             `json:"total"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &empty); err != nil {
		t.Fatalf("decode empty shared profiles %q: %v", body, err)
	}
	if empty.Total != 0 || string(empty.Data) != "null" {
		t.Fatalf("empty shared profiles = %s, want total 0 and data null", body)
	}

	personalId, groupId := seedSharedProfiles(t, db)
	status, body = callSharedProfiles(t, caller)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", status, body)
	}
	var payload struct {
		Total int `json:"total"`
		Data  []struct {
			Guid  string `json:"guid"`
			Name  string `json:"name"`
			Owner string `json:"owner"`
			Note  string `json:"note"`
			Rule  int    `json:"rule"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode shared profiles %q: %v", body, err)
	}
	got := make(map[string]string, len(payload.Data))
	for _, item := range payload.Data {
		got[item.Guid] = fmt.Sprintf("%s|%s|%s|%d", item.Name, item.Owner, item.Note, item.Rule)
	}
	want := map[string]string{
		"1-7-1":                           "mine|user-7||3",
		fmt.Sprintf("2-8-%d", personalId): "shared|alice||2",
		fmt.Sprintf("2-8-%d", groupId):    "group-shared|alice||1",
	}
	if payload.Total != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("shared profiles = %+v (data %s), want total 0 and %v", payload, body, want)
	}
}
