package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// Config serves the admin config endpoints. networkEnumerator is nil in
// production and only injected by tests so enumeration never touches a live
// network there.
type Config struct {
	networkEnumerator service.NetworkEnumerator
}

// RelayEndpoint keeps the single-endpoint response separate from native routing.
func (co *Config) relayEndpoint() string {
	return service.ConfiguredRelayEndpoint(global.Config.Rustdesk.RelayServer, os.Getenv, func() (string, error) {
		command, err := service.ParseServerCommand(model.ServerCmdTargetIdServer, "rsc", "")
		if err != nil {
			return "", err
		}
		return (&service.ServerCmdService{}).SendCmd(global.Config.Admin.IdServerPort-1, command)
	})
}

// ServerConfig RUSTDESK
// @Tags ADMIN
// @Summary RUSTDESK
// @Description ,webclientapi-server
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/config/server [get]
// @Security token
func (co *Config) ServerConfig(c *gin.Context) {
	cf := &response.ServerConfigResponse{
		IdServer:    global.Config.Rustdesk.IdServer,
		Key:         global.Config.Rustdesk.Key,
		RelayServer: co.relayEndpoint(),
		ApiServer:   global.Config.Rustdesk.ApiServer,
	}
	response.Success(c, cf)
}

// AppConfig APP
// @Tags ADMIN
// @Summary APP
// @Description APP
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/config/app [get]
// @Security token
func (co *Config) AppConfig(c *gin.Context) {
	response.Success(c, &gin.H{
		"web_client":   global.Config.App.WebClient,
		"ws_proxy":     global.Config.Rustdesk.GatewayEnabled(),
		"show_swagger": global.Config.App.ShowSwagger,
	})
}

// AllConfig
// @Tags ADMIN
// @Summary Get all admin configuration
// @Description Admin-only configuration used by the admin panel. The public_* keys are optional external/public addresses used only to prefill the Custom Client Builder's server fields; they are distinct from the operational id_server/relay_server/api_server values, which may hold internal/Docker addresses.
// @Produce json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/config/all [get]
// @Security token
func (co *Config) AllConfig(c *gin.Context) {
	// RegistrationAvailable is the single registration policy owner; it reads
	// package configuration and does not depend on service initialization.
	register := (&service.UserService{}).RegistrationAvailable()
	response.Success(c, &gin.H{
		"id_server":           global.Config.Rustdesk.IdServer,
		"relay_server":        co.relayEndpoint(),
		"api_server":          global.Config.Rustdesk.ApiServer,
		"public_id_server":    global.Config.Rustdesk.PublicIdServer,
		"public_relay_server": global.Config.Rustdesk.PublicRelayServer,
		"public_api_server":   global.Config.Rustdesk.PublicApiServer,
		"key":                 global.Config.Rustdesk.Key,
		"ws_host":             global.Config.Rustdesk.WsHost,
		"web_client":          global.Config.App.WebClient,
		"register":            register,
		"show_swagger":        global.Config.App.ShowSwagger,
		"token_expire":        global.Config.App.TokenExpire.String(),
		"title":               global.Config.Admin.Title,
		"lang":                global.Config.Lang,
		"backup_enabled":      global.Config.Backup.Enabled,
	})
}

// ServerAddresses lists the server's own network interface addresses for
// prefilling the Custom Client Builder's server fields (issue #82).
// @Tags ADMIN
// @Summary List server interface addresses
// @Description Admin-only, server-side enumeration of the server's own network interface addresses, each labeled with its interface name and address family (ipv4/ipv6). Interfaces that are down or loopback and loopback/unspecified/multicast/link-local addresses are excluded; the remaining addresses may still be internal or Docker bridge/container addresses, so the client must present them as the server's own interface addresses. No external address lookup is performed.
// @Produce json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/config/server_addresses [get]
// @Security token
func (co *Config) ServerAddresses(c *gin.Context) {
	enumerate := co.networkEnumerator
	if enumerate == nil {
		enumerate = service.SystemNetworkInterfaces
	}
	addresses, err := service.ListServerAddressCandidates(enumerate)
	if err != nil {
		response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "failed to enumerate server addresses")
		return
	}
	response.Success(c, &gin.H{
		"addresses": addresses,
	})
}

