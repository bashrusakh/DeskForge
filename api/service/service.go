package service

import (
	"log/slog"

	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/lib/lock"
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
	*GithubBuildConfigService
	*DeviceTokenService
	*DeviceDeploymentService
	*LicenseService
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
	AllService = &Service{LicenseService: &LicenseService{}}
	return AllService
}

func Paginate(page, pageSize uint) func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		if page == 0 {
			page = 1
		}
		if pageSize == 0 {
			pageSize = 10
		}
		offset := (page - 1) * pageSize
		return db.Offset(int(offset)).Limit(int(pageSize))
	}
}
