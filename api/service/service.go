package service

import (
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/lib/lock"
	"rustdesk-server/api/model"
)

type Service struct {
	//AdminService     *AdminService
	//AdminRoleService *AdminRoleService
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
	*LicenseService
}

type Dependencies struct {
	Config *config.Config
	DB     *gorm.DB
	Logger *log.Logger
	Jwt    *jwt.Jwt
	Lock   *lock.Locker
}

var Config *config.Config
var DB *gorm.DB
var Logger *log.Logger
var Jwt *jwt.Jwt
var Lock lock.Locker

var AllService *Service

func New(c *config.Config, g *gorm.DB, l *log.Logger, j *jwt.Jwt, lo lock.Locker) *Service {
	Config = c
	DB = g
	Logger = l
	Jwt = j
	Lock = lo
	AllService = &Service{LicenseService: &LicenseService{}}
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

func CommonEnable() func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Where("status = ?", model.COMMON_STATUS_ENABLE)
	}
}
