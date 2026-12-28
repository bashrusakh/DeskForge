package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/controller/admin"
	adminmy "rustdesk-server/api/http/controller/admin/my"
	controllerapi "rustdesk-server/api/http/controller/api"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func installStage4AvailabilityLocalizer(t *testing.T) {
	t.Helper()
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NoAccess", Other: "No access"},
		&i18n.Message{ID: "ParamsError", Other: "Params error"},
		&i18n.Message{ID: "ItemNotFound", Other: "Item not found"},
		&i18n.Message{ID: "ItemExists", Other: "Item exists"},
		&i18n.Message{ID: "OperationFailed", Other: "Operation failed"},
		&i18n.Message{ID: "CannotShareToSelf", Other: "Cannot share to self"},
	); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
}

type stage4AvailabilityFixture struct {
	orgA, orgB                *model.Organization
	owner, reader, reader2    *model.User
	foreign, admin            *model.User
	ownerColl, foreignColl    *model.AddressBookCollection
	existingRule              *model.AddressBookCollectionRule
	secondRule                *model.AddressBookCollectionRule
	foreignOwnedRule          *model.AddressBookCollectionRule
	tag, foreignTag           *model.Tag
	book, foreignBook         *model.AddressBook
	share, foreignShare       *model.ShareRecord
	loginLog, foreignLoginLog *model.LoginLog
	ownerToken, adminToken    string
}

