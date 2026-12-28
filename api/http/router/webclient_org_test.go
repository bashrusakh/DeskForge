package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func newOrgStage4WebClientHarness(t *testing.T) *orgHarness {
	t.Helper()
	h := newOrgHarness(t, true)
	if err := h.db.AutoMigrate(
		&model.AccessPolicy{}, &model.UserGroupRule{}, &model.DeviceGroupGrant{},
		&model.UserThird{}, &model.DeviceApiToken{},
	); err != nil {
		t.Fatalf("migrate stage4 tables: %v", err)
	}
	global.Config.App.WebClient = 1
	global.Config.Rustdesk.IdServer = "id.example.test"
	global.Config.Rustdesk.Key = "server-key-test"
	t.Chdir("../..")
	global.ApiInitValidator()
	ApiInit(h.engine)
	return h
}

func TestStage4WebClientShareCapability(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4WebClientHarness(t)
	orgA := h.createOrg("Alpha", 0)
	orgB := h.createOrg("Beta", 0)
	defaultA, _ := h.orgGroups(orgA.Id)
	defaultB, _ := h.orgGroups(orgB.Id)
	ownerA := h.createUserInGroup("owner-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	ownerB := h.createUserInGroup("owner-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	h.grantToken(ownerA, "api-owner-a")
	h.grantToken(ownerB, "api-owner-b")
	h.addScopedPeer("peer-a", ownerA.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("peer-b", ownerB.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	for _, book := range []*model.AddressBook{
		{Id: "peer-a", UserId: ownerA.Id, Username: "alice", Hostname: "host-a", Platform: "Linux"},
		{Id: "peer-a-hidden", UserId: ownerA.Id, CollectionId: 9, Username: "hidden"},
		{Id: "peer-b", UserId: ownerB.Id, Username: "bob", Hostname: "host-b", Platform: "Windows"},
	} {
		if err := h.db.Create(book).Error; err != nil {
			t.Fatalf("create address book: %v", err)
		}
	}
	seedShare := func(ownerID uint, peerID, token, password string, expire int64) *model.ShareRecord {
		t.Helper()
		record := &model.ShareRecord{
			UserId: ownerID, PeerId: peerID, ShareToken: token,
			Password: password, Expire: expire,
		}
		if err := service.AllService.ShareRecordService.Create(record); err != nil {
			t.Fatalf("create share record: %v", err)
		}
		return record
	}
	shareA := seedShare(ownerA.Id, "peer-a", "capability-a-secret", "share-password-a", 0)
	shareB := seedShare(ownerB.Id, "peer-b", "capability-b-secret", "share-password-b", 0)
	nativeA := h.nativeToken(ownerA)

	// Anonymous share capability returns only the one shared peer and never a
	// peer list or foreign organization data.
	status, env, raw := h.request("", http.MethodPost, "/api/shared-peer",
		`{"share_token":"capability-a-secret"}`, nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("shared-peer status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var shared struct {
		IdServer string `json:"id_server"`
		Key      string `json:"key"`
		Peer     struct {
			Info struct {
				Id       string `json:"id"`
				Username string `json:"username"`
				Hostname string `json:"hostname"`
			} `json:"info"`
			Tmppwd string `json:"tmppwd"`
		} `json:"peer"`
		Peers json.RawMessage `json:"peers"`
	}
	if err := json.Unmarshal(env.Data, &shared); err != nil {
		t.Fatalf("decode shared-peer data: %v (%s)", err, env.Data)
	}
	if shared.IdServer != "id.example.test" || shared.Key != "server-key-test" ||
		shared.Peer.Info.Id != "peer-a" || shared.Peer.Info.Username != "alice" ||
		shared.Peer.Info.Hostname != "host-a" || shared.Peer.Tmppwd != "share-password-a" {
		t.Fatalf("shared-peer payload = %+v", shared)
	}
	if len(shared.Peers) != 0 || strings.Contains(raw, `"peers"`) ||
		strings.Contains(raw, "peer-b") || strings.Contains(raw, "share-password-b") {
		t.Fatalf("shared-peer exposed a peer list or foreign data: %s", raw)
	}

	// A share token is not a user or device credential and grants no other
	// surface, authenticated or anonymous.
	for _, path := range []string{"/api/admin/user/current", "/api/admin/my/share_record/list?page=1&page_size=10"} {
		for _, token := range []string{"capability-a-secret", ""} {
			status, env, raw := h.request(token, http.MethodGet, path, "", nil)
			if status != http.StatusOK || env.Code == 0 {
				t.Fatalf("admin %s share token=%q status=%d code=%d raw=%s", path, token, status, env.Code, raw)
			}
		}
	}
	for _, token := range []string{"capability-a-secret", ""} {
		for _, tc := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/users?page=1&pageSize=10", ""},
			{http.MethodPost, "/api/server-config", ""},
			{http.MethodPost, "/api/devices/cli", `{"id":"peer-a","uuid":"x"}`},
			{http.MethodPost, "/api/devices/deploy", `{"id":"peer-new","uuid":"x","pk":"y"}`},
		} {
			status, body, _ := h.callNative(token, tc.method, tc.path, tc.body, nil)
			if status != http.StatusUnauthorized || !strings.Contains(body, "Unauthorized") {
				t.Fatalf("%s %s token=%q status=%d body=%s, want 401", tc.method, tc.path, token, status, body)
			}
		}
	}

	// Authenticated server-config returns only the caller's collection-0 peers.
	status, raw, _ = h.callNative(nativeA, http.MethodPost, "/api/server-config", "", nil)
	if status != http.StatusOK {
		t.Fatalf("server-config status=%d body=%s", status, raw)
	}
	var serverConfig struct {
		Code int `json:"code"`
		Data struct {
			Peers map[string]struct {
				Info struct {
					Username string `json:"username"`
					Hostname string `json:"hostname"`
					Platform string `json:"platform"`
				} `json:"info"`
			} `json:"peers"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &serverConfig); err != nil {
		t.Fatalf("decode server-config: %v (%s)", err, raw)
	}
	own, ok := serverConfig.Data.Peers["peer-a"]
	if serverConfig.Code != 0 || len(serverConfig.Data.Peers) != 1 || !ok ||
		own.Info.Username != "alice" || own.Info.Hostname != "host-a" || own.Info.Platform != "Linux" {
		t.Fatalf("server-config peers = %+v code=%d raw=%s", serverConfig.Data.Peers, serverConfig.Code, raw)
	}
	if _, leaked := serverConfig.Data.Peers["peer-b"]; leaked || strings.Contains(raw, "peer-a-hidden") || strings.Contains(raw, "peer-b") {
		t.Fatalf("server-config leaked foreign/other-collection peer: %s", raw)
	}

	// My share list/delete is owner-scoped within the caller's organization.
	status, env, raw = h.request("api-owner-a", http.MethodGet, "/api/admin/my/share_record/list?page=1&page_size=10", "", nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("owner share list status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var myList struct {
		List []struct {
			Id     uint `json:"id"`
			UserId uint `json:"user_id"`
		} `json:"list"`
	}
	if err := json.Unmarshal(env.Data, &myList); err != nil {
		t.Fatalf("decode owner share list: %v (%s)", err, env.Data)
	}
	if len(myList.List) != 1 || myList.List[0].Id != shareA.Id || myList.List[0].UserId != ownerA.Id {
		t.Fatalf("owner share list = %+v, want only own A share", myList.List)
	}
	if strings.Contains(raw, shareA.ShareToken) || strings.Contains(raw, "share-password-a") {
		t.Fatalf("owner share list leaked token or password: %s", raw)
	}
	status, env, raw = h.request("api-owner-b", http.MethodGet, "/api/admin/my/share_record/list?page=1&page_size=10", "", nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("foreign share list status=%d code=%d raw=%s", status, env.Code, raw)
	}
	myList.List = nil
	if err := json.Unmarshal(env.Data, &myList); err != nil || len(myList.List) != 1 || myList.List[0].Id != shareB.Id {
		t.Fatalf("foreign share list = %+v err=%v raw=%s", myList.List, err, raw)
	}
	status, env, raw = h.request("api-owner-b", http.MethodPost, "/api/admin/my/share_record/delete",
		`{"id":`+jsonNumber(shareA.Id)+`}`, nil)
	if status != http.StatusOK || env.Code == 0 {
		t.Fatalf("foreign share delete accepted: status=%d code=%d raw=%s", status, env.Code, raw)
	}
	if stored := service.AllService.ShareRecordService.InfoById(shareA.Id); stored.Id != shareA.Id {
		t.Fatal("foreign share delete removed the owner row")
	}
	env = h.mustOK("api-owner-a", http.MethodPost, "/api/admin/my/share_record/delete",
		`{"id":`+jsonNumber(shareA.Id)+`}`, nil)
	if stored := service.AllService.ShareRecordService.InfoById(shareA.Id); stored.Id != 0 {
		t.Fatal("owner share delete left the row")
	}

	// Expired, revoked/deleted, disabled-owner and unknown shares fail with no
	// credentials or peer identifiers.
	expired := seedShare(ownerB.Id, "peer-b", "expired-share-token", "expired-secret", 1)
	if err := h.db.Model(&model.ShareRecord{}).Where("id = ?", expired.Id).
		UpdateColumn("created_at", custom_types.AutoTime(time.Now().Add(-time.Hour))).Error; err != nil {
		t.Fatal(err)
	}
	deleted := seedShare(ownerB.Id, "peer-b", "deleted-share-token", "deleted-secret", 0)
	if err := service.AllService.ShareRecordService.Delete(deleted); err != nil {
		t.Fatal(err)
	}
	disabledOrg := h.createOrg("Disabled", 0)
	disabledDefault, _ := h.orgGroups(disabledOrg.Id)
	disabledOwner := h.createUserInGroup("disabled-owner", model.RoleSelfService,
		disabledOrg.Id, model.OrgRoleMember, disabledDefault.Id)
	h.addScopedPeer("peer-disabled", disabledOwner.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	if err := h.db.Create(&model.AddressBook{Id: "peer-disabled", UserId: disabledOwner.Id, Username: "ghost"}).Error; err != nil {
		t.Fatal(err)
	}
	disabledShare := seedShare(disabledOwner.Id, "peer-disabled", "disabled-owner-token", "disabled-secret", 0)
	h.setOrgStatus(disabledOrg.Id, model.OrganizationStatusDisabled)
	for _, tc := range []struct {
		name, token, forbidden1, forbidden2 string
	}{
		{"expired", "expired-share-token", "expired-secret", "peer-b"},
		{"deleted", "deleted-share-token", "deleted-secret", "peer-b"},
		{"disabled owner org", disabledShare.ShareToken, "disabled-secret", "peer-disabled"},
		{"unknown token", "missing-share-token", "share-password", "peer-"},
	} {
		status, env, raw := h.request("", http.MethodPost, "/api/shared-peer",
			`{"share_token":"`+tc.token+`"}`, nil)
		if status != http.StatusOK || env.Code == 0 || string(env.Data) != "null" {
			t.Fatalf("%s shared-peer status=%d code=%d data=%s raw=%s", tc.name, status, env.Code, env.Data, raw)
		}
		if strings.Contains(raw, tc.forbidden1) || strings.Contains(raw, tc.forbidden2) {
			t.Fatalf("%s shared-peer leaked credentials/peer: %s", tc.name, raw)
		}
	}

	// A disabled owner account fails closed while its organization stays enabled.
	if err := h.db.Model(&model.User{}).Where("id = ?", ownerB.Id).
		Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
		t.Fatal(err)
	}
	status, env, raw = h.request("", http.MethodPost, "/api/shared-peer",
		`{"share_token":"capability-b-secret"}`, nil)
	if status != http.StatusOK || env.Code == 0 || string(env.Data) != "null" ||
		strings.Contains(raw, "share-password-b") || strings.Contains(raw, "peer-b") {
		t.Fatalf("disabled owner account shared-peer status=%d code=%d data=%s raw=%s",
			status, env.Code, env.Data, raw)
	}

	// Disabling the authenticated user's organization also blocks server-config.
	h.setOrgStatus(orgA.Id, model.OrganizationStatusDisabled)
	status, raw, _ = h.callNative(nativeA, http.MethodPost, "/api/server-config", "", nil)
	if status != http.StatusUnauthorized || !strings.Contains(raw, "Unauthorized") {
		t.Fatalf("disabled org server-config status=%d body=%s, want 401", status, raw)
	}
}

func jsonNumber(v uint) string {
	data, _ := json.Marshal(v)
	return string(data)
}

func TestStage4GlobalStaffWebShareCapability(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4WebClientHarness(t)
	admin := h.createUser("global-share-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "api-global-share-admin")
	if err := h.db.Create(&model.AddressBook{
		Id: "admin-peer", UserId: admin.Id, Username: "admin-host", Hostname: "host", Platform: "Linux",
	}).Error; err != nil {
		t.Fatal(err)
	}
	status, env, raw := h.request("api-global-share-admin", http.MethodPost,
		"/api/admin/address_book/shareByWebClient",
		`{"id":"admin-peer","password_type":"fixed","credential_format":"password","password":"admin-secret","expire":0}`, nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("global staff share creation status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var created struct {
		ShareToken string `json:"share_token"`
	}
	if err := json.Unmarshal(env.Data, &created); err != nil || created.ShareToken == "" {
		t.Fatalf("decode global staff share token = %q err=%v data=%s", created.ShareToken, err, env.Data)
	}
	status, env, raw = h.request("", http.MethodPost, "/api/shared-peer",
		`{"share_token":"`+created.ShareToken+`"}`, nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("global staff shared-peer status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var shared struct {
		Peer struct {
			Info struct {
				Id string `json:"id"`
			} `json:"info"`
			DevicePassword string `json:"device_password"`
		} `json:"peer"`
	}
	if err := json.Unmarshal(env.Data, &shared); err != nil ||
		shared.Peer.Info.Id != "admin-peer" || shared.Peer.DevicePassword != "admin-secret" {
		t.Fatalf("global staff shared-peer payload = %+v err=%v raw=%s", shared, err, raw)
	}
}

type webClientMustLogin struct {
	value bool
	err   error
}

func (r *webClientMustLogin) MustLogin() (bool, error) { return r.value, r.err }

func TestStage4WebClientShareTargetAdmissibility(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4WebClientHarness(t)
	orgA := h.createOrg("Share Target A", 0)
	orgB := h.createOrg("Share Target B", 0)
	defaultA, _ := h.orgGroups(orgA.Id)
	defaultB, _ := h.orgGroups(orgB.Id)
	ownerA := h.createUserInGroup("share-target-owner-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	ownerB := h.createUserInGroup("share-target-owner-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	h.grantToken(ownerA, "api-share-target-owner-a")
	reader := &webClientMustLogin{}
	service.AllService.AccessService.MustLogin = reader
	if err := h.db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny}).Error; err != nil {
		t.Fatal(err)
	}
	h.addScopedPeer("share-own", ownerA.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("share-foreign", ownerB.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
	h.addScopedPeer("share-unassigned", 0, 0, model.PeerAssignmentStateNone, model.PeerMatchStateMatched, false)
	for _, id := range []string{"share-own", "share-foreign", "share-unassigned"} {
		if err := h.db.Create(&model.AddressBook{
			Id: id, UserId: ownerA.Id, Username: "user-" + id, Hostname: "host-" + id, Platform: "Linux",
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	createShare := func(peerID, password string) (orgEnvelope, string) {
		t.Helper()
		body := fmt.Sprintf(`{"id":%q,"password_type":"fixed","credential_format":"password","password":%q,"expire":0}`, peerID, password)
		status, env, raw := h.request("api-share-target-owner-a", http.MethodPost,
			"/api/admin/address_book/shareByWebClient", body, nil)
		if status != http.StatusOK {
			t.Fatalf("share create %s status=%d raw=%s", peerID, status, raw)
		}
		var data struct {
			ShareToken string `json:"share_token"`
		}
		if env.Code == 0 {
			if err := json.Unmarshal(env.Data, &data); err != nil {
				t.Fatalf("decode share token: %v data=%s", err, env.Data)
			}
		}
		return env, data.ShareToken
	}
	redeem := func(token string) (int, orgEnvelope, string) {
		t.Helper()
		return h.request("", http.MethodPost, "/api/shared-peer", fmt.Sprintf(`{"share_token":%q}`, token), nil)
	}
	var unassignedToken string
	for _, tc := range []struct{ peer, password string }{
		{"share-own", "own-secret"},
		{"share-unassigned", "unassigned-secret"},
	} {
		env, token := createShare(tc.peer, tc.password)
		if env.Code != 0 || token == "" {
			t.Fatalf("%s create code=%d message=%q data=%s", tc.peer, env.Code, env.Message, env.Data)
		}
		if tc.peer == "share-unassigned" {
			unassignedToken = token
		}
		status, exchange, raw := redeem(token)
		if status != http.StatusOK || exchange.Code != 0 ||
			!strings.Contains(raw, tc.password) || !strings.Contains(raw, tc.peer) {
			t.Fatalf("%s exchange status=%d code=%d raw=%s", tc.peer, status, exchange.Code, raw)
		}
	}
	if env, token := createShare("share-foreign", "foreign-secret"); env.Code == 0 || token != "" ||
		strings.Contains(string(env.Data), "share-foreign") {
		t.Fatalf("foreign creation accepted: code=%d token=%q data=%s", env.Code, token, env.Data)
	}
	var foreignRows int64
	if err := h.db.Model(&model.ShareRecord{}).Where("user_id = ? AND peer_id = ?", ownerA.Id, "share-foreign").
		Count(&foreignRows).Error; err != nil || foreignRows != 0 {
		t.Fatalf("foreign share rows=%d err=%v, want 0", foreignRows, err)
	}
	oldForeign := &model.ShareRecord{
		UserId: ownerA.Id, PeerId: "share-foreign", ShareToken: "share-foreign-old",
		Password: "foreign-old-secret", Expire: 0,
	}
	if err := service.AllService.ShareRecordService.Create(oldForeign); err != nil {
		t.Fatal(err)
	}
	status, env, raw := redeem(oldForeign.ShareToken)
	if status != http.StatusOK || env.Code == 0 || string(env.Data) != "null" ||
		strings.Contains(raw, "foreign-old-secret") || strings.Contains(raw, "share-foreign") {
		t.Fatalf("foreign redemption status=%d code=%d data=%s raw=%s", status, env.Code, env.Data, raw)
	}
	if err := h.db.Model(&model.AccessPolicy{}).Where("id = ?", model.AccessPolicyID).
		Update("unassigned", model.AccessUnassignedLoggedIn).Error; err != nil {
		t.Fatal(err)
	}
	status, env, raw = redeem(unassignedToken)
	if status != http.StatusOK || env.Code == 0 || string(env.Data) != "null" ||
		strings.Contains(raw, "unassigned-secret") {
		t.Fatalf("logged_in exchange status=%d code=%d data=%s raw=%s", status, env.Code, env.Data, raw)
	}
	if env, token := createShare("share-unassigned", "blocked-secret"); env.Code == 0 || token != "" {
		t.Fatalf("logged_in unassigned creation accepted: code=%d data=%s", env.Code, env.Data)
	}
	if err := h.db.Model(&model.AccessPolicy{}).Where("id = ?", model.AccessPolicyID).
		Update("unassigned", model.AccessUnassignedAny).Error; err != nil {
		t.Fatal(err)
	}
	reader.value = true
	status, env, raw = redeem(unassignedToken)
	if status != http.StatusOK || env.Code == 0 || string(env.Data) != "null" ||
		strings.Contains(raw, "unassigned-secret") {
		t.Fatalf("MUST_LOGIN true exchange status=%d code=%d data=%s raw=%s", status, env.Code, env.Data, raw)
	}
	if env, token := createShare("share-unassigned", "blocked-secret"); env.Code == 0 || token != "" {
		t.Fatalf("MUST_LOGIN true unassigned creation accepted: code=%d data=%s", env.Code, env.Data)
	}
	reader.value, reader.err = false, errors.New("hbbs down")
	status, env, raw = redeem(unassignedToken)
	if status != http.StatusInternalServerError || env.Code == 0 || string(env.Data) != "null" ||
		strings.Contains(raw, "unassigned-secret") || strings.Contains(raw, "hbbs") {
		t.Fatalf("MUST_LOGIN failure exchange status=%d code=%d data=%s raw=%s", status, env.Code, env.Data, raw)
	}
	if env, token := createShare("share-unassigned", "blocked-secret"); env.Code == 0 || token != "" ||
		strings.Contains(string(env.Data), "hbbs") {
		t.Fatalf("MUST_LOGIN failure creation code=%d token=%q data=%s", env.Code, token, env.Data)
	}
}

func TestStage4WebClientDeletedPeerScopeConsistency(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4WebClientHarness(t)
	orgA := h.createOrg("Alpha", 0)
	orgB := h.createOrg("Beta", 0)
	defaultA, _ := h.orgGroups(orgA.Id)
	defaultB, _ := h.orgGroups(orgB.Id)
	userA := h.createUserInGroup("user-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	userB := h.createUserInGroup("user-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	tokenA := h.nativeToken(userA)

	peers := []struct {
		id         string
		owner      uint
		matchState int
		guidSeed   uint64
	}{
		{"cross-deleted", userA.Id, model.PeerMatchStateRegistrationGone, 0x6201},
		{"own-deleted", userA.Id, model.PeerMatchStateRegistrationGone, 0x6202},
		{"cross-deleted", userB.Id, model.PeerMatchStateMatched, 0x6301},
		{"live-a", userA.Id, model.PeerMatchStateMatched, 0x6203},
	}
	for _, item := range peers {
		guid := fmt.Sprintf("%032x", item.guidSeed)
		peer := &model.Peer{
			Id: item.id, UserId: item.owner, AssignmentState: model.PeerAssignmentStateVerified,
			MatchState: item.matchState, Guid: &guid, Username: "alice", Hostname: "host",
		}
		if err := h.db.Create(peer).Error; err != nil {
			t.Fatalf("create peer %s: %v", item.id, err)
		}
	}
	for _, id := range []string{"cross-deleted", "own-deleted", "live-a"} {
		if err := h.db.Create(&model.AddressBook{
			Id: id, UserId: userA.Id, Username: "alice", Hostname: "host", Platform: "Linux",
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	status, raw, _ := h.callNative(tokenA, http.MethodPost, "/api/server-config", "", nil)
	if status != http.StatusOK {
		t.Fatalf("server-config status=%d body=%s", status, raw)
	}
	var serverConfig struct {
		Code int `json:"code"`
		Data struct {
			Peers map[string]json.RawMessage `json:"peers"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &serverConfig); err != nil {
		t.Fatalf("decode server-config: %v (%s)", err, raw)
	}
	if serverConfig.Code != 0 {
		t.Fatalf("server-config code=%d body=%s", serverConfig.Code, raw)
	}
	if _, ok := serverConfig.Data.Peers["live-a"]; !ok {
		t.Fatalf("server-config omitted live peer: %s", raw)
	}
	for _, id := range []string{"cross-deleted", "own-deleted"} {
		if _, ok := serverConfig.Data.Peers[id]; ok {
			t.Fatalf("server-config exposed scoped deleted peer %s: %s", id, raw)
		}
	}

	ownGUID := fmt.Sprintf("%d-%d-0", defaultA.Id, userA.Id)
	status, raw, _ = h.callNative(tokenA, http.MethodPost, "/api/ab/peers?ab="+ownGUID+"&pageSize=100", "", nil)
	if status != http.StatusOK {
		t.Fatalf("ab peers status=%d body=%s", status, raw)
	}
	var abPage struct {
		Data []struct {
			Id      string `json:"id"`
			Deleted bool   `json:"deleted"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &abPage); err != nil {
		t.Fatalf("decode ab peers: %v (%s)", err, raw)
	}
	deletedByID := map[string]bool{}
	for _, row := range abPage.Data {
		deletedByID[row.Id] = row.Deleted
	}
	for _, id := range []string{"cross-deleted", "own-deleted"} {
		if deleted, ok := deletedByID[id]; !ok || !deleted {
			t.Fatalf("ab peers %s deleted=%v present=%v, want scoped deleted=true: %s", id, deleted, ok, raw)
		}
	}
	if deleted, ok := deletedByID["live-a"]; !ok || deleted {
		t.Fatalf("ab peers live-a deleted=%v present=%v, want live: %s", deleted, ok, raw)
	}

	// The admin/my personal list uses the same scoped deleted marker: a foreign
	// matched duplicate cannot mask an own-organization gone registration.
	h.grantToken(userA, "api-user-a")
	status, myEnv, raw := h.request("api-user-a", http.MethodGet,
		"/api/admin/my/address_book/list?page=1&page_size=10", "", nil)
	if status != http.StatusOK || myEnv.Code != 0 {
		t.Fatalf("my address book list status=%d code=%d raw=%s", status, myEnv.Code, raw)
	}
	var myList struct {
		List []struct {
			Id      string `json:"id"`
			Deleted bool   `json:"deleted"`
		} `json:"list"`
	}
	if err := json.Unmarshal(myEnv.Data, &myList); err != nil {
		t.Fatalf("decode my address book list: %v (%s)", err, myEnv.Data)
	}
	myDeleted := map[string]bool{}
	for _, row := range myList.List {
		myDeleted[row.Id] = row.Deleted
	}
	for _, id := range []string{"cross-deleted", "own-deleted"} {
		if deleted, ok := myDeleted[id]; !ok || !deleted {
			t.Fatalf("my list %s deleted=%v present=%v, want scoped deleted=true: %s", id, deleted, ok, raw)
		}
	}
	if deleted, ok := myDeleted["live-a"]; !ok || deleted {
		t.Fatalf("my list live-a deleted=%v present=%v, want live: %s", deleted, ok, raw)
	}

	for _, id := range []string{"cross-deleted", "own-deleted"} {
		token := "tok-" + id
		secret := "secret-" + id
		if err := service.AllService.ShareRecordService.Create(&model.ShareRecord{
			UserId: userA.Id, PeerId: id, ShareToken: token, Password: secret,
			CredentialFormat: model.ShareCredentialPassword, Expire: 0,
		}); err != nil {
			t.Fatalf("create share %s: %v", id, err)
		}
		status, env, raw := h.request("", http.MethodPost, "/api/shared-peer",
			`{"share_token":"`+token+`"}`, nil)
		if status != http.StatusOK || env.Code == 0 || string(env.Data) != "null" ||
			strings.Contains(raw, secret) || strings.Contains(raw, id) {
			t.Fatalf("shared-peer %s status=%d code=%d data=%s raw=%s", id, status, env.Code, env.Data, raw)
		}
	}
}
