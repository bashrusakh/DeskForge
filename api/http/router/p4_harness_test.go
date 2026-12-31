package router

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

// p4Harness is the shared two-organization fixture for the stage-4 data-plane
// guard and personal/native tests. P5/P6 tests can extend it with their own
// rows instead of rebuilding orgs, users, groups and tokens.
type p4Harness struct {
	*orgHarness
	apiEngine                                           *gin.Engine
	tokens                                              map[string]string
	orgA, orgB                                          *model.Organization
	orgDisabled                                         *model.Organization
	groupA, groupB                                      uint
	globalAdmin, orgAdminA, memberA, orgAdminB, memberB *model.User
	shareGroupA                                         *model.Group
	deviceGroupA, deviceGroupB                          *model.DeviceGroup
	peerA, peerA2, peerB                                *model.Peer
	collectionA, collectionB                            *model.AddressBookCollection
	ruleA, crossRule                                    *model.AddressBookCollectionRule
	abA, abForeign, abB                                 *model.AddressBook
	tagA, tagB                                          *model.Tag
	shareA, shareCross, shareB                          *model.ShareRecord
}

func newP4Harness(t *testing.T, enabled bool) *p4Harness {
	t.Helper()
	h := &p4Harness{orgHarness: newOrgUsersRouterHarness(t, enabled), tokens: map[string]string{}}
	t.Chdir("../..")
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	global.ApiInitValidator()
	global.Config.App.WebClient = 1
	h.apiEngine = gin.New()
	ApiInit(h.apiEngine)

	h.orgA = h.createOrg("P4 Alpha", 0)
	h.orgB = h.createOrg("P4 Beta", 0)
	h.orgDisabled = h.createOrg("P4 Disabled", 0)
	h.setOrgStatus(h.orgDisabled.Id, model.OrganizationStatusDisabled)
	var err error
	if h.groupA, err = service.DefaultGroupIdFor(h.db, h.orgA.Id); err != nil {
		t.Fatal(err)
	}
	if h.groupB, err = service.DefaultGroupIdFor(h.db, h.orgB.Id); err != nil {
		t.Fatal(err)
	}
	h.globalAdmin = h.createUser("p4-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.orgAdminA = h.createUser("p4-org-admin-a", model.RoleSelfService, h.orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.memberA = h.createUser("p4-member-a", model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.orgAdminB = h.createUser("p4-org-admin-b", model.RoleSelfService, h.orgB.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.memberB = h.createUser("p4-member-b", model.RoleSelfService, h.orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.setUserGroup(h.orgAdminA, h.groupA)
	h.setUserGroup(h.memberA, h.groupA)
	h.setUserGroup(h.orgAdminB, h.groupB)
	h.setUserGroup(h.memberB, h.groupB)

	h.deviceGroupA = &model.DeviceGroup{Name: "P4 Device Group A", OrganizationId: h.orgA.Id}
	h.deviceGroupB = &model.DeviceGroup{Name: "P4 Device Group B", OrganizationId: h.orgB.Id}
	for _, row := range []any{h.deviceGroupA, h.deviceGroupB} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	h.peerA = &model.Peer{Id: "p4-peer-a", Uuid: "p4-uuid-a", UserId: h.memberA.Id, OrganizationId: h.orgA.Id, GroupId: h.deviceGroupA.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified}
	h.peerA2 = &model.Peer{Id: "p4-peer-a2", Uuid: "p4-uuid-a2", UserId: h.memberA.Id, OrganizationId: h.orgA.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified}
	h.peerB = &model.Peer{Id: "p4-peer-b", Uuid: "p4-uuid-b", UserId: h.memberB.Id, OrganizationId: h.orgB.Id, GroupId: h.deviceGroupB.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified}
	for _, row := range []any{h.peerA, h.peerA2, h.peerB} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	h.collectionA = &model.AddressBookCollection{UserId: h.memberA.Id, Name: "P4 Collection A"}
	h.collectionB = &model.AddressBookCollection{UserId: h.memberB.Id, Name: "P4 Collection B"}
	for _, row := range []any{h.collectionA, h.collectionB} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	h.ruleA = &model.AddressBookCollectionRule{UserId: h.memberA.Id, CollectionId: h.collectionA.Id, Type: model.ShareAddressBookRuleTypePersonal, ToId: h.orgAdminA.Id, Rule: model.ShareAddressBookRuleRuleRead}
	h.crossRule = &model.AddressBookCollectionRule{UserId: h.memberB.Id, CollectionId: h.collectionB.Id, Type: model.ShareAddressBookRuleTypePersonal, ToId: h.orgAdminA.Id, Rule: model.ShareAddressBookRuleRuleFullControl}
	for _, row := range []any{h.ruleA, h.crossRule} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	tags := custom_types.AutoJson([]byte("[]"))
	h.abA = &model.AddressBook{Id: h.peerA.Id, UserId: h.memberA.Id, CollectionId: h.collectionA.Id, Username: "host-a", Tags: tags}
	h.abForeign = &model.AddressBook{Id: h.peerB.Id, UserId: h.memberA.Id, CollectionId: h.collectionA.Id, Username: "foreign-b", Tags: tags}
	h.abB = &model.AddressBook{Id: h.peerB.Id, UserId: h.memberB.Id, CollectionId: h.collectionB.Id, Username: "host-b", Tags: tags}
	for _, row := range []any{h.abA, h.abForeign, h.abB} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	h.tagA = &model.Tag{UserId: h.memberA.Id, CollectionId: h.collectionA.Id, Name: "p4-tag-a"}
	h.tagB = &model.Tag{UserId: h.memberB.Id, CollectionId: h.collectionB.Id, Name: "p4-tag-b"}
	for _, row := range []any{h.tagA, h.tagB} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	shares := []*model.ShareRecord{
		{UserId: h.memberA.Id, PeerId: h.peerA.Id, ShareToken: "p4-share-a", Password: "secret-a"},
		{UserId: h.memberA.Id, PeerId: h.peerB.Id, ShareToken: "p4-share-cross", Password: "secret-cross"},
		{UserId: h.memberB.Id, PeerId: h.peerB.Id, ShareToken: "p4-share-b", Password: "secret-b"},
	}
	for _, share := range shares {
		if err := service.AllService.ShareRecordService.Create(share); err != nil {
			t.Fatal(err)
		}
	}
	h.shareA, h.shareCross, h.shareB = shares[0], shares[1], shares[2]
	for name, user := range map[string]*model.User{
		"global-admin": h.globalAdmin, "org-admin-a": h.orgAdminA, "member-a": h.memberA,
		"org-admin-b": h.orgAdminB, "member-b": h.memberB,
	} {
		h.tokens[name] = h.newToken(user)
	}
	return h
}

func (h *p4Harness) setUserGroup(user *model.User, groupID uint) {
	h.t.Helper()
	if err := h.db.Model(&model.User{}).Where("id = ?", user.Id).Update("group_id", groupID).Error; err != nil {
		h.t.Fatal(err)
	}
	user.GroupId = groupID
}

func (h *p4Harness) newToken(user *model.User) string {
	h.t.Helper()
	token := global.Jwt.GenerateToken(user.Id)
	if token == "" {
		h.t.Fatal("generated empty token")
	}
	if err := h.db.Create(&model.UserToken{UserId: user.Id, Token: token, ExpiredAt: time.Now().Add(2 * time.Hour).Unix()}).Error; err != nil {
		h.t.Fatal(err)
	}
	return token
}

func (h *p4Harness) callNative(token, method, path, body string) (int, string) {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.apiEngine.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func decodeNativeData(t *testing.T, raw string, dest any) {
	t.Helper()
	var envelope struct {
		Total uint            `json:"total"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("decode native envelope %q: %v", raw, err)
	}
	if err := json.Unmarshal(envelope.Data, dest); err != nil {
		t.Fatalf("decode native data %q: %v", envelope.Data, err)
	}
}

func decodeNames(t *testing.T, raw string) map[string]bool {
	t.Helper()
	var rows []struct {
		Name string `json:"name"`
	}
	decodeNativeData(t, raw, &rows)
	names := make(map[string]bool, len(rows))
	for _, row := range rows {
		names[row.Name] = true
	}
	return names
}

func decodePeerIDs(t *testing.T, raw string) map[string]bool {
	t.Helper()
	var rows []struct {
		Id string `json:"id"`
	}
	decodeNativeData(t, raw, &rows)
	ids := make(map[string]bool, len(rows))
	for _, row := range rows {
		ids[row.Id] = true
	}
	return ids
}

func (h *p4Harness) adminCall(name, method, path, body string) (int, orgEnvelope, string) {
	h.t.Helper()
	return h.request(h.tokens[name], method, path, body, nil)
}

func (h *p4Harness) guid(owner *model.User, cid uint) string {
	return fmt.Sprintf("%d-%d-%d", owner.GroupId, owner.Id, cid)
}