func seedStage4AvailabilityFixture(t *testing.T, h *orgHarness) *stage4AvailabilityFixture {
	t.Helper()
	orgA := h.createOrg("Availability Org A", 0)
	orgB := h.createOrg("Availability Org B", 0)
	defaultA, _ := h.orgGroups(orgA.Id)
	defaultB, _ := h.orgGroups(orgB.Id)
	owner := h.createUserInGroup("availability-owner", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	reader := h.createUserInGroup("availability-reader", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	reader2 := h.createUserInGroup("availability-reader2", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	foreign := h.createUserInGroup("availability-foreign", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	admin := h.createUserInGroup("availability-admin", model.RoleAdmin, 0, "", defaultA.Id)
	ownerToken, adminToken := "availability-owner-token", "availability-admin-token"
	h.grantToken(owner, ownerToken)
	h.grantToken(admin, adminToken)

	f := &stage4AvailabilityFixture{
		orgA: orgA, orgB: orgB, owner: owner, reader: reader, reader2: reader2,
		foreign: foreign, admin: admin,
		ownerColl:   &model.AddressBookCollection{UserId: owner.Id, Name: "Owner Collection"},
		foreignColl: &model.AddressBookCollection{UserId: foreign.Id, Name: "Foreign Collection"},
		existingRule: &model.AddressBookCollectionRule{
			UserId: owner.Id, CollectionId: 0, Rule: 1,
			Type: model.ShareAddressBookRuleTypePersonal, ToId: reader.Id,
		},
		secondRule: &model.AddressBookCollectionRule{
			UserId: owner.Id, CollectionId: 0, Rule: 1,
			Type: model.ShareAddressBookRuleTypePersonal, ToId: reader2.Id,
		},
		foreignOwnedRule: &model.AddressBookCollectionRule{
			UserId: reader.Id, CollectionId: 0, Rule: 1,
			Type: model.ShareAddressBookRuleTypeGroup, ToId: defaultA.Id,
		},
		tag:        &model.Tag{UserId: owner.Id, Name: "existing-tag", Color: 1},
		foreignTag: &model.Tag{UserId: reader.Id, Name: "foreign-tag", Color: 1},
		book:       &model.AddressBook{Id: "availability-owned-peer", UserId: owner.Id},
		foreignBook: &model.AddressBook{
			Id: "availability-foreign-peer", UserId: reader.Id,
		},
		share: &model.ShareRecord{
			UserId: owner.Id, PeerId: "availability-share-peer",
			ShareToken: "availability-share-token", Password: "secret", Expire: 60,
		},
		foreignShare: &model.ShareRecord{
			UserId: reader.Id, PeerId: "availability-foreign-share-peer",
			ShareToken: "availability-foreign-share-token", Password: "secret", Expire: 60,
		},
		loginLog: &model.LoginLog{
			UserId: owner.Id, Client: model.LoginLogClientWeb, Ip: "192.0.2.1",
		},
		foreignLoginLog: &model.LoginLog{
			UserId: reader.Id, Client: model.LoginLogClientWeb, Ip: "192.0.2.2",
		},
		ownerToken: ownerToken, adminToken: adminToken,
	}
	for _, collection := range []*model.AddressBookCollection{f.ownerColl, f.foreignColl} {
		if err := h.db.Create(collection).Error; err != nil {
			t.Fatal(err)
		}
	}
	ruleCollections := []*model.AddressBookCollectionRule{f.existingRule, f.secondRule, f.foreignOwnedRule}
	for _, rule := range ruleCollections {
		rule.CollectionId = f.ownerColl.Id
	}
	f.foreignOwnedRule.ToId = defaultA.Id
	f.book.CollectionId = f.ownerColl.Id
	f.foreignBook.CollectionId = f.ownerColl.Id
	for _, row := range []any{
		f.existingRule, f.secondRule, f.foreignOwnedRule, f.tag, f.foreignTag, f.book, f.foreignBook,
		f.share, f.foreignShare, f.loginLog, f.foreignLoginLog,
	} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatalf("seed availability fixture %T: %v", row, err)
		}
	}
	return f
}

type stage4AvailabilityDenial struct {
	name, token, path, body, want string
}

var stage4AvailabilityFlagOffDenials = map[string]string{
	"my rule update foreign owner":                            "No access",
	"my rule delete foreign owner":                            "No access",
	"my tag update foreign tag":                               "No access",
	"my tag delete foreign tag":                               "No access",
	"my address book update foreign row":                      "No access",
	"my address book delete foreign row":                      "No access",
	"my address book batchCreateFromPeers foreign collection": "No access",
	"my collection update foreign":                            "No access",
	"my collection delete foreign":                            "No access",
}

func (f *stage4AvailabilityFixture) denialCases() []stage4AvailabilityDenial {
	ruleBody := func(id uint, userID, collID uint, typ int, toID uint) string {
		prefix := ""
		if id != 0 {
			prefix = fmt.Sprintf(`"id":%d,`, id)
		}
		return fmt.Sprintf(`{%s"user_id":%d,"collection_id":%d,"rule":1,"type":%d,"to_id":%d}`,
			prefix, userID, collID, typ, toID)
	}
	abBody := func(rowID uint, id string, userID, collID uint) string {
		prefix := ""
		if rowID != 0 {
			prefix = fmt.Sprintf(`"row_id":%d,`, rowID)
		}
		return fmt.Sprintf(`{%s"id":%q,"user_id":%d,"collection_id":%d}`, prefix, id, userID, collID)
	}
	return []stage4AvailabilityDenial{
		{"my rule create foreign collection", f.ownerToken, "/api/admin/my/address_book_collection_rule/create",
			ruleBody(0, f.owner.Id, f.foreignColl.Id, model.ShareAddressBookRuleTypePersonal, f.reader.Id), "Params error"},
		{"my rule create missing target", f.ownerToken, "/api/admin/my/address_book_collection_rule/create",
			ruleBody(0, f.owner.Id, f.ownerColl.Id, model.ShareAddressBookRuleTypePersonal, 999999), "Item not found"},
		{"my rule create duplicate", f.ownerToken, "/api/admin/my/address_book_collection_rule/create",
			ruleBody(0, f.owner.Id, f.ownerColl.Id, model.ShareAddressBookRuleTypePersonal, f.reader.Id), "Item exists"},
		{"my rule create self", f.ownerToken, "/api/admin/my/address_book_collection_rule/create",
			ruleBody(0, f.owner.Id, f.ownerColl.Id, model.ShareAddressBookRuleTypePersonal, f.owner.Id), "Cannot share to self"},
		{"my rule create invalid type", f.ownerToken, "/api/admin/my/address_book_collection_rule/create",
			ruleBody(0, f.owner.Id, f.ownerColl.Id, 3, f.reader.Id), "Type must be 2 or less"},
		{"my rule update duplicate", f.ownerToken, "/api/admin/my/address_book_collection_rule/update",
			ruleBody(f.secondRule.Id, f.owner.Id, f.ownerColl.Id, model.ShareAddressBookRuleTypePersonal, f.reader.Id), "Item exists"},
		{"my rule update foreign collection", f.ownerToken, "/api/admin/my/address_book_collection_rule/update",
			ruleBody(f.secondRule.Id, f.owner.Id, f.foreignColl.Id, model.ShareAddressBookRuleTypePersonal, f.reader2.Id), "Params error"},
		{"my rule update missing", f.ownerToken, "/api/admin/my/address_book_collection_rule/update",
			ruleBody(999999, f.owner.Id, f.ownerColl.Id, model.ShareAddressBookRuleTypePersonal, f.reader2.Id), "Item not found"},
		{"my rule update foreign owner", f.ownerToken, "/api/admin/my/address_book_collection_rule/update",
			ruleBody(f.foreignOwnedRule.Id, f.owner.Id, f.ownerColl.Id, model.ShareAddressBookRuleTypePersonal, f.reader2.Id), "Item not found"},
		{"my rule delete missing", f.ownerToken, "/api/admin/my/address_book_collection_rule/delete",
			`{"id":999999}`, "Item not found"},
		{"my rule delete foreign owner", f.ownerToken, "/api/admin/my/address_book_collection_rule/delete",
			fmt.Sprintf(`{"id":%d}`, f.foreignOwnedRule.Id), "Item not found"},
		{"admin rule create foreign collection", f.adminToken, "/api/admin/address_book_collection_rule/create",
			ruleBody(0, f.owner.Id, f.foreignColl.Id, model.ShareAddressBookRuleTypePersonal, f.reader.Id), "Params error"},
		{"admin rule create missing target", f.adminToken, "/api/admin/address_book_collection_rule/create",
			ruleBody(0, f.owner.Id, f.ownerColl.Id, model.ShareAddressBookRuleTypePersonal, 999999), "Item not found"},
		{"admin rule create duplicate", f.adminToken, "/api/admin/address_book_collection_rule/create",
			ruleBody(0, f.owner.Id, f.ownerColl.Id, model.ShareAddressBookRuleTypePersonal, f.reader.Id), "Item exists"},
		{"admin rule create self", f.adminToken, "/api/admin/address_book_collection_rule/create",
			ruleBody(0, f.owner.Id, f.ownerColl.Id, model.ShareAddressBookRuleTypePersonal, f.owner.Id), "Cannot share to self"},
		{"admin rule update duplicate", f.adminToken, "/api/admin/address_book_collection_rule/update",
			ruleBody(f.secondRule.Id, f.owner.Id, f.ownerColl.Id, model.ShareAddressBookRuleTypePersonal, f.reader.Id), "Item exists"},
		{"admin rule update foreign collection", f.adminToken, "/api/admin/address_book_collection_rule/update",
			ruleBody(f.secondRule.Id, f.owner.Id, f.foreignColl.Id, model.ShareAddressBookRuleTypePersonal, f.reader2.Id), "Params error"},
		{"admin rule delete missing", f.adminToken, "/api/admin/address_book_collection_rule/delete",
			`{"id":999999}`, "Item not found"},
		{"my tag create foreign collection", f.ownerToken, "/api/admin/my/tag/create",
			fmt.Sprintf(`{"name":"denied-tag","color":1,"collection_id":%d}`, f.foreignColl.Id), "Params error"},
		{"my tag create missing collection", f.ownerToken, "/api/admin/my/tag/create",
			`{"name":"denied-tag","color":1,"collection_id":999999}`, "Params error"},
		{"my tag update missing", f.ownerToken, "/api/admin/my/tag/update",
			fmt.Sprintf(`{"id":999999,"user_id":%d,"name":"denied-tag","color":1,"collection_id":%d}`, f.owner.Id, f.ownerColl.Id), "Item not found"},
		{"my tag update foreign tag", f.ownerToken, "/api/admin/my/tag/update",
			fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"denied-tag","color":1}`, f.foreignTag.Id, f.owner.Id), "Item not found"},
		{"my tag update foreign collection", f.ownerToken, "/api/admin/my/tag/update",
			fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"denied-tag","color":1,"collection_id":%d}`, f.tag.Id, f.owner.Id, f.foreignColl.Id), "Params error"},
		{"my tag delete missing", f.ownerToken, "/api/admin/my/tag/delete", `{"id":999999}`, "Item not found"},
		{"my tag delete foreign tag", f.ownerToken, "/api/admin/my/tag/delete",
			fmt.Sprintf(`{"id":%d}`, f.foreignTag.Id), "Item not found"},
		{"my address book create foreign collection", f.ownerToken, "/api/admin/my/address_book/create",
			abBody(0, "denied-peer", f.owner.Id, f.foreignColl.Id), "Params error"},
		{"my address book create duplicate", f.ownerToken, "/api/admin/my/address_book/create",
			abBody(0, f.book.Id, f.owner.Id, f.ownerColl.Id), "Item exists"},
		{"my address book update missing", f.ownerToken, "/api/admin/my/address_book/update",
			abBody(999999, f.book.Id, f.owner.Id, f.ownerColl.Id), "Item not found"},
		{"my address book update foreign row", f.ownerToken, "/api/admin/my/address_book/update",
			abBody(f.foreignBook.RowId, f.foreignBook.Id, f.owner.Id, 0), "Item not found"},
		{"my address book update foreign collection", f.ownerToken, "/api/admin/my/address_book/update",
			abBody(f.book.RowId, f.book.Id, f.owner.Id, f.foreignColl.Id), "Params error"},
		{"my address book delete missing", f.ownerToken, "/api/admin/my/address_book/delete",
			`{"row_id":999999}`, "Item not found"},
		{"my address book delete foreign row", f.ownerToken, "/api/admin/my/address_book/delete",
			fmt.Sprintf(`{"row_id":%d}`, f.foreignBook.RowId), "Item not found"},
		{"my address book batchCreateFromPeers missing collection", f.ownerToken,
			"/api/admin/my/address_book/batchCreateFromPeers",
			`{"peer_ids":[1],"collection_id":999999}`, "Item not found"},
		{"my address book batchCreateFromPeers foreign collection", f.ownerToken,
			"/api/admin/my/address_book/batchCreateFromPeers",
			fmt.Sprintf(`{"peer_ids":[1],"collection_id":%d}`, f.foreignColl.Id), "Item not found"},
		{"my collection update missing", f.ownerToken, "/api/admin/my/address_book_collection/update",
			`{"id":999999,"name":"renamed"}`, "Item not found"},
		{"my collection update foreign", f.ownerToken, "/api/admin/my/address_book_collection/update",
			fmt.Sprintf(`{"id":%d,"name":"renamed"}`, f.foreignColl.Id), "Item not found"},
		{"my collection delete missing", f.ownerToken, "/api/admin/my/address_book_collection/delete",
			`{"id":999999}`, "Item not found"},
		{"my collection delete foreign", f.ownerToken, "/api/admin/my/address_book_collection/delete",
			fmt.Sprintf(`{"id":%d}`, f.foreignColl.Id), "Item not found"},
		{"my share record delete missing", f.ownerToken, "/api/admin/my/share_record/delete",
			`{"id":999999}`, "Item not found"},
		{"my share record delete foreign", f.ownerToken, "/api/admin/my/share_record/delete",
			fmt.Sprintf(`{"id":%d}`, f.foreignShare.Id), "Item not found"},
		{"my share record batchDelete missing", f.ownerToken, "/api/admin/my/share_record/batchDelete",
			`{"ids":[999999]}`, "Item not found"},
		{"my share record batchDelete foreign", f.ownerToken, "/api/admin/my/share_record/batchDelete",
			fmt.Sprintf(`{"ids":[%d]}`, f.foreignShare.Id), "Item not found"},
		{"my login log delete missing", f.ownerToken, "/api/admin/my/login_log/delete",
			`{"id":999999}`, "Item not found"},
		{"my login log delete foreign", f.ownerToken, "/api/admin/my/login_log/delete",
			fmt.Sprintf(`{"id":%d}`, f.foreignLoginLog.Id), "Item not found"},
		{"admin address book create foreign collection", f.adminToken, "/api/admin/address_book/create",
			abBody(0, "denied-peer", f.owner.Id, f.foreignColl.Id), "Params error"},
		{"admin address book update missing", f.adminToken, "/api/admin/address_book/update",
			abBody(999999, f.book.Id, f.owner.Id, f.ownerColl.Id), "Item not found"},
		{"admin address book update foreign collection", f.adminToken, "/api/admin/address_book/update",
			abBody(f.book.RowId, f.book.Id, f.owner.Id, f.foreignColl.Id), "Params error"},
		{"admin address book delete missing", f.adminToken, "/api/admin/address_book/delete",
			`{"row_id":999999}`, "Item not found"},
	}
}

