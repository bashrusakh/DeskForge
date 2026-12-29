package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func stage4PauseDeploymentCreate(t *testing.T, db *gorm.DB) (<-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	const callbackName = "test:stage4_pause_deployment_create"
	err := db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table != "device_deployments" {
			return
		}
		enteredOnce.Do(func() {
			close(entered)
			<-releaseCh
		})
	})
	if err != nil {
		t.Fatalf("register pause deployment callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Create().Remove(callbackName) })
	return entered, func() { releaseOnce.Do(func() { close(releaseCh) }) }
}

func stage4WaitDeployResult(t *testing.T, ch <-chan DeviceDeployResult, label string) DeviceDeployResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
		return ""
	}
}

type stage4DeployPolicyOutcome struct {
	allow bool
	err   error
}

type stage4DeviceTokenOutcome struct {
	token  *model.DeviceApiToken
	secret string
	err    error
}

func stage4WaitValue[T any](t *testing.T, ch <-chan T, label string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
		var zero T
		return zero
	}
}

func stage4AssertBlocked[T any](t *testing.T, ch <-chan T, label string) {
	t.Helper()
	select {
	case value := <-ch:
		t.Fatalf("%s completed while the lock was held: %+v", label, value)
	case <-time.After(200 * time.Millisecond):
	}
}

