package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

// RuntimeProductSettings is initialized once, before the HTTP server starts.
var RuntimeProductSettings *ProductSettings

type productField struct {
	name, env, group string
	standaloneLocked bool
	secret           bool
	get              func(*config.Config) any
	set              func(*config.Config, json.RawMessage) error
}

// field binds each catalog entry to one typed config field; no generic Viper
// key assignment or arbitrary environment/secret storage is possible.
func field[T any](name, env, group string, locked bool, ptr func(*config.Config) *T, validate func(T) error) productField {
	return productField{
		name: name, env: env, group: group, standaloneLocked: locked,
		get: func(cfg *config.Config) any { return *ptr(cfg) },
		set: func(cfg *config.Config, raw json.RawMessage) error {
			var value T
			if len(raw) > 4096 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &value) != nil {
				return errors.New("invalid setting value type")
			}
			if validate != nil {
				if err := validate(value); err != nil {
					return err
				}
			}
			*ptr(cfg) = value
			return nil
		},
	}
}

func intRange(minimum, maximum int) func(int) error {
	return func(v int) error {
		if v < minimum || v > maximum {
			return errors.New("setting is out of range")
		}
		return nil
	}
}

func plainText(maximum int, optional bool) func(string) error {
	return func(v string) error {
		if (!optional && v == "") || len(v) > maximum || strings.TrimSpace(v) != v || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return errors.New("invalid setting text")
		}
		return nil
	}
}

func endpoint(optional bool, schemes ...string) func(string) error {
	return func(v string) error {
		if optional && v == "" {
			return nil
		}
		if err := plainText(1024, false)(v); err != nil {
			return err
		}
		if strings.IndexFunc(v, unicode.IsSpace) >= 0 || strings.Contains(v, "\\") {
			return errors.New("invalid endpoint")
		}
		if len(schemes) == 0 {
			if strings.Contains(v, "/") {
				return errors.New("expected host or host:port")
			}
			if err := validateEndpointAddress(v); err != nil {
				if errors.Is(err, errEndpointPort) {
					return errors.New("invalid endpoint port")
				}
				return errors.New("invalid endpoint")
			}
			return nil
		}
		u, err := url.Parse(v)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return errors.New("invalid endpoint")
		}
		if port := u.Port(); port != "" {
			n, err := strconv.Atoi(port)
			if err != nil || n < 1 || n > 65535 {
				return errors.New("invalid endpoint port")
			}
		}
		for _, scheme := range schemes {
			if u.Scheme == scheme {
				return nil
			}
		}
		return errors.New("invalid endpoint scheme")
	}
}

func sessionLifetime() productField {
	return productField{
		name: "app.token-expire", env: "RUSTDESK_API_APP_TOKEN_EXPIRE", group: "security",
		get: func(c *config.Config) any { return c.App.TokenExpire.String() },
		set: func(c *config.Config, raw json.RawMessage) error {
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return errors.New("invalid session lifetime")
			}
			d, err := time.ParseDuration(value)
			if err != nil || d < time.Minute || d > 365*24*time.Hour {
				return errors.New("invalid session lifetime")
			}
			c.App.TokenExpire = d
			return nil
		},
	}
}

func trustedProxyList(value string) error {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if net.ParseIP(item) != nil {
			continue
		}
		_, network, err := net.ParseCIDR(item)
		if err != nil {
			return errors.New("expected comma-separated proxy IP addresses or CIDRs")
		}
		if bits, _ := network.Mask.Size(); bits == 0 {
			return errors.New("trusting all proxies is not allowed")
		}
	}
	return nil
}

func gatewayField() productField {
	return productField{
		name: "rustdesk.ws-proxy", env: "DESKFORGE_WS_PROXY", group: "connection", standaloneLocked: true,
		get: func(c *config.Config) any { return c.Rustdesk.GatewayEnabled() },
		set: func(c *config.Config, raw json.RawMessage) error {
			var value bool
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &value) != nil {
				return errors.New("invalid gateway setting")
			}
			c.Rustdesk.WsProxy = &value
			return nil
		},
	}
}