func TestStage4RuleTagAddressBookDenialClassifications(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	for _, enabled := range []bool{true, false} {
		enabled := enabled
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			h := newOrgStage4Harness(t, enabled)
			installStage4AvailabilityLocalizer(t)
			f := seedStage4AvailabilityFixture(t, h)
			for _, tc := range f.denialCases() {
				tc := tc
				want := tc.want
				if !enabled {
					if off, ok := stage4AvailabilityFlagOffDenials[tc.name]; ok {
						want = off
					}
				}
				t.Run(tc.name, func(t *testing.T) {
					status, env, raw := h.request(tc.token, http.MethodPost, tc.path, tc.body, nil)
					if status != http.StatusOK || env.Code != 101 || env.Message != want {
						t.Fatalf("status=%d code=%d message=%q want 101 %q raw=%s",
							status, env.Code, env.Message, want, raw)
					}
				})
			}
		})
	}
}

func TestStage4RuleTagAddressBookDatabaseFailures(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4Harness(t, true)
	installStage4AvailabilityLocalizer(t)
	f := seedStage4AvailabilityFixture(t, h)
	ruleBody := func(id uint, collID uint, toID uint) string {
		prefix := ""
		if id != 0 {
			prefix = fmt.Sprintf(`"id":%d,`, id)
		}
		return fmt.Sprintf(`{%s"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
			prefix, f.owner.Id, collID, toID)
	}
	abBody := func(rowID uint, id string, collID uint) string {
		prefix := ""
		if rowID != 0 {
			prefix = fmt.Sprintf(`"row_id":%d,`, rowID)
		}
		return fmt.Sprintf(`{%s"id":%q,"user_id":%d,"collection_id":%d}`,
			prefix, id, f.owner.Id, collID)
	}

	failing := false
	const callbackName = "test:stage4_availability_query_failure"
	if err := h.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if failing {
			_ = tx.AddError(errors.New("injected query failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.db.Callback().Query().Remove(callbackName) })
	failAfter := func(c *gin.Context) {
		failing = true
		c.Next()
	}
	engine := gin.New()
	routes := []struct {
		name, path, token, body string
		handler                 gin.HandlerFunc
	}{
		{"my rule create", "/api/admin/my/address_book_collection_rule/create", f.ownerToken,
			ruleBody(0, f.ownerColl.Id, f.reader.Id), (&adminmy.AddressBookCollectionRule{}).Create},
		{"my rule update", "/api/admin/my/address_book_collection_rule/update", f.ownerToken,
			ruleBody(f.secondRule.Id, f.ownerColl.Id, f.reader.Id), (&adminmy.AddressBookCollectionRule{}).Update},
		{"my rule delete", "/api/admin/my/address_book_collection_rule/delete", f.ownerToken,
			fmt.Sprintf(`{"id":%d}`, f.secondRule.Id), (&adminmy.AddressBookCollectionRule{}).Delete},
		{"admin rule create", "/api/admin/address_book_collection_rule/create", f.adminToken,
			ruleBody(0, f.ownerColl.Id, f.reader.Id), (&admin.AddressBookCollectionRule{}).Create},
		{"admin rule update", "/api/admin/address_book_collection_rule/update", f.adminToken,
			ruleBody(f.secondRule.Id, f.ownerColl.Id, f.reader.Id), (&admin.AddressBookCollectionRule{}).Update},
		{"admin rule delete", "/api/admin/address_book_collection_rule/delete", f.adminToken,
			fmt.Sprintf(`{"id":%d}`, f.secondRule.Id), (&admin.AddressBookCollectionRule{}).Delete},
		{"my tag create", "/api/admin/my/tag/create", f.ownerToken,
			fmt.Sprintf(`{"name":"failure-tag","color":1,"collection_id":%d}`, f.ownerColl.Id), (&adminmy.Tag{}).Create},
		{"my tag update", "/api/admin/my/tag/update", f.ownerToken,
			fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"failure-tag","color":1,"collection_id":%d}`,
				f.tag.Id, f.owner.Id, f.ownerColl.Id), (&adminmy.Tag{}).Update},
		{"my tag delete", "/api/admin/my/tag/delete", f.ownerToken,
			fmt.Sprintf(`{"id":%d}`, f.tag.Id), (&adminmy.Tag{}).Delete},
		{"my address book create", "/api/admin/my/address_book/create", f.ownerToken,
			abBody(0, "failure-peer", f.ownerColl.Id), (&adminmy.AddressBook{}).Create},
		{"my address book update", "/api/admin/my/address_book/update", f.ownerToken,
			abBody(f.book.RowId, f.book.Id, f.ownerColl.Id), (&adminmy.AddressBook{}).Update},
		{"my address book delete", "/api/admin/my/address_book/delete", f.ownerToken,
			fmt.Sprintf(`{"row_id":%d}`, f.book.RowId), (&adminmy.AddressBook{}).Delete},
		{"admin address book create", "/api/admin/address_book/create", f.adminToken,
			abBody(0, "admin-failure-peer", f.ownerColl.Id), (&admin.AddressBook{}).Create},
		{"admin address book update", "/api/admin/address_book/update", f.adminToken,
			abBody(f.book.RowId, f.book.Id, f.ownerColl.Id), (&admin.AddressBook{}).Update},
		{"admin address book batchCreate", "/api/admin/address_book/batchCreate", f.adminToken,
			fmt.Sprintf(`{"id":"batch-failure-peer","user_ids":[%d],"collection_id":%d}`,
				f.owner.Id, f.ownerColl.Id), (&admin.AddressBook{}).BatchCreate},
		{"my address book batchCreateFromPeers", "/api/admin/my/address_book/batchCreateFromPeers", f.ownerToken,
			fmt.Sprintf(`{"peer_ids":[%d],"collection_id":%d}`, f.book.RowId, f.ownerColl.Id), (&adminmy.AddressBook{}).BatchCreateFromPeers},
	}
	for _, route := range routes {
		engine.POST(route.path, middleware.BackendUserAuth(), middleware.OrgShadow(), middleware.OrgScopeAdmin(), failAfter, route.handler)
	}
	countRows := func(dest any) int64 {
		t.Helper()
		failing = false
		var count int64
		if err := h.db.Model(dest).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		return count
	}
	before := []int64{
		countRows(&model.AddressBookCollectionRule{}),
		countRows(&model.Tag{}),
		countRows(&model.AddressBook{}),
	}
	for _, route := range routes {
		route := route
		t.Run(route.name, func(t *testing.T) {
			failing = false
			req := httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.body))
			req.RemoteAddr = "203.0.113.88:4567"
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("api-token", route.token)
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)
			failing = false
			var payload struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode availability %q: %v", rec.Body.String(), err)
			}
			if rec.Code != http.StatusServiceUnavailable || payload.Code != http.StatusServiceUnavailable ||
				payload.Message != "AuthDatabaseUnavailable" ||
				strings.Contains(rec.Body.String(), "injected") {
				t.Fatalf("database failure = status %d body %s, want bounded 503 availability",
					rec.Code, rec.Body.String())
			}
		})
	}
	after := []int64{
		countRows(&model.AddressBookCollectionRule{}),
		countRows(&model.Tag{}),
		countRows(&model.AddressBook{}),
	}
	for i := range before {
		if after[i] != before[i] {
			t.Fatalf("failed request %d mutated rows: before=%d after=%d", i, before[i], after[i])
		}
	}
}

