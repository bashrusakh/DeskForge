package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type nativeEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func TestP4NativePersonalScoping(t *testing.T) {
	h := newP4Harness(t, true)
	foreignAssigned := &model.Peer{
		Id: "p4-peer-a-foreign-org", Uuid: "p4-uuid-a-foreign", UserId: h.memberA.Id,
		OrganizationId: h.orgB.Id, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	if err := h.db.Create(foreignAssigned).Error; err != nil {
		t.Fatal(err)
	}

	// /api/users stays inside the actor's organization and preserves the
	// personal self view for non-admin non-share accounts.
	status, raw := h.callNative(h.tokens["member-a"], http.MethodGet, "/api/users?page=1&pageSize=100", "")
	if status != http.StatusOK {
		t.Fatalf("member /api/users = %d %s", status, raw)
	}
	if names := decodeNames(t, raw); len(names) != 1 || !names["p4-member-a"] {
		t.Fatalf("member /api/users names = %v, want only self", names)
	}

	shareGroup := &model.Group{Name: "P4 Share A", Type: model.GroupTypeShare, OrganizationId: h.orgA.Id}
	if err := h.db.Create(shareGroup).Error; err != nil {
		t.Fatal(err)
	}
	shareA1 := h.createUser("p4-share-a1", model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	shareA2 := h.createUser("p4-share-a2", model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	foreignShare := h.createUser("p4-foreign-share", model.RoleSelfService, h.orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	for _, user := range []*model.User{shareA1, shareA2, foreignShare} {
		h.setUserGroup(user, shareGroup.Id)
	}
	for _, user := range []*model.User{shareA1, shareA2} {
		peer := &model.Peer{
			Id: "p4-peer-" + user.Username, Uuid: "uuid-" + user.Username, UserId: user.Id,
			OrganizationId: h.orgA.Id, MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateVerified,
		}
		if err := h.db.Create(peer).Error; err != nil {
			t.Fatal(err)
		}
	}
	foreignPeer := &model.Peer{
		Id: "p4-peer-foreign-share", Uuid: "uuid-foreign-share", UserId: foreignShare.Id,
		OrganizationId: h.orgB.Id, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	if err := h.db.Create(foreignPeer).Error; err != nil {
		t.Fatal(err)
	}
	shareToken := h.newToken(shareA1)
	status, raw = h.callNative(shareToken, http.MethodGet, "/api/users?page=1&pageSize=100", "")
	if status != http.StatusOK {
		t.Fatalf("share /api/users = %d %s", status, raw)
	}
	names := decodeNames(t, raw)
	if names["p4-foreign-share"] || names["p4-member-a"] || !names["p4-share-a1"] || !names["p4-share-a2"] {
		t.Fatalf("share /api/users names = %v, want only org A share group members", names)
	}

	status, raw = h.callNative(h.tokens["member-a"], http.MethodGet, "/api/peers?page=1&pageSize=100", "")
	if status != http.StatusOK {
		t.Fatalf("member /api/peers = %d %s", status, raw)
	}
	peerIDs := decodePeerIDs(t, raw)
	for _, want := range []string{"p4-peer-a", "p4-peer-a2"} {
		if !peerIDs[want] {
			t.Fatalf("member /api/peers missing %s: %v", want, peerIDs)
		}
	}
	for _, leaked := range []string{"p4-peer-b", "p4-peer-a-foreign-org"} {
		if peerIDs[leaked] {
			t.Fatalf("member /api/peers leaked %s: %v", leaked, peerIDs)
		}
	}
	status, raw = h.callNative(shareToken, http.MethodGet, "/api/peers?page=1&pageSize=100", "")
	if status != http.StatusOK {
		t.Fatalf("share /api/peers = %d %s", status, raw)
	}
	peerIDs = decodePeerIDs(t, raw)
	if !peerIDs["p4-peer-p4-share-a1"] || !peerIDs["p4-peer-p4-share-a2"] || peerIDs["p4-peer-foreign-share"] || peerIDs["p4-peer-b"] {
		t.Fatalf("share /api/peers = %v, want org A share group peers only", peerIDs)
	}

	// Device-group/accessible keeps its global-admin behavior; tenant roles
	// never receive foreign device groups.
	status, raw = h.callNative(h.tokens["org-admin-a"], http.MethodGet, "/api/device-group/accessible", "")
	if status != http.StatusBadRequest || !strings.Contains(raw, "Permission denied") {
		t.Fatalf("org admin device-group = %d %s, want denied", status, raw)
	}
	status, raw = h.callNative(h.tokens["global-admin"], http.MethodGet, "/api/device-group/accessible", "")
	if status != http.StatusOK {
		t.Fatalf("global admin device-group = %d %s", status, raw)
	}
	var deviceGroups []struct {
		Name           string `json:"name"`
		OrganizationId uint   `json:"organization_id"`
	}
	decodeNativeData(t, raw, &deviceGroups)
	if len(deviceGroups) != 2 || deviceGroups[0].OrganizationId == deviceGroups[1].OrganizationId {
		t.Fatalf("global admin device groups = %+v, want legacy both orgs", deviceGroups)
	}

	// Invalid, unscoped and disabled-org tenants fail closed on both native
	// and admin personal routes.
	unscoped := h.createUser("p4-unscoped", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	disabledAdmin := h.createUser("p4-disabled-admin", model.RoleSelfService, h.orgDisabled.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	for _, actor := range []*model.User{unscoped, disabledAdmin} {
		token := h.newToken(actor)
		status, raw = h.callNative(token, http.MethodGet, "/api/users", "")
		if status != http.StatusUnauthorized || !strings.Contains(raw, "Unauthorized") {
			t.Fatalf("invalid tenant %s /api/users = %d %s, want 401", actor.Username, status, raw)
		}
		status, env, body := h.request(token, http.MethodGet, "/api/admin/user/current", "", nil)
		if status != http.StatusOK || env.Code != 403 || strings.Contains(body, "p4-org") {
			t.Fatalf("invalid tenant %s current = %d %q, want 403 NoAccess envelope", actor.Username, status, body)
		}
	}
}

func decodeABPeerIDs(t *testing.T, raw string) map[string]bool {
	t.Helper()
	var page struct {
		Total uint `json:"total"`
		Data  []struct {
			Id string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &page); err != nil {
		t.Fatalf("decode AB peers %q: %v", raw, err)
	}
	ids := make(map[string]bool, len(page.Data))
	for _, row := range page.Data {
		ids[row.Id] = true
	}
	return ids
}

func TestP4AddressBookShareAndSimpleDataIsolation(t *testing.T) {
	h := newP4Harness(t, true)
	guidA := h.guid(h.memberA, h.collectionA.Id)
	status, raw := h.callNative(h.tokens["org-admin-a"], http.MethodPost,
		"/api/ab/peers?ab="+guidA+"&current=1&pageSize=100", "")
	if status != http.StatusOK {
		t.Fatalf("org admin /api/ab/peers = %d %s", status, raw)
	}
	ids := decodeABPeerIDs(t, raw)
	if len(ids) != 1 || !ids["p4-peer-a"] {
		t.Fatalf("org admin shared collection peers = %v, want only p4-peer-a", ids)
	}

	// Foreign collection guid and absent guid are indistinguishable.
	foreignStatus, foreignRaw := h.callNative(h.tokens["org-admin-a"], http.MethodPost,
		"/api/ab/peers?ab="+h.guid(h.memberB, h.collectionB.Id), "")
	missingStatus, missingRaw := h.callNative(h.tokens["org-admin-a"], http.MethodPost,
		"/api/ab/peers?ab="+h.guid(h.memberA, 999999), "")
	if foreignStatus != http.StatusBadRequest || missingStatus != foreignStatus || foreignRaw != missingRaw {
		t.Fatalf("foreign/missing AB guid differ: foreign=%d %s missing=%d %s", foreignStatus, foreignRaw, missingStatus, missingRaw)
	}

	// Shared profiles ignore the direct cross-organization rule.
	status, raw = h.callNative(h.tokens["org-admin-a"], http.MethodPost, "/api/ab/shared/profiles", "")
	if status != http.StatusOK || !strings.Contains(raw, guidA) || strings.Contains(raw, "P4 Collection B") {
		t.Fatalf("org admin shared profiles = %d %s", status, raw)
	}

	// PeerAdd rejects a peer owned by another organization and keeps the
	// owner's collection unchanged.
	ownGuid := h.guid(h.memberA, 0)
	status, raw = h.callNative(h.tokens["member-a"], http.MethodPost, "/api/ab/peer/add/"+ownGuid,
		`{"id":"p4-peer-b","platform":"Linux","username":"u","hostname":"h"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("foreign PeerAdd = %d %s, want rejection", status, raw)
	}
	var foreignRows int64
	if err := h.db.Model(&model.AddressBook{}).
		Where("user_id = ? AND collection_id = 0 AND id = ?", h.memberA.Id, h.peerB.Id).
		Count(&foreignRows).Error; err != nil || foreignRows != 0 {
		t.Fatalf("foreign PeerAdd persisted rows=%d err=%v", foreignRows, err)
	}
	status, raw = h.callNative(h.tokens["member-a"], http.MethodPost, "/api/ab/peer/add/"+ownGuid,
		fmt.Sprintf(`{"id":%q,"platform":"Linux","username":"u","hostname":"h"}`, h.peerA2.Id))
	if status != http.StatusOK || raw != "" {
		t.Fatalf("own PeerAdd = %d %s", status, raw)
	}

	// Capability share tokens open only same-organization peers.
	status, raw = h.callNative("", http.MethodPost, "/api/shared-peer", `{"share_token":"p4-share-a"}`)
	if status != http.StatusOK {
		t.Fatalf("shared-peer own token = %d %s", status, raw)
	}
	var env nativeEnvelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil || env.Code != 0 ||
		!strings.Contains(string(env.Data), `"id":"p4-peer-a"`) {
		t.Fatalf("shared-peer own response = %s", raw)
	}
	status, raw = h.callNative("", http.MethodPost, "/api/shared-peer", `{"share_token":"p4-share-cross"}`)
	if err := json.Unmarshal([]byte(raw), &env); err != nil || status != http.StatusOK || env.Code == 0 ||
		strings.Contains(raw, "p4-peer-b") || strings.Contains(raw, "secret-cross") {
		t.Fatalf("shared-peer cross token = %d %s, want denied", status, raw)
	}

	// Personal address-book list excludes entries whose peer belongs to a
	// foreign organization.
	status, adminEnv, adminRaw := h.adminCall("member-a", http.MethodGet, "/api/admin/my/address_book/list?page=1&page_size=10", "")
	if status != http.StatusOK || adminEnv.Code != 0 {
		t.Fatalf("my address book list = %d %s", status, adminRaw)
	}
	var list struct {
		List []struct {
			Id string `json:"id"`
		} `json:"list"`
	}
	if err := json.Unmarshal(adminEnv.Data, &list); err != nil {
		t.Fatalf("decode my address book list: %v", err)
	}
	for _, row := range list.List {
		if row.Id == "p4-peer-b" {
			t.Fatalf("my address book list returned foreign peer: %s", adminRaw)
		}
	}

	// simpleData: org_admin is operator-equivalent inside its own org,
	// org_member gets own address-book ids plus the org peer filter, and global
	// staff keep the legacy unrestricted behavior.
	simpleIDs := func(name, token string, ids []string) map[string]bool {
		t.Helper()
		body := fmt.Sprintf(`{"ids":[%q,%q]}`, ids[0], ids[1])
		status, env, raw := h.request(token, http.MethodPost, "/api/admin/peer/simpleData", body, nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("simpleData %s = %d %s", name, status, raw)
		}
		var payload struct {
			List []struct {
				Id string `json:"id"`
			} `json:"list"`
		}
		if err := json.Unmarshal(env.Data, &payload); err != nil {
			t.Fatalf("decode simpleData %s: %v", name, err)
		}
		got := map[string]bool{}
		for _, row := range payload.List {
			got[row.Id] = true
		}
		return got
	}
	idsArg := []string{h.peerA.Id, h.peerB.Id}
	for _, actor := range []string{"org-admin-a", "member-a"} {
		got := simpleIDs(actor, h.tokens[actor], idsArg)
		if len(got) != 1 || !got[h.peerA.Id] {
			t.Fatalf("simpleData %s = %v, want only org A peer", actor, got)
		}
	}
	if got := simpleIDs("global-admin", h.tokens["global-admin"], idsArg); len(got) != 2 {
		t.Fatalf("simpleData global staff = %v, want legacy both peers", got)
	}
}

type p4Envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func TestP4PersonalIDORAndFlagOnBatches(t *testing.T) {
	h := newP4Harness(t, true)
	sameEnvelope := func(name, foreignPath, foreignBody, missingPath, missingBody string) {
		t.Helper()
		fs, fe, fr := h.adminCall("member-a", http.MethodPost, foreignPath, foreignBody)
		ms, me, mr := h.adminCall("member-a", http.MethodPost, missingPath, missingBody)
		if fs != http.StatusOK || ms != http.StatusOK || fe.Code != 101 || fe.Code != me.Code || fe.Message != me.Message {
			t.Fatalf("%s foreign/missing differ: foreign=%d code=%d msg=%q raw=%s missing=%d code=%d msg=%q raw=%s",
				name, fs, fe.Code, fe.Message, fr, ms, me.Code, me.Message, mr)
		}
	}
	sameEnvelope("address book update",
		"/api/admin/my/address_book/update", fmt.Sprintf(`{"row_id":%d,"id":"p4-peer-b","user_id":%d}`, h.abB.RowId, h.memberA.Id),
		"/api/admin/my/address_book/update", fmt.Sprintf(`{"row_id":999999,"id":"p4-peer-b","user_id":%d}`, h.memberA.Id))
	sameEnvelope("address book delete",
		"/api/admin/my/address_book/delete", fmt.Sprintf(`{"row_id":%d}`, h.abB.RowId),
		"/api/admin/my/address_book/delete", `{"row_id":999999}`)
	sameEnvelope("tag update",
		"/api/admin/my/tag/update", fmt.Sprintf(`{"id":%d,"name":"x","color":1,"user_id":%d}`, h.tagB.Id, h.memberA.Id),
		"/api/admin/my/tag/update", fmt.Sprintf(`{"id":999999,"name":"x","color":1,"user_id":%d}`, h.memberA.Id))
	sameEnvelope("tag delete",
		"/api/admin/my/tag/delete", fmt.Sprintf(`{"id":%d}`, h.tagB.Id),
		"/api/admin/my/tag/delete", `{"id":999999}`)
	sameEnvelope("collection update",
		"/api/admin/my/address_book_collection/update", fmt.Sprintf(`{"id":%d,"name":"x","user_id":%d}`, h.collectionB.Id, h.memberA.Id),
		"/api/admin/my/address_book_collection/update", fmt.Sprintf(`{"id":999999,"name":"x","user_id":%d}`, h.memberA.Id))
	sameEnvelope("collection delete",
		"/api/admin/my/address_book_collection/delete", fmt.Sprintf(`{"id":%d}`, h.collectionB.Id),
		"/api/admin/my/address_book_collection/delete", `{"id":999999}`)
	sameEnvelope("rule update",
		"/api/admin/my/address_book_collection_rule/update",
		fmt.Sprintf(`{"id":%d,"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
			h.crossRule.Id, h.memberA.Id, h.collectionA.Id, h.orgAdminA.Id),
		"/api/admin/my/address_book_collection_rule/update",
		fmt.Sprintf(`{"id":999999,"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
			h.memberA.Id, h.collectionA.Id, h.orgAdminA.Id))
	sameEnvelope("rule delete",
		"/api/admin/my/address_book_collection_rule/delete", fmt.Sprintf(`{"id":%d}`, h.crossRule.Id),
		"/api/admin/my/address_book_collection_rule/delete", `{"id":999999}`)
	sameEnvelope("share delete",
		"/api/admin/my/share_record/delete", fmt.Sprintf(`{"id":%d}`, h.shareB.Id),
		"/api/admin/my/share_record/delete", `{"id":999999}`)
	sameEnvelope("my peer delete",
		"/api/admin/my/peer/delete", fmt.Sprintf(`{"row_id":%d}`, h.peerB.RowId),
		"/api/admin/my/peer/delete", `{"row_id":999999}`)

	// Flag-on mixed batches reject every row without a side effect.
	var abBefore model.AddressBook
	if err := h.db.First(&abBefore, h.abA.RowId).Error; err != nil {
		t.Fatal(err)
	}
	status, env, raw := h.adminCall("member-a", http.MethodPost, "/api/admin/my/address_book/batchUpdateTags",
		fmt.Sprintf(`{"row_ids":[%d,%d],"tags":["changed"]}`, h.abA.RowId, h.abB.RowId))
	if status != http.StatusOK || env.Code != 101 {
		t.Fatalf("mixed batchUpdateTags = %d code=%d raw=%s, want 101", status, env.Code, raw)
	}
	var abAfter model.AddressBook
	if err := h.db.First(&abAfter, h.abA.RowId).Error; err != nil || string(abAfter.Tags) != string(abBefore.Tags) {
		t.Fatalf("mixed batchUpdateTags changed row: before=%s after=%s err=%v", abBefore.Tags, abAfter.Tags, err)
	}
	var shareCount int64
	if err := h.db.Model(&model.ShareRecord{}).Count(&shareCount).Error; err != nil || shareCount != 3 {
		t.Fatalf("share count before = %d err=%v", shareCount, err)
	}
	status, env, raw = h.adminCall("member-a", http.MethodPost, "/api/admin/my/share_record/batchDelete",
		fmt.Sprintf(`{"ids":[%d,%d]}`, h.shareA.Id, h.shareB.Id))
	if status != http.StatusOK || env.Code != 101 {
		t.Fatalf("mixed my share batchDelete = %d code=%d raw=%s", status, env.Code, raw)
	}
	var tokenCount int64
	if err := h.db.Model(&model.UserToken{}).Count(&tokenCount).Error; err != nil {
		t.Fatal(err)
	}
	status, env, raw = h.adminCall("member-a", http.MethodPost, "/api/admin/my/peer/batchDelete",
		fmt.Sprintf(`{"row_ids":[%d,%d]}`, h.peerA.RowId, h.peerB.RowId))
	if status != http.StatusOK || env.Code != 101 {
		t.Fatalf("mixed my peer batchDelete = %d code=%d raw=%s", status, env.Code, raw)
	}
	var tokenCountAfter int64
	if err := h.db.Model(&model.UserToken{}).Count(&tokenCountAfter).Error; err != nil || tokenCountAfter != tokenCount {
		t.Fatalf("mixed my peer batchDelete revoked tokens: before=%d after=%d err=%v", tokenCount, tokenCountAfter, err)
	}
	if err := h.db.Model(&model.ShareRecord{}).Count(&shareCount).Error; err != nil || shareCount != 3 {
		t.Fatalf("mixed share batchDelete changed rows: %d err=%v", shareCount, err)
	}

	// Native address-book batches validate every id before deleting.
	guidA := h.guid(h.memberA, h.collectionA.Id)
	status, raw = h.callNative(h.tokens["member-a"], http.MethodDelete, "/api/ab/peer/"+guidA,
		`["p4-peer-a","missing"]`)
	if status != http.StatusBadRequest || !strings.Contains(raw, "Item not found") {
		t.Fatalf("mixed native PeerDel = %d %s", status, raw)
	}
	var abStill int64
	if err := h.db.Model(&model.AddressBook{}).Where("row_id = ?", h.abA.RowId).Count(&abStill).Error; err != nil || abStill != 1 {
		t.Fatalf("mixed PeerDel deleted row: %d err=%v", abStill, err)
	}
	status, raw = h.callNative(h.tokens["member-a"], http.MethodDelete, "/api/ab/tag/"+guidA,
		`["p4-tag-a","missing"]`)
	if status != http.StatusBadRequest || !strings.Contains(raw, "Item not found") {
		t.Fatalf("mixed native TagDel = %d %s", status, raw)
	}
	var tagStill int64
	if err := h.db.Model(&model.Tag{}).Where("id = ?", h.tagA.Id).Count(&tagStill).Error; err != nil || tagStill != 1 {
		t.Fatalf("mixed TagDel deleted tag: %d err=%v", tagStill, err)
	}

	// Admin flag-on batches are all-or-nothing; flag-off legacy behavior is
	// covered by TestP4FlagOffLegacyPartialBatches.
	var abCount int64
	if err := h.db.Model(&model.AddressBook{}).Count(&abCount).Error; err != nil {
		t.Fatal(err)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost, "/api/admin/address_book/batchCreate",
		fmt.Sprintf(`{"id":"p4-batch-peer","user_ids":[%d,999999]}`, h.memberA.Id))
	if status != http.StatusOK || env.Code != 101 {
		t.Fatalf("mixed admin batchCreate = %d code=%d raw=%s", status, env.Code, raw)
	}
	var abCountAfter int64
	if err := h.db.Model(&model.AddressBook{}).Count(&abCountAfter).Error; err != nil || abCountAfter != abCount {
		t.Fatalf("mixed admin batchCreate wrote rows: before=%d after=%d err=%v", abCount, abCountAfter, err)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost, "/api/admin/address_book/batchCreateFromPeers",
		fmt.Sprintf(`{"user_id":%d,"peer_ids":[%d,%d]}`, h.memberA.Id, h.peerA.RowId, h.peerB.RowId))
	if status != http.StatusOK || env.Code != 101 {
		t.Fatalf("cross-org admin batchFromPeers = %d code=%d raw=%s", status, env.Code, raw)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost, "/api/admin/share_record/batchDelete",
		fmt.Sprintf(`{"ids":[%d,999999]}`, h.shareA.Id))
	if status != http.StatusOK || env.Code != 101 {
		t.Fatalf("mixed admin share batchDelete = %d code=%d raw=%s", status, env.Code, raw)
	}
	var tokenRow model.UserToken
	if err := h.db.Where("user_id = ?", h.memberA.Id).First(&tokenRow).Error; err != nil {
		t.Fatal(err)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost, "/api/admin/user_token/batchDelete",
		fmt.Sprintf(`{"ids":[%d,999999]}`, tokenRow.Id))
	if status != http.StatusOK || env.Code != 101 {
		t.Fatalf("mixed admin user_token batchDelete = %d code=%d raw=%s", status, env.Code, raw)
	}
	if err := h.db.Model(&model.ShareRecord{}).Count(&shareCount).Error; err != nil || shareCount != 3 {
		t.Fatalf("admin share batchDelete changed rows: %d err=%v", shareCount, err)
	}
	if err := h.db.Model(&model.UserToken{}).Where("id = ?", tokenRow.Id).Count(&tokenCount).Error; err != nil || tokenCount != 1 {
		t.Fatalf("admin token batchDelete changed row: %d err=%v", tokenCount, err)
	}
}

func TestP4FlagOffLegacyPartialBatches(t *testing.T) {
	h := newP4Harness(t, false)
	status, env, raw := h.adminCall("member-a", http.MethodPost, "/api/admin/my/address_book/batchUpdateTags",
		fmt.Sprintf(`{"row_ids":[%d,%d],"tags":["legacy"]}`, h.abA.RowId, h.abB.RowId))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("flag off partial batchUpdateTags = %d code=%d raw=%s", status, env.Code, raw)
	}
	var abA, abB model.AddressBook
	if err := h.db.First(&abA, h.abA.RowId).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.First(&abB, h.abB.RowId).Error; err != nil {
		t.Fatal(err)
	}
	if string(abA.Tags) != `["legacy"]` || string(abB.Tags) != `[]` {
		t.Fatalf("flag off partial update tags: own=%s foreign=%s", abA.Tags, abB.Tags)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost, "/api/admin/share_record/batchDelete",
		fmt.Sprintf(`{"ids":[%d,999999]}`, h.shareA.Id))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("flag off admin share batchDelete = %d code=%d raw=%s", status, env.Code, raw)
	}
	var remaining int64
	if err := h.db.Model(&model.ShareRecord{}).Where("id = ?", h.shareA.Id).Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatalf("flag off admin share batchDelete did not delete existing row: %d err=%v", remaining, err)
	}
}

func TestP4AdminCrossOrganizationValidation(t *testing.T) {
	h := newP4Harness(t, true)
	otherA := h.createUser("p4-other-a", model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

	var ruleCountBefore, abCountBefore, tagCountBefore, collectionCountBefore, shareCountBefore int64
	for _, spec := range []struct {
		model any
		count *int64
	}{
		{&model.AddressBookCollectionRule{}, &ruleCountBefore},
		{&model.AddressBook{}, &abCountBefore},
		{&model.Tag{}, &tagCountBefore},
		{&model.AddressBookCollection{}, &collectionCountBefore},
		{&model.ShareRecord{}, &shareCountBefore},
	} {
		if err := h.db.Model(spec.model).Count(spec.count).Error; err != nil {
			t.Fatal(err)
		}
	}
	crossRuleBody := fmt.Sprintf(`{"user_id":%d,"collection_id":%d,"type":1,"to_id":%d,"rule":1}`,
		h.memberA.Id, h.collectionA.Id, h.memberB.Id)
	staffRuleBody := fmt.Sprintf(`{"user_id":%d,"collection_id":%d,"type":1,"to_id":%d,"rule":1}`,
		h.memberA.Id, h.collectionA.Id, h.globalAdmin.Id)
	validRuleBody := fmt.Sprintf(`{"user_id":%d,"collection_id":%d,"type":1,"to_id":%d,"rule":1}`,
		h.memberA.Id, h.collectionA.Id, otherA.Id)
	for _, tc := range []struct {
		name, path, body string
	}{
		{"cross org rule", "/api/admin/address_book_collection_rule/create", crossRuleBody},
		{"staff grantee rule", "/api/admin/address_book_collection_rule/create", staffRuleBody},
		{"cross org AB create", "/api/admin/address_book/create", fmt.Sprintf(`{"id":"p4-peer-b","user_id":%d}`, h.memberA.Id)},
		{"cross org tag assignment", "/api/admin/tag/create", fmt.Sprintf(`{"name":"x","color":1,"user_id":%d,"collection_id":%d}`, h.memberA.Id, h.collectionB.Id)},
		{"missing collection owner", "/api/admin/address_book_collection/create", `{"name":"x","user_id":999999}`},
	} {
		status, env, raw := h.adminCall("global-admin", http.MethodPost, tc.path, tc.body)
		if status != http.StatusOK || env.Code != 101 {
			t.Fatalf("%s = %d code=%d raw=%s, want bounded 101 rejection", tc.name, status, env.Code, raw)
		}
	}
	// Cross-org shareByWebClient runs as the personal route actor.
	status, env, raw := h.adminCall("member-a", http.MethodPost, "/api/admin/address_book/shareByWebClient",
		`{"id":"p4-peer-b","password_type":"once","password":"x","expire":0}`)
	if status != http.StatusOK || env.Code != 101 {
		t.Fatalf("member foreign shareByWebClient = %d code=%d raw=%s", status, env.Code, raw)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost, "/api/admin/address_book_collection_rule/update",
		fmt.Sprintf(`{"id":%d,"user_id":%d,"collection_id":%d,"type":1,"to_id":%d,"rule":1}`,
			h.ruleA.Id, h.memberA.Id, h.collectionA.Id, h.memberB.Id))
	if status != http.StatusOK || env.Code != 101 {
		t.Fatalf("cross-org rule update = %d code=%d raw=%s", status, env.Code, raw)
	}
	var loadedRule model.AddressBookCollectionRule
	if err := h.db.First(&loadedRule, h.ruleA.Id).Error; err != nil || loadedRule.ToId != h.orgAdminA.Id {
		t.Fatalf("rejected rule update changed row: %+v err=%v", loadedRule, err)
	}

	// Valid same-organization admin operations still succeed.
	status, env, raw = h.adminCall("global-admin", http.MethodPost, "/api/admin/address_book_collection_rule/create", validRuleBody)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("valid admin rule create = %d code=%d raw=%s", status, env.Code, raw)
	}
	status, env, raw = h.adminCall("member-a", http.MethodPost, "/api/admin/address_book/shareByWebClient",
		`{"id":"p4-peer-a","password_type":"once","password":"x","expire":0}`)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("valid own shareByWebClient = %d code=%d raw=%s", status, env.Code, raw)
	}
	for _, spec := range []struct {
		model  any
		before int64
	}{
		{&model.AddressBook{}, abCountBefore},
		{&model.Tag{}, tagCountBefore},
		{&model.AddressBookCollection{}, collectionCountBefore},
	} {
		var after int64
		if err := h.db.Model(spec.model).Count(&after).Error; err != nil || after != spec.before {
			t.Fatalf("rejected admin mutations changed %T: before=%d after=%d err=%v", spec.model, spec.before, after, err)
		}
	}
	var ruleAfter, shareAfter int64
	if err := h.db.Model(&model.AddressBookCollectionRule{}).Count(&ruleAfter).Error; err != nil || ruleAfter != ruleCountBefore+1 {
		t.Fatalf("rule count after valid create = %d want %d err=%v", ruleAfter, ruleCountBefore+1, err)
	}
	if err := h.db.Model(&model.ShareRecord{}).Count(&shareAfter).Error; err != nil || shareAfter != shareCountBefore+1 {
		t.Fatalf("share count after valid create = %d want %d err=%v", shareAfter, shareCountBefore+1, err)
	}

	// Global-staff administrative routes still deny org_admin; personal my
	// routes remain available.
	for _, path := range []string{"/api/admin/address_book/list", "/api/admin/tag/list", "/api/admin/address_book_collection_rule/list"} {
		status, env, raw = h.adminCall("org-admin-a", http.MethodGet, path, "")
		if status != http.StatusOK || env.Code != 403 {
			t.Fatalf("org admin reached %s = %d code=%d raw=%s", path, status, env.Code, raw)
		}
	}
	if status, env, raw = h.adminCall("org-admin-a", http.MethodGet, "/api/admin/my/address_book/list?page=1&page_size=10", ""); status != http.StatusOK || env.Code != 0 {
		t.Fatalf("org admin my route = %d code=%d raw=%s", status, env.Code, raw)
	}
	// Service-level scope helper ignores cross-org rules for direct callers.
	if service.AllService.AddressBookService.UserMaxRule(h.orgAdminA, h.memberB.Id, h.collectionB.Id) != 0 {
		t.Fatal("cross-org direct UserMaxRule granted access")
	}
}

func TestP4PersonalAdminOAuthAndGroupUsersScope(t *testing.T) {
	h := newP4Harness(t, true)
	status, env, raw := h.adminCall("org-admin-a", http.MethodPost, "/api/admin/my/groupUsers", "")
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("org admin groupUsers = %d code=%d raw=%s", status, env.Code, raw)
	}
	if strings.Contains(raw, "p4-org-admin-b") || strings.Contains(raw, "p4-member-b") ||
		!strings.Contains(raw, "p4-member-a") {
		t.Fatalf("groupUsers leaked foreign org or omitted own org: %s", raw)
	}

	oauth := service.AllService.OauthService
	const bindCode = "p4-bind-code"
	oauth.SetOauthCache(bindCode, &service.OauthCacheItem{
		Action: service.OauthActionTypeBind, Op: "github", UserId: h.orgAdminA.Id,
	}, 0)
	defer oauth.DeleteOauthCache(bindCode)
	status, env, raw = h.adminCall("org-admin-b", http.MethodGet, "/api/admin/oauth/info?code="+bindCode, "")
	if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
		t.Fatalf("foreign bind info = %d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
	status, env, raw = h.adminCall("org-admin-a", http.MethodGet, "/api/admin/oauth/info?code="+bindCode, "")
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("owner bind info = %d code=%d raw=%s", status, env.Code, raw)
	}

	var otherSession model.UserToken
	if err := h.db.Where("user_id = ?", h.orgAdminB.Id).First(&otherSession).Error; err != nil {
		t.Fatal(err)
	}
	const pendingCode = "p4-pending-code"
	oauth.SetOauthCache(pendingCode, &service.OauthCacheItem{
		Action: service.OauthActionTypeLogin, Op: "github", UserId: 0, OpenId: "p4-open",
		SourceSessionID: otherSession.Id,
	}, 0)
	defer oauth.DeleteOauthCache(pendingCode)
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/oauth/bindConfirm", `{"code":"`+pendingCode+`"}`)
	if status != http.StatusOK || env.Code != 101 || env.Message != "OauthExpired" {
		t.Fatalf("cross-user bindConfirm = %d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}

	const confirmCode = "p4-confirm-code"
	oauth.SetOauthCache(confirmCode, &service.OauthCacheItem{
		Action: service.OauthActionTypeLogin, Op: model.OauthTypeWebauth, UserId: h.orgAdminA.Id,
	}, 0)
	defer oauth.DeleteOauthCache(confirmCode)
	status, env, raw = h.adminCall("org-admin-b", http.MethodPost, "/api/admin/oauth/confirm", `{"code":"`+confirmCode+`"}`)
	if status != http.StatusOK || env.Code != 101 || env.Message != "OauthExpired" {
		t.Fatalf("cross-user oauth confirm = %d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
}

func TestP4SharedPeerRejectsDisabledOwnerOrOrganization(t *testing.T) {
	h := newP4Harness(t, true)
	share := service.AllService.AddressBookService.SharedPeer("p4-share-a")
	if share == nil || share.Id != h.shareA.Id {
		t.Fatalf("initial shared peer = %+v, want share %d", share, h.shareA.Id)
	}
	status, raw := h.callNative("", http.MethodPost, "/api/shared-peer", `{"share_token":"p4-share-a"}`)
	var env nativeEnvelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil || status != http.StatusOK || env.Code != 0 {
		t.Fatalf("initial shared-peer = %d %s", status, raw)
	}
	h.setOrgStatus(h.orgA.Id, model.OrganizationStatusDisabled)
	if got := service.AllService.AddressBookService.SharedPeer("p4-share-a"); got != nil {
		t.Fatalf("disabled org shared peer = %+v, want nil", got)
	}
	status, raw = h.callNative("", http.MethodPost, "/api/shared-peer", `{"share_token":"p4-share-a"}`)
	if err := json.Unmarshal([]byte(raw), &env); err != nil || status != http.StatusOK || env.Code == 0 {
		t.Fatalf("disabled org shared-peer = %d %s, want denied", status, raw)
	}
	var stored model.ShareRecord
	if err := h.db.First(&stored, h.shareA.Id).Error; err != nil {
		t.Fatalf("disabled org removed share row: %v", err)
	}
	h.setOrgStatus(h.orgA.Id, model.OrganizationStatusEnabled)
	if got := service.AllService.AddressBookService.SharedPeer("p4-share-a"); got == nil || got.Id != h.shareA.Id {
		t.Fatalf("re-enabled org shared peer = %+v, want share %d", got, h.shareA.Id)
	}
	env = nativeEnvelope{}
	status, raw = h.callNative("", http.MethodPost, "/api/shared-peer", `{"share_token":"p4-share-a"}`)
	if err := json.Unmarshal([]byte(raw), &env); err != nil || status != http.StatusOK || env.Code != 0 {
		t.Fatalf("re-enabled org shared-peer = %d %s", status, raw)
	}
	if err := h.db.Model(&model.User{}).Where("id = ?", h.memberA.Id).
		Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
		t.Fatal(err)
	}
	if got := service.AllService.AddressBookService.SharedPeer("p4-share-a"); got != nil {
		t.Fatalf("disabled owner shared peer = %+v, want nil", got)
	}
	if err := h.db.First(&stored, h.shareA.Id).Error; err != nil {
		t.Fatalf("disabled owner removed share row: %v", err)
	}
}
