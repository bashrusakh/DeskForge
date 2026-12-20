package global

import (
	"github.com/gin-gonic/gin"
	ut "github.com/go-playground/universal-translator"
	"github.com/go-playground/validator/v10"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/spf13/viper"
	"gorm.io/gorm"
	"log/slog"
	"rustdesk-server/api/config"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/lib/lock"
	"rustdesk-server/api/utils"
)

var (
	DB         *gorm.DB
	Logger     *slog.Logger
	ConfigPath string = ""
	Config     config.Config
	Viper      *viper.Viper
	Validator  struct {
		Validate    *validator.Validate
		UT          *ut.UniversalTranslator
		VTrans      ut.Translator
		ValidStruct func(*gin.Context, interface{}) []string
		ValidVar    func(ctx *gin.Context, field interface{}, tag string) []string
	}
	Jwt           *jwt.Jwt
	Lock          lock.Locker
	Localizer     func(lang string) *i18n.Localizer
	LoginLimiter  *utils.LoginLimiter
	RateLimiter   *utils.RateLimiter
	ReportLimiter *utils.ReportLimiter
)