type stage4PersonalState struct {
	Collections []model.AddressBookCollection
	Rules       []model.AddressBookCollectionRule
	Books       []model.AddressBook
	Tags        []model.Tag
	Shares      []model.ShareRecord
	Logs        []model.LoginLog
}

func captureStage4PersonalState(t *testing.T, h *orgHarness) stage4PersonalState {
	t.Helper()
	var state stage4PersonalState
	for table, dest := range map[string]any{
		"address_book_collections":      &state.Collections,
		"address_book_collection_rules": &state.Rules,
		"address_books":                 &state.Books,
		"tags":                          &state.Tags,
		"share_records":                 &state.Shares,
		"login_logs":                    &state.Logs,
	} {
		order := "id asc"
		if table == "address_books" {
			order = "row_id asc"
		}
		if err := h.db.Order(order).Find(dest).Error; err != nil {
			t.Fatalf("capture %s: %v", table, err)
		}
	}
	return state
}

func TestStage4PersonalMissingForeignResponseParity(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4Harness(t, true)
	installStage4AvailabilityLocalizer(t)
	f := seedStage4AvailabilityFixture(t, h)
	before := captureStage4PersonalState(t, h)
	ruleBody := func(id, collID, toID uint) string {
		return fmt.Sprintf(`{"id":%d,"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`, id, f.owner.Id, collID, toID)
	}
	abBody := func(rowID uint, id string, collID uint) string {
		return fmt.Sprintf(`{"row_id":%d,"id":%q,"user_id":%d,"collection_id":%d}`, rowID, id, f.owner.Id, collID)
	}
	pairs := []struct {
		name, path, missing, foreign string
	}{
		{"tag update", "/api/admin/my/tag/update", fmt.Sprintf(`{"id":999999,"user_id":%d,"name":"parity-tag","color":1}`, f.owner.Id), fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"parity-tag","color":1}`, f.foreignTag.Id, f.owner.Id)},
		{"tag delete", "/api/admin/my/tag/delete", `{"id":999999}`, fmt.Sprintf(`{"id":%d}`, f.foreignTag.Id)},
		{"address book update", "/api/admin/my/address_book/update", abBody(999999, f.book.Id, f.ownerColl.Id), abBody(f.foreignBook.RowId, f.foreignBook.Id, f.ownerColl.Id)},
		{"address book delete", "/api/admin/my/address_book/delete", `{"row_id":999999}`, fmt.Sprintf(`{"row_id":%d}`, f.foreignBook.RowId)},
		{"address book batchCreateFromPeers collection", "/api/admin/my/address_book/batchCreateFromPeers", `{"peer_ids":[1],"collection_id":999999}`, fmt.Sprintf(`{"peer_ids":[1],"collection_id":%d}`, f.foreignColl.Id)},
		{"address book batchUpdateTags missing/foreign", "/api/admin/my/address_book/batchUpdateTags", `{"row_ids":[999999],"tags":["parity"]}`, fmt.Sprintf(`{"row_ids":[%d],"tags":["parity"]}`, f.foreignBook.RowId)},
		{"address book batchUpdateTags mixed", "/api/admin/my/address_book/batchUpdateTags", fmt.Sprintf(`{"row_ids":[%d,999999],"tags":["parity"]}`, f.book.RowId), fmt.Sprintf(`{"row_ids":[%d,%d],"tags":["parity"]}`, f.book.RowId, f.foreignBook.RowId)},
		{"collection update", "/api/admin/my/address_book_collection/update", `{"id":999999,"name":"renamed"}`, fmt.Sprintf(`{"id":%d,"name":"renamed"}`, f.foreignColl.Id)},
		{"collection delete", "/api/admin/my/address_book_collection/delete", `{"id":999999}`, fmt.Sprintf(`{"id":%d}`, f.foreignColl.Id)},
		{"rule create foreign target", "/api/admin/my/address_book_collection_rule/create", ruleBody(0, f.ownerColl.Id, 999999), ruleBody(0, f.ownerColl.Id, f.foreign.Id)},
		{"rule update", "/api/admin/my/address_book_collection_rule/update", ruleBody(999999, f.ownerColl.Id, f.reader2.Id), ruleBody(f.foreignOwnedRule.Id, f.ownerColl.Id, f.reader2.Id)},
		{"rule delete", "/api/admin/my/address_book_collection_rule/delete", `{"id":999999}`, fmt.Sprintf(`{"id":%d}`, f.foreignOwnedRule.Id)},
		{"share record delete", "/api/admin/my/share_record/delete", `{"id":999999}`, fmt.Sprintf(`{"id":%d}`, f.foreignShare.Id)},
		{"share record batchDelete missing/foreign", "/api/admin/my/share_record/batchDelete", `{"ids":[999999]}`, fmt.Sprintf(`{"ids":[%d]}`, f.foreignShare.Id)},
		{"share record batchDelete mixed", "/api/admin/my/share_record/batchDelete", fmt.Sprintf(`{"ids":[%d,999999]}`, f.share.Id), fmt.Sprintf(`{"ids":[%d,%d]}`, f.share.Id, f.foreignShare.Id)},
		{"login log delete", "/api/admin/my/login_log/delete", `{"id":999999}`, fmt.Sprintf(`{"id":%d}`, f.foreignLoginLog.Id)},
		{"login log batchDelete missing/foreign", "/api/admin/my/login_log/batchDelete", `{"ids":[999999]}`, fmt.Sprintf(`{"ids":[%d]}`, f.foreignLoginLog.Id)},
		{"login log batchDelete mixed", "/api/admin/my/login_log/batchDelete", fmt.Sprintf(`{"ids":[%d,999999]}`, f.loginLog.Id), fmt.Sprintf(`{"ids":[%d,%d]}`, f.loginLog.Id, f.foreignLoginLog.Id)},
	}
	for _, tc := range pairs {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			ms, me, mr := h.request(f.ownerToken, http.MethodPost, tc.path, tc.missing, nil)
			fs, fe, fr := h.request(f.ownerToken, http.MethodPost, tc.path, tc.foreign, nil)
			if ms != http.StatusOK || me.Code != 101 || me.Message != "Item not found" ||
				fs != http.StatusOK || fe.Code != 101 || fe.Message != "Item not found" ||
				mr != fr {
				t.Fatalf("missing=%d/%d/%q %s foreign=%d/%d/%q %s, want identical not-found",
					ms, me.Code, me.Message, mr, fs, fe.Code, fe.Message, fr)
			}
		})
	}
	if after := captureStage4PersonalState(t, h); !reflect.DeepEqual(before, after) {
		t.Fatalf("denied personal mutations changed state: before=%+v after=%+v", before, after)
	}
}

func TestStage4PersonalBatchLegacyFlagOffBehavior(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	h := newOrgStage4Harness(t, false)
	installStage4AvailabilityLocalizer(t)
	f := seedStage4AvailabilityFixture(t, h)
	var foreignBookBefore model.AddressBook
	if err := h.db.First(&foreignBookBefore, f.foreignBook.RowId).Error; err != nil {
		t.Fatal(err)
	}
	status, env, raw := h.request(f.ownerToken, http.MethodPost, "/api/admin/my/address_book/batchUpdateTags",
		fmt.Sprintf(`{"row_ids":[%d,%d],"tags":["legacy-partial"]}`, f.book.RowId, f.foreignBook.RowId), nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("flag-off mixed tag batch status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var ownBook, foreignBook model.AddressBook
	if err := h.db.First(&ownBook, f.book.RowId).Error; err != nil || string(ownBook.Tags) != `["legacy-partial"]` {
		t.Fatalf("flag-off mixed tag batch own tags = %s err=%v", ownBook.Tags, err)
	}
	if err := h.db.First(&foreignBook, f.foreignBook.RowId).Error; err != nil ||
		string(foreignBook.Tags) != string(foreignBookBefore.Tags) {
		t.Fatalf("flag-off mixed tag batch foreign tags = %s err=%v, want unchanged %s",
			foreignBook.Tags, err, foreignBookBefore.Tags)
	}
	status, env, raw = h.request(f.ownerToken, http.MethodPost, "/api/admin/my/login_log/batchDelete",
		fmt.Sprintf(`{"ids":[%d,%d,999999]}`, f.loginLog.Id, f.foreignLoginLog.Id), nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("flag-off login batch status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var ownLog, foreignLog model.LoginLog
	if err := h.db.First(&ownLog, f.loginLog.Id).Error; err != nil || ownLog.IsDeleted != model.IsDeletedYes {
		t.Fatalf("flag-off login batch own deleted=%d err=%v", ownLog.IsDeleted, err)
	}
	if err := h.db.First(&foreignLog, f.foreignLoginLog.Id).Error; err != nil || foreignLog.IsDeleted != model.IsDeletedNo {
		t.Fatalf("flag-off login batch foreign deleted=%d err=%v", foreignLog.IsDeleted, err)
	}
	status, env, raw = h.request(f.ownerToken, http.MethodPost, "/api/admin/my/share_record/batchDelete",
		fmt.Sprintf(`{"ids":[%d,%d]}`, f.share.Id, f.foreignShare.Id), nil)
	if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
		t.Fatalf("flag-off mixed share batch status=%d code=%d message=%q raw=%s",
			status, env.Code, env.Message, raw)
	}
	for _, record := range []*model.ShareRecord{f.share, f.foreignShare} {
		var count int64
		if err := h.db.Model(&model.ShareRecord{}).Where("id = ?", record.Id).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("flag-off mixed share batch removed row %d: count=%d err=%v", record.Id, count, err)
		}
	}
}

func stage4FailTableOperation(t *testing.T, db *gorm.DB, operation, table, message string) func() {
	t.Helper()
	name := fmt.Sprintf("test:stage4_personal_failure_%s_%s", operation, table)
	matches := func(tx *gorm.DB) bool {
		current := tx.Statement.Table
		if tx.Statement.Schema != nil {
			current = tx.Statement.Schema.Table
		}
		return current == table
	}
	addError := func(tx *gorm.DB) {
		if matches(tx) {
			_ = tx.AddError(errors.New(message))
		}
	}
	switch operation {
	case "query":
		if err := db.Callback().Query().Before("gorm:query").Register(name, addError); err != nil {
			t.Fatal(err)
		}
		return func() { _ = db.Callback().Query().Remove(name) }
	case "create":
		if err := db.Callback().Create().Before("gorm:create").Register(name, addError); err != nil {
			t.Fatal(err)
		}
		return func() { _ = db.Callback().Create().Remove(name) }
	case "update":
		if err := db.Callback().Update().Before("gorm:update").Register(name, addError); err != nil {
			t.Fatal(err)
		}
		return func() { _ = db.Callback().Update().Remove(name) }
	case "delete":
		if err := db.Callback().Delete().Before("gorm:delete").Register(name, addError); err != nil {
			t.Fatal(err)
		}
		return func() { _ = db.Callback().Delete().Remove(name) }
	default:
		t.Fatalf("unknown failure operation %q", operation)
		return nil
	}
}

func TestStage4PersonalCollectionShareLoginDatabaseFailures(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	type failureCase struct {
		name, path, body, operation, table, injected string
		wantStatusOff, wantCodeOff                   int
		wantMessageOff                               string
		mutatesOff                                   bool
	}
	cases := []failureCase{
		{"collection create insert failure", "/api/admin/my/address_book_collection/create",
			`{"name":"failure-collection"}`, "create", "address_book_collections", "injected create failure",
			http.StatusOK, 101, "Operation failedinjected create failure", false},
		{"collection update lookup failure", "/api/admin/my/address_book_collection/update",
			fmt.Sprintf(`{"id":%d,"name":"changed-collection"}`, 3), "query", "address_book_collections", "injected query failure",
			http.StatusOK, 101, "Item not found", false},
		{"collection update persist failure", "/api/admin/my/address_book_collection/update",
			fmt.Sprintf(`{"id":%d,"name":"changed-collection"}`, 3), "update", "address_book_collections", "injected update failure",
			http.StatusOK, 101, "Operation failedinjected update failure", false},
		{"collection delete lookup failure", "/api/admin/my/address_book_collection/delete",
			fmt.Sprintf(`{"id":%d}`, 3), "query", "address_book_collections", "injected query failure",
			http.StatusOK, 101, "Item not found", false},
		{"collection delete persist failure", "/api/admin/my/address_book_collection/delete",
			fmt.Sprintf(`{"id":%d}`, 3), "delete", "address_book_collections", "injected delete failure",
			http.StatusOK, 101, "Operation failedinjected delete failure", false},
		{"share delete lookup failure", "/api/admin/my/share_record/delete",
			fmt.Sprintf(`{"id":%d}`, 1), "query", "share_records", "injected query failure",
			http.StatusOK, 101, "Item not found", false},
		{"share delete delete failure", "/api/admin/my/share_record/delete",
			fmt.Sprintf(`{"id":%d}`, 1), "delete", "share_records", "injected delete failure",
			http.StatusOK, 101, "Operation failedinjected delete failure", false},
		{"share batchDelete list failure", "/api/admin/my/share_record/batchDelete",
			fmt.Sprintf(`{"ids":[%d]}`, 1), "query", "share_records", "injected query failure",
			http.StatusInternalServerError, 500, "failed to load history", false},
		{"share batchDelete delete failure", "/api/admin/my/share_record/batchDelete",
			fmt.Sprintf(`{"ids":[%d]}`, 1), "delete", "share_records", "injected delete failure",
			http.StatusOK, 101, "Operation failedinjected delete failure", false},
		{"login delete lookup failure", "/api/admin/my/login_log/delete",
			fmt.Sprintf(`{"id":%d}`, 1), "query", "login_logs", "injected query failure",
			http.StatusOK, 101, "Item not found", false},
		{"login delete update failure", "/api/admin/my/login_log/delete",
			fmt.Sprintf(`{"id":%d}`, 1), "update", "login_logs", "injected update failure",
			http.StatusOK, 101, "injected update failure", false},
		{"login batchDelete list failure", "/api/admin/my/login_log/batchDelete",
			fmt.Sprintf(`{"ids":[%d]}`, 1), "query", "login_logs", "injected query failure",
			http.StatusOK, 0, "success", true},
		{"login batchDelete update failure", "/api/admin/my/login_log/batchDelete",
			fmt.Sprintf(`{"ids":[%d]}`, 1), "update", "login_logs", "injected update failure",
			http.StatusOK, 101, "injected update failure", false},
	}
	for _, enabled := range []bool{true, false} {
		enabled := enabled
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			for _, tc := range cases {
				tc := tc
				t.Run(tc.name, func(t *testing.T) {
					h := newOrgStage4Harness(t, enabled)
					installStage4AvailabilityLocalizer(t)
					f := seedStage4AvailabilityFixture(t, h)
					body := tc.body
					if tc.path == "/api/admin/my/address_book_collection/update" {
						body = fmt.Sprintf(`{"id":%d,"name":"changed-collection"}`, f.ownerColl.Id)
					} else if tc.path == "/api/admin/my/address_book_collection/delete" {
						body = fmt.Sprintf(`{"id":%d}`, f.ownerColl.Id)
					} else if tc.path == "/api/admin/my/share_record/delete" {
						body = fmt.Sprintf(`{"id":%d}`, f.share.Id)
					} else if tc.path == "/api/admin/my/share_record/batchDelete" {
						body = fmt.Sprintf(`{"ids":[%d]}`, f.share.Id)
					} else if tc.path == "/api/admin/my/login_log/delete" {
						body = fmt.Sprintf(`{"id":%d}`, f.loginLog.Id)
					} else if tc.path == "/api/admin/my/login_log/batchDelete" {
						body = fmt.Sprintf(`{"ids":[%d]}`, f.loginLog.Id)
					}
					before := captureStage4PersonalState(t, h)
					remove := stage4FailTableOperation(t, h.db, tc.operation, tc.table, tc.injected)
					status, env, raw := h.request(f.ownerToken, http.MethodPost, tc.path, body, nil)
					remove()
					after := captureStage4PersonalState(t, h)
					if enabled {
						if status != http.StatusServiceUnavailable || env.Code != http.StatusServiceUnavailable ||
							env.Message != "AuthDatabaseUnavailable" ||
							raw != `{"code":503,"message":"AuthDatabaseUnavailable","data":null}` {
							t.Fatalf("flag-on failure = status %d code %d message %q raw=%s",
								status, env.Code, env.Message, raw)
						}
						if !reflect.DeepEqual(before, after) {
							t.Fatalf("flag-on failed request mutated state")
						}
						return
					}
					if status != tc.wantStatusOff || env.Code != tc.wantCodeOff || env.Message != tc.wantMessageOff {
						t.Fatalf("flag-off failure = status %d code %d message %q raw=%s, want %d/%d/%q",
							status, env.Code, env.Message, raw, tc.wantStatusOff, tc.wantCodeOff, tc.wantMessageOff)
					}
					changed := !reflect.DeepEqual(before, after)
					if changed != tc.mutatesOff {
						t.Fatalf("flag-off mutation = %v, want %v", changed, tc.mutatesOff)
					}
				})
			}
		})
	}
}

func TestStage4AdminTagMutationDatabaseFailures(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	const (
		injectedQuery  = "injected query failure"
		injectedCreate = "injected create failure"
		injectedUpdate = "injected update failure"
		injectedDelete = "injected delete failure"
	)
	for _, enabled := range []bool{true, false} {
		enabled := enabled
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			h := newOrgStage4Harness(t, enabled)
			installStage4AvailabilityLocalizer(t)
			f := seedStage4AvailabilityFixture(t, h)

			fault := ""
			table := func(tx *gorm.DB) string {
				if tx.Statement.Schema != nil {
					return tx.Statement.Schema.Table
				}
				return tx.Statement.Table
			}
			const (
				queryCallback  = "test:stage4_tag_query_failure"
				createCallback = "test:stage4_tag_create_failure"
				updateCallback = "test:stage4_tag_update_failure"
				deleteCallback = "test:stage4_tag_delete_failure"
			)
			if err := h.db.Callback().Query().Before("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
				if fault == "query" && (table(tx) == "tags" || table(tx) == "address_book_collections") {
					_ = tx.AddError(errors.New(injectedQuery))
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := h.db.Callback().Create().Before("gorm:create").Register(createCallback, func(tx *gorm.DB) {
				if fault == "create" && table(tx) == "tags" {
					_ = tx.AddError(errors.New(injectedCreate))
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := h.db.Callback().Update().Before("gorm:update").Register(updateCallback, func(tx *gorm.DB) {
				if fault == "update" && table(tx) == "tags" {
					_ = tx.AddError(errors.New(injectedUpdate))
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := h.db.Callback().Delete().Before("gorm:delete").Register(deleteCallback, func(tx *gorm.DB) {
				if fault == "delete" && table(tx) == "tags" {
					_ = tx.AddError(errors.New(injectedDelete))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = h.db.Callback().Query().Remove(queryCallback)
				_ = h.db.Callback().Create().Remove(createCallback)
				_ = h.db.Callback().Update().Remove(updateCallback)
				_ = h.db.Callback().Delete().Remove(deleteCallback)
			})

			createBody := func(collectionID uint) string {
				return fmt.Sprintf(`{"user_id":%d,"name":"admin-availability-tag","color":3,"collection_id":%d}`,
					f.owner.Id, collectionID)
			}
			updateBody := fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"admin-availability-updated","color":4}`,
				f.tag.Id, f.tag.UserId)
			deleteBody := fmt.Sprintf(`{"id":%d}`, f.tag.Id)
			cases := []struct {
				name, path, body, fault string
				wantStatus, wantCode    int
				wantMessage             string
			}{
				{"create collection lookup failure", "/api/admin/tag/create", createBody(f.ownerColl.Id), "query", 0, 0, ""},
				{"create insert failure", "/api/admin/tag/create", createBody(f.ownerColl.Id), "create", 0, 0, ""},
				{"create foreign collection denial", "/api/admin/tag/create", createBody(f.foreignColl.Id), "", 0, 0, ""},
				{"update lookup failure", "/api/admin/tag/update", updateBody, "query", 0, 0, ""},
				{"update persistence failure", "/api/admin/tag/update", updateBody, "update", 0, 0, ""},
				{"update missing row", "/api/admin/tag/update",
					fmt.Sprintf(`{"id":999999,"user_id":%d,"name":"missing-tag","color":4}`, f.owner.Id), "missing", 0, 0, ""},
				{"delete lookup failure", "/api/admin/tag/delete", deleteBody, "query", 0, 0, ""},
				{"delete persistence failure", "/api/admin/tag/delete", deleteBody, "delete", 0, 0, ""},
				{"delete missing row", "/api/admin/tag/delete", `{"id":999999}`, "missing", 0, 0, ""},
			}
			for i := range cases {
				tc := &cases[i]
				if enabled {
					if tc.fault == "missing" {
						tc.wantStatus, tc.wantCode, tc.wantMessage = http.StatusOK, 101, "Item not found"
					} else if tc.fault == "" {
						tc.wantStatus, tc.wantCode, tc.wantMessage = http.StatusOK, 101, "Params error"
					} else {
						tc.wantStatus, tc.wantCode = http.StatusServiceUnavailable, http.StatusServiceUnavailable
						tc.wantMessage = "AuthDatabaseUnavailable"
					}
					continue
				}
				tc.wantStatus, tc.wantCode = http.StatusOK, 101
				switch tc.fault {
				case "query":
					if strings.HasPrefix(tc.name, "create") {
						tc.wantMessage = "Operation failedload tag collection: " + injectedQuery
					} else {
						tc.wantMessage = "Item not found"
					}
				case "missing":
					tc.wantMessage = "Item not found"
				case "create":
					tc.wantMessage = "Operation failed" + injectedCreate
				case "":
					tc.wantMessage = "Operation failedinvalid tag collection owner"
				case "update":
					tc.wantMessage = "Operation failed" + injectedUpdate
				case "delete":
					tc.wantMessage = injectedDelete
				}
			}
			var beforeTags []model.Tag
			if err := h.db.Order("id asc").Find(&beforeTags).Error; err != nil {
				t.Fatal(err)
			}
			for _, tc := range cases {
				tc := tc
				t.Run(tc.name, func(t *testing.T) {
					fault = tc.fault
					defer func() { fault = "" }()
					status, env, raw := h.request(f.adminToken, http.MethodPost, tc.path, tc.body, nil)
					if status != tc.wantStatus || env.Code != tc.wantCode || env.Message != tc.wantMessage {
						t.Fatalf("status=%d code=%d message=%q raw=%s, want %d/%d/%q",
							status, env.Code, env.Message, raw, tc.wantStatus, tc.wantCode, tc.wantMessage)
					}
					if enabled && strings.Contains(raw, "injected") {
						t.Fatalf("database failure leaked raw error: %s", raw)
					}
				})
			}
			var afterTags []model.Tag
			if err := h.db.Order("id asc").Find(&afterTags).Error; err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(beforeTags, afterTags) {
				t.Fatalf("failed tag mutations changed rows: before=%+v after=%+v", beforeTags, afterTags)
			}
		})
	}
}