// AdminConfig returns public admin branding, with optional authenticated greeting data.
// @Tags ADMIN
// @Summary Get public admin configuration
// @Description Public pre-authentication route returning the admin title, the application version, commit and beta marker, and, when a valid api-token is supplied, the personalized greeting. version is the same value /api/version reports; commit is the short source commit; beta is true only for beta-channel images.
// @Produce  json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/config/admin [get]
func (co *Config) AdminConfig(c *gin.Context) {

	app := service.AllService.AppService
	version := app.GetAppVersion()
	commit := app.GetAppCommit()
	beta := app.IsBeta()

	u := &model.User{}
	token := c.GetHeader("api-token")
	if token != "" {
		u, _ = service.AllService.UserService.InfoByAccessToken(token)
		if !service.AllService.UserService.CheckUserEnable(u) {
			u.Id = 0
		}
	}

	if u.Id == 0 {
		response.Success(c, &gin.H{
			"title":   global.Config.Admin.Title,
			"version": version,
			"commit":  commit,
			"beta":    beta,
		})
		return
	}

	hello := global.Config.Admin.Hello
	if hello == "" {
		helloFile := global.Config.Admin.HelloFile
		if helloFile != "" {
			b, err := os.ReadFile(helloFile)
			if err == nil && len(b) > 0 {
				hello = string(b)
			}
		}
	}

	//replace {{username}} to username
	hello = strings.Replace(hello, "{{username}}", u.Username, -1)
	response.Success(c, &gin.H{
		"title":   global.Config.Admin.Title,
		"hello":   hello,
		"version": version,
		"commit":  commit,
		"beta":    beta,
	})
}

// ProductSettings reports only explicitly supported product values, including
// their active and desired sources. Infrastructure and secret settings are not
// part of this contract. Writes are staged until the API restarts.
// @Tags ADMIN
// @Summary Read product configuration and precedence
// @Produce json
// @Success 200 {object} response.Response
// @Failure 503 {object} response.Response
// @Router /admin/config/product_settings [get]
// @Security token
func (co *Config) ProductSettings(c *gin.Context) {
	if service.RuntimeProductSettings == nil {
		response.FailStatus(c, http.StatusServiceUnavailable, 503, "product configuration is unavailable")
		return
	}
	settings, err := service.RuntimeProductSettings.Status()
	if err != nil {
		response.FailStatus(c, http.StatusServiceUnavailable, 503, "failed to read product configuration")
		return
	}
	response.Success(c, gin.H{
		"settings":          settings,
		"generation":        service.RuntimeProductSettings.Generation(),
		"restart_available": service.RuntimeProductSettings.RestartSignal() != nil,
		"domain":            service.RuntimeProductSettings.Domain(),
	})
}

// ProductSettingSave is the JSON body of the save route: the setting name and
// its JSON-encoded value.
type ProductSettingSave struct {
	Name  string          `json:"name" validate:"required"`
	Value json.RawMessage `json:"value" validate:"required"`
}

// ProductSettingReset is the JSON body of the reset route: the name of the
// override to remove. A non-empty value is rejected by the service.
type ProductSettingReset struct {
	Name string `json:"name" validate:"required"`
}

// SaveProductSetting persists a validated override; it does not change the
// running API. The operator must explicitly apply it by restarting the API.
// @Tags ADMIN
// @Summary Save a product configuration override
// @Accept json
// @Produce json
// @Param body body admin.ProductSettingSave true "Setting name and JSON value"
// @Success 200 {object} response.Response
// @Failure 403 {object} response.Response
// @Router /admin/config/product_settings/save [post]
// @Security token
func (co *Config) SaveProductSetting(c *gin.Context) {
	co.changeProductSetting(c, false)
}

// ResetProductSetting removes an override so the current deployment fallback
// becomes effective after restart.
// @Tags ADMIN
// @Summary Reset a product configuration override
// @Accept json
// @Produce json
// @Param body body admin.ProductSettingReset true "Setting name"
// @Success 200 {object} response.Response
// @Failure 403 {object} response.Response
// @Router /admin/config/product_settings/reset [post]
// @Security token
func (co *Config) ResetProductSetting(c *gin.Context) {
	co.changeProductSetting(c, true)
}

