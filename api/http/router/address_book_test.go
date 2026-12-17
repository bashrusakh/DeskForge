package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/spf13/viper"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/jwt"
	apilogger "rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func TestModernAddressBooksWithObsoleteConfiguration(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	viper.Reset()
	t.Cleanup(viper.Reset)
	t.Setenv("RUSTDESK_API_RUSTDESK_PERSONAL", "0")
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("rustdesk:\n  personal: 0\napp:\n  token-expire: 1h\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var cfg config.Config
	config.Init(&cfg, path)
	if cfg.App.TokenExpire != time.Hour {
		t.Fatalf("configuration did not load: %v", cfg.App.TokenExpire)
	}

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "address-books.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}, &model.AddressBook{}, &model.Tag{}); err != nil {
		t.Fatal(err)
	}
	create := func(value any) {
		t.Helper()
		if err := db.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	owner := &model.User{Username: "owner", GroupId: 1, Status: model.COMMON_STATUS_ENABLE}
	reader := &model.User{Username: "reader", GroupId: 2, Status: model.COMMON_STATUS_ENABLE}
	create(owner)
	create(reader)
	shared := &model.AddressBookCollection{UserId: owner.Id, Name: "shared"}
	create(shared)
	create(&model.AddressBookCollectionRule{
		UserId: owner.Id, CollectionId: shared.Id, ToId: reader.Id,
		Type: model.ShareAddressBookRuleTypePersonal, Rule: model.ShareAddressBookRuleRuleRead,
	})
	for _, cid := range []uint{0, shared.Id} {
		entry := &model.AddressBook{UserId: owner.Id, CollectionId: cid, Id: "same-peer", Alias: "original", Tags: custom_types.AutoJson([]byte("[]"))}
		if cid == 0 {
			entry.Hash, err = utils.EncryptSecretValue("personal-protocol-hash")
		} else {
			entry.Password, err = utils.EncryptSecretValue("shared-protocol-password")
		}
		if err != nil {
			t.Fatal(err)
		}
		create(entry)
		create(&model.Tag{UserId: owner.Id, CollectionId: cid, Name: "original", Color: 42})
	}

	oldDB, oldServices, oldConfig, oldJWT := service.DB, service.AllService, service.Config, service.Jwt
	oldGlobalConfig, oldGlobalJWT, oldLogger, oldLocalizer := global.Config, global.Jwt, global.Logger, global.Localizer
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Jwt = oldDB, oldServices, oldConfig, oldJWT
		global.Config, global.Jwt, global.Logger, global.Localizer = oldGlobalConfig, oldGlobalJWT, oldLogger, oldLocalizer
	})
	global.Config = cfg
	global.Jwt = jwt.NewJwt("address-book-route-test", time.Hour)
	global.Logger = apilogger.Discard()
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NoAccess", Other: "No access"},
		&i18n.Message{ID: "ParamsError", Other: "Invalid parameters"},
	); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	service.DB, service.Config, service.Jwt = db, &global.Config, global.Jwt
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		AddressBookService: &service.AddressBookService{},
		TagService:         &service.TagService{},
	}
	token := func(user *model.User) string {
		t.Helper()
		value := global.Jwt.GenerateToken(user.Id)
		create(&model.UserToken{UserId: user.Id, Token: value, ExpiredAt: time.Now().Add(time.Hour).Unix()})
		return value
	}
	ownerToken, readerToken := token(owner), token(reader)
	// ApiInit loads the production templates using a path relative to api/.
	t.Chdir("../..")
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	ApiInit(engine)
	call := func(method, path, body, token string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		engine.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	personalGUID := fmt.Sprintf("%d-%d-0", owner.GroupId, owner.Id)
	sharedGUID := fmt.Sprintf("%d-%d-%d", owner.GroupId, owner.Id, shared.Id)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		call(method, "/api/ab", `{"data":"{\"peers\":[],\"tags\":[],\"tag_colors\":\"{}\"}"}`, ownerToken, http.StatusNotFound)
	}
	call(http.MethodPost, "/api/ab/personal", "", "", http.StatusUnauthorized)
	var personal struct {
		Guid string `json:"guid"`
		Name string `json:"name"`
		Rule int    `json:"rule"`
	}
	if err := json.Unmarshal([]byte(call(http.MethodPost, "/api/ab/personal", "", ownerToken, http.StatusOK)), &personal); err != nil {
		t.Fatal(err)
	}
	if personal.Guid != personalGUID || personal.Name != owner.Username || personal.Rule != 3 {
		t.Fatalf("unexpected personal profile: %+v", personal)
	}
	call(http.MethodPost, "/api/ab/settings", "", ownerToken, http.StatusOK)
	if body := call(http.MethodPost, "/api/ab/shared/profiles", "", readerToken, http.StatusOK); !strings.Contains(body, sharedGUID) {
		t.Fatalf("shared profile missing: %s", body)
	}
	// The rejected snapshot must leave both pre-existing copies and tags intact.
	for _, cid := range []uint{0, shared.Id} {
		var peers []model.AddressBook
		var tags []model.Tag
		if err := db.Where("user_id = ? AND collection_id = ?", owner.Id, cid).Find(&peers).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Where("user_id = ? AND collection_id = ?", owner.Id, cid).Find(&tags).Error; err != nil {
			t.Fatal(err)
		}
		if len(peers) != 1 || peers[0].Id != "same-peer" || peers[0].Alias != "original" || len(tags) != 1 || tags[0].Name != "original" || tags[0].Color != 42 {
			t.Fatalf("stored data changed in collection %d", cid)
		}
	}
	for _, guid := range []string{personalGUID, sharedGUID} {
		if body := call(http.MethodPost, "/api/ab/peers?ab="+guid, "", ownerToken, http.StatusOK); !strings.Contains(body, "same-peer") {
			t.Fatalf("existing peer missing: %s", body)
		}
		call(http.MethodPost, "/api/ab/peer/add/"+guid, `{"id":"new-peer","platform":"Linux","username":"user","hostname":"host","tags":[]}`, ownerToken, http.StatusOK)
		call(http.MethodPut, "/api/ab/peer/update/"+guid, `{"id":"new-peer","alias":"changed"}`, ownerToken, http.StatusOK)
		if body := call(http.MethodPost, "/api/ab/peers?ab="+guid, "", ownerToken, http.StatusOK); !strings.Contains(body, "changed") {
			t.Fatalf("updated peer missing: %s", body)
		}
		call(http.MethodPost, "/api/ab/tag/add/"+guid, `{"name":"new-tag","color":12}`, ownerToken, http.StatusOK)
		call(http.MethodPut, "/api/ab/tag/rename/"+guid, `{"old":"new-tag","new":"renamed"}`, ownerToken, http.StatusOK)
		call(http.MethodPut, "/api/ab/tag/update/"+guid, `{"name":"renamed","color":34}`, ownerToken, http.StatusOK)
		if body := call(http.MethodPost, "/api/ab/tags/"+guid, "", ownerToken, http.StatusOK); !strings.Contains(body, "renamed") {
			t.Fatalf("updated tag missing: %s", body)
		}
		call(http.MethodDelete, "/api/ab/tag/"+guid, `["renamed"]`, ownerToken, http.StatusOK)
		call(http.MethodDelete, "/api/ab/peer/"+guid, `["new-peer"]`, ownerToken, http.StatusOK)
	}
	personalPeers := call(http.MethodPost, "/api/ab/peers?ab="+personalGUID, "", ownerToken, http.StatusOK)
	if !strings.Contains(personalPeers, `"hash":"personal-protocol-hash"`) || strings.Contains(personalPeers, "enc:v1:") || strings.Contains(personalPeers, "shared-protocol-password") {
		t.Fatal("personal credential handoff is not preserved")
	}
	sharedPeers := call(http.MethodPost, "/api/ab/peers?ab="+sharedGUID, "", readerToken, http.StatusOK)
	if !strings.Contains(sharedPeers, `"password":"shared-protocol-password"`) || strings.Contains(sharedPeers, "enc:v1:") || strings.Contains(sharedPeers, "personal-protocol-hash") {
		t.Fatal("shared credential handoff is not preserved")
	}
	call(http.MethodPut, "/api/ab/peer/update/"+personalGUID, `{"id":"same-peer","hash":42}`, ownerToken, http.StatusBadRequest)
	call(http.MethodPut, "/api/ab/peer/update/"+personalGUID, `{"id":42}`, ownerToken, http.StatusBadRequest)
	t.Setenv(utils.SecretEncryptionKeyEnv, "wrong-key")
	call(http.MethodPost, "/api/ab/peers?ab="+sharedGUID, "", readerToken, http.StatusInternalServerError)
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	call(http.MethodPost, "/api/ab/tags/"+sharedGUID, "", readerToken, http.StatusOK)
	call(http.MethodPost, "/api/ab/peers?ab="+personalGUID, "", readerToken, http.StatusBadRequest)
	call(http.MethodPut, "/api/ab/peer/update/"+sharedGUID, `{"id":"same-peer","alias":"forbidden"}`, readerToken, http.StatusBadRequest)
	call(http.MethodDelete, "/api/ab/tag/"+sharedGUID, `["original"]`, readerToken, http.StatusBadRequest)
	for _, cid := range []uint{0, shared.Id} {
		var peers []model.AddressBook
		var tags []model.Tag
		if err := db.Where("user_id = ? AND collection_id = ?", owner.Id, cid).Find(&peers).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Where("user_id = ? AND collection_id = ?", owner.Id, cid).Find(&tags).Error; err != nil {
			t.Fatal(err)
		}
		if len(peers) != 1 || peers[0].Id != "same-peer" || peers[0].Alias != "original" || len(tags) != 1 || tags[0].Name != "original" || tags[0].Color != 42 {
			t.Fatalf("modern operations changed unrelated data in collection %d", cid)
		}
	}
}