// Native policies remain in ServerCmdState; OAuth providers retain their
// existing storage. LDAP credentials use encrypted, write-only catalog entries.
var productCatalog = append([]productField{
	field("admin.title", "RUSTDESK_API_ADMIN_TITLE", "general", false, func(c *config.Config) *string { return &c.Admin.Title }, plainText(256, false)),
	field("app.web-client", "RUSTDESK_API_APP_WEB_CLIENT", "general", false, func(c *config.Config) *int { return &c.App.WebClient }, intRange(0, 1)),
	field("rustdesk.id-server", "RUSTDESK_API_RUSTDESK_ID_SERVER", "connection", true, func(c *config.Config) *string { return &c.Rustdesk.IdServer }, endpoint(false)),
	field("rustdesk.api-server", "RUSTDESK_API_RUSTDESK_API_SERVER", "connection", true, func(c *config.Config) *string { return &c.Rustdesk.ApiServer }, endpoint(false, "http", "https")),
	gatewayField(),
	field("gin.trust-proxy", "RUSTDESK_API_GIN_TRUST_PROXY", "connection", true, func(c *config.Config) *string { return &c.Gin.TrustProxy }, trustedProxyList),
	field("rustdesk.ws-host", "RUSTDESK_API_RUSTDESK_WS_HOST", "connection", true, func(c *config.Config) *string { return &c.Rustdesk.WsHost }, endpoint(true, "ws", "wss")),
	field("app.register", "RUSTDESK_API_APP_REGISTER", "security", false, func(c *config.Config) *bool { return &c.App.Register }, nil),
	field("app.require-admin-mfa", "RUSTDESK_API_APP_REQUIRE_ADMIN_MFA", "security", false, func(c *config.Config) *bool { return &c.App.RequireAdminMFA }, nil),
	field("app.require-org-admin-mfa", "RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA", "security", false, func(c *config.Config) *bool { return &c.App.RequireOrgAdminMFA }, nil),
	field("app.captcha-threshold", "RUSTDESK_API_APP_CAPTCHA_THRESHOLD", "security", false, func(c *config.Config) *int { return &c.App.CaptchaThreshold }, intRange(-1, 1000000)),
	field("app.ban-threshold", "RUSTDESK_API_APP_BAN_THRESHOLD", "security", false, func(c *config.Config) *int { return &c.App.BanThreshold }, intRange(0, 1000000)),
	sessionLifetime(),
	field("rustdesk.public-id-server", "RUSTDESK_API_RUSTDESK_PUBLIC_ID_SERVER", "builder", false, func(c *config.Config) *string { return &c.Rustdesk.PublicIdServer }, endpoint(true)),
	field("rustdesk.public-relay-server", "RUSTDESK_API_RUSTDESK_PUBLIC_RELAY_SERVER", "builder", false, func(c *config.Config) *string { return &c.Rustdesk.PublicRelayServer }, endpoint(true)),
	field("proxy.enable", "RUSTDESK_API_PROXY_ENABLE", "integration", false, func(c *config.Config) *bool { return &c.Proxy.Enable }, nil),
	field("proxy.host", "RUSTDESK_API_PROXY_HOST", "integration", false, func(c *config.Config) *string { return &c.Proxy.Host }, endpoint(true, "http", "https", "socks5", "socks5h")),
	field("rustdesk.public-api-server", "RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER", "builder", true, func(c *config.Config) *string { return &c.Rustdesk.PublicApiServer }, endpoint(true, "http", "https")),
	field("app.show-swagger", "RUSTDESK_API_APP_SHOW_SWAGGER", "general", false, func(c *config.Config) *int { return &c.App.ShowSwagger }, intRange(0, 1)),
}, ldapProductFields()...)

type ProductSettingStatus struct {
	Name           string `json:"name"`
	Group          string `json:"group"`
	Environment    string `json:"environment"`
	Value          any    `json:"value"`
	Source         string `json:"source"`
	Fallback       any    `json:"fallback"`
	FallbackSource string `json:"fallback_source"`
	Desired        any    `json:"desired"`
	DesiredSource  string `json:"desired_source"`
	Saved          bool   `json:"saved"`
	Locked         bool   `json:"locked"`
	Redacted       bool   `json:"redacted"`
	Secret         bool   `json:"secret"`
	Pending        bool   `json:"pending"`
}