func (co *Config) changeProductSetting(c *gin.Context, reset bool) {
	settings := service.RuntimeProductSettings
	if settings == nil {
		response.FailStatus(c, http.StatusServiceUnavailable, 503, "product configuration is unavailable")
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
	var form ProductSettingSave
	if err := c.ShouldBindJSON(&form); err != nil {
		response.FailStatus(c, http.StatusBadRequest, 400, "invalid product setting request")
		return
	}
	u := service.AllService.UserService.CurUser(c)
	err := settings.Change(u.Id, c.GetString("token"), c.ClientIP(), form.Name, form.Value, reset)
	switch {
	case err == nil:
		response.Success(c, nil)
	case errors.Is(err, service.ErrRecentLogin):
		response.FailStatus(c, http.StatusForbidden, 403, "RecentLoginRequired")
	case errors.Is(err, service.ErrProductSettingDenied):
		response.FailStatus(c, http.StatusForbidden, 403, "NoAccess")
	case errors.Is(err, service.ErrProductRestartPending):
		response.FailStatus(c, http.StatusConflict, 409, "RestartPending")
	case service.IsEntitlementError(err):
		response.FailEntitlement(c, err)
	case errors.Is(err, service.ErrProductSettingInvalid), errors.Is(err, service.ErrProductSettingLocked):
		response.FailStatus(c, http.StatusBadRequest, 400, err.Error())
	default:
		response.FailStatus(c, http.StatusServiceUnavailable, 503, "failed to save product configuration")
	}
}

// ApplyProductSettings requests an API-only restart after a recent full login.
// @Tags ADMIN
// @Summary Apply staged product configuration
// @Produce json
// @Success 200 {object} response.Response
// @Router /admin/config/product_settings/apply [post]
// @Security token
func (co *Config) ApplyProductSettings(c *gin.Context) {
	settings := service.RuntimeProductSettings
	if settings == nil {
		response.FailStatus(c, http.StatusServiceUnavailable, 503, "product configuration is unavailable")
		return
	}
	u := service.AllService.UserService.CurUser(c)
	err := settings.RequestRestart(u.Id, c.GetString("token"), c.ClientIP())
	switch {
	case err == nil:
		response.Success(c, gin.H{"generation": settings.Generation()})
	case errors.Is(err, service.ErrRecentLogin):
		response.FailStatus(c, http.StatusForbidden, 403, "RecentLoginRequired")
	case errors.Is(err, service.ErrProductSettingDenied):
		response.FailStatus(c, http.StatusForbidden, 403, "NoAccess")
	case errors.Is(err, service.ErrProductRestartUnavailable), errors.Is(err, service.ErrProductRestartPending), errors.Is(err, service.ErrProductNoChanges):
		response.FailStatus(c, http.StatusConflict, 409, err.Error())
	default:
		response.FailStatus(c, http.StatusServiceUnavailable, 503, "failed to apply product configuration")
	}
}

// releaseManifestFetcher reads the published release manifest for the
// explicit update check. It is a variable so a test can inject a fake and no
// request leaves the process.
var releaseManifestFetcher = service.NewReleaseManifestFetcher()

// doctorService builds the read-only doctor from the running server's
// configuration owners. The doctor never writes a file, never changes the
// configuration and only reaches the network on an explicit update check.
func doctorService() *service.Doctor {
	var license *service.LicenseService
	if service.AllService != nil {
		license = service.AllService.LicenseService
	}
	return service.NewDoctor(service.DoctorOptions{
		Config:          &global.Config,
		Getenv:          os.Getenv,
		App:             &service.AppService{},
		ProductSettings: service.RuntimeProductSettings,
		License:         license,
		SchemaVersion:   func() (int, error) { return service.CurrentSchemaVersion(service.DB) },
		Fetcher:         releaseManifestFetcher,
	})
}

// Doctor reports the read-only upgrade and configuration state of the running
// server.
// @Tags ADMIN
// @Summary Read the upgrade and configuration doctor report
// @Description Administrator-only, read-only report of the running deployment. It lists the build identity, whether each tracked operator environment setting is set (never its value), the disabled optional features with a hint naming the environment setting to change only when an operator action exists, and the deployment checks that affect an upgrade: the deployment mount, metrics ports that reuse a listener port and the artifact storage backup coverage. The report never changes the configuration and never contacts the network.
// @Produce json
// @Success 200 {object} response.Response{data=service.DoctorReport}
// @Failure 500 {object} response.Response
// @Router /admin/config/doctor [get]
// @Security token
func (co *Config) Doctor(c *gin.Context) {
	response.Success(c, doctorService().Report())
}

// UpdateCheck reads the published release manifest on an explicit
// administrator action. It is the only path that reaches the network: no
// startup, page load or background task performs it.
// @Tags ADMIN
// @Summary Check the published release manifest
// @Description Administrator-only, explicit update check. It reads the published release manifest from its fixed location, compares it with the running version and commit and returns whether a newer release exists, its release notes link and the published advisories. An unreachable or unreadable manifest is reported as an unavailable check and the server stays on the running release. The request never changes the deployment.
// @Produce json
// @Success 200 {object} response.Response{data=service.UpdateCheckResult}
// @Failure 503 {object} response.Response
// @Router /admin/config/update_check [post]
// @Security token
func (co *Config) UpdateCheck(c *gin.Context) {
	result, err := doctorService().CheckUpdate(c.Request.Context())
	if err != nil {
		response.FailStatus(c, http.StatusServiceUnavailable, 503, "the release update check is unavailable")
		return
	}
	response.Success(c, result)
}
