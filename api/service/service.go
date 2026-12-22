package service

import (
	"log/slog"

	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/lib/lock"
	"rustdesk-server/api/model"
)

type Service struct {
	*UserService
	*AddressBookService
	*TagService
	*PeerService
	*AccessService
	*GroupService
	*OauthService
	*LoginLogService
	*AuditService
	*ServerAuditService
	*ShareRecordService
	*ServerCmdService
	*LdapService
	*AppService
	*CustomBuildService
	*CustomPresetService
	*SoftwareReleaseService
	*GithubBuildConfigService
	*DeviceTokenService
	*DeviceDeploymentService
	*LicenseService
	*BackupService
}

var Config *config.Config
var DB *gorm.DB
var Logger *slog.Logger
var Jwt *jwt.Jwt
var Lock lock.Locker

var AllService *Service

func New(c *config.Config, g *gorm.DB, l *slog.Logger, j *jwt.Jwt, lo lock.Locker) *Service {
	Config = c
	DB = g
	Logger = l
	Jwt = j
	Lock = lo
	AllService = &Service{LicenseService: &LicenseService{}, BackupService: &BackupService{}}
	return AllService
}

// Paginate bounds every list query: page 1 and 10 rows by default, at most
// model.MaxPageSize rows, and an offset that cannot overflow (see
// model.NormalizePagination).
func Paginate(page, pageSize uint) func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		page, pageSize = model.NormalizePagination(page, pageSize)
		offset := (page - 1) * pageSize
		return db.Offset(int(offset)).Limit(int(pageSize))
	}
}
