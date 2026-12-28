package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestSharedProfilesExcludesDisabledOwnerInOrgMode(t *testing.T) {
	db, user, principal, activeOwner, activeCollection, _ := newAbScopeFailureFixture(t)
	if err := db.AutoMigrate(&model.AddressBookCollectionRule{}); err != nil {
		t.Fatal(err)
	}
	disabledOwner := &model.User{
		Username: "disabled-profile-owner", Role: model.RoleSelfService,
		OrganizationId: activeOwner.OrganizationId, OrgRole: model.OrgRoleMember,
		GroupId: activeOwner.GroupId, Status: model.COMMON_STATUS_DISABLED,
	}
	if err := db.Create(disabledOwner).Error; err != nil {
		t.Fatal(err)
	}
	disabledCollection := &model.AddressBookCollection{
		UserId: disabledOwner.Id, Name: "disabled-profile-secret",
	}
	if err := db.Create(disabledCollection).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.AllService.AddressBookService.CreateRule(&model.AddressBookCollectionRule{
		UserId: activeOwner.Id, CollectionId: activeCollection.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: user.Id,
	}); err != nil {
		t.Fatalf("create active rule: %v", err)
	}
	if err := db.Create(&model.AddressBookCollectionRule{
		UserId: disabledOwner.Id, CollectionId: disabledCollection.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: user.Id,
	}).Error; err != nil {
		t.Fatal(err)
	}
	status, body := callAbScopeHandler(t, (&Ab{}).SharedProfiles, http.MethodPost,
		"/api/ab/shared/profiles", "", "", user, principal)
	if status != http.StatusOK {
		t.Fatalf("shared profiles status=%d body=%s", status, body)
	}
	var payload struct {
		Data []struct {
			Name  string `json:"name"`
			Owner string `json:"owner"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode shared profiles %q: %v", body, err)
	}
	seen := map[string]string{}
	for _, item := range payload.Data {
		seen[item.Name] = item.Owner
	}
	if seen[activeCollection.Name] != activeOwner.Username {
		t.Fatalf("active shared profile missing: %s", body)
	}
	if _, ok := seen[disabledCollection.Name]; ok || strings.Contains(body, "disabled-profile-secret") || strings.Contains(body, disabledOwner.Username) {
		t.Fatalf("disabled owner collection advertised: %s", body)
	}
}

func TestSharedPeerDatabaseErrorsReturn5xxAndUnknownTokenStaysNotFound(t *testing.T) {
	t.Run("share table database error", func(t *testing.T) {
		db := setupWebClientDeletedDB(t)
		if err := db.Migrator().DropTable(&model.ShareRecord{}); err != nil {
			t.Fatal(err)
		}
		rec, env := callWebClientSharedPeer(t, "share-token")
		if rec.Code != http.StatusInternalServerError || env.Code != http.StatusInternalServerError ||
			env.Message != "failed to load peer" || string(env.Data) != "null" {
			t.Fatalf("share table failure = status %d code %d message %q data %s",
				rec.Code, env.Code, env.Message, env.Data)
		}
	})

	t.Run("owner table database error", func(t *testing.T) {
		db := setupWebClientDeletedDB(t)
		if err := db.AutoMigrate(&model.User{}); err != nil {
			t.Fatal(err)
		}
		previousConfig, previousGlobal := service.Config, global.Config
		cfg := &config.Config{App: config.App{OrganizationsEnabled: true}}
		service.Config, global.Config = cfg, *cfg
		t.Cleanup(func() { service.Config, global.Config = previousConfig, previousGlobal })
		if err := db.Create(&model.ShareRecord{
			UserId: 7, PeerId: "share-peer", ShareToken: "owner-table-token", Password: "pw", Expire: 0,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Migrator().DropTable(&model.User{}); err != nil {
			t.Fatal(err)
		}
		rec, env := callWebClientSharedPeer(t, "owner-table-token")
		if rec.Code != http.StatusInternalServerError || env.Code != http.StatusInternalServerError ||
			env.Message != "failed to load peer" || string(env.Data) != "null" {
			t.Fatalf("owner table failure = status %d code %d message %q data %s",
				rec.Code, env.Code, env.Message, env.Data)
		}
	})

	t.Run("unknown token remains not found", func(t *testing.T) {
		setupWebClientDeletedDB(t)
		rec, env := callWebClientSharedPeer(t, "missing-token")
		if rec.Code != http.StatusOK || env.Code != 101 || env.Message != "share not found" || string(env.Data) != "null" {
			t.Fatalf("unknown token = status %d code %d message %q data %s",
				rec.Code, env.Code, env.Message, env.Data)
		}
	})
}