func TestStage4DirectoryGroupLookupFailureAndWidening(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	t.Run("flag on", func(t *testing.T) {
		h := newOrgStage4Harness(t, true)
		orgA := h.createOrg("Directory Org A", 0)
		orgB := h.createOrg("Directory Org B", 0)
		defaultA, shareA := h.orgGroups(orgA.Id)
		defaultB, _ := h.orgGroups(orgB.Id)
		member := h.createUserInGroup("dir-member", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
		other := h.createUserInGroup("dir-other", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
		share1 := h.createUserInGroup("dir-share1", model.RoleSelfService, orgA.Id, model.OrgRoleMember, shareA.Id)
		share2 := h.createUserInGroup("dir-share2", model.RoleSelfService, orgA.Id, model.OrgRoleMember, shareA.Id)
		orgAdmin := h.createUserInGroup("dir-org-admin", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, defaultA.Id)
		globalAdmin := h.createUserInGroup("dir-global-admin", model.RoleAdmin, 0, "", defaultA.Id)
		foreign := h.createUserInGroup("dir-foreign", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
		tokens := map[*model.User]string{}
		for _, u := range []*model.User{member, other, share1, share2, orgAdmin, globalAdmin, foreign} {
			tokens[u] = h.nativeToken(u)
		}
		dgA := h.addDeviceGroup(orgA.Id, "Dir A Devices")
		h.addScopedPeer("dir-member-peer", member.Id, dgA.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
		h.addScopedPeer("dir-other-peer", other.Id, dgA.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
		h.addScopedPeer("dir-share1-peer", share1.Id, dgA.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
		h.addScopedPeer("dir-share2-peer", share2.Id, dgA.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)
		h.addScopedPeer("dir-foreign-peer", foreign.Id, dgA.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, false)

		usersFor := func(u *model.User) map[string]bool {
			t.Helper()
			_, body, _ := h.callNative(tokens[u], http.MethodGet, "/api/users?page=1&pageSize=50", "", nil)
			return nativeDataNames(t, body)
		}
		peersFor := func(u *model.User) map[string]string {
			t.Helper()
			_, body, _ := h.callNative(tokens[u], http.MethodGet, "/api/peers?page=1&pageSize=50", "", nil)
			ids, _ := nativePeerIDs(t, body)
			return ids
		}
		if names := usersFor(member); len(names) != 1 || !names[member.Username] {
			t.Fatalf("member users = %v, want self only", names)
		}
		if ids := peersFor(member); len(ids) != 1 || !containsID(ids, "dir-member-peer") {
			t.Fatalf("member peers = %v, want own peer only", ids)
		}
		for _, shareUser := range []*model.User{share1, share2} {
			names := usersFor(shareUser)
			if len(names) != 2 || !names[share1.Username] || !names[share2.Username] {
				t.Fatalf("share users = %v, want share group only", names)
			}
			ids := peersFor(shareUser)
			if len(ids) != 2 || !containsID(ids, "dir-share1-peer") || !containsID(ids, "dir-share2-peer") {
				t.Fatalf("share peers = %v, want share group peers only", ids)
			}
		}
		orgAdminNames := usersFor(orgAdmin)
		for _, want := range []string{member.Username, other.Username, orgAdmin.Username} {
			if !orgAdminNames[want] {
				t.Fatalf("org admin users = %v, missing %s", orgAdminNames, want)
			}
		}
		for _, forbidden := range []string{share1.Username, share2.Username, foreign.Username, globalAdmin.Username} {
			if orgAdminNames[forbidden] {
				t.Fatalf("org admin users = %v, leaked %s", orgAdminNames, forbidden)
			}
		}
		orgAdminPeers := peersFor(orgAdmin)
		for _, want := range []string{"dir-member-peer", "dir-other-peer"} {
			if !containsID(orgAdminPeers, want) {
				t.Fatalf("org admin peers = %v, missing %s", orgAdminPeers, want)
			}
		}
		for _, forbidden := range []string{"dir-share1-peer", "dir-share2-peer", "dir-foreign-peer"} {
			if containsID(orgAdminPeers, forbidden) {
				t.Fatalf("org admin peers = %v, leaked %s", orgAdminPeers, forbidden)
			}
		}
		globalAdminNames := usersFor(globalAdmin)
		for _, want := range []string{member.Username, other.Username, orgAdmin.Username, globalAdmin.Username} {
			if !globalAdminNames[want] {
				t.Fatalf("global admin users = %v, missing %s", globalAdminNames, want)
			}
		}
		if globalAdminNames[foreign.Username] || globalAdminNames[share1.Username] {
			t.Fatalf("global admin users = %v, leaked foreign/other-group account", globalAdminNames)
		}
		globalAdminPeers := peersFor(globalAdmin)
		for _, want := range []string{"dir-member-peer", "dir-other-peer"} {
			if !containsID(globalAdminPeers, want) {
				t.Fatalf("global admin peers = %v, missing %s", globalAdminPeers, want)
			}
		}
		if containsID(globalAdminPeers, "dir-share1-peer") || containsID(globalAdminPeers, "dir-foreign-peer") {
			t.Fatalf("global admin peers = %v, leaked other-group/foreign peer", globalAdminPeers)
		}
		if names := usersFor(foreign); !names[foreign.Username] || names[member.Username] {
			t.Fatalf("foreign users = %v, want self only", names)
		}

		failingTable := ""
		const callbackName = "test:dir_group_lookup_failure"
		if err := h.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if failingTable == "" {
				return
			}
			table := tx.Statement.Table
			if tx.Statement.Schema != nil {
				table = tx.Statement.Schema.Table
			}
			if table == failingTable {
				_ = tx.AddError(errors.New("injected directory query failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.db.Callback().Query().Remove(callbackName) })
		failAfter := func(c *gin.Context) {
			failingTable = "groups"
			c.Next()
		}
		engine := gin.New()
		engine.GET("/api/users",
			middleware.RustAuth(), middleware.OrgShadow(), middleware.OrgScopeNative(), failAfter,
			(&controllerapi.Group{}).Users)
		engine.GET("/api/peers",
			middleware.RustAuth(), middleware.OrgShadow(), middleware.OrgScopeNative(), failAfter,
			(&controllerapi.Group{}).Peers)
		for _, tc := range []struct {
			name, path string
			user       *model.User
		}{
			{"users member", "/api/users?page=1&pageSize=10", member},
			{"users share", "/api/users?page=1&pageSize=10", share1},
			{"users global admin", "/api/users?page=1&pageSize=10", globalAdmin},
			{"peers member", "/api/peers?page=1&pageSize=10", member},
			{"peers share", "/api/peers?page=1&pageSize=10", share1},
			{"peers org admin", "/api/peers?page=1&pageSize=10", orgAdmin},
			{"peers global admin", "/api/peers?page=1&pageSize=10", globalAdmin},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				failingTable = ""
				req := httptest.NewRequest(http.MethodGet, tc.path, nil)
				req.RemoteAddr = "203.0.113.89:4567"
				req.Header.Set("Authorization", "Bearer "+tokens[tc.user])
				rec := httptest.NewRecorder()
				engine.ServeHTTP(rec, req)
				failingTable = ""
				if rec.Code != http.StatusServiceUnavailable ||
					rec.Body.String() != `{"error":"AuthDatabaseUnavailable"}` {
					t.Fatalf("group failure = status %d body %s, want 503 AuthDatabaseUnavailable",
						rec.Code, rec.Body.String())
				}
			})
		}

		// A direct controller resolution failure (no stored middleware principal)
		// also maps to availability instead of the native 401 denial.
		failAfterUsers := func(c *gin.Context) {
			failingTable = "users"
			c.Next()
		}
		direct := gin.New()
		direct.GET("/api/users", middleware.RustAuth(), failAfterUsers, (&controllerapi.Group{}).Users)
		failingTable = ""
		req := httptest.NewRequest(http.MethodGet, "/api/users?page=1&pageSize=10", nil)
		req.RemoteAddr = "203.0.113.90:4567"
		req.Header.Set("Authorization", "Bearer "+tokens[member])
		rec := httptest.NewRecorder()
		direct.ServeHTTP(rec, req)
		failingTable = ""
		if rec.Code != http.StatusServiceUnavailable ||
			rec.Body.String() != `{"error":"AuthDatabaseUnavailable"}` {
			t.Fatalf("native principal resolution failure = status %d body %s, want 503 availability",
				rec.Code, rec.Body.String())
		}
	})

	t.Run("flag off legacy directories unchanged", func(t *testing.T) {
		h := newOrgStage4Harness(t, false)
		defaultGroup := &model.Group{Name: "legacy-default", Type: model.GroupTypeDefault}
		shareGroup := &model.Group{Name: "legacy-share", Type: model.GroupTypeShare}
		for _, group := range []*model.Group{defaultGroup, shareGroup} {
			if err := h.db.Create(group).Error; err != nil {
				t.Fatal(err)
			}
		}
		member := h.createUserInGroup("legacy-dir-member", model.RoleSelfService, 0, "", defaultGroup.Id)
		other := h.createUserInGroup("legacy-dir-other", model.RoleSelfService, 0, "", defaultGroup.Id)
		share1 := h.createUserInGroup("legacy-dir-share1", model.RoleSelfService, 0, "", shareGroup.Id)
		share2 := h.createUserInGroup("legacy-dir-share2", model.RoleSelfService, 0, "", shareGroup.Id)
		memberToken, shareToken := h.nativeToken(member), h.nativeToken(share1)
		_, body, _ := h.callNative(memberToken, http.MethodGet, "/api/users?page=1&pageSize=10", "", nil)
		if names := nativeDataNames(t, body); len(names) != 1 || !names[member.Username] {
			t.Fatalf("flag off member users = %v, want self only", names)
		}
		_, body, _ = h.callNative(shareToken, http.MethodGet, "/api/users?page=1&pageSize=10", "", nil)
		if names := nativeDataNames(t, body); len(names) != 2 || !names[share1.Username] || !names[share2.Username] {
			t.Fatalf("flag off share users = %v, want share group only", names)
		}
		_ = other
	})
}
