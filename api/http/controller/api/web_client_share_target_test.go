package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

type webClientShareMustLogin struct {
	value bool
	err   error
}

func (r *webClientShareMustLogin) MustLogin() (bool, error) { return r.value, r.err }

func newWebClientOrgShareFixture(t *testing.T) (*gorm.DB, *model.User, *model.User, *webClientShareMustLogin) {
	t.Helper()
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(
		&model.Organization{}, &model.Group{}, &model.DeviceGroup{}, &model.User{},
		&model.Peer{}, &model.AddressBook{}, &model.ShareRecord{}, &model.AccessPolicy{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	previousDB, previousServices, previousConfig := service.DB, service.AllService, service.Config
	previousGlobalDB, previousGlobalConfig := global.DB, global.Config
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config = previousDB, previousServices, previousConfig
		global.DB, global.Config = previousGlobalDB, previousGlobalConfig
	})
	reader := &webClientShareMustLogin{}
	cfg := &config.Config{App: config.App{OrganizationsEnabled: true}}
	service.Config, global.Config = cfg, *cfg
	service.DB, global.DB = db, db
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		AddressBookService: &service.AddressBookService{},
		PeerService:        &service.PeerService{},
		ShareRecordService: &service.ShareRecordService{},
		AccessService:      &service.AccessService{MustLogin: reader},
	}
	makeOrg := func(name string) (*model.Organization, *model.Group, *model.User) {
		org := &model.Organization{Name: name, Status: model.OrganizationStatusEnabled}
		if err := db.Create(org).Error; err != nil {
			t.Fatal(err)
		}
		group := &model.Group{OrganizationId: org.Id, Name: name + " default", Type: model.GroupTypeDefault}
		if err := db.Create(group).Error; err != nil {
			t.Fatal(err)
		}
		user := &model.User{
			Username: name + "-owner", Role: model.RoleSelfService,
			OrganizationId: org.Id, OrgRole: model.OrgRoleMember,
			GroupId: group.Id, Status: model.COMMON_STATUS_ENABLE,
		}
		if err := db.Create(user).Error; err != nil {
			t.Fatal(err)
		}
		return org, group, user
	}
	_, _, ownerA := makeOrg("share-org-a")
	_, _, ownerB := makeOrg("share-org-b")
	return db, ownerA, ownerB, reader
}

