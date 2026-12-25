package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

type personalTagView struct {
	Name         string `json:"name"`
	CollectionId uint   `json:"collection_id"`
	Collection   *struct {
		Id   uint   `json:"id"`
		Name string `json:"name"`
	} `json:"collection"`
}

type personalTagListPayload struct {
	Total uint              `json:"total"`
	List  []personalTagView `json:"list"`
}

func decodePersonalTagList(t *testing.T, raw []byte) personalTagListPayload {
	t.Helper()
	var payload personalTagListPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode personal tag list %s: %v", raw, err)
	}
	return payload
}

func tagCountForUser(t *testing.T, h *orgHarness, userID uint) int64 {
	t.Helper()
	var count int64
	if err := h.db.Model(&model.Tag{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func TestStage4PersonalTagOwnership(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")

	t.Run("flag on cross-organization", func(t *testing.T) {
		h := newOrgStage4Harness(t, true)
		orgA := h.createOrg("Tag Alpha", 0)
		orgB := h.createOrg("Tag Beta", 0)
		defaultA, _ := h.orgGroups(orgA.Id)
		defaultB, _ := h.orgGroups(orgB.Id)
		memberA := h.createUserInGroup("tag-member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
		memberB := h.createUserInGroup("tag-member-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
		h.grantToken(memberA, "tag-member-a-token")
		h.grantToken(memberB, "tag-member-b-token")
		collectionA := &model.AddressBookCollection{UserId: memberA.Id, Name: "Org A Own Collection"}
		collectionB := &model.AddressBookCollection{UserId: memberB.Id, Name: "Org B Secret Collection"}
		for _, collection := range []*model.AddressBookCollection{collectionA, collectionB} {
			if err := h.db.Create(collection).Error; err != nil {
				t.Fatal(err)
			}
		}

		status, env, raw := h.request("tag-member-a-token", http.MethodPost, "/api/admin/my/tag/create",
			fmt.Sprintf(`{"name":"cross-org-tag","color":1,"collection_id":%d}`, collectionB.Id), nil)
		if status != http.StatusOK || env.Code != 101 || env.Message != "Params error" || tagCountForUser(t, h, memberA.Id) != 0 {
			t.Fatalf("foreign create status=%d code=%d message=%q raw=%s tags=%d",
				status, env.Code, env.Message, raw, tagCountForUser(t, h, memberA.Id))
		}
		h.mustOK("tag-member-a-token", http.MethodPost, "/api/admin/my/tag/create",
			fmt.Sprintf(`{"name":"own-collection-tag","color":2,"collection_id":%d}`, collectionA.Id), nil)
		for _, tag := range []*model.Tag{
			{UserId: memberA.Id, CollectionId: collectionB.Id, Name: "corrupt-foreign-tag", Color: 3},
			{UserId: memberA.Id, CollectionId: 999999, Name: "corrupt-missing-tag", Color: 4},
		} {
			if err := h.db.Create(tag).Error; err != nil {
				t.Fatal(err)
			}
		}

		env = h.mustOK("tag-member-a-token", http.MethodGet, "/api/admin/my/tag/list?page=1&page_size=10", "", nil)
		if strings.Contains(string(env.Data), collectionB.Name) {
			t.Fatalf("personal tag list leaked foreign collection name: %s", string(env.Data))
		}
		list := decodePersonalTagList(t, env.Data)
		if list.Total != 3 || len(list.List) != 3 {
			t.Fatalf("list total=%d rows=%d, want 3", list.Total, len(list.List))
		}
		seen := map[string]personalTagView{}
		for _, tag := range list.List {
			seen[tag.Name] = tag
		}
		own, ok := seen["own-collection-tag"]
		if !ok || own.Collection == nil || own.Collection.Id != collectionA.Id || own.Collection.Name != collectionA.Name {
			t.Fatalf("own tag preload = %+v ok=%v, want collection %d %q", own, ok, collectionA.Id, collectionA.Name)
		}
		for _, name := range []string{"corrupt-foreign-tag", "corrupt-missing-tag"} {
			if tag, ok := seen[name]; !ok || tag.Collection != nil {
				t.Fatalf("corrupted tag %s = %+v ok=%v, want tag with nil collection", name, tag, ok)
			}
		}

		env = h.mustOK("tag-member-a-token", http.MethodGet,
			fmt.Sprintf("/api/admin/my/tag/list?page=1&page_size=10&collection_id=%d", collectionA.Id), "", nil)
		filtered := decodePersonalTagList(t, env.Data)
		if filtered.Total != 1 || len(filtered.List) != 1 || filtered.List[0].Name != "own-collection-tag" {
			t.Fatalf("own collection filter = %+v", filtered)
		}

		admin := h.createUserInGroup("tag-admin", model.RoleAdmin, 0, "", defaultA.Id)
		h.grantToken(admin, "tag-admin-token")
		h.mustOK("tag-admin-token", http.MethodPost, "/api/admin/tag/create",
			fmt.Sprintf(`{"user_id":%d,"name":"admin-created-tag","color":5,"collection_id":%d}`, memberA.Id, collectionA.Id), nil)
	})

	t.Run("flag off local users", func(t *testing.T) {
		h := newOrgStage4Harness(t, false)
		ownerA := h.createUser("local-tag-a", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		ownerB := h.createUser("local-tag-b", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		h.grantToken(ownerA, "local-tag-a-token")
		h.grantToken(ownerB, "local-tag-b-token")
		collectionA := &model.AddressBookCollection{UserId: ownerA.Id, Name: "Local A Own Collection"}
		collectionB := &model.AddressBookCollection{UserId: ownerB.Id, Name: "Local B Secret Collection"}
		for _, collection := range []*model.AddressBookCollection{collectionA, collectionB} {
			if err := h.db.Create(collection).Error; err != nil {
				t.Fatal(err)
			}
		}

		status, env, raw := h.request("local-tag-a-token", http.MethodPost, "/api/admin/my/tag/create",
			fmt.Sprintf(`{"name":"local-cross-tag","color":1,"collection_id":%d}`, collectionB.Id), nil)
		if status != http.StatusOK || env.Code != 101 || env.Message != "Params error" || tagCountForUser(t, h, ownerA.Id) != 0 {
			t.Fatalf("local foreign create status=%d code=%d message=%q raw=%s tags=%d",
				status, env.Code, env.Message, raw, tagCountForUser(t, h, ownerA.Id))
		}
		if err := h.db.Create(&model.Tag{
			UserId: ownerA.Id, CollectionId: collectionB.Id, Name: "local-corrupt-tag", Color: 2,
		}).Error; err != nil {
			t.Fatal(err)
		}
		h.mustOK("local-tag-a-token", http.MethodPost, "/api/admin/my/tag/create",
			fmt.Sprintf(`{"name":"local-own-tag","color":3,"collection_id":%d}`, collectionA.Id), nil)
		env = h.mustOK("local-tag-a-token", http.MethodGet, "/api/admin/my/tag/list?page=1&page_size=10", "", nil)
		if strings.Contains(string(env.Data), collectionB.Name) {
			t.Fatalf("local tag list leaked foreign collection name: %s", string(env.Data))
		}
		list := decodePersonalTagList(t, env.Data)
		if list.Total != 2 || len(list.List) != 2 {
			t.Fatalf("local list total=%d rows=%d, want 2", list.Total, len(list.List))
		}
		seen := map[string]personalTagView{}
		for _, tag := range list.List {
			seen[tag.Name] = tag
		}
		if own, ok := seen["local-own-tag"]; !ok || own.Collection == nil || own.Collection.Name != collectionA.Name {
			t.Fatalf("local own tag preload = %+v ok=%v", own, ok)
		}
		if corrupt, ok := seen["local-corrupt-tag"]; !ok || corrupt.Collection != nil {
			t.Fatalf("local corrupted tag = %+v ok=%v, want nil collection", corrupt, ok)
		}
	})
}
