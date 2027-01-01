package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

// The drill archive contains every test secret below, including the server
// private key material and MFA state; values are synthetic test fixtures and
// must never appear in restore stdout or restore.log.
const (
	drillAppVersion          = "v1.2.3"
	drillAppCommit           = "abcdef0"
	drillArchivePassword     = "stage6-drill-archive-password"
	drillSecretEncryptionKey = "stage6-drill-secret-encryption-key"
	drillPublicKey           = "AwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwM="
	drillPrivateKey          = "stage6-drill-private-key-material"
	drillFutureExpiry        = int64(4102444800)
	drillPastExpiry          = int64(1000000000)
	drillAuthA               = int64(1700000000)
	drillAuthB               = int64(1700000001)
	drillMFAPlainA           = "JBSWY3DPEHPK3PXP"
	drillMFAPlainB           = "KRSXG5CTMVRXEZLU"
	drillMFALastStepA        = int64(60000001)
	drillMFALastStepB        = int64(60000002)
	drillMFAFailuresA        = 3
	drillMFAFailuresB        = 1
	drillMFABlockedUntilA    = int64(1893456000)
	drillMFABlockedUntilB    = int64(1893456001)
	drillGuidAPeer1          = "11111111111111111111111111111111"
	drillGuidAPeer2          = "22222222222222222222222222222222"
	drillGuidBPeer           = "33333333333333333333333333333333"
	drillGuidOrg0Peer        = "44444444444444444444444444444444"
	drillOrgBTokenRevokedAt  = int64(1700000100)
	drillOrgAConsumedAt      = int64(1700000005)
	drillOrgBConsumedAt      = int64(1700000200)
	drillDeploymentExpiresAt = int64(1700000000)
)

type orgDrillFixture struct {
	marker                   string
	defaultOrgID             uint
	defaultGroupID           uint
	defaultShareGroupID      uint
	globalAdminID            uint
	globalOperatorID         uint
	globalAuditorID          uint
	orgA                     uint
	orgB                     uint
	orgAGroup                uint
	orgAShareGroup           uint
	orgAExtraGroup           uint
	orgBGroup                uint
	orgBShareGroup           uint
	orgAAdmin                uint
	orgAMember               uint
	orgAOperator             uint
	orgAAuditor              uint
	orgBAdmin                uint
	orgBMember               uint
	orgALaptopGroup          uint
	orgAServerGroup          uint
	orgBDeviceGroup          uint
	orgAAdminToken           string
	orgAMemberExpiredToken   string
	orgADeletedToken         string
	orgBAdminToken           string
	orgBMemberExpiredToken   string
	orgAChallengeDigest      string
	orgAChallengeFingerprint string
	orgADeviceToken          uint
	orgBDeviceToken          uint
	orgAPeer1                string
	orgAPeer2                string
	orgBPeer                 string
	org0Peer                 string
	orgACollectionID         uint
	orgAAdminMFASecret       string
	orgAAdminMFARecovery     string
	orgBAdminMFASecret       string
	orgBAdminMFARecovery     string
	orgAABPassword           string
	orgAABHash               string
	orgASharePassword        string
	orgBABPassword           string
	orgBSharePassword        string
}

func drillConfigContent() string {
	return "gorm:\n  type: sqlite\napp:\n  organizations-enabled: true\n"
}

func drillDeploymentEnv() string {
	return "STAGE6_DRILL_DEPLOY=1\nSECRET_ENCRYPTION_KEY=" + drillSecretEncryptionKey + "\n"
}

func drillWriteFile(t *testing.T, name, content string, mode os.FileMode) {
	t.Helper()
	mustNoError(t, os.MkdirAll(filepath.Dir(name), 0o700))
	mustNoError(t, os.WriteFile(name, []byte(content), mode))
}

func drillBackupPaths(base string) service.BackupPaths {
	apiData := filepath.Join(base, "api-data")
	nativeData := filepath.Join(base, "native-data")
	resources := filepath.Join(base, "resources")
	return service.BackupPaths{
		APIDataDir:          apiData,
		APIDBPath:           filepath.Join(apiData, "rustdeskapi.db"),
		NativeDataDir:       nativeData,
		NativeDBPath:        filepath.Join(nativeData, "db_v2.sqlite3"),
		UploadsDir:          filepath.Join(resources, "public", "upload"),
		ArtifactsDir:        filepath.Join(base, "rdgen-data"),
		ArtifactStorageType: config.StorageTypeLocal,
		DeploymentDir:       filepath.Join(base, "deployment"),
		ConfigFile:          filepath.Join(base, "config.yaml"),
		PublicKeyFile:       filepath.Join(nativeData, "id_ed25519.pub"),
		PrivateKeyFile:      filepath.Join(nativeData, "id_ed25519"),
		LoggerPath:          filepath.Join(apiData, "log", "api.log"),
		DatabaseEngine:      config.TypeSqlite,
	}
}