func stage4PauseDeviceTokenCreate(t *testing.T, db *gorm.DB) (<-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	const callbackName = "test:stage4_pause_device_token_create"
	err := db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table != "device_api_tokens" {
			return
		}
		enteredOnce.Do(func() {
			close(entered)
			<-releaseCh
		})
	})
	if err != nil {
		t.Fatalf("register pause device token create callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Create().Remove(callbackName) })
	return entered, func() { releaseOnce.Do(func() { close(releaseCh) }) }
}

func stage4PauseUserWrite(t *testing.T, db *gorm.DB, operation string) (<-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	name := "test:stage4_pause_user_" + operation
	callback := func(tx *gorm.DB) {
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table != "users" {
			return
		}
		enteredOnce.Do(func() {
			close(entered)
			<-releaseCh
		})
	}
	var err error
	switch operation {
	case "update":
		err = db.Callback().Update().Before("gorm:update").Register(name, callback)
	case "delete":
		err = db.Callback().Delete().Before("gorm:delete").Register(name, callback)
	default:
		t.Fatalf("unknown user write pause operation %q", operation)
	}
	if err != nil {
		t.Fatalf("register user write pause: %v", err)
	}
	t.Cleanup(func() {
		if operation == "update" {
			_ = db.Callback().Update().Remove(name)
		} else {
			_ = db.Callback().Delete().Remove(name)
		}
	})
	return entered, func() { releaseOnce.Do(func() { close(releaseCh) }) }
}

func stage4PauseOrganizationStatusUpdate(t *testing.T, db *gorm.DB) (<-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	const callbackName = "test:stage4_pause_organization_status_update"
	err := db.Callback().Update().After("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table != "organizations" {
			return
		}
		enteredOnce.Do(func() {
			close(entered)
			<-releaseCh
		})
	})
	if err != nil {
		t.Fatalf("register pause organization status update callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })
	return entered, func() { releaseOnce.Do(func() { close(releaseCh) }) }
}

type stage4BlockingPeerClaimLookup struct {
	lookup *fakePeerClaimLookup
	before func()
}

func (l *stage4BlockingPeerClaimLookup) GetRegistrationById(id string) (*PeerRegistration, error) {
	if l.before != nil {
		l.before()
	}
	return l.lookup.GetRegistrationById(id)
}

func (l *stage4BlockingPeerClaimLookup) GetDeployReceiptByGuid(guid string) (string, error) {
	return l.lookup.GetDeployReceiptByGuid(guid)
}

func stage4PauseCliTokenLock(t *testing.T, db *gorm.DB) (<-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	const callbackName = "test:stage4_pause_cli_token_lock"
	err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Schema == nil || tx.Statement.Schema.Table != "device_api_tokens" {
			return
		}
		if _, ok := tx.Statement.Dest.(*model.DeviceApiToken); !ok {
			return
		}
		if len(tx.Statement.Selects) == 0 {
			return
		}
		_, ordered := tx.Statement.Clauses["ORDER BY"]
		_, locked := tx.Statement.Clauses["FOR"]
		if !ordered && !locked {
			return
		}
		enteredOnce.Do(func() {
			close(entered)
			<-releaseCh
		})
	})
	if err != nil {
		t.Fatalf("register CLI token lock pause: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
	return entered, func() { releaseOnce.Do(func() { close(releaseCh) }) }
}

type stage4CliRaceFixture struct {
	org    *model.Organization
	admin  *model.User
	target *model.User
	token  *model.DeviceApiToken
	peer   *model.Peer
	lookup *fakePeerClaimLookup
}

func newStage4CliRaceFixture(t *testing.T, db *gorm.DB, env *orgUsersServiceEnv, label string, seed byte) *stage4CliRaceFixture {
	t.Helper()
	org := env.createOrg("Stage4 CLI "+label+" org", 0)
	admin := env.createUser("stage4-cli-"+label+"-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	target := env.createUser("stage4-cli-"+label+"-target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	guid := stage4PortabilityGuid(300 + int(seed))
	peer := stage4PortabilityPeer(t, db, "stage4-cli-"+label+"-peer", guid, func(p *model.Peer) {
		p.Uuid = projectionBase64Uuid(seed)
		p.UserId = target.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		peer.Id: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(seed), Status: 1},
	}}
	AllService.PeerService.ClaimLookup = lookup
	token, _, err := AllService.DeviceTokenService.CreateForScope(
		env.scope(org.Id), "stage4-cli-"+label+"-token",
		[]string{model.DeviceTokenScopeDevicesWrite}, 0, admin)
	if err != nil {
		t.Fatalf("create CLI race token: %v", err)
	}
	now := time.Now().Unix()
	if err := db.Create(&model.DeviceDeployment{
		Id: "stage4-cli-" + label + "-deploy", UuidHex: deployUuidHex(seed), PkHex: deployPkHex(seed),
		TokenId: token.Id, OrganizationId: org.Id, ExpiresAt: now + 3600,
	}).Error; err != nil {
		t.Fatalf("seed CLI race deployment: %v", err)
	}
	if err := db.Create(&model.UserToken{
		UserId: target.Id, Token: "stage4-cli-" + label + "-session", ExpiredAt: now + 3600,
	}).Error; err != nil {
		t.Fatalf("seed CLI race user session: %v", err)
	}
	return &stage4CliRaceFixture{org: org, admin: admin, target: target, token: token, peer: peer, lookup: lookup}
}

func (f *stage4CliRaceFixture) assignment(alias string) DeviceCliAssignment {
	return DeviceCliAssignment{
		Id: f.peer.Id, Uuid: f.peer.Uuid,
		UserName:   cliString(f.target.Username),
		DeviceName: cliString(alias),
	}
}

func stage4AssertCliSuccessAudit(t *testing.T, db *gorm.DB, f *stage4CliRaceFixture) {
	t.Helper()
	var audits []model.ServerAudit
	if err := db.Where("action = ?", model.ServerAuditActionDeviceCli).Find(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if len(audits) != 1 || audits[0].Result != model.ServerAuditResultSuccess ||
		audits[0].OrganizationId != f.org.Id ||
		!strings.Contains(audits[0].Context, "cli_result=applied") ||
		!strings.Contains(audits[0].Context, fmt.Sprintf("token_id=%d", f.token.Id)) {
		t.Fatalf("CLI success audits = %+v, want one applied org %d audit", audits, f.org.Id)
	}
}

func stage4AssertCliOrgDenied(t *testing.T, db *gorm.DB, f *stage4CliRaceFixture, result DeviceCliResult) {
	t.Helper()
	assertDeviceCliLines(t, result, []string{"device: assignment failed", "user_name: aborted", "device_name: aborted"})
	saved := loadPeer(t, db, f.peer.RowId)
	if saved.UserId != f.target.Id || saved.AssignmentState != model.PeerAssignmentStateVerified || saved.Alias != "" {
		t.Fatalf("rejected CLI changed peer: %+v", saved)
	}
	var audits []model.ServerAudit
	if err := db.Where("action = ?", model.ServerAuditActionDeviceCli).Find(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if len(audits) != 1 || audits[0].Result != model.ServerAuditResultFailure ||
		audits[0].OrganizationId != f.org.Id || audits[0].ObjectGuid != nil ||
		!strings.Contains(audits[0].Context, "cause=org_denied") ||
		!strings.Contains(audits[0].Context, fmt.Sprintf("token_id=%d", f.token.Id)) {
		t.Fatalf("CLI org-denied audits = %+v, want one bounded failure audit", audits)
	}
}

func stage4AssertCleanupApplied(t *testing.T, db *gorm.DB, f *stage4CliRaceFixture, wantOrgDisabled bool) {
	t.Helper()
	var storedToken model.DeviceApiToken
	if err := db.First(&storedToken, f.token.Id).Error; err != nil || storedToken.RevokedAt == 0 {
		t.Fatalf("token after cleanup = %+v err=%v, want revoked", storedToken, err)
	}
	var deployments int64
	if err := db.Model(&model.DeviceDeployment{}).Where("token_id = ?", f.token.Id).Count(&deployments).Error; err != nil || deployments != 0 {
		t.Fatalf("deployments after cleanup = %d err=%v, want 0", deployments, err)
	}
	if wantOrgDisabled {
		var storedOrg model.Organization
		if err := db.First(&storedOrg, f.org.Id).Error; err != nil || storedOrg.Status != model.OrganizationStatusDisabled {
			t.Fatalf("organization after cleanup = %+v err=%v, want disabled", storedOrg, err)
		}
		var sessions int64
		if err := db.Model(&model.UserToken{}).Where("user_id = ?", f.target.Id).Count(&sessions).Error; err != nil || sessions != 0 {
			t.Fatalf("member sessions after disable = %d err=%v, want 0", sessions, err)
		}
	}
}

func stage4PortabilityEnv(t *testing.T, db *gorm.DB) *orgUsersServiceEnv {
	t.Helper()
	env := newOrgUsersServiceEnv(t, db)
	env.cfg.App.OrganizationsEnabled = true
	global.Config.App.OrganizationsEnabled = true
	AllService.ShareRecordService = &ShareRecordService{}
	AllService.AccessService = &AccessService{}
	AllService.AuditService = &AuditService{}
	AllService.LoginLogService = &LoginLogService{}
	AllService.DeviceTokenService = &DeviceTokenService{}
	AllService.DeviceDeploymentService = &DeviceDeploymentService{}
	return env
}

func stage4PortabilityGuid(n int) string {
	return fmt.Sprintf("%032x", 0x5100+n)
}

func stage4PortabilityPeer(t *testing.T, db *gorm.DB, id, guid string, mutate func(*model.Peer)) *model.Peer {
	t.Helper()
	peer := &model.Peer{
		Id: id, Guid: &guid, MatchState: model.PeerMatchStateMatched,
		HbbsStatus: statusPtr(0), HbbsStatusAt: 100,
	}
	if mutate != nil {
		mutate(peer)
	}
	if err := db.Create(peer).Error; err != nil {
		t.Fatalf("create peer %q: %v", id, err)
	}
	return peer
}

func stage4PortabilityClearModels() []any {
	return []any{
		&model.AuditConn{}, &model.AuditFile{}, &model.LoginLog{},
		&model.UserGroupRule{}, &model.DeviceGroupGrant{},
		&model.AddressBookCollectionRule{}, &model.AddressBook{}, &model.AddressBookCollection{},
		&model.Tag{}, &model.ShareRecord{}, &model.UserToken{}, &model.UserThird{}, &model.MFAChallenge{},
		&model.DeviceDeployment{}, &model.DeviceApiToken{}, &model.AccessPolicy{},
		&model.Peer{}, &model.ServerAudit{}, &model.DeviceGroup{},
		&model.Oauth{}, &model.LicenseActivation{}, &model.License{},
		&model.User{}, &model.Group{}, &model.Organization{},
	}
}

func clearStage4PortabilityRows(db *gorm.DB) error {
	for _, value := range stage4PortabilityClearModels() {
		if err := db.Session(&gorm.Session{AllowGlobalUpdate: true}).
			Where("1 = 1").Delete(value).Error; err != nil {
			return fmt.Errorf("clear %T: %w", value, err)
		}
	}
	return nil
}

func TestStage4CrossEnginePortability(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skipf("%s not configured", spec.env)
			}
			if err := db.AutoMigrate(
				&model.DeviceGroup{}, &model.DeviceDeployment{}, &model.DeviceApiToken{},
				&model.AccessPolicy{}, &model.UserGroupRule{}, &model.ShareRecord{},
				&model.Tag{}, &model.LoginLog{}, &model.AuditConn{}, &model.AuditFile{},
			); err != nil {
				t.Fatalf("migrate stage4 portability tables on %s: %v", spec.name, err)
			}
			if err := clearStage4PortabilityRows(db); err != nil {
				t.Fatalf("clear stage4 portability rows on %s: %v", spec.name, err)
			}
			t.Cleanup(func() {
				if err := clearStage4PortabilityRows(db); err != nil {
					t.Errorf("clear stage4 portability rows on %s: %v", spec.name, err)
				}
			})
			reset := func(t *testing.T) {
				t.Helper()
				if err := clearStage4PortabilityRows(db); err != nil {
					t.Fatalf("clear stage4 portability rows: %v", err)
				}
			}

			t.Run("derived_scoping", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 Scope A", 0)
				orgB := env.createOrg("Stage4 Scope B", 0)
				userA := env.createUser("stage4-scope-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				userB := env.createUser("stage4-scope-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				dgB := &model.DeviceGroup{OrganizationId: orgB.Id, Name: "Stage4 B devices"}
				if err := db.Create(dgB).Error; err != nil {
					t.Fatal(err)
				}
				stage4PortabilityPeer(t, db, "stage4-peer-a", stage4PortabilityGuid(1), func(p *model.Peer) {
					p.UserId = userA.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-peer-b", stage4PortabilityGuid(2), func(p *model.Peer) {
					p.UserId = userB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-peer-group-b", stage4PortabilityGuid(3), func(p *model.Peer) {
					p.GroupId = dgB.Id
				})
				stage4PortabilityPeer(t, db, "stage4-peer-unowned", stage4PortabilityGuid(4), nil)

				scopeA := env.scope(orgA.Id)
				tx, err := PeerScopeQuery(db.Model(&model.Peer{}), scopeA)
				if err != nil {
					t.Fatalf("PeerScopeQuery: %v", err)
				}
				var peers []model.Peer
				if err := tx.Scopes(model.PeerCatalogScope()).Select("peers.*").Find(&peers).Error; err != nil {
					t.Fatalf("scoped peer query: %v", err)
				}
				if len(peers) != 1 || peers[0].Id != "stage4-peer-a" {
					t.Fatalf("PeerScopeQuery org A = %+v, want only stage4-peer-a", peers)
				}
				byUsers, err := AllService.PeerService.ListByUserIdsCheckedInScope(
					scopeA, []uint{userA.Id, userB.Id}, 1, 10)
				if err != nil {
					t.Fatalf("ListByUserIdsCheckedInScope: %v", err)
				}
				if byUsers.Total != 1 || len(byUsers.Peers) != 1 || byUsers.Peers[0].Id != "stage4-peer-a" {
					t.Fatalf("ListByUserIdsCheckedInScope org A = %+v", byUsers)
				}
				listed, err := AllService.PeerService.ListCheckedInScope(scopeA, 1, 10, nil)
				if err != nil {
					t.Fatalf("PeerService.ListCheckedInScope: %v", err)
				}
				if listed.Total != 1 || len(listed.Peers) != 1 || listed.Peers[0].Id != "stage4-peer-a" {
					t.Fatalf("PeerService.ListCheckedInScope org A = %+v", listed)
				}

				colA := &model.AddressBookCollection{UserId: userA.Id, Name: "Stage4 A collection"}
				colB := &model.AddressBookCollection{UserId: userB.Id, Name: "Stage4 B collection"}
				for _, collection := range []*model.AddressBookCollection{colA, colB} {
					if err := db.Create(collection).Error; err != nil {
						t.Fatal(err)
					}
				}
				tx, err = ScopedUserOwnedQuery(
					db.Model(&model.AddressBookCollection{}), scopeA, "address_book_collections")
				if err != nil {
					t.Fatalf("ScopedUserOwnedQuery collections: %v", err)
				}
				var collections []model.AddressBookCollection
				if err := tx.Find(&collections).Error; err != nil {
					t.Fatalf("scoped collections query: %v", err)
				}
				if len(collections) != 1 || collections[0].Id != colA.Id {
					t.Fatalf("ScopedUserOwnedQuery collections org A = %+v, want %d", collections, colA.Id)
				}
				for i, userID := range []uint{userA.Id, userB.Id} {
					share := &model.ShareRecord{
						UserId: userID, PeerId: "stage4-peer", ShareToken: fmt.Sprintf("stage4-share-%d", i),
						Password: "x", CredentialFormat: model.ShareCredentialHash,
					}
					if err := db.Create(share).Error; err != nil {
						t.Fatal(err)
					}
				}
				shares, err := AllService.ShareRecordService.ListCheckedInScope(scopeA, 1, 10, nil)
				if err != nil {
					t.Fatalf("ShareRecordService.ListCheckedInScope: %v", err)
				}
				if shares.Total != 1 || len(shares.ShareRecords) != 1 || shares.ShareRecords[0].UserId != userA.Id {
					t.Fatalf("ShareRecordService.ListCheckedInScope org A = %+v", shares)
				}
			})

			t.Run("web_share_target_policy", func(t *testing.T) {
				reset(t)
				t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
				env := stage4PortabilityEnv(t, db)
				AllService.AccessService.MustLogin = &fakeMustLogin{value: false}
				orgA := env.createOrg("Stage4 Share A", 0)
				orgB := env.createOrg("Stage4 Share B", 0)
				userA := env.createUser("stage4-share-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				userB := env.createUser("stage4-share-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				managed := stage4PortabilityPeer(t, db, "stage4-share-managed", stage4PortabilityGuid(60), func(p *model.Peer) {
					p.UserId = userA.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				foreign := stage4PortabilityPeer(t, db, "stage4-share-foreign", stage4PortabilityGuid(61), func(p *model.Peer) {
					p.UserId = userB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				unassigned := stage4PortabilityPeer(t, db, "stage4-share-unassigned", stage4PortabilityGuid(62), nil)
				if err := db.Create(&model.AccessPolicy{
					Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny,
				}).Error; err != nil {
					t.Fatal(err)
				}
				create := func(peerID string) (*model.ShareRecord, error) {
					record := &model.ShareRecord{
						UserId: userA.Id, PeerId: peerID, Password: "x",
						CredentialFormat: model.ShareCredentialHash, Expire: 0,
					}
					return record, AllService.AddressBookService.ShareByWebClient(record)
				}
				managedShare, err := create(managed.Id)
				if err != nil || AllService.AddressBookService.SharedPeer(managedShare.ShareToken) == nil {
					t.Fatalf("managed share err=%v", err)
				}
				unassignedShare, err := create(unassigned.Id)
				if err != nil || AllService.AddressBookService.SharedPeer(unassignedShare.ShareToken) == nil {
					t.Fatalf("unassigned share err=%v", err)
				}
				if _, err := create(foreign.Id); !errors.Is(err, ErrShareTargetUnavailable) {
					t.Fatalf("foreign share error = %v, want ErrShareTargetUnavailable", err)
				}
				if err := db.Model(&model.AccessPolicy{}).Where("id = ?", model.AccessPolicyID).
					Update("unassigned", model.AccessUnassignedLoggedIn).Error; err != nil {
					t.Fatal(err)
				}
				if _, err := create(unassigned.Id); !errors.Is(err, ErrShareTargetUnavailable) {
					t.Fatalf("logged_in unassigned create = %v, want ErrShareTargetUnavailable", err)
				}
				if got := AllService.AddressBookService.SharedPeer(unassignedShare.ShareToken); got != nil {
					t.Fatalf("logged_in old unassigned share = %+v, want nil", got)
				}
			})

			t.Run("tag_ownership", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				AllService.TagService = &TagService{}
				ownerA := env.createUser("stage4-tag-a", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
				ownerB := env.createUser("stage4-tag-b", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
				colA := &model.AddressBookCollection{UserId: ownerA.Id, Name: "stage4-tag-col-a"}
				colB := &model.AddressBookCollection{UserId: ownerB.Id, Name: "stage4-tag-col-b"}
				for _, collection := range []*model.AddressBookCollection{colA, colB} {
					if err := db.Create(collection).Error; err != nil {
						t.Fatal(err)
					}
				}
				if err := AllService.TagService.Create(&model.Tag{
					UserId: ownerA.Id, CollectionId: colA.Id, Name: "matching",
				}); err != nil {
					t.Fatalf("matching tag create: %v", err)
				}
				for _, tag := range []*model.Tag{
					{UserId: ownerA.Id, CollectionId: colB.Id, Name: "foreign"},
					{UserId: ownerA.Id, CollectionId: colB.Id + 100000, Name: "missing"},
				} {
					if err := AllService.TagService.Create(tag); !errors.Is(err, ErrTagCollectionOwnerInvalid) {
						t.Fatalf("tag create %+v error = %v, want ErrTagCollectionOwnerInvalid", tag, err)
					}
				}
				var stored int64
				if err := db.Model(&model.Tag{}).Where("user_id = ?", ownerA.Id).Count(&stored).Error; err != nil || stored != 1 {
					t.Fatalf("stored tags = %d err=%v, want 1", stored, err)
				}
			})

			t.Run("acl_evaluator", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 ACL A", 0)
				orgB := env.createOrg("Stage4 ACL B", 0)
				subjectGroupA := env.addOrgGroup(orgA.Id, "Stage4 ACL subject A")
				ownerGroupA := env.addOrgGroup(orgA.Id, "Stage4 ACL owner A")
				subjectGroupB := env.addOrgGroup(orgB.Id, "Stage4 ACL subject B")
				ownerGroupB := env.addOrgGroup(orgB.Id, "Stage4 ACL owner B")
				createUser := func(name string, orgID, groupID uint) *model.User {
					t.Helper()
					user := env.createUser(name, model.RoleSelfService, orgID, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
					if err := db.Model(user).Update("group_id", groupID).Error; err != nil {
						t.Fatal(err)
					}
					user.GroupId = groupID
					return user
				}
				subjectA := createUser("stage4-acl-subject-a", orgA.Id, subjectGroupA.Id)
				ownerA := createUser("stage4-acl-owner-a", orgA.Id, ownerGroupA.Id)
				subjectB := createUser("stage4-acl-subject-b", orgB.Id, subjectGroupB.Id)
				ownerB := createUser("stage4-acl-owner-b", orgB.Id, ownerGroupB.Id)
				globalOwner := env.createUser("stage4-acl-global-owner", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				otherGlobal := env.createUser("stage4-acl-other-global", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
				dgA := &model.DeviceGroup{OrganizationId: orgA.Id, Name: "Stage4 ACL A devices"}
				dgB := &model.DeviceGroup{OrganizationId: orgB.Id, Name: "Stage4 ACL B devices"}
				dg0 := &model.DeviceGroup{OrganizationId: 0, Name: "Stage4 ACL zero devices"}
				for _, group := range []*model.DeviceGroup{dgA, dgB, dg0} {
					if err := db.Create(group).Error; err != nil {
						t.Fatal(err)
					}
				}
				if err := db.Create(&model.AccessPolicy{
					Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedLoggedIn,
				}).Error; err != nil {
					t.Fatal(err)
				}
				for _, rule := range []*model.UserGroupRule{
					{FromGroupId: subjectGroupA.Id, ToGroupId: ownerGroupA.Id},
					{FromGroupId: subjectGroupA.Id, ToGroupId: ownerGroupB.Id},
				} {
					if err := db.Create(rule).Error; err != nil {
						t.Fatal(err)
					}
				}
				for _, grant := range []*model.DeviceGroupGrant{
					{DeviceGroupId: dgA.Id, GranteeType: model.GranteeTypeUser, GranteeId: subjectB.Id},
					{DeviceGroupId: dg0.Id, GranteeType: model.GranteeTypeUser, GranteeId: subjectA.Id},
				} {
					if err := db.Create(grant).Error; err != nil {
						t.Fatal(err)
					}
				}
				peerOwnerA := stage4PortabilityPeer(t, db, "stage4-acl-owner-a-peer", stage4PortabilityGuid(21), func(p *model.Peer) {
					p.UserId = ownerA.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				peerOwnerB := stage4PortabilityPeer(t, db, "stage4-acl-owner-b-peer", stage4PortabilityGuid(22), func(p *model.Peer) {
					p.UserId = ownerB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				peerDGA := stage4PortabilityPeer(t, db, "stage4-acl-dg-a-peer", stage4PortabilityGuid(23), func(p *model.Peer) {
					p.GroupId = dgA.Id
				})
				peerDG0 := stage4PortabilityPeer(t, db, "stage4-acl-dg-zero-peer", stage4PortabilityGuid(24), func(p *model.Peer) {
					p.GroupId = dg0.Id
				})
				unassigned := stage4PortabilityPeer(t, db, "stage4-acl-unassigned-peer", stage4PortabilityGuid(25), nil)
				peerGlobalDefault := stage4PortabilityPeer(t, db, "stage4-acl-global-default-peer", stage4PortabilityGuid(26), func(p *model.Peer) {
					p.UserId = globalOwner.Id
					p.GroupId = dgA.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				peerGlobalOther := stage4PortabilityPeer(t, db, "stage4-acl-global-other-peer", stage4PortabilityGuid(27), func(p *model.Peer) {
					p.UserId = globalOwner.Id
					p.GroupId = dgB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				decide := func(peer *model.Peer, operatorID uint, anonymous bool) model.AccessDecision {
					t.Helper()
					decision, err := DecideRegistrationAccess(
						db, *peer.Guid, operatorID, anonymous, model.AccessRoutePunch, "")
					if err != nil {
						t.Fatalf("DecideRegistrationAccess(%s): %v", peer.Id, err)
					}
					return decision
				}
				if got := decide(peerOwnerA, subjectA.Id, false); !got.Allow || got.Reason != model.AccessReasonUserGroupRule {
					t.Fatalf("same-org ACL rule = %+v, want allow user_group_rule", got)
				}
				if got := decide(peerOwnerB, subjectA.Id, false); got.Allow || got.Reason != model.AccessReasonOrganizationDenied {
					t.Fatalf("cross-org manual rule = %+v, want organization_denied", got)
				}
				if got := decide(peerDGA, subjectA.Id, false); got.Allow || got.Reason != model.AccessReasonNoGrant {
					t.Fatalf("manual foreign grant for org A subject = %+v, want no_grant", got)
				}
				if got := decide(peerDGA, subjectB.Id, false); got.Allow || got.Reason != model.AccessReasonOrganizationDenied {
					t.Fatalf("cross-org subject on org A device = %+v, want organization_denied", got)
				}
				if got := decide(peerDG0, subjectA.Id, false); got.Allow || got.Reason != model.AccessReasonOrganizationDenied {
					t.Fatalf("manual grant on org-zero target = %+v, want organization_denied", got)
				}
				if got := decide(peerGlobalDefault, globalOwner.Id, false); !got.Allow || got.Reason != model.AccessReasonOwnDevice {
					t.Fatalf("global staff own device in default org group = %+v, want own_device", got)
				}
				if got := decide(peerGlobalDefault, otherGlobal.Id, false); got.Allow || got.Reason != model.AccessReasonOrganizationDenied {
					t.Fatalf("other global staff on default org group = %+v, want organization_denied", got)
				}
				if got := decide(peerGlobalDefault, subjectA.Id, false); got.Allow || got.Reason != model.AccessReasonOrganizationDenied {
					t.Fatalf("org member on global default org device = %+v, want organization_denied", got)
				}
				if got := decide(peerGlobalOther, globalOwner.Id, false); got.Allow || got.Reason != model.AccessReasonOrganizationDenied {
					t.Fatalf("global staff own device in other org group = %+v, want organization_denied", got)
				}
				if got := decide(unassigned, subjectA.Id, false); !got.Allow || got.Reason != model.AccessReasonUnassignedLoggedIn {
					t.Fatalf("global unassigned logged_in policy = %+v, want allow unassigned_logged_in", got)
				}
				if got := decide(unassigned, 0, true); got.Allow || got.Reason != model.AccessReasonUnassignedLoginRequired {
					t.Fatalf("anonymous unassigned logged_in policy = %+v, want unassigned_login_required", got)
				}
			})

			t.Run("oauth_email", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 OAuth Default", 0)
				orgB := env.createOrg("Stage4 OAuth Other", 0)
				userB := env.createUser("stage4-oauth-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				if err := db.Model(userB).Update("email", "Other.User@Example.COM").Error; err != nil {
					t.Fatal(err)
				}
				userA := env.createUser("Stage4OAuthA", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				if err := db.Model(userA).Update("email", "Default.User@Example.COM").Error; err != nil {
					t.Fatal(err)
				}

				userService := &UserService{}
				if got, err := userService.resolveOauthEmailTarget(db, nil, strings.ToLower("Other.User@Example.COM")); !errors.Is(err, ErrOauthEmailLinkRejected) || got != nil {
					t.Fatalf("cross-org OAuth email resolution = %+v, %v; want ErrOauthEmailLinkRejected", got, err)
				}
				got, err := userService.resolveOauthEmailTarget(db, nil, "default.user@example.com")
				if err != nil || got == nil || got.Id != userA.Id {
					t.Fatalf("default-org OAuth email resolution = %+v, %v; want user %d", got, err, userA.Id)
				}
				synced, err := syncLdapProfileUser(userA.Id, &LdapUser{
					Username: "Stage4OAuthA", Email: "Updated.User@Example.COM",
					FirstName: "Stage4", LastName: "LDAP", Enabled: true,
				}, true)
				if err != nil || synced == nil || synced.Id != userA.Id {
					t.Fatalf("syncLdapProfileUser: user=%+v err=%v", synced, err)
				}
				var stored model.User
				if err := db.First(&stored, userA.Id).Error; err != nil {
					t.Fatal(err)
				}
				if stored.Username != "stage4oautha" || stored.Email != "Updated.User@Example.COM" ||
					stored.Nickname != "Stage4 LDAP" || stored.Role != model.RoleSelfService ||
					stored.Status != model.COMMON_STATUS_ENABLE || stored.OrganizationId != orgA.Id ||
					stored.OrgRole != model.OrgRoleMember {
					t.Fatalf("syncLdapProfileUser stored = %+v, want updated profile with preserved role/status/org", stored)
				}
				if synced.Username != stored.Username || synced.Email != stored.Email || synced.Nickname != stored.Nickname {
					t.Fatalf("syncLdapProfileUser returned = %+v, want stored profile %+v", synced, stored)
				}
				if got, err := userService.resolveOauthEmailTarget(db, nil, "updated.user@example.com"); err != nil || got == nil || got.Id != userA.Id {
					t.Fatalf("updated mixed-case OAuth email resolution = %+v, %v; want user %d", got, err, userA.Id)
				}
			})

			t.Run("oauth_ldap_username_collation", func(t *testing.T) {
				reset(t)
				srv := newFakeLDAPServer(t, false, fakeLDAPUser{
					dn: "uid=Alice,dc=example,dc=com", uid: "Alice", mail: "alice.case@example.com",
					givenName: "Alice", sn: "Collation",
				})
				env := stage4PortabilityEnv(t, db)
				enableOauthTestLDAP(env, srv)
				createOauthTestProvider(t, env)
				defaultOrg := env.createOrg("Stage4 OAuth LDAP Collation", 0)
				local := env.createUser("ALICE", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				if err := db.Model(local).Updates(map[string]any{
					"email": "local.owner@example.com", "password": "local-password-hash",
				}).Error; err != nil {
					t.Fatalf("seed case-variant local account: %v", err)
				}
				beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
				err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
					OpenId: "stage4-oauth-ldap-collation", Username: "oauth-collation",
					Email: "Alice.Case@Example.com", Name: "OAuth Collation", VerifiedEmail: true,
				}, "github")
				if spec.name == "mysql" {
					if !errors.Is(err, ErrLdapLocalAccountConflict) || linked != nil {
						t.Fatalf("MySQL collation LDAP conflict err=%v user=%+v, want ErrLdapLocalAccountConflict", err, linked)
					}
					afterUsers, afterThirds := oauthLDAPCounts(t, env)
					if afterUsers != beforeUsers || afterThirds != beforeThirds ||
						orgUsersCountRows(t, db, &model.UserThird{}, "open_id = ?", "stage4-oauth-ldap-collation") != 0 {
						t.Fatalf("MySQL collation LDAP conflict counts users=%d->%d thirds=%d->%d",
							beforeUsers, afterUsers, beforeThirds, afterThirds)
					}
					var stored model.User
					if err := db.First(&stored, local.Id).Error; err != nil ||
						stored.Username != "ALICE" || stored.Email != "local.owner@example.com" ||
						stored.Password != "local-password-hash" {
						t.Fatalf("MySQL collation LDAP conflict changed local account: %+v err=%v", stored, err)
					}
					return
				}
				if err != nil || linked == nil || linked.Id == local.Id || linked.Username != "alice" ||
					linked.Email != "alice.case@example.com" || linked.Nickname != "Alice Collation" ||
					linked.OrganizationId != defaultOrg.Id {
					t.Fatalf("exact-collation LDAP provisioning err=%v user=%+v local=%d", err, linked, local.Id)
				}
				requireOauthUserThird(t, env, "stage4-oauth-ldap-collation", linked.Id)
				afterUsers, afterThirds := oauthLDAPCounts(t, env)
				if afterUsers != beforeUsers+1 || afterThirds != beforeThirds+1 {
					t.Fatalf("exact-collation LDAP provisioning counts users=%d->%d thirds=%d->%d",
						beforeUsers, afterUsers, beforeThirds, afterThirds)
				}
				var storedLocal model.User
				if err := db.First(&storedLocal, local.Id).Error; err != nil ||
					storedLocal.Username != "ALICE" || storedLocal.Email != "local.owner@example.com" ||
					storedLocal.Password != "local-password-hash" {
					t.Fatalf("exact-collation LDAP provisioning changed local account: %+v err=%v", storedLocal, err)
				}
			})

			t.Run("oauth_ldap_link_collation", func(t *testing.T) {
				reset(t)
				srv := newFakeLDAPServer(t, false, fakeLDAPUser{
					dn: "uid=Alice,dc=example,dc=com", uid: "Alice", mail: "alice.link@example.com",
					givenName: "Alice", sn: "Link",
				})
				env := stage4PortabilityEnv(t, db)
				enableOauthTestLDAP(env, srv)
				env.cfg.Ldap.User.Sync = false
				createOauthTestProvider(t, env)
				defaultOrg := env.createOrg("Stage4 OAuth LDAP Link Collation", 0)
				local := env.createUser("ALICE", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				if err := db.Model(local).Update("email", "alice.link@example.com").Error; err != nil {
					t.Fatalf("seed link-collation local account: %v", err)
				}
				directoryUser, err := AllService.LdapService.GetUserInfoByEmailLdap("alice.link@example.com")
				if err != nil {
					t.Fatalf("load LDAP directory user: %v", err)
				}
				target, err := (&UserService{}).resolveOauthEmailTarget(db, directoryUser, "alice.link@example.com")
				if err != nil || target == nil || target.Id != local.Id {
					t.Fatalf("resolve link-collation candidate err=%v target=%+v want %d", err, target, local.Id)
				}
				if err := db.Model(&model.User{}).Where("id = ?", local.Id).
					Update("password", "local-password-hash").Error; err != nil {
					t.Fatal(err)
				}
				beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
				linked, err := (&UserService{}).linkOauthEmailTarget(
					&model.OauthUser{OpenId: "stage4-oauth-ldap-link-collation", Username: "oauth-link-collation",
						Email: "alice.link@example.com", VerifiedEmail: true},
					"github", "github", "alice.link@example.com", directoryUser, target,
				)
				if spec.name == "mysql" {
					if linked != nil || !errors.Is(err, ErrLdapLocalAccountConflict) {
						t.Fatalf("MySQL collation LDAP link conflict err=%v user=%+v, want ErrLdapLocalAccountConflict", err, linked)
					}
					afterUsers, afterThirds := oauthLDAPCounts(t, env)
					if afterUsers != beforeUsers || afterThirds != beforeThirds ||
						orgUsersCountRows(t, db, &model.UserThird{}, "open_id = ?", "stage4-oauth-ldap-link-collation") != 0 {
						t.Fatalf("MySQL collation LDAP link conflict counts users=%d->%d thirds=%d->%d",
							beforeUsers, afterUsers, beforeThirds, afterThirds)
					}
					return
				}
				if err != nil || linked == nil || linked.Id != local.Id {
					t.Fatalf("exact-collation LDAP link err=%v user=%+v want %d", err, linked, local.Id)
				}
				requireOauthUserThird(t, env, "stage4-oauth-ldap-link-collation", local.Id)
				afterUsers, afterThirds := oauthLDAPCounts(t, env)
				if afterUsers != beforeUsers || afterThirds != beforeThirds+1 {
					t.Fatalf("exact-collation LDAP link counts users=%d->%d thirds=%d->%d",
						beforeUsers, afterUsers, beforeThirds, afterThirds)
				}
			})

			t.Run("audit_scoping", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 Audit A", 0)
				orgB := env.createOrg("Stage4 Audit B", 0)
				userA := env.createUser("stage4-audit-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				userB := env.createUser("stage4-audit-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				dgA := &model.DeviceGroup{OrganizationId: orgA.Id, Name: "Stage4 Audit A devices"}
				if err := db.Create(dgA).Error; err != nil {
					t.Fatal(err)
				}
				guidA := stage4PortabilityGuid(41)
				guidB := stage4PortabilityGuid(42)
				guidGroupA := stage4PortabilityGuid(43)
				stage4PortabilityPeer(t, db, "stage4-audit-reporter-a", guidA, func(p *model.Peer) {
					p.UserId = userA.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-audit-reporter-b", guidB, func(p *model.Peer) {
					p.UserId = userB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-audit-reporter-group-a", guidGroupA, func(p *model.Peer) {
					p.GroupId = dgA.Id
				})
				stage4PortabilityPeer(t, db, "stage4-audit-source-a", stage4PortabilityGuid(44), func(p *model.Peer) {
					p.UserId = userA.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-audit-source-b", stage4PortabilityGuid(45), func(p *model.Peer) {
					p.UserId = userB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-audit-source-group-a", stage4PortabilityGuid(46), func(p *model.Peer) {
					p.GroupId = dgA.Id
				})

				audits := &AuditService{}
				connBy := map[string]*model.AuditConn{}
				connEvents := []struct {
					name, guid, from string
					wantOrg          uint
				}{
					{"same-owner", guidA, "stage4-audit-source-a", orgA.Id},
					{"same-group", guidGroupA, "stage4-audit-source-group-a", orgA.Id},
					{"cross-org", guidA, "stage4-audit-source-b", 0},
					{"unknown-source", guidA, "stage4-audit-missing", 0},
					{"foreign-org", guidB, "stage4-audit-source-b", orgB.Id},
				}
				for i, event := range connEvents {
					guid := event.guid
					row := &model.AuditConn{
						Action: model.AuditActionNew, ConnId: int64(100 + i), PeerId: "stage4-target",
						Uuid: projectionBase64Uuid(byte(0x60 + i)), FromPeer: event.from,
						Nonce: fmt.Sprintf("stage4-conn-%d", i+1), RegistrationGuid: &guid,
						Source: model.AuditSourceClient, OrganizationId: 99999,
					}
					if err := audits.RecordAuditConn(row); err != nil {
						t.Fatalf("RecordAuditConn(%s): %v", event.name, err)
					}
					var stored model.AuditConn
					if err := db.First(&stored, row.Id).Error; err != nil {
						t.Fatal(err)
					}
					if stored.OrganizationId != event.wantOrg {
						t.Fatalf("RecordAuditConn(%s) organization = %d, want %d", event.name, stored.OrganizationId, event.wantOrg)
					}
					connBy[event.name] = &stored
				}
				fileEvents := []struct {
					name, guid, from string
					wantOrg          uint
				}{
					{"same-owner", guidA, "stage4-audit-source-a", orgA.Id},
					{"same-group", guidGroupA, "stage4-audit-source-group-a", orgA.Id},
					{"cross-org", guidA, "stage4-audit-source-b", 0},
					{"unknown-source", guidA, "stage4-audit-missing", 0},
					{"foreign-org", guidB, "stage4-audit-source-b", orgB.Id},
				}
				for i, event := range fileEvents {
					guid := event.guid
					row := &model.AuditFile{
						PeerId: "stage4-target", FromPeer: event.from, Path: "/tmp/stage4-audit",
						Info: "{}", Uuid: "stage4-audit-file", ConnId: int64(200 + i),
						Nonce: fmt.Sprintf("stage4-file-%d", i+1), RegistrationGuid: &guid,
						Source: model.AuditSourceClient, OrganizationId: 99999,
					}
					if err := audits.RecordAuditFile(row); err != nil {
						t.Fatalf("RecordAuditFile(%s): %v", event.name, err)
					}
					var stored model.AuditFile
					if err := db.First(&stored, row.Id).Error; err != nil {
						t.Fatal(err)
					}
					if stored.OrganizationId != event.wantOrg {
						t.Fatalf("RecordAuditFile(%s) organization = %d, want %d", event.name, stored.OrganizationId, event.wantOrg)
					}
				}

				scopeA := env.scope(orgA.Id)
				connList, err := audits.AuditConnListCheckedInScope(scopeA, 1, 20, nil)
				if err != nil || connList.Total != 2 || len(connList.AuditConns) != 2 {
					t.Fatalf("AuditConnListCheckedInScope org A = %+v, err=%v", connList, err)
				}
				for _, row := range connList.AuditConns {
					if row.OrganizationId != orgA.Id {
						t.Fatalf("AuditConnListCheckedInScope org A leaked %+v", row)
					}
				}
				fileList, err := audits.AuditFileListCheckedInScope(scopeA, 1, 20, nil)
				if err != nil || fileList.Total != 2 || len(fileList.AuditFiles) != 2 {
					t.Fatalf("AuditFileListCheckedInScope org A = %+v, err=%v", fileList, err)
				}
				for _, row := range fileList.AuditFiles {
					if row.OrganizationId != orgA.Id {
						t.Fatalf("AuditFileListCheckedInScope org A leaked %+v", row)
					}
				}
				for _, id := range []uint{connBy["foreign-org"].Id, connBy["cross-org"].Id} {
					if err := audits.DeleteAuditConnInScope(scopeA, id); !errors.Is(err, gorm.ErrRecordNotFound) {
						t.Fatalf("DeleteAuditConnInScope(%d) error = %v, want ErrRecordNotFound", id, err)
					}
				}
				if row := audits.ConnInfoById(connBy["foreign-org"].Id); row.Id != connBy["foreign-org"].Id {
					t.Fatal("foreign audit conn delete changed the row")
				}
				if err := audits.DeleteAuditConnInScope(scopeA, connBy["same-owner"].Id); err != nil {
					t.Fatalf("own audit conn delete: %v", err)
				}
				if err := audits.BatchDeleteAuditConnInScope(
					scopeA, []uint{connBy["same-group"].Id, connBy["foreign-org"].Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("mixed audit conn batch delete error = %v, want ErrRecordNotFound", err)
				}
				if row := audits.ConnInfoById(connBy["same-group"].Id); row.Id != connBy["same-group"].Id {
					t.Fatal("mixed audit conn batch deleted an own row")
				}
				if err := audits.BatchDeleteAuditConnInScope(scopeA, []uint{connBy["same-group"].Id}); err != nil {
					t.Fatalf("own audit conn batch delete: %v", err)
				}

				mkLog := func(orgID, userID uint) *model.LoginLog {
					row := &model.LoginLog{
						OrganizationId: orgID, UserId: userID, Client: model.LoginLogClientApp,
						Type: model.LoginLogTypeAccount, Ip: "192.0.2.1",
					}
					if err := db.Create(row).Error; err != nil {
						t.Fatal(err)
					}
					return row
				}
				logA1, logA2 := mkLog(orgA.Id, userA.Id), mkLog(orgA.Id, userA.Id)
				logB, log0 := mkLog(orgB.Id, userB.Id), mkLog(0, 0)
				logins := &LoginLogService{}
				loginList, err := logins.ListCheckedInScope(scopeA, 1, 20, nil)
				if err != nil || loginList.Total != 2 || len(loginList.LoginLogs) != 2 {
					t.Fatalf("LoginLogService.ListCheckedInScope org A = %+v, err=%v", loginList, err)
				}
				for _, row := range loginList.LoginLogs {
					if row.OrganizationId != orgA.Id {
						t.Fatalf("LoginLogService.ListCheckedInScope leaked %+v", row)
					}
				}
				for _, id := range []uint{logB.Id, log0.Id} {
					if _, err := logins.InfoByIdInScope(scopeA, id); !errors.Is(err, gorm.ErrRecordNotFound) {
						t.Fatalf("foreign login InfoByIdInScope(%d) error = %v, want ErrRecordNotFound", id, err)
					}
					if err := logins.DeleteInScope(scopeA, id); !errors.Is(err, gorm.ErrRecordNotFound) {
						t.Fatalf("foreign login DeleteInScope(%d) error = %v, want ErrRecordNotFound", id, err)
					}
				}
				if err := logins.BatchDeleteInScope(scopeA, []uint{logA1.Id, logB.Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("mixed login batch delete error = %v, want ErrRecordNotFound", err)
				}
				var loginRemaining int64
				if err := db.Model(&model.LoginLog{}).Where("id IN ?", []uint{logA1.Id, logB.Id}).Count(&loginRemaining).Error; err != nil || loginRemaining != 2 {
					t.Fatalf("mixed login batch remaining = %d, err=%v, want 2", loginRemaining, err)
				}
				if err := logins.BatchDeleteInScope(scopeA, []uint{logA1.Id, logA2.Id, logA1.Id}); err != nil {
					t.Fatalf("own login batch delete: %v", err)
				}
				if err := db.Model(&model.LoginLog{}).Where("id IN ?", []uint{logA1.Id, logA2.Id}).Count(&loginRemaining).Error; err != nil || loginRemaining != 0 {
					t.Fatalf("own login batch remaining = %d, err=%v, want 0", loginRemaining, err)
				}
			})

			t.Run("deploy_org", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 Deploy A", 0)
				orgB := env.createOrg("Stage4 Deploy B", 0)
				issuer := deviceTokenTestIssuer(t, env)
				tokenA, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgA.Id), "stage4-deploy-a", []string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
				if err != nil {
					t.Fatalf("create org A deploy token: %v", err)
				}
				tokenB, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgB.Id), "stage4-deploy-b", []string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
				if err != nil {
					t.Fatalf("create org B deploy token: %v", err)
				}
				if err := db.Create(&model.AccessPolicy{
					Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny, RequireDeployment: true,
				}).Error; err != nil {
					t.Fatal(err)
				}
				lookup := &fakeDeployLookup{registrations: map[string]PeerRegistration{}}
				const peerID = "stage4-deploy-peer"
				if got := AllService.DeviceDeploymentService.Deploy(
					peerID, deployUuidBase64(0x51), deployPkBase64(0x51), tokenA, lookup); got != DeviceDeployResultOK {
					t.Fatalf("org A Deploy = %q, want OK", got)
				}
				before := loadDeployment(t, db, peerID)
				if before.OrganizationId != orgA.Id || before.TokenId != tokenA.Id ||
					before.UuidHex != deployUuidHex(0x51) || before.ConsumedAt != 0 {
					t.Fatalf("org A deployment = %+v, want org %d token %d", before, orgA.Id, tokenA.Id)
				}
				if got := AllService.DeviceDeploymentService.Deploy(
					peerID, deployUuidBase64(0x52), deployPkBase64(0x52), tokenB, lookup); got != DeviceDeployResultIDTaken {
					t.Fatalf("foreign org Deploy = %q, want ID_TAKEN", got)
				}
				after := loadDeployment(t, db, peerID)
				if after.OrganizationId != orgA.Id || after.TokenId != tokenA.Id ||
					after.UuidHex != before.UuidHex || after.PkHex != before.PkHex ||
					after.ConsumedAt != before.ConsumedAt {
					t.Fatalf("foreign deploy changed row: before %+v after %+v", before, after)
				}
			})

			t.Run("deploy_live_retry_with_expired_bound_token", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 Deploy Expired Binding A", 0)
				orgB := env.createOrg("Stage4 Deploy Expired Binding B", 0)
				issuer := deviceTokenTestIssuer(t, env)
				tokenA, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgA.Id), "stage4-deploy-expired-binding-a",
					[]string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
				if err != nil {
					t.Fatalf("create original deploy token: %v", err)
				}
				tokenB, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgA.Id), "stage4-deploy-expired-binding-b",
					[]string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
				if err != nil {
					t.Fatalf("create same-org retry token: %v", err)
				}
				foreignToken, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgB.Id), "stage4-deploy-expired-binding-foreign",
					[]string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
				if err != nil {
					t.Fatalf("create foreign deploy token: %v", err)
				}
				if err := db.Create(&model.AccessPolicy{
					Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny, RequireDeployment: true,
				}).Error; err != nil {
					t.Fatal(err)
				}
				lookup := &fakeDeployLookup{registrations: map[string]PeerRegistration{}}
				const peerID = "stage4-deploy-expired-binding-peer"
				uuid, pk := deployUuidBase64(0x56), deployPkBase64(0x56)
				if got := AllService.DeviceDeploymentService.Deploy(peerID, uuid, pk, tokenA, lookup); got != DeviceDeployResultOK {
					t.Fatalf("initial deployment = %q, want OK", got)
				}
				before := loadDeployment(t, db, peerID)
				if got := AllService.DeviceDeploymentService.Deploy(peerID, uuid, pk, tokenB, lookup); got != DeviceDeployResultOK {
					t.Fatalf("same-org retry with active bound token = %q, want OK", got)
				}
				afterValidRetry := loadDeployment(t, db, peerID)
				if afterValidRetry.TokenId != tokenA.Id || afterValidRetry.OrganizationId != orgA.Id ||
					afterValidRetry.UuidHex != before.UuidHex || afterValidRetry.PkHex != before.PkHex ||
					afterValidRetry.ExpiresAt != before.ExpiresAt || afterValidRetry.ConsumedAt != before.ConsumedAt {
					t.Fatalf("valid same-org retry changed binding: before %+v after %+v", before, afterValidRetry)
				}

				if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", tokenA.Id).
					Update("expires_at", time.Now().Add(-time.Hour).Unix()).Error; err != nil {
					t.Fatalf("expire original token: %v", err)
				}
				if got := AllService.DeviceDeploymentService.Deploy(peerID, uuid, pk, tokenB, lookup); got != DeviceDeployResultServerError {
					t.Fatalf("same-org retry with expired bound token = %q, want SERVER_ERROR", got)
				}
				afterExpiredRetry := loadDeployment(t, db, peerID)
				if afterExpiredRetry.RowId != before.RowId || afterExpiredRetry.TokenId != tokenA.Id ||
					afterExpiredRetry.OrganizationId != orgA.Id || afterExpiredRetry.UuidHex != before.UuidHex ||
					afterExpiredRetry.PkHex != before.PkHex || afterExpiredRetry.ExpiresAt != before.ExpiresAt ||
					afterExpiredRetry.ConsumedAt != before.ConsumedAt {
					t.Fatalf("expired-token retry changed deployment: before %+v after %+v", before, afterExpiredRetry)
				}
				lastAudit := latestAudit(t, db, model.ServerAuditActionDeviceDeploy)
				wantContext := fmt.Sprintf("token_id=%d deploy_result=SERVER_ERROR", tokenB.Id)
				if lastAudit.OrganizationId != orgA.Id || lastAudit.Result != model.ServerAuditResultFailure ||
					lastAudit.ObjectId != peerID || lastAudit.Context != wantContext {
					t.Fatalf("expired-token retry audit = %+v, want org %d failure %q", lastAudit, orgA.Id, wantContext)
				}
				var successAudits int64
				if err := db.Model(&model.ServerAudit{}).
					Where("action = ? AND result = ?", model.ServerAuditActionDeviceDeploy, model.ServerAuditResultSuccess).
					Count(&successAudits).Error; err != nil || successAudits != 2 {
					t.Fatalf("deploy success audits = %d err=%v, want only the initial and valid retry", successAudits, err)
				}
				if got := AllService.DeviceDeploymentService.Deploy(peerID, uuid, pk, foreignToken, lookup); got != DeviceDeployResultIDTaken {
					t.Fatalf("cross-org retry = %q, want ID_TAKEN", got)
				}
				afterForeignRetry := loadDeployment(t, db, peerID)
				if afterForeignRetry.TokenId != tokenA.Id || afterForeignRetry.OrganizationId != orgA.Id ||
					afterForeignRetry.UuidHex != before.UuidHex || afterForeignRetry.PkHex != before.PkHex ||
					afterForeignRetry.ExpiresAt != before.ExpiresAt || afterForeignRetry.ConsumedAt != before.ConsumedAt {
					t.Fatalf("cross-org retry changed deployment: before %+v after %+v", before, afterForeignRetry)
				}
			})

			t.Run("deploy_revoke_race", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 Deploy Revoke A", 0)
				issuer := deviceTokenTestIssuer(t, env)
				token, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgA.Id), "stage4-deploy-revoke",
					[]string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
				if err != nil {
					t.Fatalf("create deploy token: %v", err)
				}
				seedDeployPolicy(t, db, true)
				lookup := &fakeDeployLookup{}
				const racePeer = "stage4-deploy-revoke-peer"
				entered, release := stage4PauseDeploymentCreate(t, db)
				defer release()
				deployDone := make(chan DeviceDeployResult, 1)
				go func() {
					deployDone <- AllService.DeviceDeploymentService.Deploy(
						racePeer, deployUuidBase64(0x91), deployPkBase64(0x91), token, lookup)
				}()
				waitRaceClosed(t, entered, "deploy insert pause")
				revokeDone := make(chan error, 1)
				go func() {
					revokeDone <- AllService.DeviceTokenService.Revoke(token.Id, nil)
				}()
				assertRaceDidNotComplete(t, revokeDone, "token revoke")
				release()
				if got := stage4WaitDeployResult(t, deployDone, "deploy"); got != DeviceDeployResultOK {
					t.Fatalf("deploy racing revoke = %q, want OK", got)
				}
				if err := waitRaceDone(t, revokeDone, "revoke"); err != nil {
					t.Fatalf("revoke racing deploy: %v", err)
				}
				var stored model.DeviceApiToken
				if err := db.First(&stored, token.Id).Error; err != nil || stored.RevokedAt == 0 {
					t.Fatalf("token after deploy/revoke race = %+v err=%v, want revoked", stored, err)
				}
				var unconsumed int64
				if err := db.Model(&model.DeviceDeployment{}).
					Where("id = ? AND consumed_at = 0", racePeer).Count(&unconsumed).Error; err != nil || unconsumed != 0 {
					t.Fatalf("unconsumed deployments after revoke race = %d err=%v, want 0", unconsumed, err)
				}
				if allow, err := DeployPolicyDecision(context.Background(), db, racePeer,
					deployUuidHex(0x91), deployPkHex(0x91)); err != nil || allow {
					t.Fatalf("deploy policy after revoke race = %v, %v; want deny", allow, err)
				}

				staleToken, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgA.Id), "stage4-deploy-revoke-stale",
					[]string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
				if err != nil {
					t.Fatalf("create stale deploy token: %v", err)
				}
				if err := AllService.DeviceTokenService.Revoke(staleToken.Id, nil); err != nil {
					t.Fatalf("revoke stale deploy token: %v", err)
				}
				const stalePeer = "stage4-deploy-revoke-stale-peer"
				if got := AllService.DeviceDeploymentService.Deploy(
					stalePeer, deployUuidBase64(0x92), deployPkBase64(0x92), staleToken, lookup,
				); got != DeviceDeployResultServerError {
					t.Fatalf("deploy after revoke commit = %q, want SERVER_ERROR", got)
				}
				var staleCount int64
				if err := db.Model(&model.DeviceDeployment{}).Where("id = ?", stalePeer).
					Count(&staleCount).Error; err != nil || staleCount != 0 {
					t.Fatalf("deploy after revoke commit left %d rows err=%v, want 0", staleCount, err)
				}
			})

			t.Run("deploy_organization_disable_race", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 Deploy Disable A", 0)
				admin := env.createUser("stage4-deploy-disable-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				token, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgA.Id), "stage4-deploy-disable",
					[]string{model.DeviceTokenScopeDevicesWrite}, 0, admin)
				if err != nil {
					t.Fatalf("create deploy token: %v", err)
				}
				seedDeployPolicy(t, db, true)
				lookup := &fakeDeployLookup{}
				const racePeer = "stage4-deploy-disable-peer"
				entered, release := stage4PauseDeploymentCreate(t, db)
				defer release()
				deployDone := make(chan DeviceDeployResult, 1)
				go func() {
					deployDone <- AllService.DeviceDeploymentService.Deploy(
						racePeer, deployUuidBase64(0x93), deployPkBase64(0x93), token, lookup)
				}()
				waitRaceClosed(t, entered, "deploy insert pause")
				disableDone := make(chan error, 1)
				go func() {
					_, _, err := DisableOrganizationAudited(db, admin, orgA.Id)
					disableDone <- err
				}()
				assertRaceDidNotComplete(t, disableDone, "organization disable")
				release()
				if got := stage4WaitDeployResult(t, deployDone, "deploy"); got != DeviceDeployResultOK {
					t.Fatalf("deploy racing organization disable = %q, want OK", got)
				}
				if err := waitRaceDone(t, disableDone, "organization disable"); err != nil {
					t.Fatalf("organization disable racing deploy: %v", err)
				}
				var storedOrg model.Organization
				if err := db.First(&storedOrg, orgA.Id).Error; err != nil ||
					storedOrg.Status != model.OrganizationStatusDisabled {
					t.Fatalf("organization after race = %+v err=%v, want disabled", storedOrg, err)
				}
				var stored model.DeviceApiToken
				if err := db.First(&stored, token.Id).Error; err != nil || stored.RevokedAt == 0 {
					t.Fatalf("token after disable race = %+v err=%v, want revoked", stored, err)
				}
				var unconsumed int64
				if err := db.Model(&model.DeviceDeployment{}).
					Where("id = ? AND consumed_at = 0", racePeer).Count(&unconsumed).Error; err != nil || unconsumed != 0 {
					t.Fatalf("unconsumed deployments after disable race = %d err=%v, want 0", unconsumed, err)
				}
				if _, err := UpdateOrganizationAudited(db, admin, OrganizationUpdateInput{
					Id: orgA.Id, Status: intPtr(model.OrganizationStatusEnabled),
				}); err != nil {
					t.Fatalf("re-enable organization: %v", err)
				}
				if allow, err := DeployPolicyDecision(context.Background(), db, racePeer,
					deployUuidHex(0x93), deployPkHex(0x93)); err != nil || allow {
					t.Fatalf("deploy policy after disable race re-enable = %v, %v; want deny", allow, err)
				}
				const stalePeer = "stage4-deploy-disable-stale-peer"
				if got := AllService.DeviceDeploymentService.Deploy(
					stalePeer, deployUuidBase64(0x94), deployPkBase64(0x94), token, lookup,
				); got != DeviceDeployResultServerError {
					t.Fatalf("deploy with disabled-org token after re-enable = %q, want SERVER_ERROR", got)
				}
				var staleCount int64
				if err := db.Model(&model.DeviceDeployment{}).Where("id = ?", stalePeer).
					Count(&staleCount).Error; err != nil || staleCount != 0 {
					t.Fatalf("deploy after disable/re-enable left %d rows err=%v, want 0", staleCount, err)
				}
			})

			t.Run("deploy_existing_registration_token_state", func(t *testing.T) {
				const peerID = "stage4-existing-deploy-peer"
				const deploySeed = byte(0xa5)
				setup := func(t *testing.T) (*model.Organization, *model.DeviceApiToken, *fakeDeployLookup) {
					t.Helper()
					reset(t)
					env := stage4PortabilityEnv(t, db)
					orgA := env.createOrg("Stage4 Existing Deploy A", 0)
					owner := env.createUser("stage4-existing-deploy-owner", model.RoleSelfService,
						orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
					token, _ := orgAccessToken(t, env, orgA.Id, "stage4-existing-deploy-token")
					guid := stage4PortabilityGuid(120)
					stage4PortabilityPeer(t, db, peerID, guid, func(p *model.Peer) {
						p.Uuid = projectionBase64Uuid(deploySeed)
						p.UserId = owner.Id
						p.AssignmentState = model.PeerAssignmentStateVerified
					})
					lookup := &fakeDeployLookup{registrations: map[string]PeerRegistration{
						peerID: {Guid: guid, Id: peerID, Uuid: deployUuidHex(deploySeed), Pk: deployPkHex(deploySeed), Status: 1},
					}}
					return orgA, token, lookup
				}

				deploy := func(token *model.DeviceApiToken, lookup PeerClaimLookup) DeviceDeployResult {
					return AllService.DeviceDeploymentService.Deploy(
						peerID, deployUuidBase64(deploySeed), deployPkBase64(deploySeed), token, lookup)
				}
				assertNoSuccessOrDeployment := func(t *testing.T) {
					t.Helper()
					var audits int64
					if err := db.Model(&model.ServerAudit{}).
						Where("action = ? AND result = ?", model.ServerAuditActionDeviceDeploy, model.ServerAuditResultSuccess).
						Count(&audits).Error; err != nil || audits != 0 {
						t.Fatalf("deploy success audits = %d err=%v, want 0", audits, err)
					}
					if deployments := countDeployments(t, db); deployments != 0 {
						t.Fatalf("deploy rows = %d, want 0", deployments)
					}
				}

				t.Run("active token returns OK with success audit", func(t *testing.T) {
					orgA, token, lookup := setup(t)
					if got := deploy(token, lookup); got != DeviceDeployResultOK {
						t.Fatalf("active existing-registration deploy = %q, want OK", got)
					}
					audit := latestAudit(t, db, model.ServerAuditActionDeviceDeploy)
					wantContext := fmt.Sprintf("token_id=%d deploy_result=OK", token.Id)
					if audit.OrganizationId != orgA.Id || audit.Result != model.ServerAuditResultSuccess || audit.Context != wantContext {
						t.Fatalf("active deploy audit = %+v, want org %d success %q", audit, orgA.Id, wantContext)
					}
					if deployments := countDeployments(t, db); deployments != 0 {
						t.Fatalf("active existing-registration deploy wrote %d rows, want 0", deployments)
					}
				})

				for _, tc := range []struct {
					name   string
					mutate func(t *testing.T, token *model.DeviceApiToken)
				}{
					{"revoked token", func(t *testing.T, token *model.DeviceApiToken) {
						if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", token.Id).Update("revoked_at", time.Now().Unix()).Error; err != nil {
							t.Fatal(err)
						}
					}},
					{"expired token", func(t *testing.T, token *model.DeviceApiToken) {
						if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", token.Id).Update("expires_at", time.Now().Add(-time.Hour).Unix()).Error; err != nil {
							t.Fatal(err)
						}
					}},
					{"missing persisted token", func(t *testing.T, token *model.DeviceApiToken) {
						if err := db.Where("id = ?", token.Id).Delete(&model.DeviceApiToken{}).Error; err != nil {
							t.Fatal(err)
						}
					}},
					{"disabled organization", func(t *testing.T, token *model.DeviceApiToken) {
						if err := db.Model(&model.Organization{}).Where("id = ?", token.OrganizationId).Update("status", model.OrganizationStatusDisabled).Error; err != nil {
							t.Fatal(err)
						}
					}},
				} {
					tc := tc
					t.Run(tc.name, func(t *testing.T) {
						_, token, lookup := setup(t)
						tc.mutate(t, token)
						if got := deploy(token, lookup); got != DeviceDeployResultServerError {
							t.Fatalf("deploy with %s = %q, want SERVER_ERROR", tc.name, got)
						}
						assertNoSuccessOrDeployment(t)
					})
				}

				t.Run("concurrent revoke waits for token lock before success audit", func(t *testing.T) {
					_, token, lookup := setup(t)
					entered, releaseCh := make(chan struct{}), make(chan struct{})
					var enteredOnce, releaseOnce sync.Once
					release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
					defer release()
					const callbackName = "test:stage4_pause_deploy_success_audit"
					err := db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
						audit, ok := tx.Statement.Dest.(*model.ServerAudit)
						if !ok || audit.Action != model.ServerAuditActionDeviceDeploy ||
							audit.Result != model.ServerAuditResultSuccess {
							return
						}
						enteredOnce.Do(func() {
							close(entered)
							<-releaseCh
						})
					})
					if err != nil {
						t.Fatalf("register deploy success audit pause: %v", err)
					}
					t.Cleanup(func() { _ = db.Callback().Create().Remove(callbackName) })
					deployDone := make(chan DeviceDeployResult, 1)
					go func() { deployDone <- deploy(token, lookup) }()
					waitRaceClosed(t, entered, "deploy token lock pause")
					revokeDone := make(chan error, 1)
					go func() { revokeDone <- AllService.DeviceTokenService.Revoke(token.Id, nil) }()
					assertRaceDidNotComplete(t, revokeDone, "token revoke")
					release()
					if got := stage4WaitDeployResult(t, deployDone, "deploy"); got != DeviceDeployResultOK {
						t.Fatalf("deploy racing revoke = %q, want OK", got)
					}
					if err := waitRaceDone(t, revokeDone, "token revoke"); err != nil {
						t.Fatalf("revoke racing deploy: %v", err)
					}
					var stored model.DeviceApiToken
					if err := db.First(&stored, token.Id).Error; err != nil || stored.RevokedAt == 0 {
						t.Fatalf("token after deploy/revoke race = %+v err=%v, want revoked", stored, err)
					}
					if deployments := countDeployments(t, db); deployments != 0 {
						t.Fatalf("deploy/revoke race left %d rows, want 0", deployments)
					}
					var successAudits int64
					if err := db.Model(&model.ServerAudit{}).
						Where("action = ? AND result = ?", model.ServerAuditActionDeviceDeploy, model.ServerAuditResultSuccess).
						Count(&successAudits).Error; err != nil || successAudits != 1 {
						t.Fatalf("deploy/revoke race success audits = %d err=%v, want 1", successAudits, err)
					}
				})

				t.Run("revoke committed before transaction token check fails closed", func(t *testing.T) {
					_, token, lookup := setup(t)
					entered, releaseCh := make(chan struct{}), make(chan struct{})
					lookup.before = func() {
						close(entered)
						<-releaseCh
					}
					released := false
					release := func() {
						if !released {
							released = true
							close(releaseCh)
						}
					}
					defer release()
					deployDone := make(chan DeviceDeployResult, 1)
					go func() { deployDone <- deploy(token, lookup) }()
					waitRaceClosed(t, entered, "deploy lookup pause")
					if err := AllService.DeviceTokenService.Revoke(token.Id, nil); err != nil {
						t.Fatalf("revoke during deploy lookup: %v", err)
					}
					release()
					if got := stage4WaitDeployResult(t, deployDone, "deploy after revoke"); got != DeviceDeployResultServerError {
						t.Fatalf("deploy after revoke commit = %q, want SERVER_ERROR", got)
					}
					assertNoSuccessOrDeployment(t)
				})
			})

			t.Run("deploy_policy_token_state", func(t *testing.T) {
				env := stage4PortabilityEnv(t, db)
				setup := func(t *testing.T, name string) (*model.Organization, *model.DeviceApiToken) {
					t.Helper()
					reset(t)
					org := env.createOrg(name, 0)
					issuer := deviceTokenTestIssuer(t, env)
					token, _, err := AllService.DeviceTokenService.CreateForScope(
						env.scope(org.Id), name+"-token",
						[]string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
					if err != nil {
						t.Fatalf("create policy token %q: %v", name, err)
					}
					seedDeployPolicy(t, db, true)
					return org, token
				}
				seedRow := func(t *testing.T, id string, orgID, tokenID uint) *model.DeviceDeployment {
					t.Helper()
					row := &model.DeviceDeployment{
						Id: id, UuidHex: deployUuidHex(0x61), PkHex: deployPkHex(0x61),
						OrganizationId: orgID, TokenId: tokenID,
						ExpiresAt: time.Now().Add(time.Hour).Unix(),
					}
					if err := db.Create(row).Error; err != nil {
						t.Fatalf("seed policy deployment %q: %v", id, err)
					}
					return row
				}
				consumeAudits := func(t *testing.T) []model.ServerAudit {
					t.Helper()
					var rows []model.ServerAudit
					if err := db.Where("action = ?", model.ServerAuditActionDeviceDeployConsume).
						Order("id asc").Find(&rows).Error; err != nil {
						t.Fatalf("load consume audits: %v", err)
					}
					return rows
				}

				t.Run("active token consumes once with audit", func(t *testing.T) {
					org, token := setup(t, "Stage4 Policy Active")
					row := seedRow(t, "stage4-policy-active", org.Id, token.Id)
					allow, err := DeployPolicyDecision(context.Background(), db, row.Id,
						deployUuidHex(0x61), deployPkHex(0x61))
					if err != nil || !allow {
						t.Fatalf("active token policy = %v, %v; want allow", allow, err)
					}
					stored := loadDeployment(t, db, row.Id)
					if stored.ConsumedAt == 0 {
						t.Fatalf("active policy did not consume: %+v", stored)
					}
					audits := consumeAudits(t)
					if len(audits) != 1 || audits[0].Result != model.ServerAuditResultSuccess ||
						audits[0].OrganizationId != org.Id || audits[0].ObjectId != row.Id ||
						!strings.Contains(audits[0].Context, fmt.Sprintf("token_id=%d", token.Id)) {
						t.Fatalf("active consume audits = %+v", audits)
					}
					if strings.Contains(audits[0].Context, deployUuidHex(0x61)) ||
						strings.Contains(audits[0].Context, deployPkHex(0x61)) {
						t.Fatalf("consume audit leaked tuple material: %+v", audits[0])
					}
					if allow, err := DeployPolicyDecision(context.Background(), db, row.Id,
						deployUuidHex(0x61), deployPkHex(0x61)); err != nil || allow {
						t.Fatalf("second active policy = %v, %v; want deny", allow, err)
					}
					if len(consumeAudits(t)) != 1 {
						t.Fatalf("second policy wrote another consume audit")
					}
				})

				t.Run("internal org0 row without token consumes", func(t *testing.T) {
					reset(t)
					seedDeployPolicy(t, db, true)
					row := seedRow(t, "stage4-policy-internal", 0, 0)
					allow, err := DeployPolicyDecision(context.Background(), db, row.Id,
						deployUuidHex(0x61), deployPkHex(0x61))
					if err != nil || !allow {
						t.Fatalf("internal org0 policy = %v, %v; want allow", allow, err)
					}
					if stored := loadDeployment(t, db, row.Id); stored.ConsumedAt == 0 {
						t.Fatalf("internal org0 policy did not consume: %+v", stored)
					}
					audits := consumeAudits(t)
					if len(audits) != 1 || audits[0].OrganizationId != 0 ||
						!strings.Contains(audits[0].Context, "token_id=0") {
						t.Fatalf("internal org0 consume audits = %+v", audits)
					}
				})

				for _, tc := range []struct {
					name    string
					prepare func(t *testing.T) (rowID string, orgID, tokenID uint)
				}{
					{"expired token", func(t *testing.T) (string, uint, uint) {
						org, token := setup(t, "Stage4 Policy Expired")
						if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", token.Id).
							Update("expires_at", time.Now().Add(-time.Hour).Unix()).Error; err != nil {
							t.Fatal(err)
						}
						return "stage4-policy-expired", org.Id, token.Id
					}},
					{"revoked token", func(t *testing.T) (string, uint, uint) {
						org, token := setup(t, "Stage4 Policy Revoked")
						if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", token.Id).
							Update("revoked_at", time.Now().Unix()).Error; err != nil {
							t.Fatal(err)
						}
						return "stage4-policy-revoked", org.Id, token.Id
					}},
					{"deleted token row", func(t *testing.T) (string, uint, uint) {
						org, token := setup(t, "Stage4 Policy Deleted")
						if err := db.Delete(&model.DeviceApiToken{}, token.Id).Error; err != nil {
							t.Fatal(err)
						}
						return "stage4-policy-deleted", org.Id, token.Id
					}},
					{"missing token row on org0 row", func(t *testing.T) (string, uint, uint) {
						reset(t)
						seedDeployPolicy(t, db, true)
						return "stage4-policy-missing-token", 0, 999999
					}},
					{"disabled organization", func(t *testing.T) (string, uint, uint) {
						org, token := setup(t, "Stage4 Policy Disabled Org")
						if err := db.Model(&model.Organization{}).Where("id = ?", org.Id).
							Update("status", model.OrganizationStatusDisabled).Error; err != nil {
							t.Fatal(err)
						}
						return "stage4-policy-disabled-org", org.Id, token.Id
					}},
					{"token deployment org mismatch", func(t *testing.T) (string, uint, uint) {
						reset(t)
						orgA := env.createOrg("Stage4 Policy Mismatch A", 0)
						orgB := env.createOrg("Stage4 Policy Mismatch B", 0)
						issuer := deviceTokenTestIssuer(t, env)
						tokenB, _, err := AllService.DeviceTokenService.CreateForScope(
							env.scope(orgB.Id), "stage4-policy-mismatch-b",
							[]string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
						if err != nil {
							t.Fatalf("create mismatch token: %v", err)
						}
						seedDeployPolicy(t, db, true)
						return "stage4-policy-mismatch", orgA.Id, tokenB.Id
					}},
					{"org-owned row without token", func(t *testing.T) (string, uint, uint) {
						reset(t)
						org := env.createOrg("Stage4 Policy No Token", 0)
						seedDeployPolicy(t, db, true)
						return "stage4-policy-no-token", org.Id, 0
					}},
				} {
					tc := tc
					t.Run(tc.name, func(t *testing.T) {
						rowID, orgID, tokenID := tc.prepare(t)
						row := seedRow(t, rowID, orgID, tokenID)
						allow, err := DeployPolicyDecision(context.Background(), db, row.Id,
							deployUuidHex(0x61), deployPkHex(0x61))
						if err != nil || allow {
							t.Fatalf("%s policy = %v, %v; want deny nil", tc.name, allow, err)
						}
						if stored := loadDeployment(t, db, row.Id); stored.ConsumedAt != 0 {
							t.Fatalf("%s consumed deployment: %+v", tc.name, stored)
						}
						if audits := consumeAudits(t); len(audits) != 0 {
							t.Fatalf("%s wrote consume audits: %+v", tc.name, audits)
						}
					})
				}
			})

			t.Run("deploy_policy_token_race", func(t *testing.T) {
				env := stage4PortabilityEnv(t, db)

				t.Run("policy consumes before revoke", func(t *testing.T) {
					reset(t)
					org := env.createOrg("Stage4 Policy Race A", 0)
					issuer := deviceTokenTestIssuer(t, env)
					token, _, err := AllService.DeviceTokenService.CreateForScope(
						env.scope(org.Id), "stage4-policy-race-a",
						[]string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
					if err != nil {
						t.Fatalf("create race token: %v", err)
					}
					seedDeployPolicy(t, db, true)
					row := &model.DeviceDeployment{
						Id: "stage4-policy-race-peer", UuidHex: deployUuidHex(0x62), PkHex: deployPkHex(0x62),
						OrganizationId: org.Id, TokenId: token.Id,
						ExpiresAt: time.Now().Add(time.Hour).Unix(),
					}
					if err := db.Create(row).Error; err != nil {
						t.Fatal(err)
					}
					entered := make(chan struct{})
					releaseCh := make(chan struct{})
					var enteredOnce, releaseOnce sync.Once
					release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
					defer release()
					const callbackName = "test:stage4_pause_policy_token_lock"
					err = db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
						table := tx.Statement.Table
						if tx.Statement.Schema != nil {
							table = tx.Statement.Schema.Table
						}
						if table != "device_api_tokens" {
							return
						}
						locked, ok := tx.Statement.Dest.(*model.DeviceApiToken)
						if !ok || locked.Id != token.Id {
							return
						}
						enteredOnce.Do(func() {
							close(entered)
							<-releaseCh
						})
					})
					if err != nil {
						t.Fatalf("register policy token lock pause: %v", err)
					}
					t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

					policyDone := make(chan stage4DeployPolicyOutcome, 1)
					go func() {
						allow, err := DeployPolicyDecision(context.Background(), db, row.Id,
							deployUuidHex(0x62), deployPkHex(0x62))
						policyDone <- stage4DeployPolicyOutcome{allow: allow, err: err}
					}()
					waitRaceClosed(t, entered, "policy token lock pause")
					revokeDone := make(chan error, 1)
					go func() { revokeDone <- AllService.DeviceTokenService.Revoke(token.Id, nil) }()
					assertRaceDidNotComplete(t, revokeDone, "token revoke blocking on policy token lock")
					release()
					outcome := stage4WaitValue(t, policyDone, "deploy policy")
					if outcome.err != nil || !outcome.allow {
						t.Fatalf("policy-first outcome = %+v, want allow", outcome)
					}
					if err := waitRaceDone(t, revokeDone, "token revoke"); err != nil {
						t.Fatalf("revoke after policy commit: %v", err)
					}
					if stored := loadDeployment(t, db, row.Id); stored.ConsumedAt == 0 {
						t.Fatalf("policy-first deployment not consumed: %+v", stored)
					}
					var storedToken model.DeviceApiToken
					if err := db.First(&storedToken, token.Id).Error; err != nil || storedToken.RevokedAt == 0 {
						t.Fatalf("token after policy-first revoke = %+v err=%v", storedToken, err)
					}
					var audits []model.ServerAudit
					if err := db.Where("action = ?", model.ServerAuditActionDeviceDeployConsume).Find(&audits).Error; err != nil ||
						len(audits) != 1 || audits[0].Result != model.ServerAuditResultSuccess ||
						!strings.Contains(audits[0].Context, fmt.Sprintf("token_id=%d", token.Id)) {
						t.Fatalf("policy-first consume audits = %+v err=%v", audits, err)
					}
				})

				t.Run("revoke commits before policy locks token", func(t *testing.T) {
					reset(t)
					org := env.createOrg("Stage4 Policy Race B", 0)
					issuer := deviceTokenTestIssuer(t, env)
					token, _, err := AllService.DeviceTokenService.CreateForScope(
						env.scope(org.Id), "stage4-policy-race-b",
						[]string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
					if err != nil {
						t.Fatalf("create race token: %v", err)
					}
					seedDeployPolicy(t, db, true)
					row := &model.DeviceDeployment{
						Id: "stage4-policy-race-reverse-peer", UuidHex: deployUuidHex(0x63), PkHex: deployPkHex(0x63),
						OrganizationId: org.Id, TokenId: token.Id,
						ExpiresAt: time.Now().Add(time.Hour).Unix(),
					}
					if err := db.Create(row).Error; err != nil {
						t.Fatal(err)
					}
					entered := make(chan struct{})
					releaseCh := make(chan struct{})
					var enteredOnce, releaseOnce sync.Once
					release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
					defer release()
					const callbackName = "test:stage4_pause_revoke_token_update"
					err = db.Callback().Update().After("gorm:update").Register(callbackName, func(tx *gorm.DB) {
						table := tx.Statement.Table
						if tx.Statement.Schema != nil {
							table = tx.Statement.Schema.Table
						}
						if table != "device_api_tokens" {
							return
						}
						enteredOnce.Do(func() {
							close(entered)
							<-releaseCh
						})
					})
					if err != nil {
						t.Fatalf("register revoke token update pause: %v", err)
					}
					t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })

					revokeDone := make(chan error, 1)
					go func() { revokeDone <- AllService.DeviceTokenService.Revoke(token.Id, nil) }()
					waitRaceClosed(t, entered, "revoke token update pause")
					policyDone := make(chan stage4DeployPolicyOutcome, 1)
					go func() {
						allow, err := DeployPolicyDecision(context.Background(), db, row.Id,
							deployUuidHex(0x63), deployPkHex(0x63))
						policyDone <- stage4DeployPolicyOutcome{allow: allow, err: err}
					}()
					stage4AssertBlocked(t, policyDone, "deploy policy blocking on revoked token")
					release()
					if err := waitRaceDone(t, revokeDone, "token revoke"); err != nil {
						t.Fatalf("revoke-before-policy: %v", err)
					}
					outcome := stage4WaitValue(t, policyDone, "deploy policy")
					if outcome.err != nil || outcome.allow {
						t.Fatalf("revoke-first outcome = %+v, want deny nil", outcome)
					}
					var audits int64
					if err := db.Model(&model.ServerAudit{}).
						Where("action = ?", model.ServerAuditActionDeviceDeployConsume).
						Count(&audits).Error; err != nil || audits != 0 {
						t.Fatalf("revoke-first consume audits = %d err=%v, want 0", audits, err)
					}
					var stored model.DeviceDeployment
					if err := db.Where("id = ?", row.Id).Limit(1).Find(&stored).Error; err != nil {
						t.Fatal(err)
					}
					if stored.RowId != 0 && stored.ConsumedAt != 0 {
						t.Fatalf("revoke-first policy consumed deployment: %+v", stored)
					}
				})
			})

			t.Run("device_token_create_disable_race", func(t *testing.T) {
				env := stage4PortabilityEnv(t, db)
				for _, mode := range []struct {
					name     string
					operator bool
				}{
					{"CreateForScope", false},
					{"Create with org operator", true},
				} {
					mode := mode
					createInMode := func(name string, scope Scope, operator *model.User) (*model.DeviceApiToken, string, error) {
						if mode.operator {
							return AllService.DeviceTokenService.Create(
								name, []string{model.DeviceTokenScopeDevicesWrite}, 0, operator)
						}
						return AllService.DeviceTokenService.CreateForScope(
							scope, name, []string{model.DeviceTokenScopeDevicesWrite}, 0, operator)
					}
					t.Run(mode.name, func(t *testing.T) {
						t.Run("create wins", func(t *testing.T) {
							reset(t)
							org := env.createOrg("Stage4 Token Race "+mode.name, 0)
							admin := env.createUser("stage4-token-admin-"+mode.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
							operator := env.createUser("stage4-token-op-"+mode.name, model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
							existing, _, err := AllService.DeviceTokenService.CreateForScope(
								env.scope(org.Id), "stage4-token-existing-"+mode.name,
								[]string{model.DeviceTokenScopeDevicesWrite}, 0, admin)
							if err != nil {
								t.Fatalf("create existing token: %v", err)
							}
							if err := db.Create(&model.DeviceDeployment{
								Id: "stage4-token-deployment-" + mode.name, UuidHex: deployUuidHex(0x71),
								PkHex: deployPkHex(0x71), OrganizationId: org.Id, TokenId: existing.Id,
								ExpiresAt: time.Now().Add(time.Hour).Unix(),
							}).Error; err != nil {
								t.Fatal(err)
							}
							entered, release := stage4PauseDeviceTokenCreate(t, db)
							defer release()
							createDone := make(chan stage4DeviceTokenOutcome, 1)
							go func() {
								token, secret, err := createInMode("stage4-token-new-"+mode.name, env.scope(org.Id), operator)
								createDone <- stage4DeviceTokenOutcome{token: token, secret: secret, err: err}
							}()
							waitRaceClosed(t, entered, "device token insert pause")
							disableDone := make(chan error, 1)
							go func() {
								_, _, err := DisableOrganizationAudited(db, admin, org.Id)
								disableDone <- err
							}()
							assertRaceDidNotComplete(t, disableDone, "organization disable blocking on create org lock")
							release()
							outcome := stage4WaitValue(t, createDone, "device token create")
							if outcome.err != nil || outcome.token == nil || outcome.token.Id == 0 {
								t.Fatalf("create-in-race outcome = %+v", outcome)
							}
							if outcome.token.OrganizationId != org.Id {
								t.Fatalf("create-in-race token org = %d, want %d", outcome.token.OrganizationId, org.Id)
							}
							if err := waitRaceDone(t, disableDone, "organization disable"); err != nil {
								t.Fatalf("organization disable after create commit: %v", err)
							}
							var storedToken model.DeviceApiToken
							if err := db.First(&storedToken, outcome.token.Id).Error; err != nil || storedToken.RevokedAt == 0 {
								t.Fatalf("new token after disable = %+v err=%v, want revoked", storedToken, err)
							}
							var storedExisting model.DeviceApiToken
							if err := db.First(&storedExisting, existing.Id).Error; err != nil || storedExisting.RevokedAt == 0 {
								t.Fatalf("existing token after disable = %+v err=%v, want revoked", storedExisting, err)
							}
							var active int64
							if err := db.Model(&model.DeviceApiToken{}).
								Where("organization_id = ? AND revoked_at = 0", org.Id).Count(&active).Error; err != nil || active != 0 {
								t.Fatalf("active tokens after disable = %d err=%v, want 0", active, err)
							}
							var deployments int64
							if err := db.Model(&model.DeviceDeployment{}).
								Where("organization_id = ?", org.Id).Count(&deployments).Error; err != nil || deployments != 0 {
								t.Fatalf("deployments after disable = %d err=%v, want 0", deployments, err)
							}
							var createAudits []model.ServerAudit
							if err := db.Where("action = ? AND object_id = ?", model.ServerAuditActionDeviceTokenCreate,
								fmt.Sprintf("%d", outcome.token.Id)).Find(&createAudits).Error; err != nil {
								t.Fatal(err)
							}
							if len(createAudits) != 1 || createAudits[0].Result != model.ServerAuditResultSuccess ||
								createAudits[0].OrganizationId != org.Id || createAudits[0].OperatorUserId != operator.Id {
								t.Fatalf("new token create audits = %+v", createAudits)
							}
							var failedCreate int64
							if err := db.Model(&model.ServerAudit{}).
								Where("action = ? AND result <> ?", model.ServerAuditActionDeviceTokenCreate,
									model.ServerAuditResultSuccess).Count(&failedCreate).Error; err != nil || failedCreate != 0 {
								t.Fatalf("failed create audits = %d err=%v, want 0", failedCreate, err)
							}
							if _, err := UpdateOrganizationAudited(db, admin, OrganizationUpdateInput{
								Id: org.Id, Status: intPtr(model.OrganizationStatusEnabled),
							}); err != nil {
								t.Fatalf("re-enable organization: %v", err)
							}
							if _, _, err := AllService.DeviceTokenService.Authenticate(outcome.secret); !errors.Is(err, ErrDeviceTokenRevoked) {
								t.Fatalf("authenticate after re-enable = %v, want ErrDeviceTokenRevoked", err)
							}
						})

						t.Run("disable wins", func(t *testing.T) {
							reset(t)
							org := env.createOrg("Stage4 Token Reverse "+mode.name, 0)
							admin := env.createUser("stage4-token-reverse-admin-"+mode.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
							operator := env.createUser("stage4-token-reverse-op-"+mode.name, model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
							entered, release := stage4PauseOrganizationStatusUpdate(t, db)
							defer release()
							disableDone := make(chan error, 1)
							go func() {
								_, _, err := DisableOrganizationAudited(db, admin, org.Id)
								disableDone <- err
							}()
							waitRaceClosed(t, entered, "organization disable status update pause")
							createDone := make(chan stage4DeviceTokenOutcome, 1)
							go func() {
								token, secret, err := createInMode("stage4-token-blocked-"+mode.name, env.scope(org.Id), operator)
								createDone <- stage4DeviceTokenOutcome{token: token, secret: secret, err: err}
							}()
							stage4AssertBlocked(t, createDone, "device token create blocking on disable org lock")
							release()
							if err := waitRaceDone(t, disableDone, "organization disable"); err != nil {
								t.Fatalf("organization disable first: %v", err)
							}
							outcome := stage4WaitValue(t, createDone, "device token create")
							if !errors.Is(outcome.err, ErrOrgContextDenied) || outcome.token != nil {
								t.Fatalf("disable-first create = %+v, want ErrOrgContextDenied without token", outcome)
							}
							var tokenCount int64
							if err := db.Model(&model.DeviceApiToken{}).
								Where("organization_id = ?", org.Id).Count(&tokenCount).Error; err != nil || tokenCount != 0 {
								t.Fatalf("tokens after disable-first create = %d err=%v, want 0", tokenCount, err)
							}
							var createAudits int64
							if err := db.Model(&model.ServerAudit{}).
								Where("action = ?", model.ServerAuditActionDeviceTokenCreate).
								Count(&createAudits).Error; err != nil || createAudits != 0 {
								t.Fatalf("create audits after disable-first create = %d err=%v, want 0", createAudits, err)
							}
							var storedOrg model.Organization
							if err := db.First(&storedOrg, org.Id).Error; err != nil ||
								storedOrg.Status != model.OrganizationStatusDisabled {
								t.Fatalf("organization after disable-first create = %+v err=%v", storedOrg, err)
							}
						})
					})
				}
			})

			t.Run("device_token_account_races", func(t *testing.T) {
				env := stage4PortabilityEnv(t, db)
				type mutation struct {
					name   string
					kind   string
					apply  func(org *model.Organization, actor, target *model.User) error
					verify func(t *testing.T, target *model.User)
				}
				targetStatus := func(t *testing.T, target *model.User) model.StatusCode {
					t.Helper()
					var stored model.User
					if err := db.First(&stored, target.Id).Error; err != nil {
						t.Fatalf("load target account: %v", err)
					}
					return stored.Status
				}
				targetGone := func(t *testing.T, target *model.User) {
					t.Helper()
					var count int64
					if err := db.Model(&model.User{}).Where("id = ?", target.Id).Count(&count).Error; err != nil || count != 0 {
						t.Fatalf("target account rows = %d err=%v, want deleted", count, err)
					}
				}
				orgRoleMember := model.OrgRoleMember
				orgMutations := []mutation{
					{"disable", "update", func(org *model.Organization, actor, target *model.User) error {
						_, err := UpdateOrgUserStatusAudited(db, actor.Id, env.scope(org.Id), OrgUserStatusInput{
							Id: target.Id, Status: model.COMMON_STATUS_DISABLED,
						})
						return err
					}, func(t *testing.T, target *model.User) {
						if got := targetStatus(t, target); got != model.COMMON_STATUS_DISABLED {
							t.Fatalf("disabled target status = %d", got)
						}
					}},
					{"demote", "update", func(org *model.Organization, actor, target *model.User) error {
						_, err := UpdateOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserUpdateInput{
							Id: target.Id, OrgRole: &orgRoleMember,
						})
						return err
					}, func(t *testing.T, target *model.User) {
						var stored model.User
						if err := db.First(&stored, target.Id).Error; err != nil || stored.OrgRole != model.OrgRoleMember {
							t.Fatalf("demoted target = %+v err=%v, want org_member", stored, err)
						}
					}},
					{"delete", "delete", func(org *model.Organization, actor, target *model.User) error {
						return DeleteOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{
							Id: target.Id, Permanent: true,
						})
					}, targetGone},
				}
				globalMutations := []mutation{
					{"disable", "update", func(_ *model.Organization, _, target *model.User) error {
						return AllService.UserService.UpdateStatus(target.Id, model.COMMON_STATUS_DISABLED)
					}, func(t *testing.T, target *model.User) {
						if got := targetStatus(t, target); got != model.COMMON_STATUS_DISABLED {
							t.Fatalf("disabled target status = %d", got)
						}
					}},
					{"demote", "update", func(_ *model.Organization, _, target *model.User) error {
						u := *target
						u.Role = model.RoleSelfService
						return AllService.UserService.UpdateAdmin(&u, nil, nil, nil)
					}, func(t *testing.T, target *model.User) {
						var stored model.User
						if err := db.First(&stored, target.Id).Error; err != nil || stored.Role != model.RoleSelfService {
							t.Fatalf("demoted target = %+v err=%v, want self-service", stored, err)
						}
					}},
					{"delete", "delete", func(_ *model.Organization, actor, target *model.User) error {
						return AllService.UserService.Delete(target, actor)
					}, targetGone},
				}
				type creationMode struct {
					name      string
					create    func(org *model.Organization, target *model.User, name string) (*model.DeviceApiToken, string, error)
					orgTarget bool
				}
				legacyCreate := creationMode{"Create", func(org *model.Organization, target *model.User, name string) (*model.DeviceApiToken, string, error) {
					return AllService.DeviceTokenService.Create(name, []string{model.DeviceTokenScopeDevicesWrite}, 0, target)
				}, true}
				scopeCreate := creationMode{"CreateForScope", func(org *model.Organization, target *model.User, name string) (*model.DeviceApiToken, string, error) {
					if org == nil {
						return AllService.DeviceTokenService.CreateForScope(
							GlobalScope(), name, []string{model.DeviceTokenScopeDevicesWrite}, 0, target)
					}
					return AllService.DeviceTokenService.CreateForScope(
						env.scope(org.Id), name, []string{model.DeviceTokenScopeDevicesWrite}, 0, target)
				}, true}
				globalCreate := creationMode{"Create global staff", legacyCreate.create, false}
				globalScopeCreate := creationMode{"CreateForScope global", scopeCreate.create, false}
				type scenario struct {
					name     string
					orgBound bool
					create   func(org *model.Organization, target *model.User, name string) (*model.DeviceApiToken, string, error)
					mutation mutation
				}
				scenarios := make([]scenario, 0, 15)
				for _, create := range []creationMode{legacyCreate, scopeCreate} {
					for _, mut := range orgMutations {
						scenarios = append(scenarios, scenario{
							name: "organization " + create.name + " " + mut.name, orgBound: true,
							create: create.create, mutation: mut,
						})
					}
				}
				for _, create := range []creationMode{globalCreate, globalScopeCreate} {
					for _, mut := range globalMutations {
						scenarios = append(scenarios, scenario{
							name: "global " + create.name + " " + mut.name, orgBound: false,
							create: create.create, mutation: mut,
						})
					}
				}
				scenarios = append(scenarios, scenario{
					name: "organization CreateForScope global account disable", orgBound: true,
					create: scopeCreate.create, mutation: globalMutations[0],
				})
				for _, sc := range scenarios {
					sc := sc
					t.Run(sc.name, func(t *testing.T) {
						for _, winner := range []string{"mutation_wins", "create_wins"} {
							winner := winner
							t.Run(winner, func(t *testing.T) {
								reset(t)
								setup := func(t *testing.T) (*model.Organization, *model.User, *model.User) {
									t.Helper()
									if sc.orgBound {
										org := env.createOrg("Stage4 Token Account Race", 0)
										actor := env.createUser("stage4-token-race-actor", model.RoleSelfService,
											org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
										target := env.createUser("stage4-token-race-target", model.RoleSelfService,
											org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
										return org, actor, target
									}
									actor := env.createUser("stage4-token-race-global-actor", model.RoleAdmin,
										0, "", model.COMMON_STATUS_ENABLE)
									target := env.createUser("stage4-token-race-global-target", model.RoleOperator,
										0, "", model.COMMON_STATUS_ENABLE)
									return nil, actor, target
								}
								org, actor, target := setup(t)
								wantOrg := uint(0)
								if sc.orgBound {
									wantOrg = org.Id
								}
								if winner == "mutation_wins" {
									entered, release := stage4PauseUserWrite(t, db, sc.mutation.kind)
									defer release()
									mutateDone := make(chan error, 1)
									go func() {
										mutateDone <- sc.mutation.apply(org, actor, target)
									}()
									waitRaceClosed(t, entered, "account mutation pause")
									createDone := make(chan stage4DeviceTokenOutcome, 1)
									go func() {
										token, secret, err := sc.create(org, target, "stage4-token-race-denied")
										createDone <- stage4DeviceTokenOutcome{token: token, secret: secret, err: err}
									}()
									stage4AssertBlocked(t, createDone, "token create on account mutation")
									release()
									if err := waitRaceDone(t, mutateDone, "account mutation"); err != nil {
										t.Fatalf("account mutation failed: %v", err)
									}
									outcome := stage4WaitValue(t, createDone, "token create")
									if !errors.Is(outcome.err, ErrOrgContextDenied) || outcome.token != nil || outcome.secret != "" {
										t.Fatalf("mutation-first create = %+v, want ErrOrgContextDenied", outcome)
									}
									sc.mutation.verify(t, target)
									var tokenCount, auditCount int64
									if err := db.Model(&model.DeviceApiToken{}).Count(&tokenCount).Error; err != nil || tokenCount != 0 {
										t.Fatalf("mutation-first tokens = %d err=%v, want 0", tokenCount, err)
									}
									if err := db.Model(&model.ServerAudit{}).
										Where("action = ?", model.ServerAuditActionDeviceTokenCreate).
										Count(&auditCount).Error; err != nil || auditCount != 0 {
										t.Fatalf("mutation-first create audits = %d err=%v, want 0", auditCount, err)
									}
									return
								}
								entered, release := stage4PauseDeviceTokenCreate(t, db)
								defer release()
								createDone := make(chan stage4DeviceTokenOutcome, 1)
								go func() {
									token, secret, err := sc.create(org, target, "stage4-token-race-created")
									createDone <- stage4DeviceTokenOutcome{token: token, secret: secret, err: err}
								}()
								waitRaceClosed(t, entered, "device token insert pause")
								mutateDone := make(chan error, 1)
								go func() {
									mutateDone <- sc.mutation.apply(org, actor, target)
								}()
								stage4AssertBlocked(t, mutateDone, "account mutation on token create")
								release()
								outcome := stage4WaitValue(t, createDone, "token create")
								if outcome.err != nil || outcome.token == nil || outcome.token.Id == 0 {
									t.Fatalf("create-first token = %+v", outcome)
								}
								if outcome.token.OrganizationId != wantOrg || outcome.token.CreatedByUserId != target.Id {
									t.Fatalf("create-first token org=%d creator=%d, want %d/%d",
										outcome.token.OrganizationId, outcome.token.CreatedByUserId, wantOrg, target.Id)
								}
								if err := waitRaceDone(t, mutateDone, "account mutation"); err != nil {
									t.Fatalf("account mutation after token commit: %v", err)
								}
								sc.mutation.verify(t, target)
								var stored model.DeviceApiToken
								if err := db.First(&stored, outcome.token.Id).Error; err != nil ||
									stored.CreatedByUserId != target.Id || stored.OrganizationId != wantOrg {
									t.Fatalf("stored token = %+v err=%v", stored, err)
								}
								var audit model.ServerAudit
								if err := db.Where("action = ? AND object_id = ?", model.ServerAuditActionDeviceTokenCreate,
									fmt.Sprint(outcome.token.Id)).First(&audit).Error; err != nil ||
									audit.OrganizationId != wantOrg || audit.OperatorUserId != target.Id ||
									audit.OperatorName != target.Username {
									t.Fatalf("create-first audit = %+v err=%v", audit, err)
								}
							})
						}
					})
				}
			})

			t.Run("cli_audit_boundary", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 CLI Audit A", 0)
				orgB := env.createOrg("Stage4 CLI Audit B", 0)
				userB := env.createUser("stage4-cli-audit-user-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				issuer := deviceTokenTestIssuer(t, env)
				tokenA, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgA.Id), "stage4-cli-audit-a",
					[]string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
				if err != nil {
					t.Fatalf("create CLI audit token: %v", err)
				}
				lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
				AllService.PeerService.ClaimLookup = lookup
				seedPeer := func(id, guid string, seedByte byte, mutate func(*model.Peer)) model.Peer {
					peer := stage4PortabilityPeer(t, db, id, guid, func(p *model.Peer) {
						p.Uuid = projectionBase64Uuid(seedByte)
						if mutate != nil {
							mutate(p)
						}
					})
					lookup.registrations[id] = PeerRegistration{
						Guid: guid, Id: id, Uuid: projectionHexUuid(seedByte), Status: 1,
					}
					return *peer
				}
				foreignGuid := stage4PortabilityGuid(101)
				unownedGuid := stage4PortabilityGuid(102)
				missingGuid := stage4PortabilityGuid(103)
				foreign := seedPeer("stage4-cli-audit-foreign", foreignGuid, 0x71, func(p *model.Peer) {
					p.UserId = userB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				unowned := seedPeer("stage4-cli-audit-unowned", unownedGuid, 0x72, nil)
				const missingID = "stage4-cli-audit-missing"
				lookup.registrations[missingID] = PeerRegistration{
					Guid: missingGuid, Id: missingID, Uuid: projectionHexUuid(0x73), Status: 1,
				}
				foreignBefore := loadPeer(t, db, foreign.RowId)
				unownedBefore := loadPeer(t, db, unowned.RowId)
				wantContext := fmt.Sprintf("token_id=%d cli_result=rejected cause=registration_not_found", tokenA.Id)
				requests := []struct {
					id, uuid string
				}{
					{foreign.Id, foreign.Uuid},
					{unowned.Id, unowned.Uuid},
					{missingID, projectionBase64Uuid(0x73)},
				}
				for _, req := range requests {
					result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
						Id: req.id, Uuid: req.uuid, Note: cliString("denied"),
					}, tokenA.Id)
					assertDeviceCliLines(t, result, []string{"device: registration not found", "note: aborted"})
					audit := latestAudit(t, db, model.ServerAuditActionDeviceCli)
					if audit.OrganizationId != orgA.Id || audit.Result != model.ServerAuditResultFailure ||
						audit.ObjectGuid != nil || audit.ObjectId != req.id || audit.Context != wantContext {
						t.Fatalf("peer boundary audit for %q = %+v, want uniform rejected context %q", req.id, audit, wantContext)
					}
					for _, guid := range []string{foreignGuid, unownedGuid, missingGuid} {
						if strings.Contains(audit.Context, guid) {
							t.Fatalf("audit context leaked peer guid %s: %+v", guid, audit)
						}
					}
				}
				if after := loadPeer(t, db, foreign.RowId); after.UserId != foreignBefore.UserId ||
					after.GroupId != foreignBefore.GroupId ||
					after.AssignmentState != foreignBefore.AssignmentState ||
					after.Alias != foreignBefore.Alias || after.Note != foreignBefore.Note ||
					after.Username != foreignBefore.Username || after.Guid == nil ||
					foreignBefore.Guid == nil || *after.Guid != *foreignBefore.Guid {
					t.Fatalf("foreign peer changed: %+v, before %+v", after, foreignBefore)
				}
				if after := loadPeer(t, db, unowned.RowId); after.UserId != unownedBefore.UserId ||
					after.GroupId != unownedBefore.GroupId ||
					after.AssignmentState != unownedBefore.AssignmentState ||
					after.Alias != unownedBefore.Alias || after.Note != unownedBefore.Note ||
					after.Username != unownedBefore.Username || after.Guid == nil ||
					unownedBefore.Guid == nil || *after.Guid != *unownedBefore.Guid {
					t.Fatalf("unowned peer changed: %+v, before %+v", after, unownedBefore)
				}
				var missingRows int64
				if err := db.Model(&model.Peer{}).Where("id = ?", missingID).Count(&missingRows).Error; err != nil || missingRows != 0 {
					t.Fatalf("missing projection rows = %d err=%v, want 0", missingRows, err)
				}
				listA, err := AllService.ServerAuditService.ListCheckedInScope(
					env.scope(orgA.Id), 1, 20, ServerAuditFilter{Action: model.ServerAuditActionDeviceCli})
				if err != nil || listA.Total != int64(len(requests)) || len(listA.ServerAudits) != len(requests) {
					t.Fatalf("org A device_cli audits = total %d rows %d err=%v, want %d",
						listA.Total, len(listA.ServerAudits), err, len(requests))
				}
				for _, row := range listA.ServerAudits {
					if row.OrganizationId != orgA.Id || row.Result != model.ServerAuditResultFailure ||
						row.ObjectGuid != nil || row.Context != wantContext {
						t.Fatalf("org A scoped device_cli audit = %+v, want uniform rejection", row)
					}
				}
				listB, err := AllService.ServerAuditService.ListCheckedInScope(
					env.scope(orgB.Id), 1, 20, ServerAuditFilter{Action: model.ServerAuditActionDeviceCli})
				if err != nil || listB.Total != 0 || len(listB.ServerAudits) != 0 {
					t.Fatalf("org B scoped device_cli audits = total %d rows %d err=%v, want 0",
						listB.Total, len(listB.ServerAudits), err)
				}
			})

			t.Run("cli_username_collation", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				previousLocalFlag := env.cfg.App.OrganizationsEnabled
				previousGlobalFlag := global.Config.App.OrganizationsEnabled
				t.Cleanup(func() {
					env.cfg.App.OrganizationsEnabled = previousLocalFlag
					global.Config.App.OrganizationsEnabled = previousGlobalFlag
				})
				orgA := env.createOrg("Stage4 CLI Collation A", 0)
				ownerA := env.createUser("stage4-cli-collation-owner", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				mixedUser := &model.User{
					Username: "AliceMixed", Role: model.RoleSelfService, OrganizationId: orgA.Id,
					OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE,
				}
				if err := db.Create(mixedUser).Error; err != nil {
					t.Fatalf("seed mixed-case user: %v", err)
				}
				issuer := deviceTokenTestIssuer(t, env)
				tokenA, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgA.Id), "stage4-cli-collation-a",
					[]string{model.DeviceTokenScopeDevicesWrite}, 0, issuer)
				if err != nil {
					t.Fatalf("create CLI collation token: %v", err)
				}
				lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
				AllService.PeerService.ClaimLookup = lookup
				cases := []struct {
					name      string
					flagOn    bool
					id        string
					seed      byte
					request   string
					wantMatch bool
				}{
					{"flag_off_lowercase", false, "stage4-cli-collation-off-lower", 0x81, "alicemixed", spec.name == "mysql"},
					{"flag_off_exact", false, "stage4-cli-collation-off-exact", 0x82, "AliceMixed", true},
					{"flag_on_lowercase", true, "stage4-cli-collation-on-lower", 0x83, "alicemixed", spec.name == "mysql"},
					{"flag_on_exact", true, "stage4-cli-collation-on-exact", 0x84, "AliceMixed", true},
				}
				for _, tc := range cases {
					guid := stage4PortabilityGuid(200 + int(tc.seed))
					peer := stage4PortabilityPeer(t, db, tc.id, guid, func(p *model.Peer) {
						p.Uuid = projectionBase64Uuid(tc.seed)
						p.UserId = ownerA.Id
						p.AssignmentState = model.PeerAssignmentStateVerified
					})
					lookup.registrations[tc.id] = PeerRegistration{
						Guid: guid, Id: tc.id, Uuid: projectionHexUuid(tc.seed), Status: 1,
					}
					env.cfg.App.OrganizationsEnabled = tc.flagOn
					global.Config.App.OrganizationsEnabled = tc.flagOn
					if got := organizationsFeatureEnabled(); got != tc.flagOn {
						t.Fatalf("%s: organizationsFeatureEnabled() = %v, want %v", tc.name, got, tc.flagOn)
					}
					result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
						Id: tc.id, Uuid: peer.Uuid, UserName: cliString(tc.request), Note: cliString("collation-check"),
					}, tokenA.Id)
					saved := loadPeer(t, db, peer.RowId)
					if tc.wantMatch {
						assertDeviceCliLines(t, result, []string{"user_name: assigned", "note: applied"})
						if saved.UserId != mixedUser.Id ||
							saved.AssignmentState != model.PeerAssignmentStateVerified ||
							saved.Note != "collation-check" {
							t.Fatalf("%s: assignment = %+v, want owner %d and applied note",
								tc.name, saved, mixedUser.Id)
						}
						continue
					}
					assertDeviceCliLines(t, result, []string{"user_name: user not found", "note: aborted"})
					if saved.UserId != ownerA.Id ||
						saved.AssignmentState != model.PeerAssignmentStateVerified ||
						saved.Note != "" {
						t.Fatalf("%s: no-match changed peer: %+v", tc.name, saved)
					}
				}
			})

			t.Run("cli_token_revoke_race", func(t *testing.T) {
				t.Run("cli_commits_before_revoke", func(t *testing.T) {
					reset(t)
					env := stage4PortabilityEnv(t, db)
					f := newStage4CliRaceFixture(t, db, env, "revoke-cli-first", 0x95)
					entered, release := stage4PauseCliTokenLock(t, db)
					defer release()
					cliDone := make(chan DeviceCliResult, 1)
					go func() {
						cliDone <- AllService.PeerService.AssignDeviceCli(
							f.assignment("stage4-cli-revoke-first-renamed"), f.token.Id)
					}()
					waitRaceClosed(t, entered, "CLI token lock pause")
					revokeDone := make(chan error, 1)
					go func() { revokeDone <- AllService.DeviceTokenService.Revoke(f.token.Id, f.admin) }()
					stage4AssertBlocked(t, revokeDone, "token revoke")
					release()
					result := stage4WaitValue(t, cliDone, "CLI assignment")
					assertDeviceCliLines(t, result, []string{"user_name: unchanged", "device_name: applied"})
					if err := stage4WaitValue(t, revokeDone, "token revoke"); err != nil {
						t.Fatalf("token revoke after CLI commit: %v", err)
					}
					saved := loadPeer(t, db, f.peer.RowId)
					if saved.Alias != "stage4-cli-revoke-first-renamed" || saved.UserId != f.target.Id {
						t.Fatalf("peer after CLI/revoke race = %+v", saved)
					}
					stage4AssertCleanupApplied(t, db, f, false)
					stage4AssertCliSuccessAudit(t, db, f)
				})

				t.Run("revoke_commits_before_cli_token_check", func(t *testing.T) {
					reset(t)
					env := stage4PortabilityEnv(t, db)
					f := newStage4CliRaceFixture(t, db, env, "revoke-cleanup-first", 0x96)
					entered := make(chan struct{})
					releaseCh := make(chan struct{})
					var enteredOnce, releaseOnce sync.Once
					release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
					defer release()
					AllService.PeerService.ClaimLookup = &stage4BlockingPeerClaimLookup{
						lookup: f.lookup,
						before: func() {
							enteredOnce.Do(func() {
								close(entered)
								<-releaseCh
							})
						},
					}
					cliDone := make(chan DeviceCliResult, 1)
					go func() {
						cliDone <- AllService.PeerService.AssignDeviceCli(
							f.assignment("stage4-cli-revoke-cleanup-renamed"), f.token.Id)
					}()
					waitRaceClosed(t, entered, "CLI claim lookup pause")
					revokeDone := make(chan error, 1)
					go func() { revokeDone <- AllService.DeviceTokenService.Revoke(f.token.Id, f.admin) }()
					if err := stage4WaitValue(t, revokeDone, "token revoke while CLI paused"); err != nil {
						t.Fatalf("token revoke while CLI paused: %v", err)
					}
					release()
					result := stage4WaitValue(t, cliDone, "CLI assignment")
					stage4AssertCliOrgDenied(t, db, f, result)
					stage4AssertCleanupApplied(t, db, f, false)
				})
			})

			t.Run("cli_organization_disable_race", func(t *testing.T) {
				t.Run("cli_commits_before_disable", func(t *testing.T) {
					reset(t)
					env := stage4PortabilityEnv(t, db)
					f := newStage4CliRaceFixture(t, db, env, "disable-cli-first", 0x97)
					entered, release := stage4PauseCliTokenLock(t, db)
					defer release()
					cliDone := make(chan DeviceCliResult, 1)
					go func() {
						cliDone <- AllService.PeerService.AssignDeviceCli(
							f.assignment("stage4-cli-disable-first-renamed"), f.token.Id)
					}()
					waitRaceClosed(t, entered, "CLI token lock pause")
					disableDone := make(chan error, 1)
					go func() {
						_, _, err := DisableOrganizationAudited(db, f.admin, f.org.Id)
						disableDone <- err
					}()
					stage4AssertBlocked(t, disableDone, "organization disable")
					release()
					result := stage4WaitValue(t, cliDone, "CLI assignment")
					assertDeviceCliLines(t, result, []string{"user_name: unchanged", "device_name: applied"})
					if err := stage4WaitValue(t, disableDone, "organization disable"); err != nil {
						t.Fatalf("organization disable after CLI commit: %v", err)
					}
					saved := loadPeer(t, db, f.peer.RowId)
					if saved.Alias != "stage4-cli-disable-first-renamed" || saved.UserId != f.target.Id {
						t.Fatalf("peer after CLI/disable race = %+v", saved)
					}
					stage4AssertCleanupApplied(t, db, f, true)
					stage4AssertCliSuccessAudit(t, db, f)
				})

				t.Run("disable_commits_before_cli_token_check", func(t *testing.T) {
					reset(t)
					env := stage4PortabilityEnv(t, db)
					f := newStage4CliRaceFixture(t, db, env, "disable-cleanup-first", 0x98)
					entered := make(chan struct{})
					releaseCh := make(chan struct{})
					var enteredOnce, releaseOnce sync.Once
					release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
					defer release()
					AllService.PeerService.ClaimLookup = &stage4BlockingPeerClaimLookup{
						lookup: f.lookup,
						before: func() {
							enteredOnce.Do(func() {
								close(entered)
								<-releaseCh
							})
						},
					}
					cliDone := make(chan DeviceCliResult, 1)
					go func() {
						cliDone <- AllService.PeerService.AssignDeviceCli(
							f.assignment("stage4-cli-disable-cleanup-renamed"), f.token.Id)
					}()
					waitRaceClosed(t, entered, "CLI claim lookup pause")
					disableDone := make(chan error, 1)
					go func() {
						_, _, err := DisableOrganizationAudited(db, f.admin, f.org.Id)
						disableDone <- err
					}()
					if err := stage4WaitValue(t, disableDone, "organization disable while CLI paused"); err != nil {
						t.Fatalf("organization disable while CLI paused: %v", err)
					}
					release()
					result := stage4WaitValue(t, cliDone, "CLI assignment")
					stage4AssertCliOrgDenied(t, db, f, result)
					stage4AssertCleanupApplied(t, db, f, true)
				})
			})
		})
	}
}