func TestSharedPeerAllowsLiveUnassignedTargetWithOldOrgTombstone(t *testing.T) {
	db, ownerA, ownerB, reader := newWebClientOrgShareFixture(t)
	if err := db.Create(&model.AccessPolicy{
		Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny,
	}).Error; err != nil {
		t.Fatal(err)
	}
	reader.value = false
	const peerID = "share-live-unassigned"

	goneGuid := fmt.Sprintf("%032x", 0x9101)
	liveGuid := fmt.Sprintf("%032x", 0x9102)
	if err := db.Create(&model.Peer{
		Id: peerID, UserId: ownerA.Id, AssignmentState: model.PeerAssignmentStateVerified,
		MatchState: model.PeerMatchStateRegistrationGone, Guid: &goneGuid,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Peer{
		Id: peerID, MatchState: model.PeerMatchStateMatched, Guid: &liveGuid,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.AddressBook{
		Id: peerID, UserId: ownerA.Id, Username: "alice", Hostname: "host-a",
	}).Error; err != nil {
		t.Fatal(err)
	}
	record := &model.ShareRecord{
		UserId: ownerA.Id, PeerId: peerID, Password: "unassigned-share-secret",
		CredentialFormat: model.ShareCredentialPassword, Expire: 0,
	}
	if err := service.AllService.AddressBookService.ShareByWebClient(record); err != nil || record.ShareToken == "" {
		t.Fatalf("unassigned share creation token=%q err=%v", record.ShareToken, err)
	}
	rec, env := callWebClientSharedPeer(t, record.ShareToken)
	if rec.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("unassigned exchange status=%d code=%d message=%q", rec.Code, env.Code, env.Message)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "unassigned-share-secret") || !strings.Contains(body, peerID) {
		t.Fatalf("unassigned exchange omitted peer/credential: %s", body)
	}

	t.Run("deleted-only target remains rejected", func(t *testing.T) {
		const deletedID = "share-deleted-only"
		deletedGuid := fmt.Sprintf("%032x", 0x9103)
		if err := db.Create(&model.Peer{
			Id: deletedID, UserId: ownerA.Id, AssignmentState: model.PeerAssignmentStateVerified,
			MatchState: model.PeerMatchStateRegistrationGone, Guid: &deletedGuid,
		}).Error; err != nil {
			t.Fatal(err)
		}
		creation := &model.ShareRecord{
			UserId: ownerA.Id, PeerId: deletedID, Password: "deleted-secret",
			CredentialFormat: model.ShareCredentialPassword, Expire: 0,
		}
		if err := service.AllService.AddressBookService.ShareByWebClient(creation); !errors.Is(err, service.ErrShareTargetUnavailable) || creation.ShareToken != "" {
			t.Fatalf("deleted-only creation token=%q err=%v, want unavailable", creation.ShareToken, err)
		}
		old := &model.ShareRecord{
			UserId: ownerA.Id, PeerId: deletedID, ShareToken: "deleted-only-token",
			Password: "deleted-secret", CredentialFormat: model.ShareCredentialPassword, Expire: 0,
		}
		if err := service.AllService.ShareRecordService.Create(old); err != nil {
			t.Fatal(err)
		}
		rec, env := callWebClientSharedPeer(t, old.ShareToken)
		if rec.Code != http.StatusOK || env.Code == 0 || string(env.Data) != "null" ||
			strings.Contains(rec.Body.String(), "deleted-secret") || strings.Contains(rec.Body.String(), deletedID) {
			t.Fatalf("deleted-only exchange status=%d code=%d data=%s body=%s, want rejected",
				rec.Code, env.Code, env.Data, rec.Body.String())
		}
	})

	t.Run("foreign live target remains rejected", func(t *testing.T) {
		const foreignID = "share-foreign-live"
		foreignGuid := fmt.Sprintf("%032x", 0x9104)
		if err := db.Create(&model.Peer{
			Id: foreignID, UserId: ownerB.Id, AssignmentState: model.PeerAssignmentStateVerified,
			MatchState: model.PeerMatchStateMatched, Guid: &foreignGuid,
		}).Error; err != nil {
			t.Fatal(err)
		}
		creation := &model.ShareRecord{
			UserId: ownerA.Id, PeerId: foreignID, Password: "foreign-secret",
			CredentialFormat: model.ShareCredentialPassword, Expire: 0,
		}
		if err := service.AllService.AddressBookService.ShareByWebClient(creation); !errors.Is(err, service.ErrShareTargetUnavailable) || creation.ShareToken != "" {
			t.Fatalf("foreign creation token=%q err=%v, want unavailable", creation.ShareToken, err)
		}
		old := &model.ShareRecord{
			UserId: ownerA.Id, PeerId: foreignID, ShareToken: "foreign-live-token",
			Password: "foreign-secret", CredentialFormat: model.ShareCredentialPassword, Expire: 0,
		}
		if err := service.AllService.ShareRecordService.Create(old); err != nil {
			t.Fatal(err)
		}
		rec, env := callWebClientSharedPeer(t, old.ShareToken)
		if rec.Code != http.StatusOK || env.Code == 0 || string(env.Data) != "null" ||
			strings.Contains(rec.Body.String(), "foreign-secret") || strings.Contains(rec.Body.String(), foreignID) {
			t.Fatalf("foreign exchange status=%d code=%d data=%s body=%s, want rejected",
				rec.Code, env.Code, env.Data, rec.Body.String())
		}
	})
}
