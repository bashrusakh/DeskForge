package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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
)

// RuntimeProductSettings is initialized once, before the HTTP server starts.
var RuntimeProductSettings *ProductSettings

type productField struct {
	name, env, group string
	standaloneLocked bool
	get func(*config.Config) any
	set func(*config.Config, json.RawMessage) error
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
				if err := validate(value); err != nil { return err }
			}
			*ptr(cfg) = value
			return nil
		},
	}
}

func intRange(minimum, maximum int) func(int) error {
	return func(v int) error {
		if v < minimum || v > maximum { return errors.New("setting is out of range") }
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
		if optional && v == "" { return nil }
		if err := plainText(1024, false)(v); err != nil { return err }
		if strings.IndexFunc(v, unicode.IsSpace) >= 0 || strings.Contains(v, "\\") { return errors.New("invalid endpoint") }
		input := v
		if len(schemes) == 0 { input = "tcp://" + v }
		u, err := url.Parse(input)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return errors.New("invalid endpoint")
		}
		if port := u.Port(); port != "" {
			n, err := strconv.Atoi(port)
			if err != nil || n < 1 || n > 65535 { return errors.New("invalid endpoint port") }
		}
		if len(schemes) == 0 {
			if u.Path != "" || strings.Contains(v, "/") { return errors.New("expected host or host:port") }
			return nil
		}
		for _, scheme := range schemes {
			if u.Scheme == scheme { return nil }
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
			if err := json.Unmarshal(raw, &value); err != nil { return errors.New("invalid session lifetime") }
			d, err := time.ParseDuration(value)
			if err != nil || d < time.Minute || d > 365*24*time.Hour { return errors.New("invalid session lifetime") }
			c.App.TokenExpire = d
			return nil
		},
	}
}

// Initial catalog: general, connection, security and builder prefill settings.
// Native policies remain in ServerCmdState; OAuth providers remain in OAuth
// storage. LDAP credentials, outbound proxy and gateway edits require their
// own validation and guarded mutation integration before joining this catalog.
var productCatalog = []productField{
	field("admin.title", "RUSTDESK_API_ADMIN_TITLE", "general", false, func(c *config.Config) *string { return &c.Admin.Title }, plainText(256, false)),
	field("app.web-client", "RUSTDESK_API_APP_WEB_CLIENT", "general", false, func(c *config.Config) *int { return &c.App.WebClient }, intRange(0, 1)),
	field("rustdesk.id-server", "RUSTDESK_API_RUSTDESK_ID_SERVER", "connection", true, func(c *config.Config) *string { return &c.Rustdesk.IdServer }, endpoint(false)),
	field("rustdesk.relay-server", "RUSTDESK_API_RUSTDESK_RELAY_SERVER", "connection", true, func(c *config.Config) *string { return &c.Rustdesk.RelayServer }, endpoint(true)),
	field("rustdesk.api-server", "RUSTDESK_API_RUSTDESK_API_SERVER", "connection", true, func(c *config.Config) *string { return &c.Rustdesk.ApiServer }, endpoint(false, "http", "https")),
	field("rustdesk.ws-host", "RUSTDESK_API_RUSTDESK_WS_HOST", "connection", false, func(c *config.Config) *string { return &c.Rustdesk.WsHost }, endpoint(true, "ws", "wss")),
	field("app.register", "RUSTDESK_API_APP_REGISTER", "security", false, func(c *config.Config) *bool { return &c.App.Register }, nil),
	field("app.require-admin-mfa", "RUSTDESK_API_APP_REQUIRE_ADMIN_MFA", "security", false, func(c *config.Config) *bool { return &c.App.RequireAdminMFA }, nil),
	field("app.captcha-threshold", "RUSTDESK_API_APP_CAPTCHA_THRESHOLD", "security", false, func(c *config.Config) *int { return &c.App.CaptchaThreshold }, intRange(-1, 1000000)),
	field("app.ban-threshold", "RUSTDESK_API_APP_BAN_THRESHOLD", "security", false, func(c *config.Config) *int { return &c.App.BanThreshold }, intRange(0, 1000000)),
	sessionLifetime(),
	field("rustdesk.public-id-server", "RUSTDESK_API_RUSTDESK_PUBLIC_ID_SERVER", "builder", false, func(c *config.Config) *string { return &c.Rustdesk.PublicIdServer }, endpoint(true)),
	field("rustdesk.public-relay-server", "RUSTDESK_API_RUSTDESK_PUBLIC_RELAY_SERVER", "builder", false, func(c *config.Config) *string { return &c.Rustdesk.PublicRelayServer }, endpoint(true)),
	field("rustdesk.public-api-server", "RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER", "builder", false, func(c *config.Config) *string { return &c.Rustdesk.PublicApiServer }, endpoint(true, "http", "https")),
}