func prepareDrillSourceLayout(t *testing.T, paths service.BackupPaths) {
	t.Helper()
	for _, dir := range []string{
		paths.APIDataDir, paths.NativeDataDir, paths.UploadsDir,
		paths.ArtifactsDir, paths.DeploymentDir,
	} {
		mustNoError(t, os.MkdirAll(dir, 0o700))
	}
	drillWriteFile(t, paths.PrivateKeyFile, drillPrivateKey, 0o600)
	drillWriteFile(t, paths.PublicKeyFile, drillPublicKey, 0o644)
	drillWriteFile(t, filepath.Join(paths.APIDataDir, "note.txt"), "api-drill-note", 0o644)
	drillWriteFile(t, paths.LoggerPath, "excluded-drill-log-line", 0o640)
	drillWriteFile(t, filepath.Join(paths.UploadsDir, "logo.png"), "drill-upload", 0o644)
	drillWriteFile(t, filepath.Join(paths.ArtifactsDir, "output", "1", "build.zip"), "drill-artifact", 0o644)
	drillWriteFile(t, paths.ConfigFile, drillConfigContent(), 0o600)
	drillWriteFile(t, filepath.Join(paths.DeploymentDir, ".env"), drillDeploymentEnv(), 0o600)
	drillWriteFile(t, filepath.Join(paths.DeploymentDir, "compose.yaml"), "services: {}\n", 0o644)

	nativeDB, err := gorm.Open(sqlite.Open(paths.NativeDBPath), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	mustNoError(t, err)
	mustNoError(t, nativeDB.Exec("CREATE TABLE peer (value TEXT)").Error)
	mustNoError(t, nativeDB.Exec("INSERT INTO peer (value) VALUES ('native-drill')").Error)
	nativeSQL, err := nativeDB.DB()
	mustNoError(t, err)
	mustNoError(t, nativeSQL.Close())
}

func prepareCleanDrillDestination(t *testing.T, paths service.BackupPaths) {
	t.Helper()
	for _, dir := range []string{
		paths.APIDataDir, paths.NativeDataDir, paths.UploadsDir,
		paths.ArtifactsDir, paths.DeploymentDir,
	} {
		mustNoError(t, os.MkdirAll(dir, 0o700))
	}
}

func openDrillSQLite(t *testing.T, path string) (*gorm.DB, *sql.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{
		Logger:                                   gormlogger.Default.LogMode(gormlogger.Silent),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	mustNoError(t, err)
	sqlDB, err := db.DB()
	mustNoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	return db, sqlDB
}

func useDrillGlobals(t *testing.T, db *gorm.DB, organizationsEnabled bool) {
	t.Helper()
	previousGlobalDB := global.DB
	previousGlobalLogger := global.Logger
	previousGlobalType := global.Config.Gorm.Type
	previousGlobalOrgFlag := global.Config.App.OrganizationsEnabled
	previousServiceDB := service.DB
	previousServiceConfig := service.Config
	previousServiceAll := service.AllService
	previousServiceLogger := service.Logger

	logger := slog.New(slog.DiscardHandler)
	global.DB, global.Logger = db, logger
	global.Config.Gorm.Type = config.TypeSqlite
	global.Config.App.OrganizationsEnabled = organizationsEnabled
	service.DB = db
	service.Config = &config.Config{App: config.App{
		OrganizationsEnabled: organizationsEnabled,
		TokenExpire:          time.Hour,
	}}
	service.AllService = &service.Service{
		UserService:   &service.UserService{},
		BackupService: &service.BackupService{},
	}
	service.Logger = logger
	t.Cleanup(func() {
		global.DB, global.Logger = previousGlobalDB, previousGlobalLogger
		global.Config.Gorm.Type = previousGlobalType
		global.Config.App.OrganizationsEnabled = previousGlobalOrgFlag
		service.DB, service.Config, service.AllService = previousServiceDB, previousServiceConfig, previousServiceAll
		service.Logger = previousServiceLogger
	})
}

func drillGroupsForOrg(t *testing.T, db *gorm.DB, orgID uint) (defaultID, shareID uint) {
	t.Helper()
	var groups []model.Group
	mustNoError(t, db.Where("organization_id = ?", orgID).Order("id asc").Find(&groups).Error)
	for _, group := range groups {
		switch group.Type {
		case model.GroupTypeDefault:
			defaultID = group.Id
		case model.GroupTypeShare:
			shareID = group.Id
		}
	}
	if defaultID == 0 || shareID == 0 {
		t.Fatalf("organization %d is missing provisioned default/share groups", orgID)
	}
	return defaultID, shareID
}

func seedDrillOrganizationState(t *testing.T, db *gorm.DB) orgDrillFixture {
	t.Helper()
	fx := orgDrillFixture{marker: "stage6-drill"}

	var defaultOrg model.Organization
	mustNoError(t, db.Order("id asc").First(&defaultOrg).Error)
	if defaultOrg.Name != service.DefaultOrganizationName || defaultOrg.Status != model.OrganizationStatusEnabled || defaultOrg.SeatLimit != 0 {
		t.Fatalf("fresh default organization = %+v", defaultOrg)
	}
	fx.defaultOrgID = defaultOrg.Id
	fx.defaultGroupID, fx.defaultShareGroupID = drillGroupsForOrg(t, db, defaultOrg.Id)

	var admin model.User
	mustNoError(t, db.Where("username = ?", "admin").First(&admin).Error)
	fx.globalAdminID = admin.Id

	orgA := &model.Organization{Name: fx.marker + "-org-a", SeatLimit: 25}
	_, err := service.CreateOrganization(db, orgA)
	mustNoError(t, err)
	fx.orgA = orgA.Id
	fx.orgAGroup, fx.orgAShareGroup = drillGroupsForOrg(t, db, orgA.Id)

	orgB := &model.Organization{Name: fx.marker + "-org-b", SeatLimit: 10}
	_, err = service.CreateOrganization(db, orgB)
	mustNoError(t, err)
	fx.orgB = orgB.Id
	fx.orgBGroup, fx.orgBShareGroup = drillGroupsForOrg(t, db, orgB.Id)
	mustNoError(t, db.Model(&model.Organization{}).Where("id = ?", orgB.Id).
		Update("status", model.OrganizationStatusDisabled).Error)

	extraGroup := &model.Group{OrganizationId: orgA.Id, Name: fx.marker + "-a-extra-group", Type: 3}
	mustNoError(t, db.Create(extraGroup).Error)
	fx.orgAExtraGroup = extraGroup.Id

	createUser := func(user *model.User) model.User {
		t.Helper()
		user.UsernameKey = service.CanonicalIdentityKey(user.Username)
		if user.EmailLinkEligible {
			user.EmailKey = service.CanonicalIdentityKey(user.Email)
		} else {
			user.EmailKey = nil
		}
		mustNoError(t, db.Create(user).Error)
		return *user
	}

	globalOperator := createUser(&model.User{
		Username: fx.marker + "-global-operator", Password: "hash-global-operator", Nickname: "Global Operator",
		GroupId: fx.defaultGroupID, Role: model.RoleOperator, OrganizationId: 0, OrgRole: "",
		Status: model.COMMON_STATUS_ENABLE,
	})
	fx.globalOperatorID = globalOperator.Id
	globalAuditor := createUser(&model.User{
		Username: fx.marker + "-global-auditor", Password: "hash-global-auditor", Nickname: "Global Auditor",
		GroupId: fx.defaultGroupID, Role: model.RoleAuditor, OrganizationId: 0, OrgRole: "",
		Status: model.COMMON_STATUS_ENABLE,
	})
	fx.globalAuditorID = globalAuditor.Id

	fx.orgAAdminMFASecret, err = utils.EncryptSecret(drillMFAPlainA)
	mustNoError(t, err)
	fx.orgAAdminMFARecovery = strings.Repeat("1", 64) + "," + strings.Repeat("2", 64)
	orgAAdmin := createUser(&model.User{
		Username: fx.marker + "-a-admin", Email: fx.marker + "-a-admin@example.test",
		EmailLinkEligible: true, Password: "hash-a-admin", Nickname: "Drill A Admin",
		GroupId: fx.orgAGroup, Role: model.RoleSelfService, OrganizationId: fx.orgA,
		OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE,
		MFASecret: fx.orgAAdminMFASecret, MFARecovery: fx.orgAAdminMFARecovery,
		MFALastStep: drillMFALastStepA, MFAFailures: drillMFAFailuresA,
		MFABlockedUntil: drillMFABlockedUntilA,
	})
	fx.orgAAdmin = orgAAdmin.Id
	orgAMember := createUser(&model.User{
		Username: fx.marker + "-a-member", Password: "hash-a-member", Nickname: "Drill A Member",
		GroupId: fx.orgAGroup, Role: model.RoleSelfService, OrganizationId: fx.orgA,
		OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE,
	})
	fx.orgAMember = orgAMember.Id
	orgAOperator := createUser(&model.User{
		Username: fx.marker + "-a-operator", Password: "hash-a-operator", Nickname: "Drill A Operator",
		GroupId: fx.orgAGroup, Role: model.RoleSelfService, OrganizationId: fx.orgA,
		OrgRole: model.OrgRoleOperator, Status: model.COMMON_STATUS_ENABLE,
	})
	fx.orgAOperator = orgAOperator.Id
	orgAAuditor := createUser(&model.User{
		Username: fx.marker + "-a-auditor", Password: "hash-a-auditor", Nickname: "Drill A Auditor",
		GroupId: fx.orgAGroup, Role: model.RoleSelfService, OrganizationId: fx.orgA,
		OrgRole: model.OrgRoleAuditor, Status: model.COMMON_STATUS_ENABLE,
	})
	fx.orgAAuditor = orgAAuditor.Id

	fx.orgBAdminMFASecret, err = utils.EncryptSecret(drillMFAPlainB)
	mustNoError(t, err)
	fx.orgBAdminMFARecovery = strings.Repeat("3", 64) + "," + strings.Repeat("4", 64)
	orgBAdmin := createUser(&model.User{
		Username: fx.marker + "-b-admin", Email: fx.marker + "-b-admin@example.test",
		EmailLinkEligible: true, Password: "hash-b-admin", Nickname: "Drill B Admin",
		GroupId: fx.orgBGroup, Role: model.RoleSelfService, OrganizationId: fx.orgB,
		OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE,
		MFASecret: fx.orgBAdminMFASecret, MFARecovery: fx.orgBAdminMFARecovery,
		MFALastStep: drillMFALastStepB, MFAFailures: drillMFAFailuresB,
		MFABlockedUntil: drillMFABlockedUntilB,
	})
	fx.orgBAdmin = orgBAdmin.Id
	orgBMember := createUser(&model.User{
		Username: fx.marker + "-b-member", Password: "hash-b-member", Nickname: "Drill B Member",
		GroupId: fx.orgBGroup, Role: model.RoleSelfService, OrganizationId: fx.orgB,
		OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_DISABLED,
	})
	fx.orgBMember = orgBMember.Id

	fx.orgAAdminToken = fx.marker + "-a-admin-active-token"
	activeA := model.UserToken{
		UserId: fx.orgAAdmin, DeviceUuid: fx.marker + "-a-admin-uuid",
		DeviceId: fx.marker + "-a-admin-device", Token: fx.orgAAdminToken,
		ExpiredAt: drillFutureExpiry, AuthenticatedAt: drillAuthA,
	}
	mustNoError(t, db.Create(&activeA).Error)
	fx.orgAMemberExpiredToken = fx.marker + "-a-member-expired-token"
	mustNoError(t, db.Create(&model.UserToken{
		UserId: fx.orgAMember, DeviceUuid: fx.marker + "-a-member-uuid",
		DeviceId: fx.marker + "-a-member-device", Token: fx.orgAMemberExpiredToken,
		ExpiredAt: drillPastExpiry, AuthenticatedAt: drillAuthA - 1000,
	}).Error)
	fx.orgADeletedToken = fx.marker + "-a-member-deleted-token"
	deletedToken := model.UserToken{
		UserId: fx.orgAMember, DeviceId: fx.marker + "-a-deleted-device",
		Token: fx.orgADeletedToken, ExpiredAt: drillFutureExpiry,
	}
	mustNoError(t, db.Create(&deletedToken).Error)
	mustNoError(t, db.Delete(&deletedToken).Error)

	fx.orgBAdminToken = fx.marker + "-b-admin-active-token"
	mustNoError(t, db.Create(&model.UserToken{
		UserId: fx.orgBAdmin, DeviceUuid: fx.marker + "-b-admin-uuid",
		DeviceId: fx.marker + "-b-admin-device", Token: fx.orgBAdminToken,
		ExpiredAt: drillFutureExpiry, AuthenticatedAt: drillAuthB,
	}).Error)
	fx.orgBMemberExpiredToken = fx.marker + "-b-member-expired-token"
	mustNoError(t, db.Create(&model.UserToken{
		UserId: fx.orgBMember, DeviceId: fx.marker + "-b-member-device",
		Token: fx.orgBMemberExpiredToken, ExpiredAt: drillPastExpiry,
		AuthenticatedAt: drillAuthB - 1000,
	}).Error)

	fx.orgAChallengeDigest = strings.Repeat("c", 64)
	fx.orgAChallengeFingerprint = strings.Repeat("d", 64)
	mustNoError(t, db.Create(&model.MFAChallenge{
		UserId: fx.orgAAdmin, Digest: fx.orgAChallengeDigest,
		Fingerprint: fx.orgAChallengeFingerprint, ExpiresAt: drillFutureExpiry,
		Client: "webadmin", DeviceId: fx.marker + "-challenge-device",
		Uuid: fx.marker + "-challenge-uuid", Ip: "192.0.2.10",
		Type: "account", Platform: "linux",
	}).Error)

	laptopGroup := &model.DeviceGroup{OrganizationId: fx.orgA, Name: fx.marker + "-a-laptops"}
	serverGroup := &model.DeviceGroup{OrganizationId: fx.orgA, Name: fx.marker + "-a-servers"}
	bDeviceGroup := &model.DeviceGroup{OrganizationId: fx.orgB, Name: fx.marker + "-b-devices"}
	for _, group := range []*model.DeviceGroup{laptopGroup, serverGroup, bDeviceGroup} {
		mustNoError(t, db.Create(group).Error)
	}
	fx.orgALaptopGroup = laptopGroup.Id
	fx.orgAServerGroup = serverGroup.Id
	fx.orgBDeviceGroup = bDeviceGroup.Id

	fx.orgAPeer1 = fx.marker + "-a-peer-1"
	fx.orgAPeer2 = fx.marker + "-a-peer-2"
	fx.orgBPeer = fx.marker + "-b-peer-1"
	fx.org0Peer = fx.marker + "-org0-peer"
	peers := []model.Peer{
		{Id: fx.orgAPeer1, OrganizationId: fx.orgA, UserId: fx.orgAAdmin, GroupId: fx.orgALaptopGroup,
			Guid: guidPtr(drillGuidAPeer1), MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateVerified, Hostname: fx.marker + "-a-host-1",
			Alias: fx.marker + "-a-alias-1", Note: fx.marker + "-a-note-1"},
		{Id: fx.orgAPeer2, OrganizationId: fx.orgA, UserId: fx.orgAOperator, GroupId: fx.orgAServerGroup,
			Guid: guidPtr(drillGuidAPeer2), MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateVerified, Hostname: fx.marker + "-a-host-2"},
		{Id: fx.orgBPeer, OrganizationId: fx.orgB, UserId: fx.orgBAdmin, GroupId: fx.orgBDeviceGroup,
			Guid: guidPtr(drillGuidBPeer), MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateVerified, Hostname: fx.marker + "-b-host-1"},
		{Id: fx.org0Peer, OrganizationId: 0, Guid: guidPtr(drillGuidOrg0Peer),
			MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateNone},
	}
	for i := range peers {
		mustNoError(t, db.Create(&peers[i]).Error)
	}

	deviceTokenA := &model.DeviceApiToken{
		OrganizationId: fx.orgA, Name: fx.marker + "-a-device-token",
		TokenHash: strings.Repeat("a", 64), Scopes: "devices:read,devices:write",
		CreatedByUserId: fx.orgAAdmin,
	}
	deviceTokenB := &model.DeviceApiToken{
		OrganizationId: fx.orgB, Name: fx.marker + "-b-device-token",
		TokenHash: strings.Repeat("b", 64), Scopes: "devices:read",
		CreatedByUserId: fx.orgBAdmin, RevokedAt: drillOrgBTokenRevokedAt,
	}
	mustNoError(t, db.Create(deviceTokenA).Error)
	mustNoError(t, db.Create(deviceTokenB).Error)
	fx.orgADeviceToken = deviceTokenA.Id
	fx.orgBDeviceToken = deviceTokenB.Id

	for _, deployment := range []model.DeviceDeployment{
		{OrganizationId: fx.orgA, Id: fx.orgAPeer1, UuidHex: fx.marker + "-a-deploy-consumed-uuid",
			PkHex: strings.Repeat("e", 64), TokenId: fx.orgADeviceToken,
			ExpiresAt: drillDeploymentExpiresAt, ConsumedAt: drillOrgAConsumedAt},
		{OrganizationId: fx.orgA, Id: fx.orgAPeer2, UuidHex: fx.marker + "-a-deploy-pending-uuid",
			PkHex: strings.Repeat("f", 64), TokenId: fx.orgADeviceToken,
			ExpiresAt: drillFutureExpiry},
		{OrganizationId: fx.orgB, Id: fx.orgBPeer, UuidHex: fx.marker + "-b-deploy-uuid",
			PkHex: strings.Repeat("0", 64), TokenId: fx.orgBDeviceToken,
			ExpiresAt: drillDeploymentExpiresAt, ConsumedAt: drillOrgBConsumedAt},
	} {
		mustNoError(t, db.Create(&deployment).Error)
	}

	loginLogs := []model.LoginLog{
		{OrganizationId: fx.orgA, UserId: fx.orgAAdmin, Client: model.LoginLogClientWebAdmin,
			DeviceId: fx.marker + "-login-a-admin", Uuid: fx.marker + "-login-a-uuid",
			Ip: "192.0.2.21", Type: model.LoginLogTypeAccount, Platform: "linux", UserTokenId: activeA.Id},
		{OrganizationId: fx.orgA, UserId: fx.orgAMember, Client: model.LoginLogClientApp,
			DeviceId: fx.marker + "-login-a-member", Uuid: fx.marker + "-login-a-member-uuid",
			Ip: "192.0.2.22", Type: model.LoginLogTypeAccount, Platform: "linux"},
		{OrganizationId: fx.orgB, UserId: fx.orgBAdmin, Client: model.LoginLogClientWebAdmin,
			DeviceId: fx.marker + "-login-b", Uuid: fx.marker + "-login-b-uuid",
			Ip: "192.0.2.23", Type: model.LoginLogTypeAccount, Platform: "linux"},
		{OrganizationId: 0, UserId: fx.globalAdminID, Client: model.LoginLogClientWebAdmin,
			DeviceId: fx.marker + "-login-global", Uuid: fx.marker + "-login-global-uuid",
			Ip: "192.0.2.24", Type: model.LoginLogTypeAccount, Platform: "linux"},
	}
	for i := range loginLogs {
		mustNoError(t, db.Create(&loginLogs[i]).Error)
	}

	mustNoError(t, db.Create(&model.AuditConn{
		OrganizationId: fx.orgA, Action: model.AuditActionNew, ConnId: 101,
		PeerId: fx.orgAPeer1, FromPeer: fx.marker + "-from-a", FromName: "Drill A",
		Ip: "192.0.2.31", SessionId: fx.marker + "-auditconn-a", Type: 1,
		Uuid: fx.marker + "-audit-a-uuid", RegistrationGuid: guidPtr(drillGuidAPeer1),
		Source: model.AuditSourceClient,
	}).Error)
	mustNoError(t, db.Create(&model.AuditConn{
		OrganizationId: fx.orgB, Action: model.AuditActionNew, ConnId: 202,
		PeerId: fx.orgBPeer, FromPeer: fx.marker + "-from-b", FromName: "Drill B",
		Ip: "192.0.2.32", SessionId: fx.marker + "-auditconn-b", Type: 1,
		Uuid: fx.marker + "-audit-b-uuid", RegistrationGuid: guidPtr(drillGuidBPeer),
		Source: model.AuditSourceClient,
	}).Error)
	mustNoError(t, db.Create(&model.AuditFile{
		OrganizationId: fx.orgA, FromPeer: fx.orgAPeer1, Info: "[]", IsFile: true,
		Path: fx.marker + "-audit-file-a", PeerId: fx.orgAPeer1, Type: 1,
		Uuid: fx.marker + "-audit-file-uuid-a", Ip: "192.0.2.31", Num: 1,
		FromName: "Drill A", ConnId: 101, RegistrationGuid: guidPtr(drillGuidAPeer1),
		Source: model.AuditSourceClient,
	}).Error)
	mustNoError(t, db.Create(&model.AuditFile{
		OrganizationId: fx.orgB, FromPeer: fx.orgBPeer, Info: "[]", IsFile: false,
		Path: fx.marker + "-audit-file-b", PeerId: fx.orgBPeer, Type: 2,
		Uuid: fx.marker + "-audit-file-uuid-b", Ip: "192.0.2.32", Num: 2,
		FromName: "Drill B", ConnId: 202, RegistrationGuid: guidPtr(drillGuidBPeer),
		Source: model.AuditSourceClient,
	}).Error)

	serverAudits := []model.ServerAudit{
		{OrganizationId: fx.orgA, OperatorUserId: fx.orgAAdmin, OperatorName: fx.marker + "-a-admin",
			Action: model.ServerAuditActionOrganizationUserCreate, ObjectId: fx.marker + "-audit-a",
			Result: model.ServerAuditResultSuccess, Context: "role=org_member"},
		{OrganizationId: fx.orgB, OperatorUserId: fx.globalAdminID, OperatorName: "admin",
			Action: model.ServerAuditActionOrganizationDisable, ObjectId: fx.marker + "-audit-b",
			Result: model.ServerAuditResultSuccess, Context: "status=disabled"},
		{OrganizationId: 0, OperatorUserId: fx.globalAdminID, OperatorName: "admin",
			Action: model.ServerAuditActionOrganizationDelete, ObjectId: fx.marker + "-audit-global",
			Result: model.ServerAuditResultSuccess, Context: "retained_history=1"},
	}
	for i := range serverAudits {
		mustNoError(t, db.Create(&serverAudits[i]).Error)
	}

	collection := &model.AddressBookCollection{UserId: fx.orgAAdmin, Name: fx.marker + "-collection"}
	mustNoError(t, db.Create(collection).Error)
	fx.orgACollectionID = collection.Id
	fx.orgAABPassword, err = utils.EncryptSecret("drill-ab-password-a")
	mustNoError(t, err)
	fx.orgAABHash, err = utils.EncryptSecret("drill-ab-hash-a")
	mustNoError(t, err)
	mustNoError(t, db.Create(&model.AddressBook{
		Id: fx.marker + "-ab-a", UserId: fx.orgAAdmin, Hostname: fx.marker + "-ab-host-a",
		Alias: fx.marker + "-ab-alias-a", Platform: "linux", Password: fx.orgAABPassword,
		Hash: fx.orgAABHash, CollectionId: collection.Id, Tags: custom_types.AutoJson(`["stage6"]`),
	}).Error)
	mustNoError(t, db.Create(&model.AddressBookCollectionRule{
		UserId: fx.orgAAdmin, CollectionId: collection.Id,
		Rule: model.ShareAddressBookRuleRuleRead, Type: model.ShareAddressBookRuleTypePersonal,
		ToId: fx.orgAAdmin,
	}).Error)
	mustNoError(t, db.Create(&model.Tag{
		Name: fx.marker + "-tag", UserId: fx.orgAAdmin, Color: 42, CollectionId: collection.Id,
	}).Error)
	fx.orgASharePassword, err = utils.EncryptSecret("drill-share-password-a")
	mustNoError(t, err)
	mustNoError(t, db.Create(&model.ShareRecord{
		UserId: fx.orgAAdmin, PeerId: fx.orgAPeer1, ShareToken: fx.marker + "-share-a",
		PasswordType: "password", Password: fx.orgASharePassword,
		CredentialFormat: model.ShareCredentialHash, Expire: 3600,
	}).Error)
	fx.orgBABPassword, err = utils.EncryptSecret("drill-ab-password-b")
	mustNoError(t, err)
	mustNoError(t, db.Create(&model.AddressBook{
		Id: fx.marker + "-ab-b", UserId: fx.orgBMember, Hostname: fx.marker + "-ab-host-b",
		Password: fx.orgBABPassword, Hash: fx.orgBABPassword,
		Tags: custom_types.AutoJson(`[]`),
	}).Error)
	fx.orgBSharePassword, err = utils.EncryptSecret("drill-share-password-b")
	mustNoError(t, err)
	mustNoError(t, db.Create(&model.ShareRecord{
		UserId: fx.orgBMember, PeerId: fx.orgBPeer, ShareToken: fx.marker + "-share-b",
		PasswordType: "password", Password: fx.orgBSharePassword,
		CredentialFormat: model.ShareCredentialPassword, Expire: 0,
	}).Error)

	mustNoError(t, service.EnsureIdentityKeys(db))
	return fx
}

func mustFindDrill(t *testing.T, db *gorm.DB, dest any, label, query string, args ...any) {
	t.Helper()
	value := reflect.ValueOf(dest).Elem()
	value.Set(reflect.Zero(value.Type()))
	if err := db.Where(query, args...).First(dest).Error; err != nil {
		t.Fatalf("%s: %v", label, err)
	}
}

func assertDrillUserKey(t *testing.T, label string, user model.User, value string) {
	t.Helper()
	want := service.CanonicalIdentityKey(value)
	if want == nil || user.UsernameKey == nil || *user.UsernameKey != *want {
		t.Fatalf("%s username key is missing or stale", label)
	}
}

func assertDrillMFA(t *testing.T, label string, user model.User, secret, recovery, plain string, lastStep int64, failures int, blockedUntil int64) {
	t.Helper()
	if !utils.IsEncryptedSecret(user.MFASecret) {
		t.Fatalf("%s MFA secret is not encrypted", label)
	}
	if user.MFASecret != secret {
		t.Fatalf("%s MFA secret ciphertext changed", label)
	}
	if user.MFASecret == plain {
		t.Fatalf("%s MFA secret is plaintext", label)
	}
	decrypted, err := utils.DecryptSecret(user.MFASecret)
	if err != nil || decrypted != plain {
		t.Fatalf("%s MFA secret does not decrypt with the archived encryption key", label)
	}
	if user.MFARecovery != recovery {
		t.Fatalf("%s MFA recovery hashes changed", label)
	}
	if user.MFALastStep != lastStep || user.MFAFailures != failures || user.MFABlockedUntil != blockedUntil {
		t.Fatalf("%s MFA replay/rate-limit fields changed", label)
	}
}

func assertDrillOrganizationState(t *testing.T, db *gorm.DB, fx orgDrillFixture) {
	t.Helper()
	if organizationBackfillMarker != "organization_backfill_v313" || organizationDataBackfillMarker != "organization_data_backfill_v314" {
		t.Fatalf("organization backfill marker constants changed")
	}
	if DatabaseVersion != 314 {
		t.Fatalf("DatabaseVersion = %d, want 314", DatabaseVersion)
	}
	if got := latestVersion(t, db); got != 314 {
		t.Fatalf("app schema version = %d, want 314", got)
	}
	if got := organizationRowCount(t, db, &model.Version{}, ""); got != 1 {
		t.Fatalf("versions rows = %d, want 1", got)
	}
	for _, marker := range []string{organizationBackfillMarker, organizationDataBackfillMarker} {
		if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", marker); got != 1 {
			t.Fatalf("data migration marker %s count = %d, want 1", marker, got)
		}
	}

	if got := organizationRowCount(t, db, &model.MutationGuard{}, "name = ?", model.MutationGuardGlobal); got != 1 {
		t.Fatalf("global mutation guard count = %d, want 1", got)
	}

	requireOrgCount := func(label string, value any, want int64, query string, args ...any) {
		t.Helper()
		if got := organizationRowCount(t, db, value, query, args...); got != want {
			t.Fatalf("%s count = %d, want %d", label, got, want)
		}
	}
	requireOrgCount("organizations", &model.Organization{}, 3, "")

	var defaultOrg, orgA, orgB model.Organization
	mustFindDrill(t, db, &defaultOrg, "default organization", "id = ?", fx.defaultOrgID)
	if defaultOrg.Name != service.DefaultOrganizationName || defaultOrg.Status != model.OrganizationStatusEnabled || defaultOrg.SeatLimit != 0 {
		t.Fatalf("default organization state changed: %+v", defaultOrg)
	}
	mustFindDrill(t, db, &orgA, "org A", "id = ?", fx.orgA)
	if orgA.Name != fx.marker+"-org-a" || orgA.Status != model.OrganizationStatusEnabled || orgA.SeatLimit != 25 {
		t.Fatalf("org A state changed: %+v", orgA)
	}
	mustFindDrill(t, db, &orgB, "org B", "id = ?", fx.orgB)
	if orgB.Name != fx.marker+"-org-b" || orgB.Status != model.OrganizationStatusDisabled || orgB.SeatLimit != 10 {
		t.Fatalf("org B state changed: %+v", orgB)
	}
	var lowest model.Organization
	mustNoError(t, db.Order("id asc").First(&lowest).Error)
	if lowest.Id != fx.defaultOrgID {
		t.Fatalf("lowest organization id = %d, want default organization %d", lowest.Id, fx.defaultOrgID)
	}

	requireOrgCount("org-0 users", &model.User{}, 3, "organization_id = 0")
	requireOrgCount("default-org users", &model.User{}, 0, "organization_id = ?", fx.defaultOrgID)
	requireOrgCount("org A users", &model.User{}, 4, "organization_id = ?", fx.orgA)
	requireOrgCount("org B users", &model.User{}, 2, "organization_id = ?", fx.orgB)
	requireOrgCount("all users", &model.User{}, 9, "")

	var globalAdmin model.User
	mustFindDrill(t, db, &globalAdmin, "bootstrap global admin", "id = ?", fx.globalAdminID)
	if globalAdmin.Username != "admin" || globalAdmin.Role != model.RoleAdmin || globalAdmin.OrganizationId != 0 ||
		globalAdmin.OrgRole != "" || globalAdmin.Status != model.COMMON_STATUS_ENABLE || globalAdmin.GroupId != fx.defaultGroupID {
		t.Fatalf("bootstrap global admin state changed: %+v", globalAdmin)
	}
	assertDrillUserKey(t, "bootstrap global admin", globalAdmin, "admin")
	for _, tc := range []struct {
		id   uint
		name string
		role model.Role
	}{
		{fx.globalOperatorID, fx.marker + "-global-operator", model.RoleOperator},
		{fx.globalAuditorID, fx.marker + "-global-auditor", model.RoleAuditor},
	} {
		var user model.User
		mustFindDrill(t, db, &user, tc.name, "id = ?", tc.id)
		if user.Username != tc.name || user.Role != tc.role || user.OrganizationId != 0 ||
			user.OrgRole != "" || user.Status != model.COMMON_STATUS_ENABLE {
			t.Fatalf("global staff user %s state changed", tc.name)
		}
		assertDrillUserKey(t, tc.name, user, tc.name)
	}

	for _, tc := range []struct {
		id       uint
		username string
		orgID    uint
		orgRole  string
		status   model.StatusCode
		groupID  uint
	}{
		{fx.orgAAdmin, fx.marker + "-a-admin", fx.orgA, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE, fx.orgAGroup},
		{fx.orgAMember, fx.marker + "-a-member", fx.orgA, model.OrgRoleMember, model.COMMON_STATUS_ENABLE, fx.orgAGroup},
		{fx.orgAOperator, fx.marker + "-a-operator", fx.orgA, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE, fx.orgAGroup},
		{fx.orgAAuditor, fx.marker + "-a-auditor", fx.orgA, model.OrgRoleAuditor, model.COMMON_STATUS_ENABLE, fx.orgAGroup},
		{fx.orgBAdmin, fx.marker + "-b-admin", fx.orgB, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE, fx.orgBGroup},
		{fx.orgBMember, fx.marker + "-b-member", fx.orgB, model.OrgRoleMember, model.COMMON_STATUS_DISABLED, fx.orgBGroup},
	} {
		var user model.User
		mustFindDrill(t, db, &user, tc.username, "id = ?", tc.id)
		if user.Username != tc.username || user.Role != model.RoleSelfService || user.OrganizationId != tc.orgID ||
			user.OrgRole != tc.orgRole || user.Status != tc.status || user.GroupId != tc.groupID {
			t.Fatalf("organization user %s attribution/status changed", tc.username)
		}
		assertDrillUserKey(t, tc.username, user, tc.username)
		if tc.orgRole == model.OrgRoleAdmin {
			if !user.EmailLinkEligible || user.Email == "" || user.EmailKey == nil || *user.EmailKey != *service.CanonicalIdentityKey(user.Email) {
				t.Fatalf("%s email identity fields changed", tc.username)
			}
		}
	}
	var orgAAdmin, orgBAdmin, orgAMember model.User
	mustFindDrill(t, db, &orgAAdmin, "org A admin MFA", "id = ?", fx.orgAAdmin)
	assertDrillMFA(t, "org A admin", orgAAdmin, fx.orgAAdminMFASecret, fx.orgAAdminMFARecovery, drillMFAPlainA,
		drillMFALastStepA, drillMFAFailuresA, drillMFABlockedUntilA)
	mustFindDrill(t, db, &orgBAdmin, "org B admin MFA", "id = ?", fx.orgBAdmin)
	assertDrillMFA(t, "org B admin", orgBAdmin, fx.orgBAdminMFASecret, fx.orgBAdminMFARecovery, drillMFAPlainB,
		drillMFALastStepB, drillMFAFailuresB, drillMFABlockedUntilB)
	mustFindDrill(t, db, &orgAMember, "org A member MFA", "id = ?", fx.orgAMember)
	if orgAMember.MFASecret != "" || orgAMember.MFARecovery != "" {
		t.Fatal("org A member acquired MFA state")
	}

	requireOrgCount("user tokens", &model.UserToken{}, 4, "")
	var tokenA model.UserToken
	mustFindDrill(t, db, &tokenA, "org A active token", "token = ?", fx.orgAAdminToken)
	if tokenA.UserId != fx.orgAAdmin || tokenA.ExpiredAt != drillFutureExpiry ||
		tokenA.AuthenticatedAt != drillAuthA || tokenA.DeviceId != fx.marker+"-a-admin-device" {
		t.Fatal("org A active token state changed")
	}
	var tokenAMember model.UserToken
	mustFindDrill(t, db, &tokenAMember, "org A expired token", "token = ?", fx.orgAMemberExpiredToken)
	if tokenAMember.UserId != fx.orgAMember || tokenAMember.ExpiredAt != drillPastExpiry {
		t.Fatal("org A expired token state changed")
	}
	if got := organizationRowCount(t, db, &model.UserToken{}, "token = ?", fx.orgADeletedToken); got != 0 {
		t.Fatalf("deleted-before-backup token reappeared: %d", got)
	}
	var tokenB model.UserToken
	mustFindDrill(t, db, &tokenB, "org B active token", "token = ?", fx.orgBAdminToken)
	if tokenB.UserId != fx.orgBAdmin || tokenB.ExpiredAt != drillFutureExpiry || tokenB.AuthenticatedAt != drillAuthB {
		t.Fatal("org B active token state changed")
	}
	var tokenBMember model.UserToken
	mustFindDrill(t, db, &tokenBMember, "org B expired token", "token = ?", fx.orgBMemberExpiredToken)
	if tokenBMember.UserId != fx.orgBMember || tokenBMember.ExpiredAt != drillPastExpiry {
		t.Fatal("org B expired token state changed")
	}

	requireOrgCount("MFA challenges", &model.MFAChallenge{}, 1, "")
	var challenge model.MFAChallenge
	mustFindDrill(t, db, &challenge, "org A MFA challenge", "user_id = ?", fx.orgAAdmin)
	if challenge.Digest != fx.orgAChallengeDigest || challenge.Fingerprint != fx.orgAChallengeFingerprint ||
		challenge.ExpiresAt != drillFutureExpiry || challenge.Client != "webadmin" ||
		challenge.DeviceId != fx.marker+"-challenge-device" || challenge.Uuid != fx.marker+"-challenge-uuid" ||
		challenge.Ip != "192.0.2.10" || challenge.Type != "account" || challenge.Platform != "linux" ||
		challenge.InheritedAuthenticatedAt != nil || challenge.SourceSessionID != 0 {
		t.Fatal("org A MFA challenge state changed")
	}

	requireOrgCount("default-org groups", &model.Group{}, 2, "organization_id = ?", fx.defaultOrgID)
	requireOrgCount("org A groups", &model.Group{}, 3, "organization_id = ?", fx.orgA)
	requireOrgCount("org B groups", &model.Group{}, 2, "organization_id = ?", fx.orgB)
	requireOrgCount("org-0 groups", &model.Group{}, 0, "organization_id = 0")
	requireOrgCount("all groups", &model.Group{}, 7, "")
	for _, tc := range []struct {
		id    uint
		orgID uint
		typ   int
		name  string
	}{
		{fx.defaultGroupID, fx.defaultOrgID, model.GroupTypeDefault, "Default Group"},
		{fx.defaultShareGroupID, fx.defaultOrgID, model.GroupTypeShare, "Share Group"},
		{fx.orgAGroup, fx.orgA, model.GroupTypeDefault, "Default Group"},
		{fx.orgAShareGroup, fx.orgA, model.GroupTypeShare, "Share Group"},
		{fx.orgAExtraGroup, fx.orgA, 3, fx.marker + "-a-extra-group"},
		{fx.orgBGroup, fx.orgB, model.GroupTypeDefault, "Default Group"},
		{fx.orgBShareGroup, fx.orgB, model.GroupTypeShare, "Share Group"},
	} {
		var group model.Group
		mustFindDrill(t, db, &group, "group", "id = ?", tc.id)
		if group.OrganizationId != tc.orgID || group.Type != tc.typ || group.Name != tc.name {
			t.Fatalf("group %d state changed: %+v", tc.id, group)
		}
	}

	requireOrgCount("default-org device groups", &model.DeviceGroup{}, 0, "organization_id = ?", fx.defaultOrgID)
	requireOrgCount("org A device groups", &model.DeviceGroup{}, 2, "organization_id = ?", fx.orgA)
	requireOrgCount("org B device groups", &model.DeviceGroup{}, 1, "organization_id = ?", fx.orgB)
	requireOrgCount("org-0 device groups", &model.DeviceGroup{}, 0, "organization_id = 0")
	for _, tc := range []struct {
		id    uint
		orgID uint
		name  string
	}{
		{fx.orgALaptopGroup, fx.orgA, fx.marker + "-a-laptops"},
		{fx.orgAServerGroup, fx.orgA, fx.marker + "-a-servers"},
		{fx.orgBDeviceGroup, fx.orgB, fx.marker + "-b-devices"},
	} {
		var group model.DeviceGroup
		mustFindDrill(t, db, &group, "device group", "id = ?", tc.id)
		if group.OrganizationId != tc.orgID || group.Name != tc.name {
			t.Fatalf("device group %d state changed: %+v", tc.id, group)
		}
	}

	requireOrgCount("default-org peers", &model.Peer{}, 0, "organization_id = ?", fx.defaultOrgID)
	requireOrgCount("org A peers", &model.Peer{}, 2, "organization_id = ?", fx.orgA)
	requireOrgCount("org B peers", &model.Peer{}, 1, "organization_id = ?", fx.orgB)
	requireOrgCount("org-0 peers", &model.Peer{}, 1, "organization_id = 0")
	var peer model.Peer
	mustFindDrill(t, db, &peer, "org A peer 1", "id = ?", fx.orgAPeer1)
	if peer.OrganizationId != fx.orgA || peer.UserId != fx.orgAAdmin || peer.GroupId != fx.orgALaptopGroup ||
		peer.Guid == nil || *peer.Guid != drillGuidAPeer1 || peer.MatchState != model.PeerMatchStateMatched ||
		peer.AssignmentState != model.PeerAssignmentStateVerified || peer.Hostname != fx.marker+"-a-host-1" ||
		peer.Alias != fx.marker+"-a-alias-1" || peer.Note != fx.marker+"-a-note-1" {
		t.Fatal("org A peer 1 state changed")
	}
	mustFindDrill(t, db, &peer, "org A peer 2", "id = ?", fx.orgAPeer2)
	if peer.OrganizationId != fx.orgA || peer.UserId != fx.orgAOperator || peer.GroupId != fx.orgAServerGroup ||
		peer.Guid == nil || *peer.Guid != drillGuidAPeer2 || peer.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatal("org A peer 2 state changed")
	}
	mustFindDrill(t, db, &peer, "org B peer", "id = ?", fx.orgBPeer)
	if peer.OrganizationId != fx.orgB || peer.UserId != fx.orgBAdmin || peer.GroupId != fx.orgBDeviceGroup ||
		peer.Guid == nil || *peer.Guid != drillGuidBPeer || peer.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatal("org B peer state changed")
	}
	mustFindDrill(t, db, &peer, "org-0 peer", "id = ?", fx.org0Peer)
	if peer.OrganizationId != 0 || peer.UserId != 0 || peer.Guid == nil ||
		*peer.Guid != drillGuidOrg0Peer || peer.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatal("org-0 peer was re-attributed")
	}

	requireOrgCount("default-org device tokens", &model.DeviceApiToken{}, 0, "organization_id = ?", fx.defaultOrgID)
	requireOrgCount("org A device tokens", &model.DeviceApiToken{}, 1, "organization_id = ?", fx.orgA)
	requireOrgCount("org B device tokens", &model.DeviceApiToken{}, 1, "organization_id = ?", fx.orgB)
	var deviceToken model.DeviceApiToken
	mustFindDrill(t, db, &deviceToken, "org A device token", "id = ?", fx.orgADeviceToken)
	if deviceToken.OrganizationId != fx.orgA || deviceToken.Name != fx.marker+"-a-device-token" ||
		deviceToken.TokenHash != strings.Repeat("a", 64) || deviceToken.Scopes != "devices:read,devices:write" ||
		deviceToken.CreatedByUserId != fx.orgAAdmin || deviceToken.RevokedAt != 0 {
		t.Fatal("org A device token state changed")
	}
	mustFindDrill(t, db, &deviceToken, "org B device token", "id = ?", fx.orgBDeviceToken)
	if deviceToken.OrganizationId != fx.orgB || deviceToken.Name != fx.marker+"-b-device-token" ||
		deviceToken.RevokedAt != drillOrgBTokenRevokedAt || deviceToken.CreatedByUserId != fx.orgBAdmin {
		t.Fatal("org B device token state changed")
	}

	requireOrgCount("default-org deployments", &model.DeviceDeployment{}, 0, "organization_id = ?", fx.defaultOrgID)
	requireOrgCount("org A deployments", &model.DeviceDeployment{}, 2, "organization_id = ?", fx.orgA)
	requireOrgCount("org B deployments", &model.DeviceDeployment{}, 1, "organization_id = ?", fx.orgB)
	var deployment model.DeviceDeployment
	mustFindDrill(t, db, &deployment, "org A consumed deployment", "id = ?", fx.orgAPeer1)
	if deployment.OrganizationId != fx.orgA || deployment.TokenId != fx.orgADeviceToken ||
		deployment.ExpiresAt != drillDeploymentExpiresAt || deployment.ConsumedAt != drillOrgAConsumedAt {
		t.Fatal("org A consumed deployment state changed")
	}
	mustFindDrill(t, db, &deployment, "org A unconsumed deployment", "id = ?", fx.orgAPeer2)
	if deployment.OrganizationId != fx.orgA || deployment.TokenId != fx.orgADeviceToken ||
		deployment.ExpiresAt != drillFutureExpiry || deployment.ConsumedAt != 0 {
		t.Fatal("org A unconsumed deployment state changed")
	}
	mustFindDrill(t, db, &deployment, "org B consumed deployment", "id = ?", fx.orgBPeer)
	if deployment.OrganizationId != fx.orgB || deployment.TokenId != fx.orgBDeviceToken ||
		deployment.ConsumedAt != drillOrgBConsumedAt {
		t.Fatal("org B consumed deployment state changed")
	}

	requireOrgCount("default-org login logs", &model.LoginLog{}, 0, "organization_id = ?", fx.defaultOrgID)
	requireOrgCount("org A login logs", &model.LoginLog{}, 2, "organization_id = ?", fx.orgA)
	requireOrgCount("org B login logs", &model.LoginLog{}, 1, "organization_id = ?", fx.orgB)
	requireOrgCount("org-0 login logs", &model.LoginLog{}, 1, "organization_id = 0")
	var loginLog model.LoginLog
	mustFindDrill(t, db, &loginLog, "org A admin login log", "device_id = ?", fx.marker+"-login-a-admin")
	if loginLog.OrganizationId != fx.orgA || loginLog.UserId != fx.orgAAdmin ||
		loginLog.UserTokenId != tokenA.Id || loginLog.Ip != "192.0.2.21" ||
		loginLog.Client != model.LoginLogClientWebAdmin || loginLog.Type != model.LoginLogTypeAccount {
		t.Fatal("org A admin login log state changed")
	}
	mustFindDrill(t, db, &loginLog, "org A member login log", "device_id = ?", fx.marker+"-login-a-member")
	if loginLog.OrganizationId != fx.orgA || loginLog.UserId != fx.orgAMember {
		t.Fatal("org A member login log state changed")
	}
	mustFindDrill(t, db, &loginLog, "org B login log", "device_id = ?", fx.marker+"-login-b")
	if loginLog.OrganizationId != fx.orgB || loginLog.UserId != fx.orgBAdmin {
		t.Fatal("org B login log state changed")
	}
	mustFindDrill(t, db, &loginLog, "org-0 login log", "device_id = ?", fx.marker+"-login-global")
	if loginLog.OrganizationId != 0 || loginLog.UserId != fx.globalAdminID {
		t.Fatal("org-0 login log was re-attributed")
	}

	requireOrgCount("org A audit conns", &model.AuditConn{}, 1, "organization_id = ?", fx.orgA)
	requireOrgCount("org B audit conns", &model.AuditConn{}, 1, "organization_id = ?", fx.orgB)
	requireOrgCount("default-org audit conns", &model.AuditConn{}, 0, "organization_id = ?", fx.defaultOrgID)
	requireOrgCount("org-0 audit conns", &model.AuditConn{}, 0, "organization_id = 0")
	var auditConn model.AuditConn
	mustFindDrill(t, db, &auditConn, "org A audit conn", "session_id = ?", fx.marker+"-auditconn-a")
	if auditConn.OrganizationId != fx.orgA || auditConn.Action != model.AuditActionNew || auditConn.ConnId != 101 ||
		auditConn.PeerId != fx.orgAPeer1 || auditConn.RegistrationGuid == nil || *auditConn.RegistrationGuid != drillGuidAPeer1 ||
		auditConn.Source != model.AuditSourceClient || auditConn.FromPeer != fx.marker+"-from-a" {
		t.Fatal("org A audit conn state changed")
	}
	mustFindDrill(t, db, &auditConn, "org B audit conn", "session_id = ?", fx.marker+"-auditconn-b")
	if auditConn.OrganizationId != fx.orgB || auditConn.ConnId != 202 || auditConn.PeerId != fx.orgBPeer {
		t.Fatal("org B audit conn state changed")
	}

	requireOrgCount("org A audit files", &model.AuditFile{}, 1, "organization_id = ?", fx.orgA)
	requireOrgCount("org B audit files", &model.AuditFile{}, 1, "organization_id = ?", fx.orgB)
	requireOrgCount("default-org audit files", &model.AuditFile{}, 0, "organization_id = ?", fx.defaultOrgID)
	requireOrgCount("org-0 audit files", &model.AuditFile{}, 0, "organization_id = 0")
	var auditFile model.AuditFile
	mustFindDrill(t, db, &auditFile, "org A audit file", "path = ?", fx.marker+"-audit-file-a")
	if auditFile.OrganizationId != fx.orgA || auditFile.FromPeer != fx.orgAPeer1 || auditFile.Info != "[]" ||
		!auditFile.IsFile || auditFile.ConnId != 101 || auditFile.RegistrationGuid == nil ||
		*auditFile.RegistrationGuid != drillGuidAPeer1 || auditFile.Source != model.AuditSourceClient {
		t.Fatal("org A audit file state changed")
	}
	mustFindDrill(t, db, &auditFile, "org B audit file", "path = ?", fx.marker+"-audit-file-b")
	if auditFile.OrganizationId != fx.orgB || auditFile.PeerId != fx.orgBPeer || auditFile.IsFile || auditFile.ConnId != 202 {
		t.Fatal("org B audit file state changed")
	}

	requireOrgCount("org A server audits", &model.ServerAudit{}, 1, "organization_id = ?", fx.orgA)
	requireOrgCount("org B server audits", &model.ServerAudit{}, 1, "organization_id = ?", fx.orgB)
	requireOrgCount("default-org server audits", &model.ServerAudit{}, 0, "organization_id = ?", fx.defaultOrgID)
	requireOrgCount("org-0 server audits", &model.ServerAudit{}, 1, "organization_id = 0")
	var serverAudit model.ServerAudit
	mustFindDrill(t, db, &serverAudit, "org A server audit", "object_id = ?", fx.marker+"-audit-a")
	if serverAudit.OrganizationId != fx.orgA || serverAudit.OperatorUserId != fx.orgAAdmin ||
		serverAudit.OperatorName != fx.marker+"-a-admin" ||
		serverAudit.Action != model.ServerAuditActionOrganizationUserCreate ||
		serverAudit.Result != model.ServerAuditResultSuccess || serverAudit.Context != "role=org_member" {
		t.Fatal("org A server audit state changed")
	}
	mustFindDrill(t, db, &serverAudit, "org B server audit", "object_id = ?", fx.marker+"-audit-b")
	if serverAudit.OrganizationId != fx.orgB || serverAudit.OperatorUserId != fx.globalAdminID ||
		serverAudit.Action != model.ServerAuditActionOrganizationDisable ||
		serverAudit.Result != model.ServerAuditResultSuccess || serverAudit.Context != "status=disabled" {
		t.Fatal("org B server audit state changed")
	}
	mustFindDrill(t, db, &serverAudit, "org-0 server audit", "object_id = ?", fx.marker+"-audit-global")
	if serverAudit.OrganizationId != 0 || serverAudit.Action != model.ServerAuditActionOrganizationDelete ||
		serverAudit.Context != "retained_history=1" {
		t.Fatal("org-0 server audit state changed")
	}

	requireOrgCount("address books", &model.AddressBook{}, 2, "")
	var addressBook model.AddressBook
	mustFindDrill(t, db, &addressBook, "org A address book", "id = ?", fx.marker+"-ab-a")
	if addressBook.UserId != fx.orgAAdmin || addressBook.CollectionId != fx.orgACollectionID ||
		addressBook.Password != fx.orgAABPassword || addressBook.Hash != fx.orgAABHash ||
		addressBook.Hostname != fx.marker+"-ab-host-a" || addressBook.Alias != fx.marker+"-ab-alias-a" ||
		!strings.Contains(string(addressBook.Tags), "stage6") {
		t.Fatal("org A address book state changed")
	}
	mustFindDrill(t, db, &addressBook, "org B address book", "id = ?", fx.marker+"-ab-b")
	if addressBook.UserId != fx.orgBMember || addressBook.Password != fx.orgBABPassword ||
		addressBook.Hostname != fx.marker+"-ab-host-b" {
		t.Fatal("org B address book state changed")
	}
	requireOrgCount("address book collections", &model.AddressBookCollection{}, 1, "")
	var collection model.AddressBookCollection
	mustFindDrill(t, db, &collection, "org A collection", "id = ?", fx.orgACollectionID)
	if collection.UserId != fx.orgAAdmin || collection.Name != fx.marker+"-collection" {
		t.Fatal("org A collection state changed")
	}
	requireOrgCount("address book rules", &model.AddressBookCollectionRule{}, 1, "")
	var rule model.AddressBookCollectionRule
	mustFindDrill(t, db, &rule, "org A collection rule", "user_id = ?", fx.orgAAdmin)
	if rule.CollectionId != fx.orgACollectionID || rule.Rule != model.ShareAddressBookRuleRuleRead ||
		rule.Type != model.ShareAddressBookRuleTypePersonal || rule.ToId != fx.orgAAdmin {
		t.Fatal("org A collection rule state changed")
	}
	requireOrgCount("tags", &model.Tag{}, 1, "")
	var tag model.Tag
	mustFindDrill(t, db, &tag, "org A tag", "user_id = ?", fx.orgAAdmin)
	if tag.Name != fx.marker+"-tag" || tag.Color != 42 || tag.CollectionId != fx.orgACollectionID {
		t.Fatal("org A tag state changed")
	}
	requireOrgCount("share records", &model.ShareRecord{}, 2, "")
	var share model.ShareRecord
	mustFindDrill(t, db, &share, "org A share", "share_token = ?", fx.marker+"-share-a")
	if share.UserId != fx.orgAAdmin || share.PeerId != fx.orgAPeer1 || share.PasswordType != "password" ||
		share.Password != fx.orgASharePassword || share.CredentialFormat != model.ShareCredentialHash || share.Expire != 3600 {
		t.Fatal("org A share record state changed")
	}
	mustFindDrill(t, db, &share, "org B share", "share_token = ?", fx.marker+"-share-b")
	if share.UserId != fx.orgBMember || share.PeerId != fx.orgBPeer ||
		share.Password != fx.orgBSharePassword || share.CredentialFormat != model.ShareCredentialPassword || share.Expire != 0 {
		t.Fatal("org B share record state changed")
	}
}