// ProductSettings keeps an immutable startup baseline and active snapshot.
// Save/Reset persist only explicit changes; no request mutates live Config.
type ProductSettings struct {
	db               *gorm.DB
	base             config.Config
	sources          map[string]string
	standalone       bool
	active           config.Config
	activeSources    map[string]string
	generation       string
	domain           string
	restart          chan struct{}
	mutationMu       sync.Mutex
	restartRequested bool
}

func NewProductSettings(db *gorm.DB, baseline config.Config, getenv func(string) string) *ProductSettings {
	s := &ProductSettings{db: db, base: baseline, sources: make(map[string]string), standalone: getenv("DESKFORGE_DOMAIN") != ""}
	gateway := s.standalone || getenv("DESKFORGE_WS_PROXY") == "1"
	s.base.Rustdesk.WsProxy = &gateway
	s.generation = uuid.NewString()
	s.domain = getenv("DESKFORGE_DOMAIN")
	if getenv("DESKFORGE_MANAGED_API") == "1" {
		s.restart = make(chan struct{})
	}
	for _, f := range productCatalog {
		s.sources[f.name] = "default"
		// Viper's normal environment binding ignores empty variables.
		if getenv(f.env) != "" {
			s.sources[f.name] = "env"
		}
		if s.isLocked(f) {
			s.sources[f.name] = "deployment"
		}
	}
	return s
}

// A legacy authenticated/malformed proxy URL stays deployment-owned and is
// never returned by the product settings endpoint or copied into the DB.
func (s *ProductSettings) redact(f productField) bool {
	return f.name == "proxy.host" && endpoint(true, "http", "https", "socks5", "socks5h")(s.base.Proxy.Host) != nil
}

func (s *ProductSettings) isLocked(f productField) bool {
	return (s.standalone && f.standaloneLocked) || s.redact(f)
}

func validateProductConnection(c config.Config, sources map[string]string) error {
	if c.Proxy.Enable && c.Proxy.Host == "" && (sources["proxy.enable"] == "override" || sources["proxy.host"] == "override") {
		return errors.New("enabled outgoing proxy requires an address")
	}
	return validateProductLDAP(c.Ldap, sources)
}

func findProductField(name string) (productField, bool) {
	for _, f := range productCatalog {
		if f.name == name {
			return f, true
		}
	}
	return productField{}, false
}

// ldapSettingName reports whether name belongs to LDAP administration.
func ldapSettingName(name string) bool {
	return strings.HasPrefix(name, "ldap.")
}

// organizationMFASettingEnabled reports whether name is an organization-only
// setting that is currently exposed. The organization MFA policy exists only
// while the organization feature is enabled, so flag-off responses and
// mutations stay unchanged.
func organizationMFASettingEnabled(name string) bool {
	return name != "app.require-org-admin-mfa" || organizationsFeatureEnabled()
}

// ldapAdministrationEnabled reports whether the commercial ldap feature is
// available. A nil license service (test wiring) is the unrestricted default.
func ldapAdministrationEnabled() bool {
	return license().FeatureEnabled(model.LicenseFeatureLDAP)
}

// requireLDAPAdministration rejects LDAP product administration when the
// commercial ldap feature is not enabled. LDAP sign-in is a login entry and is
// never gated: stored and deployment LDAP configuration still applies at
// startup and local login keeps working.
func requireLDAPAdministration(name string) error {
	if !ldapSettingName(name) || ldapAdministrationEnabled() {
		return nil
	}
	return newFeatureEntitlementError(model.LicenseFeatureLDAP)
}

func (s *ProductSettings) resolve() (config.Config, map[string]string, map[string]string, error) {
	return s.resolveWithDB(s.db)
}

func (s *ProductSettings) resolveWithDB(db *gorm.DB) (config.Config, map[string]string, map[string]string, error) {
	var rows []model.ProductSetting
	if err := db.Find(&rows).Error; err != nil {
		return config.Config{}, nil, nil, fmt.Errorf("read product settings: %w", err)
	}
	values := make(map[string]string, len(rows))
	for _, row := range rows {
		values[row.Name] = row.Value
	}
	resolved := s.base
	sources := make(map[string]string, len(productCatalog))
	for _, f := range productCatalog {
		sources[f.name] = s.sources[f.name]
		if raw, ok := values[f.name]; ok && !s.isLocked(f) {
			if f.secret {
				if !utils.IsEncryptedSecret(raw) {
					return config.Config{}, nil, nil, fmt.Errorf("unencrypted stored product setting %s", f.name)
				}
				decrypted, err := utils.DecryptSecret(raw)
				if err != nil {
					return config.Config{}, nil, nil, fmt.Errorf("cannot decrypt product setting %s", f.name)
				}
				raw = decrypted
			}
			if err := f.set(&resolved, json.RawMessage(raw)); err != nil {
				return config.Config{}, nil, nil, fmt.Errorf("invalid stored product setting %s: %w", f.name, err)
			}
			sources[f.name] = "override"
		}
	}
	return resolved, sources, values, nil
}