type ProductSettingStatus struct {
	Name string `json:"name"`
	Group string `json:"group"`
	Environment string `json:"environment"`
	Value any `json:"value"`
	Source string `json:"source"`
	Fallback any `json:"fallback"`
	FallbackSource string `json:"fallback_source"`
	Desired any `json:"desired"`
	DesiredSource string `json:"desired_source"`
	Saved bool `json:"saved"`
	Locked bool `json:"locked"`
	Pending bool `json:"pending"`
}

// ProductSettings keeps an immutable startup baseline and active snapshot.
// Save/Reset persist only explicit changes; no request mutates live Config.
type ProductSettings struct {
	db *gorm.DB
	base config.Config
	sources map[string]string
	standalone bool
	active config.Config
	activeSources map[string]string
	generation string
	domain string
	restart chan struct{}
	mutationMu sync.Mutex
	restartRequested bool
}

func NewProductSettings(db *gorm.DB, baseline config.Config, getenv func(string) string) *ProductSettings {
	s := &ProductSettings{db: db, base: baseline, sources: make(map[string]string), standalone: getenv("DESKFORGE_DOMAIN") != ""}
	s.generation = uuid.NewString()
	s.domain = getenv("DESKFORGE_DOMAIN")
	if getenv("DESKFORGE_MANAGED_API") == "1" {
		s.restart = make(chan struct{})
	}
	for _, f := range productCatalog {
		s.sources[f.name] = "default"
		// Viper's normal environment binding ignores empty variables.
		if getenv(f.env) != "" { s.sources[f.name] = "env" }
		if s.standalone && f.standaloneLocked { s.sources[f.name] = "deployment" }
	}
	return s
}

func findProductField(name string) (productField, bool) {
	for _, f := range productCatalog {
		if f.name == name { return f, true }
	}
	return productField{}, false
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
	for _, row := range rows { values[row.Name] = row.Value }
	resolved := s.base
	sources := make(map[string]string, len(productCatalog))
	for _, f := range productCatalog {
		sources[f.name] = s.sources[f.name]
		if raw, ok := values[f.name]; ok && !(s.standalone && f.standaloneLocked) {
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
	if err != nil { return err }
	*cfg = resolved
	s.active = resolved
	s.activeSources = sources
	return nil
}

func (s *ProductSettings) Status() ([]ProductSettingStatus, error) {
	if s.activeSources == nil { return nil, errors.New("product settings not initialized") }
	desired, sources, saved, err := s.resolve()
	if err != nil { return nil, err }
	out := make([]ProductSettingStatus, 0, len(productCatalog))
	for _, f := range productCatalog {
		active, next := f.get(&s.active), f.get(&desired)
		_, hasSaved := saved[f.name]
		out = append(out, ProductSettingStatus{
			Name: f.name, Group: f.group, Environment: f.env,
			Value: active, Source: s.activeSources[f.name],
			Fallback: f.get(&s.base), FallbackSource: s.sources[f.name],
			Desired: next, DesiredSource: sources[f.name], Saved: hasSaved,
			Locked: s.standalone && f.standaloneLocked,
			Pending: active != next || s.activeSources[f.name] != sources[f.name],
		})
	}
	return out, nil
}

// Save validates and canonicalizes a single explicit override. The guarded
// HTTP mutation/audit flow will call this boundary; it is not exposed yet.
func (s *ProductSettings) Save(name string, value json.RawMessage) error {
	return s.saveWithDB(s.db, name, value)
}

func (s *ProductSettings) saveWithDB(db *gorm.DB, name string, value json.RawMessage) error {
	f, ok := findProductField(name)
	if !ok { return errors.New("unknown product setting") }
	if s.standalone && f.standaloneLocked { return errors.New("setting is deployment-managed") }
	next := s.base
	if err := f.set(&next, value); err != nil { return err }
	canonical, err := json.Marshal(f.get(&next))
	if err != nil { return err }
	row := model.ProductSetting{Name: name, Value: string(canonical)}
	return db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "name"}}, DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"})}).Create(&row).Error
}

// Reset removes the row rather than copying the current fallback into storage.
func (s *ProductSettings) Reset(name string) error {
	if name == "all" {
		return s.db.Where("1 = 1").Delete(&model.ProductSetting{}).Error
	}
	if _, ok := findProductField(name); !ok { return errors.New("unknown product setting") }
	return s.db.Where("name = ?", name).Delete(&model.ProductSetting{}).Error
}