func assertDrillNoSecrets(t *testing.T, label, text string) {
	t.Helper()
	for _, secret := range []string{
		drillArchivePassword, drillSecretEncryptionKey, drillMFAPlainA, drillMFAPlainB,
		drillPrivateKey,
	} {
		if strings.Contains(text, secret) {
			t.Fatalf("%s leaked a secret value", label)
		}
	}
}

// TestOrganizationProductArchiveRestoreDrill exercises the product backup
// archive across a full stop/restore cycle for a multi-organization dataset:
// enabled and disabled organizations, delegated org roles, MFA enrollment and
// pending challenges, active/expired/deleted sessions, device tokens and
// deployments, login/audit/server-audit rows, address-book data and schema-314
// backfill markers. The archive is age-encrypted; it contains every secret
// (environment, server private key, database), so the password and synthetic
// secrets must stay out of restore output and logs. Restore uses matching
// app version/commit and a clean destination; version/engine mismatches and
// overlay behavior remain covered by the existing backup/restore tests.
func TestOrganizationProductArchiveRestoreDrill(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, drillSecretEncryptionKey)

	root := t.TempDir()
	sourcePaths := drillBackupPaths(filepath.Join(root, "source"))
	restoredPaths := drillBackupPaths(filepath.Join(root, "restored"))
	prepareDrillSourceLayout(t, sourcePaths)
	prepareCleanDrillDestination(t, restoredPaths)

	sourceDB, sourceSQL := openDrillSQLite(t, sourcePaths.APIDBPath)
	t.Cleanup(func() { _ = sourceSQL.Close() })
	useDrillGlobals(t, sourceDB, false)
	mustNoError(t, Migrate(DatabaseVersion))
	fx := seedDrillOrganizationState(t, sourceDB)
	assertDrillOrganizationState(t, sourceDB, fx)

	var archive bytes.Buffer
	exportResult, err := (&service.BackupService{}).Export(service.BackupRequest{
		Writer: &archive,
		Paths:  sourcePaths,
		DB:     sourceDB,
		Environment: []string{
			"RUSTDESK_API_APP_ORGANIZATIONS_ENABLED=true",
			"SECRET_ENCRYPTION_KEY=" + drillSecretEncryptionKey,
		},
		Password:   drillArchivePassword,
		AppVersion: drillAppVersion,
		AppCommit:  drillAppCommit,
		Now:        func() time.Time { return time.Date(2026, 12, 22, 10, 11, 12, 0, time.UTC) },
	})
	mustNoError(t, err)
	if !exportResult.Encrypted || exportResult.Bytes != int64(archive.Len()) || exportResult.Entries == 0 {
		t.Fatalf("encrypted export result = %+v, archive bytes = %d", exportResult, archive.Len())
	}
	archiveBytes := archive.Bytes()
	for _, forbidden := range []string{service.BackupManifestName, drillMFAPlainA, drillPrivateKey, drillArchivePassword} {
		if bytes.Contains(archiveBytes, []byte(forbidden)) {
			t.Fatal("encrypted archive exposes plaintext entry names or secret material")
		}
	}
	archivePath := filepath.Join(root, "deskforge-drill-backup.zip.age")
	mustNoError(t, os.WriteFile(archivePath, archiveBytes, 0o600))

	// Stop the source service before restoring: close its database connection.
	mustNoError(t, sourceSQL.Close())
	if err := sourceSQL.Ping(); err == nil {
		t.Fatal("source database connection is still open after simulated stop")
	}

	var restoreOut bytes.Buffer
	restoreResult, err := (&service.BackupService{}).Restore(service.BackupRestoreOptions{
		ArchivePath:    archivePath,
		Password:       drillArchivePassword,
		Paths:          restoredPaths,
		Config:         &config.Config{Gorm: config.Gorm{Type: config.TypeSqlite}},
		ConfigFile:     restoredPaths.ConfigFile,
		CurrentVersion: drillAppVersion,
		CurrentCommit:  drillAppCommit,
		WorkDir:        filepath.Join(root, "restore-work"),
		Stdout:         &restoreOut,
	})
	mustNoError(t, err)
	if restoreResult.SchemaVersion != service.BackupSchemaVersion || restoreResult.SchemaVersion == DatabaseVersion {
		t.Fatalf("restore manifest schema version = %d, want archive layout %d", restoreResult.SchemaVersion, service.BackupSchemaVersion)
	}
	if restoreResult.AppVersion != drillAppVersion || restoreResult.AppCommit != drillAppCommit ||
		restoreResult.DatabaseEngine != config.TypeSqlite {
		t.Fatal("restore identity fields do not match the exported archive")
	}
	if restoreResult.Entries == 0 || restoreResult.AppliedEntries == 0 || restoreResult.AppliedEntries >= restoreResult.Entries {
		t.Fatalf("restore entries = %d, applied = %d", restoreResult.Entries, restoreResult.AppliedEntries)
	}
	safetyPrefix := filepath.Join(restoredPaths.APIDataDir, service.BackupRestoreDirName) + string(filepath.Separator)
	if restoreResult.SafetyDir == "" || !strings.HasPrefix(restoreResult.SafetyDir, safetyPrefix) {
		t.Fatalf("restore safety directory %q is not under %q", restoreResult.SafetyDir, safetyPrefix)
	}
	restoreLogPath := filepath.Join(restoreResult.SafetyDir, "restore.log")
	restoreLog, err := os.ReadFile(restoreLogPath)
	mustNoError(t, err)
	logText := string(restoreLog)
	for _, want := range []string{
		"restore start archive=", "restored database/api.sqlite3", "staged config/config.yaml",
		"deployment files staged", "restore complete; restart the DeskForge services",
	} {
		if !strings.Contains(logText, want) {
			t.Fatalf("restore.log is missing %q", want)
		}
	}
	if restoreResult.StagedConfigPath == "" {
		t.Fatal("configuration staging was not reported")
	}
	stagedConfig, err := os.ReadFile(restoreResult.StagedConfigPath)
	mustNoError(t, err)
	if string(stagedConfig) != drillConfigContent() {
		t.Fatal("staged configuration does not match the archived configuration")
	}
	configInfo, err := os.Stat(restoreResult.StagedConfigPath)
	mustNoError(t, err)
	if configInfo.Mode().Perm() != 0o600 {
		t.Fatalf("staged configuration mode = %04o, want 0600", configInfo.Mode().Perm())
	}
	if restoreResult.StagedDeploymentDir == "" {
		t.Fatal("deployment staging was not reported")
	}
	stagedEnv, err := os.ReadFile(filepath.Join(restoreResult.StagedDeploymentDir, ".env"))
	mustNoError(t, err)
	if string(stagedEnv) != drillDeploymentEnv() {
		t.Fatal("staged deployment .env does not match the archived deployment file")
	}
	stagedCompose, err := os.ReadFile(filepath.Join(restoreResult.StagedDeploymentDir, "compose.yaml"))
	mustNoError(t, err)
	if string(stagedCompose) != "services: {}\n" {
		t.Fatal("staged compose.yaml does not match the archived deployment file")
	}
	assertDrillNoSecrets(t, "restore stdout", restoreOut.String())
	assertDrillNoSecrets(t, "restore.log", logText)
	if !strings.Contains(restoreOut.String(), "restore complete; restart the DeskForge services") {
		t.Fatal("restore stdout does not report completion")
	}

	for _, tc := range []struct {
		name    string
		path    string
		content string
		mode    os.FileMode
	}{
		{"api note", filepath.Join(restoredPaths.APIDataDir, "note.txt"), "api-drill-note", 0o644},
		{"upload", filepath.Join(restoredPaths.UploadsDir, "logo.png"), "drill-upload", 0o644},
		{"artifact", filepath.Join(restoredPaths.ArtifactsDir, "output", "1", "build.zip"), "drill-artifact", 0o644},
	} {
		data, readErr := os.ReadFile(tc.path)
		mustNoError(t, readErr)
		if string(data) != tc.content {
			t.Fatalf("restored %s content changed", tc.name)
		}
		info, statErr := os.Stat(tc.path)
		mustNoError(t, statErr)
		if info.Mode().Perm() != tc.mode {
			t.Fatalf("restored %s mode = %04o, want %04o", tc.name, info.Mode().Perm(), tc.mode)
		}
	}
	privateInfo, err := os.Stat(restoredPaths.PrivateKeyFile)
	mustNoError(t, err)
	if privateInfo.Mode().Perm() != 0o600 {
		t.Fatalf("restored private key mode = %04o, want 0600", privateInfo.Mode().Perm())
	}
	publicInfo, err := os.Stat(restoredPaths.PublicKeyFile)
	mustNoError(t, err)
	if publicInfo.Mode().Perm() != 0o644 {
		t.Fatalf("restored public key mode = %04o, want 0644", publicInfo.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(restoredPaths.APIDataDir, "log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("excluded log directory was restored: %v", err)
	}

	nativeRestored, err := gorm.Open(sqlite.Open(restoredPaths.NativeDBPath), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	mustNoError(t, err)
	var nativeValue string
	mustNoError(t, nativeRestored.Raw("SELECT value FROM peer").Scan(&nativeValue).Error)
	if nativeValue != "native-drill" {
		t.Fatalf("restored native database marker = %q", nativeValue)
	}
	nativeSQL, err := nativeRestored.DB()
	mustNoError(t, err)
	mustNoError(t, nativeSQL.Close())

	restoredDB, restoredSQL := openDrillSQLite(t, restoredPaths.APIDBPath)
	t.Cleanup(func() { _ = restoredSQL.Close() })
	useDrillGlobals(t, restoredDB, true)
	assertDrillOrganizationState(t, restoredDB, fx)

	// The real flag-on startup gate must be idempotent on restored data: no
	// re-attribution, duplicate markers or schema change.
	mustNoError(t, DatabaseAutoUpdate())
	assertDrillOrganizationState(t, restoredDB, fx)
	if got := organizationRowCount(t, restoredDB, &model.Version{}, ""); got != 1 {
		t.Fatalf("startup added a version row: %d", got)
	}

	us := &service.UserService{}
	user, token, err := us.InfoByAccessTokenChecked(context.Background(), fx.orgAAdminToken)
	if err != nil || user.Id != fx.orgAAdmin || user.OrganizationId != fx.orgA ||
		user.OrgRole != model.OrgRoleAdmin || token.Id == 0 {
		t.Fatal("restored active org A token is not accepted")
	}
	for _, tc := range []struct {
		label     string
		token     string
		wantAllow bool
	}{
		{"expired", fx.orgAMemberExpiredToken, false},
		{"deleted", fx.orgADeletedToken, false},
		{"disabled-org", fx.orgBAdminToken, false},
	} {
		gotUser, _, authErr := us.InfoByAccessTokenChecked(context.Background(), tc.token)
		if authErr != nil {
			t.Fatalf("%s token lookup failed: %v", tc.label, authErr)
		}
		if (gotUser.Id != 0) != tc.wantAllow {
			t.Fatalf("%s token allowed = %v, want %v", tc.label, gotUser.Id != 0, tc.wantAllow)
		}
	}

	principal, err := service.ResolvePrincipal(restoredDB, fx.orgAAdmin)
	mustNoError(t, err)
	if principal.OrgRole != model.OrgRoleAdmin || principal.Organization == nil || principal.Organization.Id != fx.orgA ||
		principal.Scope.Global || principal.Scope.OrgId != fx.orgA ||
		!model.HasOrgPermission(principal.OrgRole, model.OrgPermissionUsersUpdate) {
		t.Fatal("restored org A admin principal is invalid")
	}
	operator, err := service.ResolvePrincipal(restoredDB, fx.orgAOperator)
	mustNoError(t, err)
	if operator.OrgRole != model.OrgRoleOperator || operator.Organization.Id != fx.orgA ||
		model.HasOrgPermission(operator.OrgRole, model.OrgPermissionUsersUpdate) ||
		!model.HasOrgPermission(operator.OrgRole, model.OrgPermissionDevicesUpdate) {
		t.Fatal("restored org A operator principal permissions changed")
	}
	auditor, err := service.ResolvePrincipal(restoredDB, fx.orgAAuditor)
	mustNoError(t, err)
	if auditor.OrgRole != model.OrgRoleAuditor || auditor.Organization.Id != fx.orgA ||
		!model.HasOrgPermission(auditor.OrgRole, model.OrgPermissionAuditRead) ||
		model.HasOrgPermission(auditor.OrgRole, model.OrgPermissionDevicesUpdate) {
		t.Fatal("restored org A auditor principal permissions changed")
	}
	if _, err := service.ResolvePrincipal(restoredDB, fx.orgBAdmin); !errors.Is(err, service.ErrOrgContextDenied) {
		t.Fatalf("restored disabled-org principal error = %v, want ErrOrgContextDenied", err)
	}
	var disabledAdmin model.User
	mustFindDrill(t, restoredDB, &disabledAdmin, "disabled org B admin", "id = ?", fx.orgBAdmin)
	loginToken, challenge, err := us.BeginAdminLogin(&disabledAdmin, &model.LoginLog{
		Client: model.LoginLogClientWebAdmin, Type: model.LoginLogTypeAccount,
	}, nil, 0)
	if !errors.Is(err, service.ErrOrganizationDisabled) || loginToken != nil || challenge != "" {
		t.Fatalf("disabled-org login error = %v, token/challenge issued = %v/%v", err, loginToken != nil, challenge != "")
	}
}