// Apply is a startup-only operation. No partial config is installed on failure.
func (s *ProductSettings) Apply(cfg *config.Config) error {
	resolved, sources, _, err := s.resolve()
	if err != nil {
		return err
	}
	if err := validateProductConnection(resolved, sources); err != nil {
		return err
	}
	*cfg = resolved
	s.active = resolved
	s.activeSources = sources
	return nil
}

func (s *ProductSettings) Status() ([]ProductSettingStatus, error) {
	if s.activeSources == nil {
		return nil, errors.New("product settings not initialized")
	}
	desired, sources, saved, err := s.resolve()
	if err != nil {
		return nil, err
	}
	out := make([]ProductSettingStatus, 0, len(productCatalog))
	for _, f := range productCatalog {
		// LDAP administration is the commercial ldap feature; with it off the
		// keys are neither exposed nor writable. Applied LDAP configuration is
		// unaffected: resolve() still applies stored values for sign-in.
		if (ldapSettingName(f.name) && !ldapAdministrationEnabled()) ||
			!organizationMFASettingEnabled(f.name) {
			continue
		}
		active, next := f.get(&s.active), f.get(&desired)
		_, hasSaved := saved[f.name]
		fallback := f.get(&s.base)
		redacted := s.redact(f)
		pending := active != next || s.activeSources[f.name] != sources[f.name]
		if redacted {
			active, next, fallback = nil, nil, nil
		}
		if f.secret {
			active, next, fallback = active != "", next != "", fallback != ""
		}
		out = append(out, ProductSettingStatus{
			Name: f.name, Group: f.group, Environment: f.env,
			Value: active, Source: s.activeSources[f.name],
			Fallback: fallback, FallbackSource: s.sources[f.name],
			Desired: next, DesiredSource: sources[f.name], Saved: hasSaved,
			Locked: s.isLocked(f), Redacted: redacted, Secret: f.secret,
			Pending: pending,
		})
	}
	return out, nil
}

// Save validates and canonicalizes a single explicit override. The guarded
// HTTP mutation/audit flow uses the transaction-aware boundary below.
func (s *ProductSettings) Save(name string, value json.RawMessage) error {
	return s.saveWithDB(s.db, name, value)
}

func (s *ProductSettings) saveWithDB(db *gorm.DB, name string, value json.RawMessage) error {
	f, ok := findProductField(name)
	if !ok {
		return errors.New("unknown product setting")
	}
	if !organizationMFASettingEnabled(name) {
		return errors.New("unknown product setting")
	}
	if s.isLocked(f) {
		return errors.New("setting is deployment-managed")
	}
	if err := requireLDAPAdministration(name); err != nil {
		return err
	}
	next := s.base
	if err := f.set(&next, value); err != nil {
		return err
	}
	canonical, err := json.Marshal(f.get(&next))
	if err != nil {
		return err
	}
	stored := string(canonical)
	if f.secret {
		stored, err = utils.EncryptSecret(stored)
		if err != nil {
			return fmt.Errorf("cannot encrypt product setting %s: %w", name, err)
		}
	}
	row := model.ProductSetting{Name: name, Value: stored}
	return db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "name"}}, DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"})}).Create(&row).Error
}

// Reset removes the row rather than copying the current fallback into storage.
func (s *ProductSettings) Reset(name string) error {
	if name == "all" {
		return s.db.Where("1 = 1").Delete(&model.ProductSetting{}).Error
	}
	if _, ok := findProductField(name); !ok {
		return errors.New("unknown product setting")
	}
	if !organizationMFASettingEnabled(name) {
		return errors.New("unknown product setting")
	}
	if err := requireLDAPAdministration(name); err != nil {
		return err
	}
	return s.db.Where("name = ?", name).Delete(&model.ProductSetting{}).Error
}
