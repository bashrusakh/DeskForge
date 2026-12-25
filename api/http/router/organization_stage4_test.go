package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func newOrgStage4Harness(t *testing.T, enabled bool) *orgHarness {
	t.Helper()
	h := newOrgHarness(t, enabled)
	if err := h.db.AutoMigrate(
		&model.AccessPolicy{}, &model.UserGroupRule{}, &model.DeviceGroupGrant{},
		&model.UserThird{}, &model.DeviceApiToken{},
	); err != nil {
		t.Fatalf("migrate stage4 tables: %v", err)
	}
	t.Chdir("../..")
	global.ApiInitValidator()
	ApiInit(h.engine)
	return h
}

func (h *orgHarness) createUserInGroup(username string, role model.Role, orgID uint, orgRole string, groupID uint) *model.User {
	h.t.Helper()
	u := &model.User{
		Username: username, Role: role, OrganizationId: orgID, OrgRole: orgRole,
		GroupId: groupID, Status: model.COMMON_STATUS_ENABLE,
	}
	if err := h.db.Create(u).Error; err != nil {
		h.t.Fatalf("create user %s: %v", username, err)
	}
	return u
}

func (h *orgHarness) nativeToken(user *model.User) string {
	h.t.Helper()
	token := global.Jwt.GenerateToken(user.Id)
	if err := h.db.Create(&model.UserToken{
		UserId: user.Id, Token: token, ExpiredAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		h.t.Fatalf("grant native token: %v", err)
	}
	return token
}

func (h *orgHarness) callNative(token, method, path, body string, headers map[string]string) (int, string, map[string]any) {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.77:4567"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	h.engine.ServeHTTP(rec, req)
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	return rec.Code, rec.Body.String(), payload
}

func (h *orgHarness) orgGroups(orgID uint) (defaultGroup, shareGroup *model.Group) {
	h.t.Helper()
	var groups []model.Group
	if err := h.db.Where("organization_id = ?", orgID).Order("id asc").Find(&groups).Error; err != nil {
		h.t.Fatalf("load org groups: %v", err)
	}
	for i := range groups {
		switch groups[i].Type {
		case model.GroupTypeDefault:
			defaultGroup = &groups[i]
		case model.GroupTypeShare:
			shareGroup = &groups[i]
		}
	}
	if defaultGroup == nil || shareGroup == nil {
		h.t.Fatalf("org %d groups missing: %+v", orgID, groups)
	}
	return defaultGroup, shareGroup
}

func (h *orgHarness) addScopedPeer(id string, userID, groupID uint, assignment, matchState int, online bool, metadata ...string) *model.Peer {
	h.t.Helper()
	peer := &model.Peer{
		Id: id, UserId: userID, GroupId: groupID,
		AssignmentState: assignment, MatchState: matchState,
		HbbsOnline: online,
	}
	if len(metadata) == 3 {
		peer.Username, peer.Hostname, peer.Os = metadata[0], metadata[1], metadata[2]
	}
	if matchState == model.PeerMatchStateMatched {
		guid := fmt.Sprintf("%032x", h.nextPeerGuid())
		peer.Guid = &guid
	}
	if err := h.db.Create(peer).Error; err != nil {
		h.t.Fatalf("create peer %s: %v", id, err)
	}
	return peer
}

func (h *orgHarness) nextPeerGuid() uint64 {
	var count int64
	_ = h.db.Model(&model.Peer{}).Count(&count).Error
	return uint64(10000 + count)
}

func nativeDataNames(t *testing.T, raw string) map[string]bool {
	t.Helper()
	var payload struct {
		Total uint `json:"total"`
		Data  []struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("decode native users %q: %v", raw, err)
	}
	out := map[string]bool{}
	for _, item := range payload.Data {
		out[item.Name] = true
	}
	if int(payload.Total) != len(payload.Data) {
		t.Fatalf("native users total=%d rows=%d", payload.Total, len(payload.Data))
	}
	return out
}

func nativePeerIDs(t *testing.T, raw string) (map[string]string, uint) {
	t.Helper()
	var payload struct {
		Total uint `json:"total"`
		Data  []struct {
			Id              string `json:"id"`
			DeviceGroupName string `json:"device_group_name"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("decode native peers %q: %v", raw, err)
	}
	out := map[string]string{}
	for _, item := range payload.Data {
		out[item.Id] = item.DeviceGroupName
	}
	return out, payload.Total
}

func TestStage4FlagOffPreservesDirectoryAndShareSurfaces(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4Harness(t, false)
	defaultGroup := &model.Group{Name: "legacy-default", Type: model.GroupTypeDefault}
	shareGroup := &model.Group{Name: "legacy-share", Type: model.GroupTypeShare}
	for _, group := range []*model.Group{defaultGroup, shareGroup} {
		if err := h.db.Create(group).Error; err != nil {
			t.Fatal(err)
		}
	}
	dg1 := h.addDeviceGroup(0, "legacy-dg1")
	dg2 := h.addDeviceGroup(0, "legacy-dg2")
	member := h.createUserInGroup("legacy-member", model.RoleSelfService, 0, "", defaultGroup.Id)
	other := h.createUserInGroup("legacy-other", model.RoleSelfService, 0, "", defaultGroup.Id)
	share1 := h.createUserInGroup("legacy-share-1", model.RoleSelfService, 0, "", shareGroup.Id)
	share2 := h.createUserInGroup("legacy-share-2", model.RoleSelfService, 0, "", shareGroup.Id)
	admin := h.createUserInGroup("legacy-admin", model.RoleAdmin, 0, "", defaultGroup.Id)
	for _, u := range []*model.User{member, other, share1, share2, admin} {
		h.grantToken(u, "api-"+u.Username)
	}
	memberNative, otherNative, shareNative, adminNative := h.nativeToken(member), h.nativeToken(other), h.nativeToken(share1), h.nativeToken(admin)
	_ = otherNative
	h.addScopedPeer("legacy-member-peer", member.Id, dg1.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("legacy-other-peer", other.Id, dg1.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("legacy-share-peer", share1.Id, dg2.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("legacy-share-peer-2", share2.Id, dg2.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	if err := h.db.Create(&model.AddressBook{Id: "legacy-member-peer", UserId: member.Id}).Error; err != nil {
		t.Fatal(err)
	}
	collection := &model.AddressBookCollection{UserId: other.Id, Name: "legacy-shared"}
	if err := h.db.Create(collection).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.Create(&model.AddressBookCollectionRule{
		UserId: other.Id, CollectionId: collection.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: member.Id,
	}).Error; err != nil {
		t.Fatal(err)
	}

	_, body, _ := h.callNative(memberNative, http.MethodGet, "/api/users?page=1&pageSize=10", "", nil)
	if names := nativeDataNames(t, body); len(names) != 1 || !names[member.Username] {
		t.Fatalf("flag off member /api/users = %v, want self only", names)
	}
	_, body, _ = h.callNative(shareNative, http.MethodGet, "/api/users?page=1&pageSize=10", "", nil)
	if names := nativeDataNames(t, body); len(names) != 2 || !names[share1.Username] || !names[share2.Username] {
		t.Fatalf("flag off share /api/users = %v", names)
	}
	_, body, _ = h.callNative(adminNative, http.MethodGet, "/api/users?page=1&pageSize=10", "", nil)
	if names := nativeDataNames(t, body); len(names) != 3 || !names[member.Username] || !names[other.Username] || !names[admin.Username] {
		t.Fatalf("flag off admin /api/users = %v", names)
	}

	_, body, _ = h.callNative(memberNative, http.MethodGet, "/api/peers?page=1&pageSize=10", "", nil)
	if ids, _ := nativePeerIDs(t, body); len(ids) != 1 || !containsID(ids, "legacy-member-peer") {
		t.Fatalf("flag off member /api/peers = %v", ids)
	}
	_, body, _ = h.callNative(shareNative, http.MethodGet, "/api/peers?page=1&pageSize=10", "", nil)
	if ids, _ := nativePeerIDs(t, body); len(ids) != 2 || !containsID(ids, "legacy-share-peer") || !containsID(ids, "legacy-share-peer-2") {
		t.Fatalf("flag off share /api/peers = %v", ids)
	}

	_, body, _ = h.callNative(adminNative, http.MethodGet, "/api/device-group/accessible", "", nil)
	var devices struct {
		Total uint `json:"total"`
		Data  []struct {
			Id   uint   `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &devices); err != nil || devices.Total != 0 || len(devices.Data) != 2 {
		t.Fatalf("flag off admin device groups = %s err=%v", body, err)
	}
	status, deniedBody, _ := h.callNative(memberNative, http.MethodGet, "/api/device-group/accessible", "", nil)
	if status != http.StatusBadRequest || !strings.Contains(deniedBody, "Permission denied") {
		t.Fatalf("flag off member device groups status=%d body=%s", status, deniedBody)
	}

	status, abBody, _ := h.callNative(memberNative, http.MethodPost, "/api/ab/shared/profiles", "", nil)
	if status != http.StatusOK || !strings.Contains(abBody, "legacy-shared") {
		t.Fatalf("flag off shared profiles status=%d body=%s", status, abBody)
	}

	simple := fmt.Sprintf(`{"ids":["legacy-member-peer","legacy-other-peer"]}`)
	env := h.mustOK("api-"+member.Username, http.MethodPost, "/api/admin/peer/simpleData", simple, nil)
	if !strings.Contains(string(env.Data), "legacy-member-peer") || strings.Contains(string(env.Data), "legacy-other-peer") {
		t.Fatalf("flag off member simpleData = %s", string(env.Data))
	}
	env = h.mustOK("api-"+admin.Username, http.MethodPost, "/api/admin/peer/simpleData", simple, nil)
	if !strings.Contains(string(env.Data), "legacy-member-peer") || !strings.Contains(string(env.Data), "legacy-other-peer") {
		t.Fatalf("flag off admin simpleData = %s", string(env.Data))
	}

	env = h.mustOK("api-"+member.Username, http.MethodPost, "/api/admin/my/groupUsers", "", nil)
	var sharePicker struct {
		Groups []struct {
			Id uint `json:"id"`
		} `json:"groups"`
		Users []struct {
			Username string `json:"username"`
		} `json:"users"`
	}
	if err := json.Unmarshal(env.Data, &sharePicker); err != nil || len(sharePicker.Groups) != 1 || len(sharePicker.Users) != 1 || sharePicker.Users[0].Username != member.Username {
		t.Fatalf("flag off member share picker = %s err=%v", string(env.Data), err)
	}
	env = h.mustOK("api-"+share1.Username, http.MethodPost, "/api/admin/my/groupUsers", "", nil)
	if err := json.Unmarshal(env.Data, &sharePicker); err != nil || len(sharePicker.Groups) != 1 || len(sharePicker.Users) != 2 {
		t.Fatalf("flag off share picker = %s err=%v", string(env.Data), err)
	}
	env = h.mustOK("api-"+admin.Username, http.MethodPost, "/api/admin/my/groupUsers", "", nil)
	if err := json.Unmarshal(env.Data, &sharePicker); err != nil || len(sharePicker.Groups) != 2 || len(sharePicker.Users) != 5 {
		t.Fatalf("flag off admin share picker = %s err=%v", string(env.Data), err)
	}
}

func containsID(ids map[string]string, id string) bool {
	_, ok := ids[id]
	return ok
}

func TestStage4FlagOnCrossTenantMatrix(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4Harness(t, true)
	orgA := h.createOrg("Alpha", 0)
	orgB := h.createOrg("Beta", 0)
	orgDisabled := h.createOrg("Gamma", 0)
	h.setOrgStatus(orgDisabled.Id, model.OrganizationStatusDisabled)
	defaultA, shareA := h.orgGroups(orgA.Id)
	defaultB, _ := h.orgGroups(orgB.Id)
	dgA := h.addDeviceGroup(orgA.Id, "A Devices")
	dgB := h.addDeviceGroup(orgB.Id, "B Devices")

	admin := h.createUserInGroup("global-admin", model.RoleAdmin, 0, "", defaultA.Id)
	operator := h.createUserInGroup("global-operator", model.RoleOperator, 0, "", defaultA.Id)
	orgAdminA := h.createUserInGroup("a-admin", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, defaultA.Id)
	memberA := h.createUserInGroup("a-member", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	ownerA := h.createUserInGroup("a-owner", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	readerA := h.createUserInGroup("a-reader", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	shareA1 := h.createUserInGroup("a-share-1", model.RoleSelfService, orgA.Id, model.OrgRoleMember, shareA.Id)
	shareA2 := h.createUserInGroup("a-share-2", model.RoleSelfService, orgA.Id, model.OrgRoleMember, shareA.Id)
	memberB := h.createUserInGroup("b-member", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	ownerB := h.createUserInGroup("b-owner", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	foreignInDefaultA := h.createUserInGroup("foreign-in-a-default", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultA.Id)
	foreignInShareA := h.createUserInGroup("foreign-in-a-share", model.RoleSelfService, orgB.Id, model.OrgRoleMember, shareA.Id)
	staffInGroupA := h.createUserInGroup("staff-in-a-group", model.RoleAdmin, orgA.Id, model.OrgRoleAdmin, defaultA.Id)
	unscoped := h.createUserInGroup("unscoped-user", model.RoleSelfService, 0, "", defaultA.Id)
	disabledUser := h.createUserInGroup("disabled-org-user", model.RoleSelfService, orgDisabled.Id, model.OrgRoleAdmin, defaultB.Id)
	for _, u := range []*model.User{admin, operator, orgAdminA, memberA, ownerA, readerA, shareA1, shareA2, memberB, ownerB, foreignInDefaultA, foreignInShareA, staffInGroupA, unscoped, disabledUser} {
		h.grantToken(u, "api-"+u.Username)
	}
	native := map[*model.User]string{}
	for _, u := range []*model.User{admin, operator, orgAdminA, memberA, ownerA, readerA, shareA1, shareA2, memberB, ownerB, unscoped, disabledUser} {
		native[u] = h.nativeToken(u)
	}

	// Directory / peer / device-group surfaces.
	adminNames := nativeDataNames(t, func() string {
		_, b, _ := h.callNative(native[admin], http.MethodGet, "/api/users?page=1&pageSize=50", "", nil)
		return b
	}())
	if !adminNames[foreignInDefaultA.Username] || !adminNames[staffInGroupA.Username] || !adminNames[memberA.Username] {
		t.Fatalf("global staff directory is not global inside caller group: %v", adminNames)
	}
	_, body, _ := h.callNative(native[orgAdminA], http.MethodGet,
		"/api/users?page=1&pageSize=50&org_id="+fmt.Sprint(orgB.Id)+"&organization_id="+fmt.Sprint(orgB.Id),
		"", map[string]string{"X-Org-Id": fmt.Sprint(orgB.Id), "organization_id": fmt.Sprint(orgB.Id)})
	orgAdminNames := nativeDataNames(t, body)
	for _, want := range []string{orgAdminA.Username, memberA.Username, ownerA.Username, readerA.Username} {
		if !orgAdminNames[want] {
			t.Fatalf("org admin directory missing %s: %v", want, orgAdminNames)
		}
	}
	for _, forbidden := range []string{memberB.Username, foreignInDefaultA.Username, staffInGroupA.Username} {
		if orgAdminNames[forbidden] {
			t.Fatalf("org admin directory leaked %s: %v", forbidden, orgAdminNames)
		}
	}
	_, body, _ = h.callNative(native[memberA], http.MethodGet, "/api/users?page=1&pageSize=10", "", nil)
	if names := nativeDataNames(t, body); len(names) != 1 || !names[memberA.Username] {
		t.Fatalf("org member default directory = %v, want self only", names)
	}
	_, body, _ = h.callNative(native[shareA1], http.MethodGet, "/api/users?page=1&pageSize=10", "", nil)
	if names := nativeDataNames(t, body); len(names) != 2 || !names[shareA1.Username] || !names[shareA2.Username] || names[foreignInShareA.Username] {
		t.Fatalf("org share directory = %v", names)
	}

	h.addScopedPeer("a-peer", memberA.Id, dgA.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("a-peer-foreign-group", memberA.Id, dgB.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("b-peer", memberB.Id, dgB.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("share-a-peer", shareA1.Id, dgA.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	_, body, _ = h.callNative(native[orgAdminA], http.MethodGet, "/api/peers?page=1&pageSize=20", "", nil)
	peers, _ := nativePeerIDs(t, body)
	if _, ok := peers["a-peer"]; !ok || peers["a-peer"] != "A Devices" {
		t.Fatalf("org admin peer = %v, want a-peer with scoped group name", peers)
	}
	if _, ok := peers["a-peer-foreign-group"]; !ok || peers["a-peer-foreign-group"] != "" {
		t.Fatalf("foreign group name leaked in org admin peers: %v", peers)
	}
	if _, ok := peers["b-peer"]; ok {
		t.Fatalf("org admin peers leaked foreign peer: %v", peers)
	}
	_, body, _ = h.callNative(native[memberA], http.MethodGet, "/api/peers?page=1&pageSize=20", "", nil)
	peers, _ = nativePeerIDs(t, body)
	if len(peers) != 2 || !containsID(peers, "a-peer") || !containsID(peers, "a-peer-foreign-group") {
		t.Fatalf("member peers = %v", peers)
	}
	_, body, _ = h.callNative(native[shareA1], http.MethodGet, "/api/peers?page=1&pageSize=20", "", nil)
	peers, _ = nativePeerIDs(t, body)
	if len(peers) != 1 || !containsID(peers, "share-a-peer") {
		t.Fatalf("share peers = %v", peers)
	}

	_, body, _ = h.callNative(native[orgAdminA], http.MethodGet,
		"/api/device-group/accessible?org_id="+fmt.Sprint(orgB.Id),
		"", map[string]string{"X-Org-Id": fmt.Sprint(orgB.Id)})
	var orgDevices struct {
		Total uint `json:"total"`
		Data  []struct {
			Id             uint `json:"id"`
			OrganizationId uint `json:"organization_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &orgDevices); err != nil || orgDevices.Total != 0 ||
		len(orgDevices.Data) != 1 || orgDevices.Data[0].Id != dgA.Id {
		t.Fatalf("org admin accessible device groups = %s err=%v", body, err)
	}
	_, body, _ = h.callNative(native[admin], http.MethodGet, "/api/device-group/accessible", "", nil)
	var allDevices struct {
		Total uint `json:"total"`
		Data  []struct {
			Id             uint `json:"id"`
			OrganizationId uint `json:"organization_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &allDevices); err != nil || allDevices.Total != 0 ||
		len(allDevices.Data) != 2 || allDevices.Data[0].OrganizationId == allDevices.Data[1].OrganizationId {
		t.Fatalf("global admin accessible device groups = %s err=%v", body, err)
	}
	status, deniedBody, _ := h.callNative(native[memberA], http.MethodGet, "/api/device-group/accessible", "", nil)
	if status != http.StatusBadRequest || !strings.Contains(deniedBody, "Permission denied") {
		t.Fatalf("member accessible device groups status=%d body=%s", status, deniedBody)
	}
	status, deniedBody, _ = h.callNative(native[operator], http.MethodGet, "/api/device-group/accessible", "", nil)
	if status != http.StatusBadRequest || !strings.Contains(deniedBody, "Permission denied") {
		t.Fatalf("operator accessible device groups status=%d body=%s", status, deniedBody)
	}

	// Address book surfaces: cross-org CheckGuid and SharedProfiles filtering.
	collectionA := &model.AddressBookCollection{UserId: ownerA.Id, Name: "A Shared Collection"}
	collectionB := &model.AddressBookCollection{UserId: ownerB.Id, Name: "B Shared Collection"}
	for _, collection := range []*model.AddressBookCollection{collectionA, collectionB} {
		if err := h.db.Create(collection).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := h.db.Create(&model.AddressBookCollectionRule{
		UserId: ownerA.Id, CollectionId: collectionA.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: readerA.Id,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.Create(&model.AddressBookCollectionRule{
		UserId: ownerB.Id, CollectionId: collectionB.Id, Rule: model.ShareAddressBookRuleRuleFullControl,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: readerA.Id,
	}).Error; err != nil {
		t.Fatal(err)
	}
	status, body, _ = h.callNative(native[readerA], http.MethodPost, "/api/ab/shared/profiles", "", nil)
	if status != http.StatusOK || !strings.Contains(body, collectionA.Name) || strings.Contains(body, collectionB.Name) {
		t.Fatalf("flag on shared profiles status=%d body=%s", status, body)
	}
	foreignGUID := fmt.Sprintf("%d-%d-%d", defaultB.Id, ownerB.Id, collectionB.Id)
	ownGUID := fmt.Sprintf("%d-%d-0", defaultA.Id, memberA.Id)
	status, body, _ = h.callNative(native[memberA], http.MethodPost, "/api/ab/peers?ab="+foreignGUID, "", nil)
	if status != http.StatusBadRequest || !strings.Contains(body, "Params") {
		t.Fatalf("flag on foreign CheckGuid status=%d body=%s", status, body)
	}
	status, _, _ = h.callNative(native[memberA], http.MethodPost, "/api/ab/peers?ab="+ownGUID, "", nil)
	if status != http.StatusOK {
		t.Fatalf("flag on own CheckGuid status=%d", status)
	}

	// PeerAdd metadata must only read peer rows in the caller's organization.
	h.addScopedPeer("own-meta-peer", memberA.Id, dgA.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false, "a-user", "a-host", "Linux")
	h.addScopedPeer("foreign-meta-peer", memberB.Id, dgB.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false, "b-user", "b-host", "Windows")
	addBody := `{"id":"foreign-meta-peer","alias":"foreign"}`
	status, body, _ = h.callNative(native[memberA], http.MethodPost, "/api/ab/peer/add/"+ownGUID, addBody, nil)
	if status != http.StatusOK || body != "" {
		t.Fatalf("PeerAdd foreign metadata status=%d body=%s", status, body)
	}
	status, body, _ = h.callNative(native[memberA], http.MethodPost, "/api/ab/peer/add/"+ownGUID, `{"id":"own-meta-peer","alias":"own"}`, nil)
	if status != http.StatusOK || body != "" {
		t.Fatalf("PeerAdd own metadata status=%d body=%s", status, body)
	}
	var foreignBook, ownBook model.AddressBook
	if err := h.db.Where("user_id = ? AND id = ?", memberA.Id, "foreign-meta-peer").First(&foreignBook).Error; err != nil {
		t.Fatal(err)
	}
	if foreignBook.Username != "" || foreignBook.Hostname != "" || foreignBook.Platform != "" {
		t.Fatalf("PeerAdd filled foreign metadata: %+v", foreignBook)
	}
	if err := h.db.Where("user_id = ? AND id = ?", memberA.Id, "own-meta-peer").First(&ownBook).Error; err != nil {
		t.Fatal(err)
	}
	if ownBook.Username != "a-user" || ownBook.Hostname != "a-host" || ownBook.Platform != "Linux" {
		t.Fatalf("PeerAdd did not fill own metadata: %+v", ownBook)
	}

	// Scoped deleted/online lookup ignores foreign peer rows with the same Id.
	if err := h.db.Create(&model.PresenceSnapshot{
		Id: model.PresenceSnapshotID, SyncedAt: time.Now().Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []*model.Peer{
		{Id: "gone-shared", GroupId: dgA.Id, MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "gone-shared", GroupId: dgB.Id, MatchState: model.PeerMatchStateMatched, Guid: strPtr(fmt.Sprintf("%032x", 0x9001))},
		{Id: "online-shared", GroupId: dgA.Id, MatchState: model.PeerMatchStateMatched, HbbsOnline: true, Guid: strPtr(fmt.Sprintf("%032x", 0x9002))},
		{Id: "online-shared", GroupId: dgB.Id, MatchState: model.PeerMatchStateMatched, HbbsOnline: false, Guid: strPtr(fmt.Sprintf("%032x", 0x9003))},
	} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"gone-shared", "online-shared"} {
		if err := h.db.Create(&model.AddressBook{Id: id, UserId: memberA.Id}).Error; err != nil {
			t.Fatal(err)
		}
	}
	_, body, _ = h.callNative(native[memberA], http.MethodPost, "/api/ab/peers?ab="+ownGUID+"&pageSize=100", "", nil)
	var abPayload struct {
		Data []struct {
			Id      string `json:"id"`
			Deleted bool   `json:"deleted"`
			Online  bool   `json:"online"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &abPayload); err != nil {
		t.Fatalf("decode ab peers: %v (%s)", err, body)
	}
	seen := map[string]struct {
		deleted bool
		online  bool
	}{}
	for _, item := range abPayload.Data {
		seen[item.Id] = struct {
			deleted bool
			online  bool
		}{item.Deleted, item.Online}
	}
	if !seen["gone-shared"].deleted {
		t.Fatalf("scoped deleted lookup did not mark gone-shared: %s", body)
	}
	if !seen["online-shared"].online {
		t.Fatalf("scoped online lookup did not mark online-shared: %s", body)
	}

	// SimpleData: org callers get only own-address-book AND same-org peers;
	// global staff keep arbitrary requested ids; injection is ignored.
	h.addScopedPeer("unowned-peer", 0, 0, model.PeerAssignmentStateNone, model.PeerMatchStateMatched, false)
	simple := `{"ids":["own-meta-peer","foreign-meta-peer","unowned-peer","missing","own-meta-peer"],"organization_id":` + fmt.Sprint(orgB.Id) + `}`
	env := h.mustOK("api-"+memberA.Username, http.MethodPost,
		"/api/admin/peer/simpleData?org_id="+fmt.Sprint(orgB.Id), simple, map[string]string{"X-Org-Id": fmt.Sprint(orgB.Id)})
	var simpleData struct {
		List     []map[string]any `json:"list"`
		Total    int64            `json:"total"`
		Page     int64            `json:"page"`
		PageSize int64            `json:"page_size"`
	}
	if err := json.Unmarshal(env.Data, &simpleData); err != nil {
		t.Fatalf("simpleData data: %v (%s)", err, string(env.Data))
	}
	if simpleData.Total != 1 || len(simpleData.List) != 1 || simpleData.List[0]["id"] != "own-meta-peer" ||
		simpleData.List[0]["presence"] != model.PeerPresenceOffline ||
		simpleData.Page != 1 || simpleData.PageSize != 1000 {
		t.Fatalf("org principal simpleData = %+v", simpleData)
	}
	emptySimple := h.mustOK("api-"+memberA.Username, http.MethodPost, "/api/admin/peer/simpleData", `{"ids":["foreign-meta-peer"]}`, nil)
	if strings.TrimSpace(string(emptySimple.Data)) == "" || !strings.Contains(string(emptySimple.Data), `"list":[]`) {
		t.Fatalf("empty simpleData data = %s, want empty list []", string(emptySimple.Data))
	}
	adminSimple := h.mustOK("api-"+admin.Username, http.MethodPost, "/api/admin/peer/simpleData",
		`{"ids":["own-meta-peer","foreign-meta-peer","unowned-peer"]}`, nil)
	if !strings.Contains(string(adminSimple.Data), "own-meta-peer") ||
		!strings.Contains(string(adminSimple.Data), "foreign-meta-peer") ||
		!strings.Contains(string(adminSimple.Data), "unowned-peer") {
		t.Fatalf("global staff simpleData = %s", string(adminSimple.Data))
	}
	orgAdminSimple := h.mustOK("api-"+orgAdminA.Username, http.MethodPost, "/api/admin/peer/simpleData",
		`{"ids":["own-meta-peer","foreign-meta-peer"]}`, nil)
	if strings.Contains(string(orgAdminSimple.Data), "own-meta-peer") || strings.Contains(string(orgAdminSimple.Data), "foreign-meta-peer") {
		t.Fatalf("org admin simpleData must be own-address-book only: %s", string(orgAdminSimple.Data))
	}

	// Share picker: org_admin org-wide, member self/share-group, global all,
	// injected org_id/body/header do not move scope.
	pickerFor := func(token, body string, headers map[string]string) (groups []uint, users []string) {
		t.Helper()
		env := h.mustOK(token, http.MethodPost, "/api/admin/my/groupUsers?org_id="+fmt.Sprint(orgB.Id), body, headers)
		var picker struct {
			Groups []struct {
				Id uint `json:"id"`
			} `json:"groups"`
			Users []struct {
				Username string `json:"username"`
			} `json:"users"`
		}
		if err := json.Unmarshal(env.Data, &picker); err != nil {
			t.Fatalf("decode picker: %v", err)
		}
		for _, g := range picker.Groups {
			groups = append(groups, g.Id)
		}
		for _, u := range picker.Users {
			users = append(users, u.Username)
		}
		return groups, users
	}
	groups, users := pickerFor("api-"+orgAdminA.Username, fmt.Sprintf(`{"org_id":%d}`, orgB.Id),
		map[string]string{"X-Org-Id": fmt.Sprint(orgB.Id), "org_id": fmt.Sprint(orgB.Id)})
	if len(groups) != 2 || groups[0] != defaultA.Id && groups[1] != defaultA.Id || groups[0] != shareA.Id && groups[1] != shareA.Id {
		t.Fatalf("org admin picker groups = %v, want only org A groups", groups)
	}
	userSet := map[string]bool{}
	for _, name := range users {
		userSet[name] = true
	}
	for _, want := range []string{orgAdminA.Username, memberA.Username, ownerA.Username, readerA.Username, shareA1.Username, shareA2.Username} {
		if !userSet[want] {
			t.Fatalf("org admin picker missing %s: %v", want, userSet)
		}
	}
	for _, forbidden := range []string{memberB.Username, foreignInDefaultA.Username, foreignInShareA.Username, staffInGroupA.Username} {
		if userSet[forbidden] {
			t.Fatalf("org admin picker leaked %s: %v", forbidden, userSet)
		}
	}
	groups, users = pickerFor("api-"+memberA.Username, "", nil)
	if len(groups) != 1 || groups[0] != defaultA.Id || len(users) != 1 || users[0] != memberA.Username {
		t.Fatalf("member picker groups=%v users=%v", groups, users)
	}
	groups, users = pickerFor("api-"+shareA1.Username, "", nil)
	if len(groups) != 1 || groups[0] != shareA.Id || len(users) != 2 || !containsString(users, shareA1.Username) || !containsString(users, shareA2.Username) {
		t.Fatalf("share picker groups=%v users=%v", groups, users)
	}
	groups, users = pickerFor("api-"+admin.Username, "", nil)
	if len(groups) != 6 || len(users) < 8 {
		t.Fatalf("global admin picker groups=%d users=%d", len(groups), len(users))
	}

	// Invalid/disabled organization principals fail closed with native 401
	// and admin 403 envelopes.
	status, body, _ = h.callNative(native[unscoped], http.MethodGet, "/api/users", "", nil)
	if status != http.StatusUnauthorized || !strings.Contains(body, "Unauthorized") {
		t.Fatalf("unscoped native status=%d body=%s", status, body)
	}
	status, env, raw := h.request("api-"+unscoped.Username, http.MethodPost, "/api/admin/my/groupUsers", "", nil)
	if status != http.StatusOK || env.Code != 403 {
		t.Fatalf("unscoped admin status=%d code=%d raw=%s", status, env.Code, raw)
	}
	status, body, _ = h.callNative(native[disabledUser], http.MethodGet, "/api/users", "", nil)
	if status != http.StatusUnauthorized || !strings.Contains(body, "Unauthorized") {
		t.Fatalf("disabled org native status=%d body=%s", status, body)
	}
	status, env, raw = h.request("api-"+disabledUser.Username, http.MethodPost, "/api/admin/my/groupUsers", "", nil)
	if status != http.StatusOK || env.Code == 0 {
		t.Fatalf("disabled org admin status=%d code=%d raw=%s", status, env.Code, raw)
	}
	_ = operator
}

func strPtr(value string) *string { return &value }

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestStage4RuleControllersRejectCrossOrgWrites(t *testing.T) {
	h := newOrgStage4Harness(t, true)
	orgA := h.createOrg("Alpha", 0)
	orgB := h.createOrg("Beta", 0)
	defaultA, _ := h.orgGroups(orgA.Id)
	defaultB, _ := h.orgGroups(orgB.Id)
	admin := h.createUserInGroup("rule-admin", model.RoleAdmin, 0, "", defaultA.Id)
	h.grantToken(admin, "rule-admin-token")
	ownerA := h.createUserInGroup("rule-owner-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	readerA := h.createUserInGroup("rule-reader-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	ownerB := h.createUserInGroup("rule-owner-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	readerB := h.createUserInGroup("rule-reader-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	h.grantToken(ownerA, "rule-owner-a-token")
	h.grantToken(readerA, "rule-reader-a-token")
	collectionA := &model.AddressBookCollection{UserId: ownerA.Id, Name: "A Collection"}
	collectionB := &model.AddressBookCollection{UserId: ownerB.Id, Name: "B Collection"}
	readerCollection := &model.AddressBookCollection{UserId: readerA.Id, Name: "Reader A Collection"}
	adminCollection := &model.AddressBookCollection{UserId: admin.Id, Name: "Admin Collection"}
	for _, collection := range []*model.AddressBookCollection{collectionA, collectionB, readerCollection, adminCollection} {
		if err := h.db.Create(collection).Error; err != nil {
			t.Fatal(err)
		}
	}
	ruleCount := func() int64 {
		var count int64
		if err := h.db.Model(&model.AddressBookCollectionRule{}).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		return count
	}
	adminBody := func(collectionID, targetID uint) string {
		return fmt.Sprintf(`{"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
			ownerA.Id, collectionID, targetID)
	}
	for _, tc := range []struct {
		name string
		body string
	}{
		{"admin cross-org target", adminBody(collectionA.Id, readerB.Id)},
		{"admin mismatched collection owner", adminBody(collectionB.Id, readerA.Id)},
		{"admin global staff target", adminBody(collectionA.Id, admin.Id)},
	} {
		before := ruleCount()
		status, env, raw := h.request("rule-admin-token", http.MethodPost,
			"/api/admin/address_book_collection_rule/create", tc.body, nil)
		if status != http.StatusOK || env.Code == 0 {
			t.Fatalf("%s accepted: status=%d raw=%s", tc.name, status, raw)
		}
		if ruleCount() != before {
			t.Fatalf("%s wrote a rule", tc.name)
		}
	}
	validBody := adminBody(collectionA.Id, readerA.Id)
	env := h.mustOK("rule-admin-token", http.MethodPost, "/api/admin/address_book_collection_rule/create", validBody, nil)
	if env.Code != 0 || ruleCount() != 1 {
		t.Fatalf("admin same-org create failed: %+v count=%d", env, ruleCount())
	}
	var rule model.AddressBookCollectionRule
	if err := h.db.First(&rule).Error; err != nil {
		t.Fatal(err)
	}
	invalidUpdate := fmt.Sprintf(`{"id":%d,"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
		rule.Id, ownerA.Id, collectionA.Id, readerB.Id)
	status, env, raw := h.request("rule-admin-token", http.MethodPost,
		"/api/admin/address_book_collection_rule/update", invalidUpdate, nil)
	if status != http.StatusOK || env.Code == 0 {
		t.Fatalf("admin cross-org update accepted: status=%d raw=%s", status, raw)
	}
	if err := h.db.First(&rule, rule.Id).Error; err != nil || rule.ToId != readerA.Id {
		t.Fatalf("cross-org update changed rule: %+v err=%v", rule, err)
	}

	// Global staff keep the legacy personal namespace: admin/my rule writes on
	// the global admin's own collection may target cross-organization users.
	adminGlobalBody := fmt.Sprintf(`{"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
		admin.Id, adminCollection.Id, readerA.Id)
	env = h.mustOK("rule-admin-token", http.MethodPost,
		"/api/admin/address_book_collection_rule/create", adminGlobalBody, nil)
	if env.Code != 0 || ruleCount() != 2 {
		t.Fatalf("admin global-staff own collection create failed: %+v count=%d", env, ruleCount())
	}
	var globalRule model.AddressBookCollectionRule
	if err := h.db.Where("user_id = ? AND collection_id = ?", admin.Id, adminCollection.Id).First(&globalRule).Error; err != nil {
		t.Fatal(err)
	}
	globalUpdateBody := fmt.Sprintf(`{"id":%d,"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
		globalRule.Id, admin.Id, adminCollection.Id, readerB.Id)
	env = h.mustOK("rule-admin-token", http.MethodPost,
		"/api/admin/address_book_collection_rule/update", globalUpdateBody, nil)
	if env.Code != 0 {
		t.Fatalf("admin global-staff rule update failed: %+v", env)
	}
	if err := h.db.First(&globalRule, globalRule.Id).Error; err != nil || globalRule.ToId != readerB.Id {
		t.Fatalf("global-staff updated rule = %+v err=%v, want target %d", globalRule, err, readerB.Id)
	}
	myGlobalBody := fmt.Sprintf(`{"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
		adminCollection.Id, ownerA.Id)
	env = h.mustOK("rule-admin-token", http.MethodPost,
		"/api/admin/my/address_book_collection_rule/create", myGlobalBody, nil)
	if env.Code != 0 || ruleCount() != 3 {
		t.Fatalf("my global-staff own collection create failed: %+v count=%d", env, ruleCount())
	}

	myValid := fmt.Sprintf(`{"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
		readerCollection.Id, ownerA.Id)
	env = h.mustOK("rule-reader-a-token", http.MethodPost,
		"/api/admin/my/address_book_collection_rule/create", myValid, nil)
	if env.Code != 0 {
		t.Fatalf("my same-org create failed: %+v", env)
	}
	before := ruleCount()
	myCross := fmt.Sprintf(`{"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
		readerCollection.Id, readerB.Id)
	status, env, raw = h.request("rule-reader-a-token", http.MethodPost,
		"/api/admin/my/address_book_collection_rule/create", myCross, nil)
	if status != http.StatusOK || env.Code == 0 || ruleCount() != before {
		t.Fatalf("my cross-org create accepted: status=%d raw=%s", status, raw)
	}
	myForeignCollection := fmt.Sprintf(`{"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
		ownerA.Id, collectionA.Id, readerA.Id)
	status, env, raw = h.request("rule-reader-a-token", http.MethodPost,
		"/api/admin/my/address_book_collection_rule/create", myForeignCollection, nil)
	if status != http.StatusOK || env.Code == 0 || ruleCount() != before {
		t.Fatalf("my foreign collection create accepted: status=%d raw=%s", status, raw)
	}
	_ = readerB
}

func TestStage4CollectionOwnershipImmutable(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4Harness(t, true)
	orgA := h.createOrg("Alpha", 0)
	orgB := h.createOrg("Beta", 0)
	defaultA, _ := h.orgGroups(orgA.Id)
	defaultB, _ := h.orgGroups(orgB.Id)
	ownerA := h.createUserInGroup("collection-owner-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	ownerB := h.createUserInGroup("collection-owner-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	h.grantToken(ownerA, "collection-owner-a-token")
	h.grantToken(ownerB, "collection-owner-b-token")
	collection := &model.AddressBookCollection{UserId: ownerA.Id, Name: "Owner A Collection"}
	if err := h.db.Create(collection).Error; err != nil {
		t.Fatal(err)
	}
	book := &model.AddressBook{Id: "peer-a", UserId: ownerA.Id, CollectionId: collection.Id, Username: "alice"}
	if err := h.db.Create(book).Error; err != nil {
		t.Fatal(err)
	}
	updateBody := fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"Renamed Collection"}`,
		collection.Id, ownerB.Id)
	h.mustOK("collection-owner-a-token", http.MethodPost,
		"/api/admin/my/address_book_collection/update", updateBody, nil)
	var storedCollection model.AddressBookCollection
	if err := h.db.First(&storedCollection, collection.Id).Error; err != nil {
		t.Fatal(err)
	}
	if storedCollection.UserId != ownerA.Id || storedCollection.Name != "Renamed Collection" {
		t.Fatalf("collection after owner injection = %+v, want owner %d renamed", storedCollection, ownerA.Id)
	}
	var storedBook model.AddressBook
	if err := h.db.Where("id = ?", book.Id).First(&storedBook).Error; err != nil {
		t.Fatal(err)
	}
	if storedBook.UserId != ownerA.Id || storedBook.CollectionId != collection.Id {
		t.Fatalf("address book entry moved after collection update: %+v", storedBook)
	}
	status, env, raw := h.request("collection-owner-b-token", http.MethodGet,
		"/api/admin/my/address_book_collection/list?page=1&page_size=10", "", nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("org B collection list status=%d code=%d raw=%s", status, env.Code, raw)
	}
	if strings.Contains(raw, "Renamed Collection") || strings.Contains(raw, fmt.Sprintf(`"id":%d`, collection.Id)) {
		t.Fatalf("org B collection list exposed org A collection after update attempt: %s", raw)
	}
}

func TestStage4NativeUnscopedPrincipalUnauthorized(t *testing.T) {
	h := newOrgStage4Harness(t, true)
	org := h.createOrg("Alpha", 0)
	defaultGroup, _ := h.orgGroups(org.Id)
	unscoped := h.createUserInGroup("unscoped", model.RoleSelfService, 0, "", defaultGroup.Id)
	token := h.nativeToken(unscoped)
	status, body, _ := h.callNative(token, http.MethodGet, "/api/users", "", nil)
	if status != http.StatusUnauthorized || !strings.Contains(body, "Unauthorized") {
		t.Fatalf("native unscoped status=%d body=%s", status, body)
	}
}

func TestStage4AdminScopeMiddlewareRequiresEnabledOrg(t *testing.T) {
	// Covered in the cross-tenant matrix for both unscoped and disabled org;
	// this focused test pins the admin 403 NoAccess envelope itself.
	h := newOrgStage4Harness(t, true)
	org := h.createOrg("Alpha", 0)
	defaultGroup, _ := h.orgGroups(org.Id)
	unscoped := h.createUserInGroup("unscoped-admin-scope", model.RoleSelfService, 0, "", defaultGroup.Id)
	h.grantToken(unscoped, "unscoped-admin-token")
	status, env, raw := h.request("unscoped-admin-token", http.MethodGet, "/api/admin/user/current", "", nil)
	if status != http.StatusOK || env.Code != 403 {
		t.Fatalf("unscoped admin current status=%d code=%d raw=%s", status, env.Code, raw)
	}
	// Flag off remains a no-op for the same account.
	service.Config.App.OrganizationsEnabled = false
	global.Config.App.OrganizationsEnabled = false
	status, env, raw = h.request("unscoped-admin-token", http.MethodGet, "/api/admin/user/current", "", nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("flag off admin current status=%d code=%d raw=%s", status, env.Code, raw)
	}
}

func TestStage4GlobalStaffAddressBookLegacyAndScopedMembers(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4Harness(t, true)
	orgA := h.createOrg("Alpha", 0)
	orgB := h.createOrg("Beta", 0)
	defaultA, _ := h.orgGroups(orgA.Id)
	defaultB, _ := h.orgGroups(orgB.Id)
	admin := h.createUserInGroup("global-admin", model.RoleAdmin, 0, "", defaultA.Id)
	ownerA := h.createUserInGroup("owner-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	memberA := h.createUserInGroup("member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	ownerB := h.createUserInGroup("owner-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	adminToken, memberToken := h.nativeToken(admin), h.nativeToken(memberA)
	if err := h.db.Create(&model.AddressBook{
		Id: "admin-personal-peer", UserId: admin.Id, Username: "admin-host",
	}).Error; err != nil {
		t.Fatal(err)
	}
	collA := &model.AddressBookCollection{UserId: ownerA.Id, Name: "A Shared"}
	collB := &model.AddressBookCollection{UserId: ownerB.Id, Name: "B Shared"}
	for _, collection := range []*model.AddressBookCollection{collA, collB} {
		if err := h.db.Create(collection).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, rule := range []*model.AddressBookCollectionRule{
		{UserId: ownerA.Id, CollectionId: collA.Id, Rule: model.ShareAddressBookRuleRuleRead, Type: model.ShareAddressBookRuleTypePersonal, ToId: admin.Id},
		{UserId: ownerA.Id, CollectionId: collA.Id, Rule: model.ShareAddressBookRuleRuleRead, Type: model.ShareAddressBookRuleTypePersonal, ToId: memberA.Id},
		{UserId: ownerB.Id, CollectionId: collB.Id, Rule: model.ShareAddressBookRuleRuleRead, Type: model.ShareAddressBookRuleTypePersonal, ToId: memberA.Id},
	} {
		if err := h.db.Create(rule).Error; err != nil {
			t.Fatal(err)
		}
	}

	adminGUID := fmt.Sprintf("%d-%d-0", defaultA.Id, admin.Id)
	status, body, _ := h.callNative(adminToken, http.MethodPost, "/api/ab/peers?ab="+adminGUID+"&pageSize=100", "", nil)
	if status != http.StatusOK || !strings.Contains(body, "admin-personal-peer") {
		t.Fatalf("global admin personal ab peers status=%d body=%s", status, body)
	}
	status, body, _ = h.callNative(adminToken, http.MethodPost, "/api/ab/shared/profiles", "", nil)
	if status != http.StatusOK || !strings.Contains(body, collA.Name) || !strings.Contains(body, ownerA.Username) {
		t.Fatalf("global admin shared profiles status=%d body=%s", status, body)
	}
	status, body, _ = h.callNative(memberToken, http.MethodPost, "/api/ab/shared/profiles", "", nil)
	if status != http.StatusOK || !strings.Contains(body, collA.Name) || strings.Contains(body, collB.Name) {
		t.Fatalf("org member shared profiles status=%d body=%s", status, body)
	}
	status, body, _ = h.callNative(memberToken, http.MethodPost, "/api/ab/peers?ab="+adminGUID, "", nil)
	if status != http.StatusBadRequest || !strings.Contains(body, "Params") {
		t.Fatalf("org member global-staff guid status=%d body=%s", status, body)
	}
	memberGUID := fmt.Sprintf("%d-%d-0", defaultA.Id, memberA.Id)
	status, _, _ = h.callNative(memberToken, http.MethodPost, "/api/ab/peers?ab="+memberGUID, "", nil)
	if status != http.StatusOK {
		t.Fatalf("org member own ab peers status=%d", status)
	}
}

// TestStage4SimpleDataGlobalAuditorAddressBook pins the flag-on SimpleData
// caller boundary: only admin and operator keep arbitrary-id lookup, while a
// global auditor is limited to its own address book and organization members
// stay restricted to their own organization.
func TestStage4SimpleDataGlobalAuditorAddressBook(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4Harness(t, true)
	orgA := h.createOrg("SimpleData Org A", 0)
	orgB := h.createOrg("SimpleData Org B", 0)
	defaultA, _ := h.orgGroups(orgA.Id)
	defaultB, _ := h.orgGroups(orgB.Id)
	admin := h.createUserInGroup("sd-global-admin", model.RoleAdmin, 0, "", defaultA.Id)
	operator := h.createUserInGroup("sd-global-operator", model.RoleOperator, 0, "", defaultA.Id)
	auditor := h.createUserInGroup("sd-global-auditor", model.RoleAuditor, 0, "", defaultA.Id)
	memberA := h.createUserInGroup("sd-member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	memberB := h.createUserInGroup("sd-member-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	for _, user := range []*model.User{admin, operator, auditor, memberA, memberB} {
		h.grantToken(user, "api-"+user.Username)
	}
	if err := h.db.Create(&model.PresenceSnapshot{
		Id: model.PresenceSnapshotID, SyncedAt: time.Now().Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	h.addScopedPeer("sd-a-peer", memberA.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("sd-b-booked", memberB.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("sd-b-unbooked", memberB.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("sd-zero-peer", 0, 0, model.PeerAssignmentStateNone, model.PeerMatchStateMatched, false)
	for _, book := range []model.AddressBook{
		{Id: "sd-a-peer", UserId: auditor.Id},
		{Id: "sd-b-booked", UserId: auditor.Id},
		{Id: "sd-a-peer", UserId: memberA.Id},
		{Id: "sd-b-booked", UserId: memberA.Id},
		{Id: "sd-zero-peer", UserId: memberA.Id},
	} {
		if err := h.db.Create(&book).Error; err != nil {
			t.Fatal(err)
		}
	}

	requested := `{"ids":["sd-a-peer","sd-b-booked","sd-b-unbooked","sd-zero-peer","sd-missing"]}`
	simpleDataIDs := func(username string) map[string]bool {
		t.Helper()
		env := h.mustOK("api-"+username, http.MethodPost, "/api/admin/peer/simpleData", requested, nil)
		var payload struct {
			List []struct {
				Id string `json:"id"`
			} `json:"list"`
			Total int `json:"total"`
		}
		if err := json.Unmarshal(env.Data, &payload); err != nil {
			t.Fatalf("decode %s simpleData: %v (%s)", username, err, string(env.Data))
		}
		if payload.Total != len(payload.List) {
			t.Fatalf("%s simpleData total=%d rows=%d", username, payload.Total, len(payload.List))
		}
		ids := make(map[string]bool, len(payload.List))
		for _, row := range payload.List {
			ids[row.Id] = true
		}
		return ids
	}
	for _, tc := range []struct {
		username string
		want     []string
	}{
		{"sd-global-admin", []string{"sd-a-peer", "sd-b-booked", "sd-b-unbooked", "sd-zero-peer"}},
		{"sd-global-operator", []string{"sd-a-peer", "sd-b-booked", "sd-b-unbooked", "sd-zero-peer"}},
		{"sd-global-auditor", []string{"sd-a-peer", "sd-b-booked"}},
		{"sd-member-a", []string{"sd-a-peer"}},
	} {
		got := simpleDataIDs(tc.username)
		if len(got) != len(tc.want) {
			t.Fatalf("%s simpleData ids = %v, want %v", tc.username, got, tc.want)
		}
		for _, id := range tc.want {
			if !got[id] {
				t.Fatalf("%s simpleData missing %q: %v", tc.username, id, got)
			}
		}
	}
}
