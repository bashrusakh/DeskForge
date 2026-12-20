package service

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"

	"rustdesk-server/api/config"
	"rustdesk-server/api/utils"
)

// Platform is a platform supported by the Custom Client builder.
type Platform string

const (
	PlatformWindows Platform = "windows"
	PlatformLinux   Platform = "linux"
	PlatformAndroid Platform = "android"
)

const maxBuildAppNameBytes = 128

// maxBrandingURLBytes bounds a branding URL value (download_url, website_url,
// privacy_policy_url). The fork Windows build workflow caps the URL text at
// 2048 bytes, so DeskForge rejects a longer value here instead of accepting it
// and failing late at build time.
const maxBrandingURLBytes = 2048

// maxCompanyNameBytes bounds the company_name branding value. The fork build
// workflow caps it at 256 bytes, so DeskForge rejects a longer value here.
const maxCompanyNameBytes = 256

var androidAppIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

// MaxPublicCustomTxtBytes bounds the generated native payload that may be
// parsed while preparing a public download. Larger or malformed payloads are
// omitted by the archive exporter rather than copied as opaque bytes.
const MaxPublicCustomTxtBytes = 128 << 10

// SettingsScope selects the native settings object that consumes option keys.
// The form currently has no manual/raw scope input, so normalization defaults
// to DefaultSettingsScope unless the typed record context selects otherwise.
type SettingsScope string

const (
	DefaultSettingsScope  SettingsScope = "default"
	OverrideSettingsScope SettingsScope = "override"
)

// BuildRecordContext contains values owned by the build record rather than by
// custom_json. These values may be sent to the workflow; AppName is also
// emitted into the generated custom_.txt as the native top-level "app-name"
// key, while the other context values never enter that mapping.
type BuildRecordContext struct {
	BuildID       uint
	Platform      string
	AppName       string
	Version       string
	SettingsScope SettingsScope
	// AllowMissingAndroidAppID is reserved for explicit legacy-read/migration
	// normalization. Ordinary build and preset writes leave this false, so the
	// typed Android identity is required before persistence or dispatch.
	AllowMissingAndroidAppID bool
}

// BuildSpec is the typed form of user-authored Custom Client settings.
// ServerIP and Key are persisted L1 dispatch fields and are intentionally not
// serialized into custom_.txt. Persisted-only fields retain form values for
// preset/build restore; CompanyName/DownloadURL/WebsiteURL/PrivacyPolicyURL
// and the AppIconURL/AppLogoURL/PrivacyScreenURL image URLs are also delivered
// into the workflow branding context, but have no proven native runtime
// consumer inside custom_.txt and are never emitted there.
type BuildSpec struct {
	BuildID       uint
	Platform      Platform
	AppName       string
	Version       string
	SettingsScope SettingsScope

	ServerIP string
	Key      string

	CompanyName           string
	DownloadURL           string
	WebsiteURL            string
	PrivacyPolicyURL      string
	RemoveNewVersionNotif *bool
	CycleMonitor          *bool
	XOffline              *bool
	AndroidAppID          string
	AppIconURL            string
	AppLogoURL            string
	PrivacyScreenURL      string

	APIServer           string
	RelayServer         string
	Direction           string
	PermanentPassword   string
	PassApproveMode     string
	Theme               string
	PermissionsType     string
	DenyLAN             *bool
	EnableDirectIP      *bool
	AutoClose           *bool
	HideCM              *bool
	RemoveWallpaper     *bool
	EnableRemoteModi    *bool
	EnableKeyboard      *bool
	EnableClipboard     *bool
	EnableFileTransfer  *bool
	EnableAudio         *bool
	EnableTCP           *bool
	EnableRemoteRestart *bool
	EnableRecording     *bool
	EnableBlockingInput *bool
	EnablePrinter       *bool
	EnableCamera        *bool
	EnableTerminal      *bool

	// Buildin client options are consumed by the signed custom client config
	// (KEYS_BUILDIN_SETTINGS in the client fork) rather than by the runtime
	// settings above; nil keeps the native key absent so the client default
	// applies.
	HidePoweredBy                  *bool
	HideHelpCards                  *bool
	HideUsernameOnCard             *bool
	MainWindowAlwaysOnTop          *bool
	HideAccountPasswordLogin       *bool
	AllowLogonScreenPassword       *bool
	OneWayClipboardRedirection     *bool
	OneWayFileTransfer             *bool
	DisableChangeID                *bool
	DisableChangePermanentPassword *bool
	HideGeneralSettings            *bool
	HideSecuritySettings           *bool
	HideNetworkSettings            *bool
	HideServerSettings             *bool
	HideProxySettings              *bool
	HideRemotePrinterSettings      *bool
	HideWebsocketSettings          *bool
	HideStopService                *bool

	// stringPresence distinguishes an authored empty string from an omitted
	// field while keeping the presence bookkeeping internal to the typed
	// boundary.
	stringPresence           map[string]struct{}
	allowMissingAndroidAppID bool
}

type buildSpecStringField struct {
	name          string
	persisted     bool
	persistedOnly bool
	get           func(BuildSpec) string
	set           func(*BuildSpec, string)
}

var buildSpecStringFields = []buildSpecStringField{
	{name: "server_ip", persisted: true, get: func(spec BuildSpec) string { return spec.ServerIP }, set: func(spec *BuildSpec, value string) { spec.ServerIP = value }},
	{name: "key", persisted: true, get: func(spec BuildSpec) string { return spec.Key }, set: func(spec *BuildSpec, value string) { spec.Key = value }},
	{name: "api_server", persisted: true, get: func(spec BuildSpec) string { return spec.APIServer }, set: func(spec *BuildSpec, value string) { spec.APIServer = value }},
	{name: "relay_server", persisted: true, get: func(spec BuildSpec) string { return spec.RelayServer }, set: func(spec *BuildSpec, value string) { spec.RelayServer = value }},
	{name: "direction", persisted: true, get: func(spec BuildSpec) string { return spec.Direction }, set: func(spec *BuildSpec, value string) { spec.Direction = value }},
	{name: "permanent_password", persisted: true, get: func(spec BuildSpec) string { return spec.PermanentPassword }, set: func(spec *BuildSpec, value string) { spec.PermanentPassword = value }},
	{name: "pass_approve_mode", persisted: true, get: func(spec BuildSpec) string { return spec.PassApproveMode }, set: func(spec *BuildSpec, value string) { spec.PassApproveMode = value }},
	{name: "theme", persisted: true, get: func(spec BuildSpec) string { return spec.Theme }, set: func(spec *BuildSpec, value string) { spec.Theme = value }},
	{name: "permissions_type", persisted: true, get: func(spec BuildSpec) string { return spec.PermissionsType }, set: func(spec *BuildSpec, value string) { spec.PermissionsType = value }},
	{name: "company_name", persistedOnly: true, get: func(spec BuildSpec) string { return spec.CompanyName }, set: func(spec *BuildSpec, value string) { spec.CompanyName = value }},
	{name: "download_url", persistedOnly: true, get: func(spec BuildSpec) string { return spec.DownloadURL }, set: func(spec *BuildSpec, value string) { spec.DownloadURL = value }},
	{name: "website_url", persistedOnly: true, get: func(spec BuildSpec) string { return spec.WebsiteURL }, set: func(spec *BuildSpec, value string) { spec.WebsiteURL = value }},
	{name: "privacy_policy_url", persistedOnly: true, get: func(spec BuildSpec) string { return spec.PrivacyPolicyURL }, set: func(spec *BuildSpec, value string) { spec.PrivacyPolicyURL = value }},
	{name: "android_app_id", persistedOnly: true, get: func(spec BuildSpec) string { return spec.AndroidAppID }, set: func(spec *BuildSpec, value string) { spec.AndroidAppID = value }},
	{name: "app_icon_url", persistedOnly: true, get: func(spec BuildSpec) string { return spec.AppIconURL }, set: func(spec *BuildSpec, value string) { spec.AppIconURL = value }},
	{name: "app_logo_url", persistedOnly: true, get: func(spec BuildSpec) string { return spec.AppLogoURL }, set: func(spec *BuildSpec, value string) { spec.AppLogoURL = value }},
	{name: "privacy_screen_url", persistedOnly: true, get: func(spec BuildSpec) string { return spec.PrivacyScreenURL }, set: func(spec *BuildSpec, value string) { spec.PrivacyScreenURL = value }},
}

type buildSpecBoolField struct {
	name          string
	persisted     bool
	persistedOnly bool
	get           func(BuildSpec) *bool
	set           func(*BuildSpec, *bool)
}

var buildSpecBoolFields = []buildSpecBoolField{
	{name: "deny_lan", persisted: true, get: func(spec BuildSpec) *bool { return spec.DenyLAN }, set: func(spec *BuildSpec, value *bool) { spec.DenyLAN = value }},
	{name: "enable_direct_ip", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableDirectIP }, set: func(spec *BuildSpec, value *bool) { spec.EnableDirectIP = value }},
	{name: "auto_close", persisted: true, get: func(spec BuildSpec) *bool { return spec.AutoClose }, set: func(spec *BuildSpec, value *bool) { spec.AutoClose = value }},
	{name: "hide_cm", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideCM }, set: func(spec *BuildSpec, value *bool) { spec.HideCM = value }},
	{name: "remove_wallpaper", persisted: true, get: func(spec BuildSpec) *bool { return spec.RemoveWallpaper }, set: func(spec *BuildSpec, value *bool) { spec.RemoveWallpaper = value }},
	{name: "remove_new_version_notif", persistedOnly: true, get: func(spec BuildSpec) *bool { return spec.RemoveNewVersionNotif }, set: func(spec *BuildSpec, value *bool) { spec.RemoveNewVersionNotif = value }},
	{name: "cycle_monitor", persistedOnly: true, get: func(spec BuildSpec) *bool { return spec.CycleMonitor }, set: func(spec *BuildSpec, value *bool) { spec.CycleMonitor = value }},
	{name: "x_offline", persistedOnly: true, get: func(spec BuildSpec) *bool { return spec.XOffline }, set: func(spec *BuildSpec, value *bool) { spec.XOffline = value }},
	{name: "enable_remote_modi", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableRemoteModi }, set: func(spec *BuildSpec, value *bool) { spec.EnableRemoteModi = value }},
	{name: "enable_keyboard", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableKeyboard }, set: func(spec *BuildSpec, value *bool) { spec.EnableKeyboard = value }},
	{name: "enable_clipboard", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableClipboard }, set: func(spec *BuildSpec, value *bool) { spec.EnableClipboard = value }},
	{name: "enable_file_transfer", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableFileTransfer }, set: func(spec *BuildSpec, value *bool) { spec.EnableFileTransfer = value }},
	{name: "enable_audio", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableAudio }, set: func(spec *BuildSpec, value *bool) { spec.EnableAudio = value }},
	{name: "enable_tcp", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableTCP }, set: func(spec *BuildSpec, value *bool) { spec.EnableTCP = value }},
	{name: "enable_remote_restart", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableRemoteRestart }, set: func(spec *BuildSpec, value *bool) { spec.EnableRemoteRestart = value }},
	{name: "enable_recording", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableRecording }, set: func(spec *BuildSpec, value *bool) { spec.EnableRecording = value }},
	{name: "enable_blocking_input", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableBlockingInput }, set: func(spec *BuildSpec, value *bool) { spec.EnableBlockingInput = value }},
	{name: "enable_printer", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnablePrinter }, set: func(spec *BuildSpec, value *bool) { spec.EnablePrinter = value }},
	{name: "enable_camera", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableCamera }, set: func(spec *BuildSpec, value *bool) { spec.EnableCamera = value }},
	{name: "enable_terminal", persisted: true, get: func(spec BuildSpec) *bool { return spec.EnableTerminal }, set: func(spec *BuildSpec, value *bool) { spec.EnableTerminal = value }},
	{name: "hide_powered_by", persisted: true, get: func(spec BuildSpec) *bool { return spec.HidePoweredBy }, set: func(spec *BuildSpec, value *bool) { spec.HidePoweredBy = value }},
	{name: "hide_help_cards", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideHelpCards }, set: func(spec *BuildSpec, value *bool) { spec.HideHelpCards = value }},
	{name: "hide_username_on_card", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideUsernameOnCard }, set: func(spec *BuildSpec, value *bool) { spec.HideUsernameOnCard = value }},
	{name: "main_window_always_on_top", persisted: true, get: func(spec BuildSpec) *bool { return spec.MainWindowAlwaysOnTop }, set: func(spec *BuildSpec, value *bool) { spec.MainWindowAlwaysOnTop = value }},
	{name: "hide_account_password_login", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideAccountPasswordLogin }, set: func(spec *BuildSpec, value *bool) { spec.HideAccountPasswordLogin = value }},
	{name: "allow_logon_screen_password", persisted: true, get: func(spec BuildSpec) *bool { return spec.AllowLogonScreenPassword }, set: func(spec *BuildSpec, value *bool) { spec.AllowLogonScreenPassword = value }},
	{name: "one_way_clipboard_redirection", persisted: true, get: func(spec BuildSpec) *bool { return spec.OneWayClipboardRedirection }, set: func(spec *BuildSpec, value *bool) { spec.OneWayClipboardRedirection = value }},
	{name: "one_way_file_transfer", persisted: true, get: func(spec BuildSpec) *bool { return spec.OneWayFileTransfer }, set: func(spec *BuildSpec, value *bool) { spec.OneWayFileTransfer = value }},
	{name: "disable_change_id", persisted: true, get: func(spec BuildSpec) *bool { return spec.DisableChangeID }, set: func(spec *BuildSpec, value *bool) { spec.DisableChangeID = value }},
	{name: "disable_change_permanent_password", persisted: true, get: func(spec BuildSpec) *bool { return spec.DisableChangePermanentPassword }, set: func(spec *BuildSpec, value *bool) { spec.DisableChangePermanentPassword = value }},
	{name: "hide_general_settings", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideGeneralSettings }, set: func(spec *BuildSpec, value *bool) { spec.HideGeneralSettings = value }},
	{name: "hide_security_settings", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideSecuritySettings }, set: func(spec *BuildSpec, value *bool) { spec.HideSecuritySettings = value }},
	{name: "hide_network_settings", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideNetworkSettings }, set: func(spec *BuildSpec, value *bool) { spec.HideNetworkSettings = value }},
	{name: "hide_server_settings", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideServerSettings }, set: func(spec *BuildSpec, value *bool) { spec.HideServerSettings = value }},
	{name: "hide_proxy_settings", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideProxySettings }, set: func(spec *BuildSpec, value *bool) { spec.HideProxySettings = value }},
	{name: "hide_remote_printer_settings", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideRemotePrinterSettings }, set: func(spec *BuildSpec, value *bool) { spec.HideRemotePrinterSettings = value }},
	{name: "hide_websocket_settings", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideWebsocketSettings }, set: func(spec *BuildSpec, value *bool) { spec.HideWebsocketSettings = value }},
	{name: "hide_stop_service", persisted: true, get: func(spec BuildSpec) *bool { return spec.HideStopService }, set: func(spec *BuildSpec, value *bool) { spec.HideStopService = value }},
}

// NormalizedBuild is the service-owned result consumed by persistence and
// dispatch code. DispatchParams contains workflow/L1 values and the generated
// native custom_txt payload; PersistedJSON is the canonical form-field JSON
// stored in custom_json. CustomTxt is kept separately for direct callers/tests.
type NormalizedBuild struct {
	Spec           BuildSpec
	DispatchParams map[string]any
	CustomTxt      string
	PersistedJSON  string
}

// NormalizedCustomTxt is the only representation of custom_txt accepted by
// the shared workflow-dispatch boundary. It can only be produced by the typed
// BuildSpec encoder; a plain string from a caller is rejected there so raw
// native payloads cannot bypass BuildSpec validation.
type NormalizedCustomTxt struct {
	value string
}

func newNormalizedCustomTxt(value string) NormalizedCustomTxt {
	return NormalizedCustomTxt{value: value}
}

// Value returns the generated native payload for diagnostics/tests. Callers
// cannot construct a non-empty normalized value because its storage is private.
func (v NormalizedCustomTxt) Value() string { return v.value }

func (v NormalizedCustomTxt) MarshalJSON() ([]byte, error) {
	return json.Marshal(v.value)
}

// ClientValidationError marks input errors that must be returned as a client
// error by HTTP handlers. Storage errors remain untyped and keep the existing
// legacy error response path.
type ClientValidationError struct {
	Err error
}

func (e *ClientValidationError) Error() string {
	return e.Err.Error()
}

func (e *ClientValidationError) Unwrap() error {
	return e.Err
}

// IsClientValidationError reports whether err originated from user input.
func IsClientValidationError(err error) bool {
	if err == nil {
		return false
	}
	var validationErr *ClientValidationError
	return errors.As(err, &validationErr)
}

// Field validation codes are the machine-readable reason contract consumed by
// the admin UI to localize a per-field message. They are intentionally stable
// identifiers, never user-facing prose.
const (
	FieldCodeRequired        = "required"
	FieldCodeInvalidFormat   = "invalid_format"
	FieldCodeInvalidEndpoint = "invalid_endpoint"
	FieldCodeNotFound        = "not_found"
	// FieldCodeIncompatible marks a valid field value that cannot be combined
	// with the current values of other fields, keeping the rejecting
	// combination explicit instead of silently switching behavior.
	FieldCodeIncompatible = "incompatible"
)

// structuredFieldNames is the closed set of fields the admin UI can localize.
// Validators only attach machine-readable field metadata for these names so the
// error payload never gains noise for internal/native-only parameters.
var structuredFieldNames = map[string]struct{}{
	"platform":           {},
	"version":            {},
	"app_name":           {},
	"server_ip":          {},
	"key":                {},
	"api_server":         {},
	"relay_server":       {},
	"permanent_password": {},
	"preset_id":          {},
	"pass_approve_mode":  {},
	"download_url":       {},
	"website_url":        {},
	"privacy_policy_url": {},
	"company_name":       {},
	"app_icon_url":       {},
	"app_logo_url":       {},
	"privacy_screen_url": {},
}

// FieldError attaches a machine-readable field/reason pair to an input
// validation failure. The human message from the authoritative validator is
// preserved verbatim for logs and the legacy message field; Code is the
// localization contract. It never carries a field value, so secrets cannot
// enter the error payload.
type FieldError struct {
	Field string
	Code  string
	Err   error
}

func (e *FieldError) Error() string { return e.Err.Error() }

func (e *FieldError) Unwrap() error { return e.Err }

// FieldErrorMetadata extracts the first structured field/reason pair from err.
// It reports ok=false when no annotated field error is present.
func FieldErrorMetadata(err error) (field, code string, ok bool) {
	var fieldErr *FieldError
	if !errors.As(err, &fieldErr) || fieldErr == nil {
		return "", "", false
	}
	if fieldErr.Field == "" || fieldErr.Code == "" {
		return "", "", false
	}
	return fieldErr.Field, fieldErr.Code, true
}

// NewFieldError annotates an authoritative validation failure with
// field/reason metadata. Names outside structuredFieldNames keep their plain
// error. The human message is preserved for logs; Field/Code are the
// machine-readable localization contract and never carry a field value.
func NewFieldError(field, code string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := structuredFieldNames[field]; !ok {
		return err
	}
	return &FieldError{Field: field, Code: code, Err: err}
}

// ParsePlatform validates the closed platform domain used by BuildSpec.
func ParsePlatform(value string) (Platform, error) {
	switch platform := Platform(value); platform {
	case PlatformWindows, PlatformLinux, PlatformAndroid:
		return platform, nil
	default:
		return "", fmt.Errorf("platform has unsupported value %q", value)
	}
}

// ValidateCustomPlatform is the shared persistence boundary for custom build
// and preset records. Existing rows are still readable; only new writes and
// updates are rejected when their platform is outside the supported domain.
func ValidateCustomPlatform(value string) error {
	if _, err := ParsePlatform(value); err != nil {
		return &ClientValidationError{Err: err}
	}
	return nil
}

// ValidateCustomBuildRecordFieldsRequired applies only the record-owned required
// part of ValidateCustomBuildInput (platform/app_name/version). It lets the
// controller surface those machine-readable field errors before the generic
// request-shape validator without changing the authoritative full validation.
func ValidateCustomBuildRecordFieldsRequired(platform, appName, version string) error {
	for _, field := range []struct {
		name  string
		value string
	}{
		{name: "platform", value: platform},
		{name: "app_name", value: appName},
		{name: "version", value: version},
	} {
		if strings.TrimSpace(field.value) == "" {
			return &ClientValidationError{Err: NewFieldError(field.name, FieldCodeRequired, fmt.Errorf("%s is required", field.name))}
		}
	}
	return nil
}

// ValidateCustomBuildInput validates the normal typed request path without
// changing the persisted custom_json representation. Empty custom_json keeps
// the existing optional-payload representation; a non-empty value must pass the
// authoritative BuildSpec normalizer.
//
// This is the production build boundary. Create is always followed by dispatch,
// and dispatch requires a valid non-empty public key on every platform
// (RequireDispatchPublicKey), so the public key is required on every platform
// here as well. Validating it only for Windows would report a false create
// success for a Linux/Android row whose dispatch then fails without field
// feedback. The remaining transport fields stay Windows-only. The permissive
// draft/preset path (CreateNormalized without a resolved identity) intentionally
// keeps its previous lenient contract.
func ValidateCustomBuildInput(platform, customJSON, appName, version string) error {
	if err := ValidateCustomBuildRecordFieldsRequired(platform, appName, version); err != nil {
		return err
	}
	context := BuildRecordContext{
		Platform: platform,
		AppName:  appName,
		Version:  version,
	}
	if err := ValidateBuildRecordContext(context); err != nil {
		return &ClientValidationError{Err: err}
	}
	if err := ValidateCustomPlatform(platform); err != nil {
		return err
	}
	// An empty payload is still normalized so the platform-independent required
	// contract is enforced before persistence. NormalizeCustomBuildJSON keeps the
	// empty persisted representation for an empty payload, so this does not
	// change the stored value.
	normalized, err := NormalizeCustomBuildJSON(customJSON, context)
	if err != nil {
		return &ClientValidationError{Err: err}
	}
	// Keep the historical Windows classification order (server_ip, key,
	// api_server, relay_server) while making the key requirement
	// platform-independent: server_ip stays Windows-only, then the key is
	// required on every platform, then the remaining Windows transport fields.
	if platform == string(PlatformWindows) && strings.TrimSpace(normalized.Spec.ServerIP) == "" {
		return &ClientValidationError{Err: NewFieldError("server_ip", FieldCodeRequired, fmt.Errorf("server_ip is required for Windows builds"))}
	}
	if strings.TrimSpace(normalized.Spec.Key) == "" {
		return &ClientValidationError{Err: NewFieldError("key", FieldCodeRequired, fmt.Errorf("key is required"))}
	}
	if platform == string(PlatformWindows) {
		for _, field := range []struct {
			name  string
			value string
		}{
			{name: "api_server", value: normalized.Spec.APIServer},
			{name: "relay_server", value: normalized.Spec.RelayServer},
		} {
			if strings.TrimSpace(field.value) == "" {
				return &ClientValidationError{Err: NewFieldError(field.name, FieldCodeRequired, fmt.Errorf("%s is required for Windows builds", field.name))}
			}
		}
	}
	return nil
}

// ValidateDirectCustomBuilderJSON applies the shared exact storage validator
// before a build or preset service writes a caller-supplied custom_json. The
// normalizer still owns semantic validation; this boundary prevents direct
// saves from accepting compact aliases or record/internal fields.
func ValidateDirectCustomBuilderJSON(customJSON string) error {
	if err := utils.ValidateCustomBuilderJSONFields(customJSON); err != nil {
		return &ClientValidationError{Err: err}
	}
	return nil
}

// CanonicalizeCustomBuildJSON applies the typed parse/validate/normalize path
// and returns the form-field JSON used for persistence. An empty payload keeps
// the existing optional-payload representation; non-empty payloads are always
// rewritten from BuildSpec before a caller writes them.
func CanonicalizeCustomBuildJSON(customJSON string, context BuildRecordContext) (string, error) {
	normalized, err := NormalizeCustomBuildJSON(customJSON, context)
	if err != nil {
		return "", &ClientValidationError{Err: err}
	}
	return normalized.PersistedJSON, nil
}

// ParseSettingsScope validates the closed native settings placement domain.
func ParseSettingsScope(value SettingsScope) (SettingsScope, error) {
	if value == "" {
		return DefaultSettingsScope, nil
	}
	switch value {
	case DefaultSettingsScope, OverrideSettingsScope:
		return value, nil
	default:
		return "", fmt.Errorf("settings scope has unsupported value %q", value)
	}
}

// ValidateBuildRecordContext validates record-owned values before a caller
// constructs workflow parameters, even when custom_json is empty.
func ValidateBuildRecordContext(context BuildRecordContext) error {
	if _, err := ParsePlatform(context.Platform); err != nil {
		return err
	}
	if err := ValidateOutputAppName(context.AppName); err != nil {
		return NewFieldError("app_name", FieldCodeInvalidFormat, err)
	}
	if err := validateWorkflowValue("version", context.Version); err != nil {
		return NewFieldError("version", FieldCodeInvalidFormat, err)
	}
	_, err := ParseSettingsScope(context.SettingsScope)
	return err
}

// NormalizeCustomBuildJSON parses and normalizes the persisted custom_json
// boundary once. The controller passes record context only; it does not parse
// or map raw fields itself.
func NormalizeCustomBuildJSON(rawJSON string, context BuildRecordContext) (NormalizedBuild, error) {
	if rawJSON == "" {
		normalized, err := NormalizeCustomBuild(map[string]any{}, context)
		if err != nil {
			return NormalizedBuild{}, err
		}
		normalized.PersistedJSON = ""
		return normalized, nil
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
		return NormalizedBuild{}, fmt.Errorf("invalid custom JSON: %w", err)
	}
	if raw == nil {
		return NormalizedBuild{}, fmt.Errorf("custom JSON must be an object")
	}
	return NormalizeCustomBuild(raw, context)
}

// NormalizeCustomBuild converts form fields and record context into the
// single typed BuildSpec owner and workflow parameters. It deliberately keeps
// L1 dispatch values out of custom_.txt and puts every native option in the
// selected settings object.
func NormalizeCustomBuild(raw map[string]any, context BuildRecordContext) (NormalizedBuild, error) {
	if err := ValidateBuildRecordContext(context); err != nil {
		return NormalizedBuild{}, err
	}
	platform, _ := ParsePlatform(context.Platform)
	scope, err := ParseSettingsScope(context.SettingsScope)
	if err != nil {
		return NormalizedBuild{}, err
	}

	spec, err := parseBuildSpec(raw)
	if err != nil {
		return NormalizedBuild{}, err
	}
	spec.BuildID = context.BuildID
	spec.Platform = platform
	spec.AppName = context.AppName
	spec.Version = context.Version
	spec.SettingsScope = scope
	spec.allowMissingAndroidAppID = context.AllowMissingAndroidAppID

	customTxt, err := EncodeCustomTxt(spec)
	if err != nil {
		return NormalizedBuild{}, err
	}
	params := map[string]any{
		"app_name": spec.AppName,
		"version":  spec.Version,
	}
	if spec.ServerIP != "" {
		params["server"] = spec.ServerIP
	}
	if spec.Key != "" {
		params["key"] = spec.Key
	}
	if platform == PlatformAndroid {
		if spec.AndroidAppID != "" {
			params["android_app_id"] = spec.AndroidAppID
		}
	}
	// Branding context delivered to the workflow like app_name/custom_txt. The
	// image URLs are absolutized and normalized to the ASCII wire form the
	// workflow fetcher sends; empty values are omitted so the client keeps the
	// corresponding defaults.
	if spec.CompanyName != "" {
		params["company_name"] = spec.CompanyName
	}
	if spec.DownloadURL != "" {
		params["download_url"] = spec.DownloadURL
	}
	if spec.WebsiteURL != "" {
		params["website_url"] = spec.WebsiteURL
	}
	if spec.PrivacyPolicyURL != "" {
		params["privacy_policy_url"] = spec.PrivacyPolicyURL
	}
	if spec.AppIconURL != "" {
		resolved, err := absolutizeBrandingImageURL("app_icon_url", spec.AppIconURL)
		if err != nil {
			return NormalizedBuild{}, NewFieldError("app_icon_url", FieldCodeInvalidFormat, err)
		}
		params["app_icon_url"] = resolved
	}
	if spec.AppLogoURL != "" {
		resolved, err := absolutizeBrandingImageURL("app_logo_url", spec.AppLogoURL)
		if err != nil {
			return NormalizedBuild{}, NewFieldError("app_logo_url", FieldCodeInvalidFormat, err)
		}
		params["app_logo_url"] = resolved
	}
	if spec.PrivacyScreenURL != "" {
		resolved, err := absolutizeBrandingImageURL("privacy_screen_url", spec.PrivacyScreenURL)
		if err != nil {
			return NormalizedBuild{}, NewFieldError("privacy_screen_url", FieldCodeInvalidFormat, err)
		}
		params["privacy_screen_url"] = resolved
	}
	params["custom_txt"] = newNormalizedCustomTxt(customTxt)

	persistedJSON, err := spec.PersistedJSON()
	if err != nil {
		return NormalizedBuild{}, err
	}
	return NormalizedBuild{Spec: spec, DispatchParams: params, CustomTxt: customTxt, PersistedJSON: persistedJSON}, nil
}

// PersistedJSON serializes the typed fields used by custom_json, including L1
// dispatch values needed for preset restore/retry and persisted-only form
// values whose native runtime consumers are outside custom_.txt, including the
// workflow branding image URLs. Record
// context, unsupported fields, and raw custom_txt are not included. The
// custom_.txt encoder has its own explicit native allowlist, so none of the
// persisted-only fields enter it.
// Non-nil bool pointers are intentionally emitted even when false so authored
// false remains distinct from omission.
func (spec BuildSpec) PersistedJSON() (string, error) {
	if err := validateBuildSpec(spec); err != nil {
		return "", err
	}
	persisted := make(map[string]any)
	for _, field := range buildSpecStringFields {
		if field.persisted || field.persistedOnly {
			if value := field.get(spec); value != "" || spec.hasString(field.name) {
				persisted[field.name] = value
			}
		}
	}
	for _, field := range buildSpecBoolFields {
		if !field.persisted && !field.persistedOnly {
			continue
		}
		if value := field.get(spec); value != nil {
			persisted[field.name] = *value
		}
	}
	encoded, err := json.Marshal(persisted)
	if err != nil {
		return "", fmt.Errorf("marshal persisted custom JSON: %w", err)
	}
	return string(encoded), nil
}

// ParseBuildSpec validates the typed form boundary and converts it into BuildSpec.
// Raw workflow payloads such as custom_txt are deliberately not accepted here.
func ParseBuildSpec(raw map[string]any) (BuildSpec, error) {
	return parseBuildSpec(raw)
}

// BuildCustomTxtFromForm returns base64(JSON) after parsing and validating the
// ordinary typed form path. Raw custom_txt is rejected rather than forwarded.
func BuildCustomTxtFromForm(raw map[string]any) (string, error) {
	spec, err := ParseBuildSpec(raw)
	if err != nil {
		return "", err
	}
	return EncodeCustomTxt(spec)
}

func parseBuildSpec(raw map[string]any) (BuildSpec, error) {
	var spec BuildSpec
	if err := validateKnownBuildFields(raw); err != nil {
		return BuildSpec{}, err
	}

	for _, field := range buildSpecStringFields {
		value, fieldErr := optionalString(raw, field.name)
		if fieldErr != nil {
			return BuildSpec{}, fieldErr
		}
		if field.name == "key" {
			value = config.NormalizePublicKey(value)
		}
		field.set(&spec, value)
		if _, ok := raw[field.name]; ok {
			spec.markString(field.name)
		}
	}

	for _, field := range buildSpecBoolFields {
		value, fieldErr := optionalBool(raw, field.name)
		if fieldErr != nil {
			return BuildSpec{}, fieldErr
		}
		field.set(&spec, value)
	}
	if spec.AndroidAppID != "" {
		if err := ValidateAndroidAppID(spec.AndroidAppID); err != nil {
			return BuildSpec{}, err
		}
	}
	if err := validateBuildSpecTransportFields(spec); err != nil {
		return BuildSpec{}, err
	}
	for _, validation := range []struct {
		name    string
		value   string
		allowed []string
	}{
		{"direction", spec.Direction, []string{"both", "incoming", "outgoing"}},
		{"permissions_type", spec.PermissionsType, []string{"custom", "full", "view"}},
		{"theme", spec.Theme, []string{"light", "dark", "system"}},
		{"pass_approve_mode", spec.PassApproveMode, []string{"password", "click", "password-click", "both"}},
	} {
		if err := validateEnum(validation.name, validation.value, validation.allowed...); err != nil {
			return BuildSpec{}, err
		}
	}
	for _, endpoint := range []struct {
		name  string
		value string
	}{
		{"server_ip", spec.ServerIP},
		{"relay_server", spec.RelayServer},
	} {
		if err := validateEndpoint(endpoint.name, endpoint.value); err != nil {
			return BuildSpec{}, NewFieldError(endpoint.name, FieldCodeInvalidEndpoint, err)
		}
	}
	if err := validateAPIURL("api_server", spec.APIServer); err != nil {
		return BuildSpec{}, NewFieldError("api_server", FieldCodeInvalidFormat, err)
	}
	if err := validateBrandingURL("website_url", spec.WebsiteURL); err != nil {
		return BuildSpec{}, NewFieldError("website_url", FieldCodeInvalidFormat, err)
	}
	if err := validateBrandingURL("privacy_policy_url", spec.PrivacyPolicyURL); err != nil {
		return BuildSpec{}, NewFieldError("privacy_policy_url", FieldCodeInvalidFormat, err)
	}
	if err := validateBrandingURL("download_url", spec.DownloadURL); err != nil {
		return BuildSpec{}, NewFieldError("download_url", FieldCodeInvalidFormat, err)
	}
	if err := validateCompanyName(spec.CompanyName); err != nil {
		return BuildSpec{}, NewFieldError("company_name", FieldCodeInvalidFormat, err)
	}
	if err := validateBuildSpecImageFields(spec); err != nil {
		return BuildSpec{}, err
	}
	if err := validateHideCMCombination(spec); err != nil {
		return BuildSpec{}, err
	}

	return spec, nil
}

var buildSpecRecordFields = map[string]struct{}{
	"app_name": {},
	"build_id": {},
	"platform": {},
	"version":  {},
}

func validateKnownBuildFields(raw map[string]any) error {
	for name := range raw {
		if name == "custom_txt" {
			return fmt.Errorf("custom_txt is not accepted by the typed build path")
		}
		if _, ok := buildSpecRecordFields[name]; ok {
			continue
		}
		known := false
		for _, field := range buildSpecStringFields {
			if field.name == name {
				known = true
				break
			}
		}
		if !known {
			for _, field := range buildSpecBoolFields {
				if field.name == name {
					known = true
					break
				}
			}
		}
		if !known {
			return fmt.Errorf("unsupported custom field %q", name)
		}
	}
	return nil
}

func (spec *BuildSpec) markString(name string) {
	if spec.stringPresence == nil {
		spec.stringPresence = make(map[string]struct{})
	}
	spec.stringPresence[name] = struct{}{}
}

func (spec BuildSpec) hasString(name string) bool {
	_, ok := spec.stringPresence[name]
	return ok
}

// EncodeCustomTxt serializes the exact native contract. App-name, password,
// and conn-type are flat; all other options are consumed from one selected
// default-settings or override-settings object.
func EncodeCustomTxt(spec BuildSpec) (string, error) {
	if err := validateBuildSpec(spec); err != nil {
		return "", err
	}

	config := make(map[string]any)
	// The native top-level runtime application name read by read_custom_client().
	// It is owned by the build record, not by custom_json.
	if spec.AppName != "" {
		config["app-name"] = spec.AppName
	}
	if spec.Direction != "" && spec.Direction != "both" {
		config["conn-type"] = spec.Direction
	}
	if spec.PermanentPassword != "" {
		config["password"] = spec.PermanentPassword
	}

	settings := make(map[string]string)
	// nil means the user did not author a value; omission preserves the
	// downstream/system-derived default and is not a user-authored false.
	if spec.DenyLAN != nil {
		settings["enable-lan-discovery"] = yn(!*spec.DenyLAN)
	}
	if spec.AutoClose != nil {
		settings["allow-auto-disconnect"] = yn(*spec.AutoClose)
	}
	if spec.APIServer != "" {
		settings["api-server"] = spec.APIServer
	}
	if spec.RelayServer != "" {
		settings["relay-server"] = spec.RelayServer
	}
	if spec.PermissionsType != "" {
		settings["access-mode"] = spec.PermissionsType
	}
	if spec.PassApproveMode != "" {
		settings["approve-mode"] = spec.PassApproveMode
	}
	// Native theme is platform-independent here. Do not invent the legacy
	// allow-darktheme key without a proven local runtime consumer.
	if spec.Theme != "" && spec.Theme != "system" {
		settings["theme"] = spec.Theme
	}
	if spec.EnableDirectIP != nil {
		settings["direct-server"] = yn(*spec.EnableDirectIP)
	}
	if spec.HideCM != nil {
		settings["allow-hide-cm"] = yn(*spec.HideCM)
		if *spec.HideCM {
			settings["verification-method"] = "use-permanent-password"
		} else {
			settings["verification-method"] = "use-both-passwords"
		}
	}
	if spec.RemoveWallpaper != nil {
		settings["allow-remove-wallpaper"] = yn(*spec.RemoveWallpaper)
	}

	for _, field := range []struct {
		value *bool
		key   string
	}{
		{spec.EnableRemoteModi, "allow-remote-config-modification"},
		{spec.EnableKeyboard, "enable-keyboard"},
		{spec.EnableClipboard, "enable-clipboard"},
		{spec.EnableFileTransfer, "enable-file-transfer"},
		{spec.EnableAudio, "enable-audio"},
		{spec.EnableTCP, "enable-tunnel"},
		{spec.EnableRemoteRestart, "enable-remote-restart"},
		{spec.EnableRecording, "enable-record-session"},
		{spec.EnableBlockingInput, "enable-block-input"},
		{spec.EnablePrinter, "enable-remote-printer"},
		{spec.EnableCamera, "enable-camera"},
		{spec.EnableTerminal, "enable-terminal"},
		// Buildin options consumed by the client from the signed custom config.
		{spec.HidePoweredBy, "hide-powered-by-me"},
		{spec.HideHelpCards, "hide-help-cards"},
		{spec.HideUsernameOnCard, "hide-username-on-card"},
		{spec.MainWindowAlwaysOnTop, "main-window-always-on-top"},
		{spec.HideAccountPasswordLogin, "hide-account-password-login"},
		{spec.AllowLogonScreenPassword, "allow-logon-screen-password"},
		{spec.OneWayClipboardRedirection, "one-way-clipboard-redirection"},
		{spec.OneWayFileTransfer, "one-way-file-transfer"},
		{spec.DisableChangeID, "disable-change-id"},
		{spec.DisableChangePermanentPassword, "disable-change-permanent-password"},
		{spec.HideGeneralSettings, "hide-general-settings"},
		{spec.HideSecuritySettings, "hide-security-settings"},
		{spec.HideNetworkSettings, "hide-network-settings"},
		{spec.HideServerSettings, "hide-server-settings"},
		{spec.HideProxySettings, "hide-proxy-settings"},
		{spec.HideRemotePrinterSettings, "hide-remote-printer-settings"},
		{spec.HideWebsocketSettings, "hide-websocket-settings"},
		{spec.HideStopService, "hide-stop-service"},
	} {
		if field.value != nil {
			settings[field.key] = yn(*field.value)
		}
	}

	if len(settings) > 0 {
		scope := spec.SettingsScope
		if scope == "" {
			scope = DefaultSettingsScope
		}
		config[string(scope)+"-settings"] = settings
	}
	if len(config) == 0 {
		return "", nil
	}

	encoded, err := json.Marshal(config)
	if err != nil {
		return "", fmt.Errorf("marshal custom client config: %w", err)
	}
	return base64.StdEncoding.EncodeToString(encoded), nil
}

// nativeCustomTxt is the typed/native schema boundary for generated
// custom_.txt. Password is accepted only so it can be removed; it is never
// included in the public representation. App-name is the non-secret record
// identity and is preserved. The settings type has its own allowlist so
// unknown or secret-like fields cannot pass through as raw JSON.
type nativeCustomTxt struct {
	ConnType         string                  `json:"conn-type,omitempty"`
	AppName          string                  `json:"app-name,omitempty"`
	Password         string                  `json:"password,omitempty"`
	DefaultSettings  nativeCustomTxtSettings `json:"default-settings,omitempty"`
	OverrideSettings nativeCustomTxtSettings `json:"override-settings,omitempty"`
}

type nativeCustomTxtSettings map[string]string

var nativeCustomTxtSafeSettings = map[string]struct{}{
	"enable-lan-discovery":              {},
	"allow-auto-disconnect":             {},
	"api-server":                        {},
	"relay-server":                      {},
	"access-mode":                       {},
	"approve-mode":                      {},
	"theme":                             {},
	"direct-server":                     {},
	"allow-remove-wallpaper":            {},
	"allow-remote-config-modification":  {},
	"enable-keyboard":                   {},
	"enable-clipboard":                  {},
	"enable-file-transfer":              {},
	"enable-audio":                      {},
	"enable-tunnel":                     {},
	"enable-remote-restart":             {},
	"enable-record-session":             {},
	"enable-block-input":                {},
	"enable-remote-printer":             {},
	"enable-camera":                     {},
	"enable-terminal":                   {},
	"hide-powered-by-me":                {},
	"hide-help-cards":                   {},
	"hide-username-on-card":             {},
	"main-window-always-on-top":         {},
	"hide-account-password-login":       {},
	"allow-logon-screen-password":       {},
	"one-way-clipboard-redirection":     {},
	"one-way-file-transfer":             {},
	"disable-change-id":                 {},
	"disable-change-permanent-password": {},
	"hide-general-settings":             {},
	"hide-security-settings":            {},
	"hide-network-settings":             {},
	"hide-server-settings":              {},
	"hide-proxy-settings":               {},
	"hide-remote-printer-settings":      {},
	"hide-websocket-settings":           {},
	"hide-stop-service":                 {},
}

var nativeCustomTxtPasswordDependentSettings = map[string]struct{}{
	"allow-hide-cm":       {},
	"verification-method": {},
}

func (s *nativeCustomTxtSettings) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("native settings must be an object: %w", err)
	}
	if raw == nil {
		return errors.New("native settings must be an object")
	}
	settings := make(nativeCustomTxtSettings, len(raw))
	for key, value := range raw {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("native setting %q must not be null", key)
		}
		var stringValue string
		if err := json.Unmarshal(value, &stringValue); err != nil {
			return fmt.Errorf("native setting %q must be a string", key)
		}
		if err := validateWorkflowValue("native setting", stringValue); err != nil {
			return err
		}
		if _, passwordDependent := nativeCustomTxtPasswordDependentSettings[key]; passwordDependent {
			continue
		}
		if _, safe := nativeCustomTxtSafeSettings[key]; !safe {
			return fmt.Errorf("native setting %q is not safe for public export", key)
		}
		settings[key] = stringValue
	}
	*s = settings
	return nil
}

// PublicCustomTxt parses generated base64(JSON) custom_.txt content and
// returns a canonical public variant. It preserves conn-type, app-name, and
// allowlisted non-secret L2 settings, while removing password,
// allow-hide-cm, and verification-method together. Unknown fields fail closed
// so callers can omit the file instead of exposing opaque private bytes.
func PublicCustomTxt(encoded string) (string, error) {
	if encoded == "" {
		return "", errors.New("custom_.txt payload is empty")
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode custom_.txt payload: %w", err)
	}
	if len(decoded) == 0 || len(decoded) > MaxPublicCustomTxtBytes {
		return "", errors.New("custom_.txt payload exceeds public parsing bounds")
	}
	if err := rejectDuplicateJSONKeys(decoded); err != nil {
		return "", fmt.Errorf("custom_.txt payload is not canonical JSON: %w", err)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(decoded, &raw); err != nil {
		return "", fmt.Errorf("decode custom_.txt JSON: %w", err)
	}
	if raw == nil {
		return "", errors.New("custom_.txt JSON must be an object")
	}
	for key, value := range raw {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return "", fmt.Errorf("custom_.txt field %q must not be null", key)
		}
	}

	decoder := json.NewDecoder(bytes.NewReader(decoded))
	decoder.DisallowUnknownFields()
	var native nativeCustomTxt
	if err := decoder.Decode(&native); err != nil {
		return "", fmt.Errorf("decode typed custom_.txt JSON: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return "", errors.New("custom_.txt JSON contains trailing data")
		}
		return "", fmt.Errorf("decode custom_.txt trailing data: %w", err)
	}
	if native.ConnType != "" {
		if err := validateEnum("conn-type", native.ConnType, "both", "incoming", "outgoing"); err != nil {
			return "", err
		}
	}
	if native.Password != "" {
		if err := validateWorkflowValue("password", native.Password); err != nil {
			return "", err
		}
	}
	if native.AppName != "" {
		if err := ValidateOutputAppName(native.AppName); err != nil {
			return "", err
		}
	}

	public := make(map[string]any, 4)
	if native.ConnType != "" {
		public["conn-type"] = native.ConnType
	}
	if native.AppName != "" {
		public["app-name"] = native.AppName
	}
	if len(native.DefaultSettings) > 0 {
		public["default-settings"] = native.DefaultSettings
	}
	if len(native.OverrideSettings) > 0 {
		public["override-settings"] = native.OverrideSettings
	}
	canonical, err := json.Marshal(public)
	if err != nil {
		return "", fmt.Errorf("marshal public custom_.txt JSON: %w", err)
	}
	return base64.StdEncoding.EncodeToString(canonical), nil
}

// validateHideCMCombination enforces the native Hide Connection Management
// contract at the typed spec boundary: hide_cm=true only has an effect when a
// permanent password is configured, verification-method becomes
// use-permanent-password, and the native approve-mode is explicitly
// "password". An incompatible combination is rejected with an actionable
// error instead of silently switching the approve mode.
func validateHideCMCombination(spec BuildSpec) error {
	if spec.HideCM == nil || !*spec.HideCM {
		return nil
	}
	if strings.TrimSpace(spec.PermanentPassword) == "" {
		return NewFieldError("permanent_password", FieldCodeRequired, fmt.Errorf("permanent_password is required when hide_cm is true"))
	}
	if spec.PassApproveMode == "" {
		return NewFieldError("pass_approve_mode", FieldCodeIncompatible,
			fmt.Errorf("pass_approve_mode must be \"password\" when hide_cm is true; hide connection management only takes effect with approve mode \"password\""))
	}
	if spec.PassApproveMode != "password" {
		return NewFieldError("pass_approve_mode", FieldCodeIncompatible,
			fmt.Errorf("pass_approve_mode %q is incompatible with hide_cm; hide connection management only takes effect with approve mode \"password\"", spec.PassApproveMode))
	}
	return nil
}

func validateBuildSpec(spec BuildSpec) error {
	if spec.Platform != "" {
		if _, err := ParsePlatform(string(spec.Platform)); err != nil {
			return err
		}
		if spec.Platform == PlatformAndroid && !spec.allowMissingAndroidAppID {
			if spec.AndroidAppID == "" {
				return fmt.Errorf("android_app_id is required for Android builds")
			}
			if err := ValidateAndroidAppID(spec.AndroidAppID); err != nil {
				return err
			}
		}
	}
	if _, err := ParseSettingsScope(spec.SettingsScope); err != nil {
		return err
	}
	for _, validation := range []struct {
		name    string
		value   string
		allowed []string
	}{
		{"direction", spec.Direction, []string{"both", "incoming", "outgoing"}},
		{"permissions_type", spec.PermissionsType, []string{"custom", "full", "view"}},
		{"theme", spec.Theme, []string{"light", "dark", "system"}},
		{"pass_approve_mode", spec.PassApproveMode, []string{"password", "click", "password-click", "both"}},
	} {
		if err := validateEnum(validation.name, validation.value, validation.allowed...); err != nil {
			return err
		}
	}
	if err := validateHideCMCombination(spec); err != nil {
		return err
	}
	if err := validateBrandingURL("website_url", spec.WebsiteURL); err != nil {
		return NewFieldError("website_url", FieldCodeInvalidFormat, err)
	}
	if err := validateBrandingURL("privacy_policy_url", spec.PrivacyPolicyURL); err != nil {
		return NewFieldError("privacy_policy_url", FieldCodeInvalidFormat, err)
	}
	if err := validateBrandingURL("download_url", spec.DownloadURL); err != nil {
		return NewFieldError("download_url", FieldCodeInvalidFormat, err)
	}
	if err := validateCompanyName(spec.CompanyName); err != nil {
		return NewFieldError("company_name", FieldCodeInvalidFormat, err)
	}
	if err := validateBuildSpecImageFields(spec); err != nil {
		return err
	}
	if err := validateBuildSpecTransportFields(spec); err != nil {
		return err
	}
	for _, endpoint := range []struct {
		name  string
		value string
	}{
		{"server_ip", spec.ServerIP},
		{"relay_server", spec.RelayServer},
	} {
		if err := validateEndpoint(endpoint.name, endpoint.value); err != nil {
			return NewFieldError(endpoint.name, FieldCodeInvalidEndpoint, err)
		}
	}
	if err := validateAPIURL("api_server", spec.APIServer); err != nil {
		return NewFieldError("api_server", FieldCodeInvalidFormat, err)
	}
	return nil
}

func validateBuildSpecTransportFields(spec BuildSpec) error {
	for _, field := range []struct {
		name  string
		value string
	}{
		{"server_ip", spec.ServerIP},
		{"key", spec.Key},
	} {
		if err := validateWorkflowValue(field.name, field.value); err != nil {
			return NewFieldError(field.name, FieldCodeInvalidFormat, err)
		}
	}
	// A non-empty key must be canonical 32-byte base64 public-key material, the
	// same contract RequireDispatchPublicKey enforces before dispatch and the
	// key-file loader enforces at startup. This is the create-time equivalent of
	// the removed client-side isValidPublicKeyFormat check, so create returns a
	// structured key/invalid_format error instead of persisting a row whose
	// dispatch later fails without field feedback. An empty key keeps its
	// separate per-platform required policy and is not a material error here.
	// The underlying PublicKeyConfigurationError never carries key material.
	if spec.Key != "" {
		if err := config.ValidatePublicKeyMaterial(spec.Key); err != nil {
			return NewFieldError("key", FieldCodeInvalidFormat, err)
		}
	}
	return nil
}

// absolutizeBrandingImageURL validates a branding image value (app_icon_url,
// app_logo_url, privacy_screen_url) and returns the absolute URL the build
// workflow must send. A server-relative upload path ("/upload/...") is resolved
// against the configured public API origin (public-api-server) — the externally
// reachable address the GitHub runner can fetch from, never the operational
// api-server, which may hold an internal/Docker address such as
// http://localhost:21114. The returned value is the ASCII wire form the
// workflow's HTTP client can send (publicURLWireForm): an ASCII value is
// returned unchanged except that one terminal root-label dot on the host is
// dropped (the fetcher's TLS server_hostname would not match a certificate for
// the undotted host), while a raw non-ASCII host/path/query is converted (host
// to its non-transitional IDNA wire form, only the non-ASCII path/query bytes
// percent-encoded). The rewrite is idempotent for the values a caller derived
// from a prior resolution.
//
// It fails closed with an error instead of a value when the value cannot become
// a fetchable public URL: a relative value with no configured/usable public
// origin, a non-http(s) scheme (file:, ftp:, ...), a malformed URL, a missing
// host, userinfo/credentials, embedded control characters or whitespace, a
// value over the 2048-byte branding URL cap, a literal host outside the
// public-address policy (loopback, private, link-local, unspecified, multicast,
// reserved, and the other special-purpose and IANA-reserved ranges), or a host,
// path, or query that cannot be represented in the ASCII wire form the fetcher
// sends. A DNS hostname is not resolved here: it passes the syntactic rule and
// is finally constrained at the workflow fetch boundary. There is deliberately
// no fallback to the operational api-server, because the runner cannot reach
// that address.
//
// persisted custom_json keeps the stored relative value; only the producer's
// dispatch payload is absolutized and normalized to wire form.
func absolutizeBrandingImageURL(name, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if err := validateWorkflowValue(name, value); err != nil {
		return "", err
	}
	if strings.HasPrefix(value, "/") {
		if strings.HasPrefix(value, "//") {
			return "", fmt.Errorf("%s has invalid URL %q", name, value)
		}
		origin, err := publicAPIOrigin()
		if err != nil {
			return "", fmt.Errorf("%s cannot be resolved to a fetchable URL: %w", name, err)
		}
		resolved := origin + value
		return publicURLWireForm(name, resolved)
	}
	return publicURLWireForm(name, value)
}

// publicAPIOrigin returns the configured public API origin used to resolve
// server-relative branding assets, normalized without a trailing slash. It fails
// closed when public-api-server is absent or is not a usable public absolute
// http(s) URL, so a build never emits an address the runner cannot reach.
func publicAPIOrigin() (string, error) {
	if Config == nil {
		return "", fmt.Errorf("no public API server (public-api-server) is configured")
	}
	origin := strings.TrimRight(Config.Rustdesk.PublicApiServer, "/")
	if origin == "" {
		return "", fmt.Errorf("no public API server (public-api-server) is configured")
	}
	if err := validatePublicHTTPURL("public-api-server", origin); err != nil {
		return "", err
	}
	return origin, nil
}

// validateBuildSpecImageFields resolves the branding image URLs against the
// configured public origin at the typed boundary. A relative asset with no
// usable public origin is a field-level invalid_format error at create time, so
// the build cannot be persisted and later fail at dispatch or build time.
func validateBuildSpecImageFields(spec BuildSpec) error {
	for _, field := range []struct {
		name  string
		value string
	}{
		{"app_icon_url", spec.AppIconURL},
		{"app_logo_url", spec.AppLogoURL},
		{"privacy_screen_url", spec.PrivacyScreenURL},
	} {
		if _, err := absolutizeBrandingImageURL(field.name, field.value); err != nil {
			return NewFieldError(field.name, FieldCodeInvalidFormat, err)
		}
	}
	return nil
}

func validateWorkflowValue(name, value string) error {
	if !utf8.ValidString(value) {
		return fmt.Errorf("%s contains invalid UTF-8", name)
	}
	for _, char := range value {
		if unicode.IsControl(char) {
			return fmt.Errorf("%s contains unsafe control characters", name)
		}
	}
	return nil
}

// NormalizeWorkflowDispatchParams validates the typed values that may enter a
// workflow payload. Provider-derived identity fields are still overwritten by
// DispatchBuild, but caller-supplied duplicates are type-checked before that
// overwrite so an arbitrary map cannot bypass the normal BuildSpec boundary.
func NormalizeWorkflowDispatchParams(platform string, raw map[string]any) (map[string]any, error) {
	if _, err := ParsePlatform(platform); err != nil {
		return nil, err
	}

	normalized := make(map[string]any, len(raw))
	specRaw := make(map[string]any)
	context := BuildRecordContext{
		Platform: platform,
		AppName:  "dispatch-output",
		Version:  "1.0.0",
	}
	for name, value := range raw {
		switch name {
		case "app_name":
			stringValue, err := dispatchStringValue(name, value)
			if err != nil {
				return nil, err
			}
			if err := ValidateOutputAppName(stringValue); err != nil {
				return nil, err
			}
			context.AppName = stringValue
			normalized[name] = stringValue
		case "server":
			stringValue, err := dispatchStringValue(name, value)
			if err != nil {
				return nil, err
			}
			specRaw["server_ip"] = stringValue
			normalized[name] = stringValue
		case "key":
			stringValue, err := dispatchStringValue(name, value)
			if err != nil {
				return nil, err
			}
			stringValue = config.NormalizePublicKey(stringValue)
			specRaw[name] = stringValue
			normalized[name] = stringValue
		case "custom_txt":
			normalizedValue, ok := value.(NormalizedCustomTxt)
			if !ok {
				return nil, fmt.Errorf("workflow dispatch field %q must be generated from typed BuildSpec", name)
			}
			stringValue := normalizedValue.value
			if err := validateWorkflowValue(name, stringValue); err != nil {
				return nil, err
			}
			normalized[name] = stringValue
		case "android_app_id":
			if platform != string(PlatformAndroid) {
				return nil, fmt.Errorf("workflow dispatch field %q is only valid for Android", name)
			}
			stringValue, err := dispatchStringValue(name, value)
			if err != nil {
				return nil, err
			}
			if err := ValidateAndroidAppID(stringValue); err != nil {
				return nil, err
			}
			specRaw[name] = stringValue
			normalized[name] = stringValue
		case "version":
			stringValue, err := dispatchStringValue(name, value)
			if err != nil {
				return nil, err
			}
			if !utils.ValidateBuildVersion(stringValue) {
				return nil, fmt.Errorf("version has invalid or unsafe format")
			}
			normalized[name] = stringValue
		case "source_sha":
			stringValue, err := dispatchStringValue(name, value)
			if err != nil {
				return nil, err
			}
			if !validGithubSourceSHA(stringValue) {
				return nil, fmt.Errorf("source_sha must be a 40-64 character hexadecimal SHA")
			}
			normalized[name] = stringValue
		case "workflow_repo":
			stringValue, err := dispatchStringValue(name, value)
			if err != nil {
				return nil, err
			}
			if err := validateGithubRepo(stringValue); err != nil {
				return nil, fmt.Errorf("workflow_repo is invalid: %w", err)
			}
			normalized[name] = stringValue
		case "release_repo":
			stringValue, err := dispatchStringValue(name, value)
			if err != nil {
				return nil, err
			}
			if err := validateGithubRepo(stringValue); err != nil {
				return nil, fmt.Errorf("release_repo is invalid: %w", err)
			}
			normalized[name] = stringValue
		case "assets_release_tag":
			stringValue, err := dispatchStringValue(name, value)
			if err != nil {
				return nil, err
			}
			if err := validateWorkflowValue(name, stringValue); err != nil {
				return nil, err
			}
			normalized[name] = stringValue
		case "assets_release_id":
			integer, err := dispatchIntegerValue(name, value)
			if err != nil {
				return nil, err
			}
			normalized[name] = integer
		case "company_name", "download_url", "website_url", "privacy_policy_url",
			"app_icon_url", "app_logo_url", "privacy_screen_url":
			// Branding context keys are generated by NormalizeCustomBuild from
			// the typed spec; forged caller values are validated but never
			// replaced with provider-derived data. download_url/website_url/
			// privacy_policy_url reach the fork workflow as absolute http(s)
			// URLs, so they share the fork-subset validateBrandingURL rule here
			// as well as at the typed boundary. company_name shares the fork
			// length cap. The image-URL values are re-resolved against the
			// configured public origin here too (idempotent for already-absolute
			// values) and returned in the ASCII wire form the workflow fetcher
			// sends, so a config change between create and dispatch cannot emit
			// an unfetchable URL.
			stringValue, err := dispatchStringValue(name, value)
			if err != nil {
				return nil, err
			}
			switch name {
			case "app_icon_url", "app_logo_url", "privacy_screen_url":
				resolved, err := absolutizeBrandingImageURL(name, stringValue)
				if err != nil {
					return nil, NewFieldError(name, FieldCodeInvalidFormat, err)
				}
				normalized[name] = resolved
				continue
			}
			if err := validateWorkflowValue(name, stringValue); err != nil {
				return nil, err
			}
			switch name {
			case "download_url", "website_url", "privacy_policy_url":
				if err := validateBrandingURL(name, stringValue); err != nil {
					return nil, NewFieldError(name, FieldCodeInvalidFormat, err)
				}
			case "company_name":
				if err := validateCompanyName(stringValue); err != nil {
					return nil, NewFieldError(name, FieldCodeInvalidFormat, err)
				}
			}
			normalized[name] = stringValue
		case "release_assets":
			assets, ok := value.([]ReleaseAsset)
			if !ok {
				return nil, fmt.Errorf("workflow dispatch field %q must use typed release assets", name)
			}
			// This caller value is deliberately retained only until DispatchBuild
			// overwrites it with the resolved catalog identity. Preserve the
			// existing overwrite rule; forged asset metadata must never be used,
			// but it also must not replace the provider-derived payload contract.
			normalized[name] = assets
		default:
			return nil, fmt.Errorf("unsupported workflow dispatch field %q", name)
		}
	}
	if len(specRaw) > 0 {
		if _, err := NormalizeCustomBuild(specRaw, context); err != nil {
			return nil, err
		}
	}
	if platform == string(PlatformAndroid) {
		if _, ok := normalized["android_app_id"]; !ok {
			return nil, fmt.Errorf("android_app_id is required for Android workflow dispatch")
		}
	}
	return normalized, nil
}

func dispatchStringValue(name string, value any) (string, error) {
	stringValue, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("workflow dispatch field %q must be a string", name)
	}
	return stringValue, nil
}

func dispatchIntegerValue(name string, value any) (int64, error) {
	var integer int64
	switch typed := value.(type) {
	case int:
		integer = int64(typed)
	case int64:
		integer = typed
	case float64:
		if typed != float64(int64(typed)) {
			return 0, fmt.Errorf("workflow dispatch field %q must be an integer", name)
		}
		integer = int64(typed)
	default:
		return 0, fmt.Errorf("workflow dispatch field %q must be an integer", name)
	}
	if integer <= 0 {
		return 0, fmt.Errorf("workflow dispatch field %q must be positive", name)
	}
	return integer, nil
}

// ValidateOutputAppName validates the user-authored name used in artifact and
// response filenames. It accepts ordinary Unicode names and spaces, but never
// permits an empty, traversing, or control-bearing path component.
func ValidateOutputAppName(value string) error {
	if err := validateWorkflowValue("app_name", value); err != nil {
		return err
	}
	if value == "" {
		return fmt.Errorf("app_name is required")
	}
	if len(value) > maxBuildAppNameBytes {
		return fmt.Errorf("app_name exceeds %d bytes", maxBuildAppNameBytes)
	}
	if value == "." || value == ".." || strings.ContainsAny(value, `/\\<>:"|?*`) ||
		strings.HasSuffix(value, ".") || strings.HasSuffix(value, " ") {
		return fmt.Errorf("app_name must be a single safe filename component")
	}
	if isWindowsReservedDeviceName(value) {
		return fmt.Errorf("app_name uses a reserved Windows device name")
	}
	return nil
}

// ValidateAndroidAppID validates the user-authored Android application/package
// identifier before it can reach Gradle or the Android manifest. It is a
// platform-specific typed field and is never accepted as a generic workflow
// or raw native parameter.
func ValidateAndroidAppID(value string) error {
	if err := validateWorkflowValue("android_app_id", value); err != nil {
		return err
	}
	if len(value) == 0 || len(value) > 255 || !androidAppIDPattern.MatchString(value) {
		return fmt.Errorf("android_app_id must be a lowercase Java package identifier")
	}
	return nil
}

// ValidateWindowsArtifactFilename validates a filename that may cross the
// provider ZIP/publication boundary. It is stricter than app-name validation:
// Windows output is flat, must have a known executable/archive/config
// extension, and may not contain path syntax or device names.
func ValidateWindowsArtifactFilename(value string) error {
	if !utf8.ValidString(value) {
		return fmt.Errorf("artifact filename contains invalid UTF-8")
	}
	if value == "" || len(value) > 255 || value == "." || value == ".." {
		return fmt.Errorf("artifact filename is empty or too long")
	}
	for _, char := range value {
		if unicode.IsControl(char) {
			return fmt.Errorf("artifact filename contains unsafe control characters")
		}
	}
	if strings.ContainsAny(value, `/\\<>:"|?*`) || strings.HasSuffix(value, ".") || strings.HasSuffix(value, " ") {
		return fmt.Errorf("artifact filename contains unsafe Windows path characters")
	}
	if isWindowsReservedDeviceName(value) {
		return fmt.Errorf("artifact filename uses a reserved Windows device name")
	}
	dot := strings.LastIndexByte(value, '.')
	if dot <= 0 {
		return fmt.Errorf("artifact filename must have a supported extension")
	}
	switch strings.ToLower(value[dot:]) {
	case ".dll", ".exe", ".zip", ".txt":
		return nil
	default:
		return fmt.Errorf("artifact filename uses an unsupported extension")
	}
}

// WindowsArtifactNameKey returns the publication identity used for Windows
// artifact names. Windows-delivered output is case-insensitive even when it is
// staged on a case-sensitive filesystem.
func WindowsArtifactNameKey(value string) string {
	return strings.ToLower(value)
}

func isWindowsReservedDeviceName(value string) bool {
	base := value
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	base = strings.TrimRight(base, " .")
	upper := strings.ToUpper(base)
	if upper == "CON" || upper == "PRN" || upper == "AUX" || upper == "NUL" {
		return true
	}
	if len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) {
		return upper[3] >= '1' && upper[3] <= '9'
	}
	return false
}

// errIPv6EndpointForm is the shared ID/relay endpoint rule for IPv6 literals.
// The RustDesk client decides whether a port is present by checking for ':',
// so a bare IPv6 literal never gets the default port appended and cannot
// connect. IPv6 is always written as [address]:port.
var errIPv6EndpointForm = errors.New("IPv6 must be written as [address]:port")

// isIPv6Literal reports whether value is an unbracketed IPv6 literal, ignoring
// an optional zone identifier. IPv4 addresses and ordinary host names report
// false.
func isIPv6Literal(value string) bool {
	if zone := strings.IndexByte(value, '%'); zone >= 0 {
		value = value[:zone]
	}
	return strings.Contains(value, ":") && net.ParseIP(value) != nil
}

// validateIPv6EndpointForm enforces the shared ID/relay endpoint rule that an
// IPv6 literal always carries brackets and a port. It returns nil for
// non-IPv6 values and for [address]:port, leaving the remaining endpoint
// validation to the caller's existing checks.
func validateIPv6EndpointForm(value string) error {
	if strings.HasPrefix(value, "[") {
		if host, port, err := net.SplitHostPort(value); err == nil {
			if port == "" && isIPv6Literal(host) {
				return errIPv6EndpointForm
			}
			return nil
		}
		if strings.HasSuffix(value, "]") && isIPv6Literal(value[1:len(value)-1]) {
			return errIPv6EndpointForm
		}
		return nil
	}
	if !strings.Contains(value, ":") {
		return nil
	}
	if isIPv6Literal(value) {
		return errIPv6EndpointForm
	}
	// An unbracketed IPv6 literal followed by a numeric group is ambiguous:
	// the client reads the last ':' as the port separator while the host part
	// is still an IPv6 literal.
	if i := strings.LastIndexByte(value, ':'); i >= 0 {
		host, port := value[:i], value[i+1:]
		if isIPv6Literal(host) {
			if _, err := strconv.Atoi(port); err == nil || port == "" {
				return errIPv6EndpointForm
			}
		}
	}
	return nil
}

func validateEndpoint(name, value string) error {
	if value == "" {
		return nil
	}
	if strings.TrimSpace(value) != value {
		return fmt.Errorf("%s must not contain surrounding whitespace", name)
	}
	if err := validateIPv6EndpointForm(value); err != nil {
		return fmt.Errorf("%s has invalid endpoint %q: %w", name, value, err)
	}
	if net.ParseIP(value) != nil {
		return nil
	}
	if host, port, err := net.SplitHostPort(value); err == nil {
		if port == "" {
			return fmt.Errorf("%s has invalid endpoint %q", name, value)
		}
		portNumber, err := strconv.ParseUint(port, 10, 16)
		if err != nil || portNumber == 0 {
			return fmt.Errorf("%s has invalid endpoint %q", name, value)
		}
		if strings.HasPrefix(value, "[") && net.ParseIP(host) == nil {
			return fmt.Errorf("%s has invalid endpoint %q", name, value)
		}
		if net.ParseIP(host) == nil {
			if err := validateHost(host); err != nil {
				return fmt.Errorf("%s has invalid endpoint %q: %w", name, value, err)
			}
		}
		return nil
	}
	if strings.Contains(value, ":") {
		return fmt.Errorf("%s has invalid endpoint %q", name, value)
	}
	if err := validateHost(value); err != nil {
		return fmt.Errorf("%s has invalid endpoint %q: %w", name, value, err)
	}
	return nil
}

func validateAPIURL(name, value string) error {
	if value == "" {
		return nil
	}
	if strings.TrimSpace(value) != value {
		return fmt.Errorf("%s must not contain surrounding whitespace", name)
	}
	parsed, err := url.ParseRequestURI(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
		return fmt.Errorf("%s has invalid URL %q", name, value)
	}
	return nil
}

// brandingURLHost applies the shared branding-URL acceptance rule and returns the
// parsed hostname. It requires an absolute URL with a lowercase http:// or
// https:// prefix, no whitespace anywhere, at most maxBrandingURLBytes bytes, no
// userinfo, and a usable host. The lowercase prefix test is deliberately
// case-sensitive: the fork uses a case-sensitive prefix match, so the mixed-case
// scheme net/url would otherwise normalize (HTTP://example.com) must be rejected
// here instead of passing this boundary. The host check is the minimal
// non-narrowing one: net/url accepts degenerate hosts that are pure punctuation
// ("https://.", "https://..", "https://-"), which would render as links with no
// usable domain, so a hostname containing no letter or digit is rejected. Every
// host with at least one alphanumeric character stays accepted, including DNS
// names, single-label hosts, IPv4/IPv6 literals, and IDN/punycode. An empty value
// stays allowed so callers can omit the field and returns an empty host.
func brandingURLHost(name, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if len(value) > maxBrandingURLBytes {
		return "", fmt.Errorf("%s exceeds %d bytes", name, maxBrandingURLBytes)
	}
	if !strings.HasPrefix(value, "http://") && !strings.HasPrefix(value, "https://") {
		return "", fmt.Errorf("%s must be an absolute http(s) URL", name)
	}
	if strings.ContainsFunc(value, unicode.IsSpace) {
		return "", fmt.Errorf("%s must not contain whitespace", name)
	}
	parsed, err := url.ParseRequestURI(value)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return "", fmt.Errorf("%s has invalid URL %q", name, value)
	}
	if !hasAlphanumeric(parsed.Hostname()) {
		return "", fmt.Errorf("%s has invalid URL %q: host has no usable domain", name, value)
	}
	return parsed.Hostname(), nil
}

// validateBrandingURL enforces the fork build workflow's branding-URL
// acceptance domain at the typed boundary, the dispatch gate, and the stored
// seam for download_url, website_url, and privacy_policy_url, so the three
// boundaries accept exactly the same values and a value accepted here is never
// rejected late at build time or by the migration preflight. It applies the
// shared control-character safety rule (validateWorkflowValue) before the URL
// shape rule: those fields reach the fork workflow as raw text, so a control
// character that is neither whitespace nor caught by url.ParseRequestURI (for
// example U+0086) must fail closed here with the same rule the dispatch gate
// and the stored seam otherwise apply. An empty value stays allowed so callers
// can omit the field. api_server keeps validateAPIURL, whose permissive scheme
// handling is part of its existing contract.
func validateBrandingURL(name, value string) error {
	if err := validateWorkflowValue(name, value); err != nil {
		return err
	}
	_, err := brandingURLHost(name, value)
	return err
}

// validatePublicHTTPURL applies the public-fetch URL rule (including the
// 1..65535 port rule) and rejects an empty value. It is used for the public
// origin (public-api-server) and for a stored absolute branding image URL; the
// typed boundary and the dispatch gate use publicURLWireForm, which additionally
// returns the value they must dispatch.
func validatePublicHTTPURL(name, value string) error {
	_, err := publicURLWireForm(name, value)
	return err
}

// publicURLWireForm validates a URL against the public-fetch URL rule and
// returns it exactly as it must be sent to the build workflow's HTTP client.
//
// Validation is the branding-URL shape rule plus the literal public-fetch
// address policy: the GitHub build runner fetches these assets over the public
// internet, so a literal address outside the public-address policy (loopback,
// unspecified, RFC 1918 / unique-local, link-local, shared/CGNAT,
// documentation, benchmarking, multicast, reserved, NAT64/6to4, the IANA
// reserved IPv6 space, ...) or the name "localhost" is refused here as a
// build-time failure. No DNS lookup happens at create or dispatch: a literal
// target is classified by isPublicLiteralIP (public_host_policy.go), while a DNS
// hostname passes only the syntactic host-plausibility rule and is not thereby
// proven public or reachable — it is finally constrained at the workflow fetch
// boundary.
//
// Wire form: the workflow fetcher (fetch_branding_image.py) refuses a raw
// non-ASCII host and builds a Python http.client request whose request-target
// must be ASCII, so a raw non-ASCII host, path, or query would fail at fetch
// time after the producer accepted the value. The producer instead derives the
// ASCII wire form:
//
//   - A present port must be an integer in 1..65535 (validateFetchURLPort):
//     Python's urllib.parse raises ValueError outside that range and the
//     fetcher reads the port before connecting, while Go's net/url accepts any
//     all-digit port. Port 0 is refused as an undialable destination.
//   - The host is converted label by label with asciiFetchHost, which emits the
//     non-transitional IDNA (IDNA2008 / UTS #46) wire form of the host the
//     operator typed (idnaFetchHostProfile explains why transitional mappings
//     are not used). The converted host is re-classified with the shared
//     public-host rule before use, because a Unicode spelling can map to a
//     non-public literal (for example the full-width digit spelling
//     "１２７.０.０.１" maps to 127.0.0.1); a conversion that fails or lands
//     outside the public-address policy is refused fail-closed.
//   - The fetch identity drops exactly one terminal root-label dot: a resolver
//     reads "example.com." and "example.com" as the same host, but the fetcher
//     passes the host bytes to getaddrinfo, the Host header, and
//     ssl.wrap_socket(server_hostname=...), and Python/OpenSSL does not strip
//     the root dot for certificate matching, so the dotted spelling would fail
//     TLS after DNS and TCP succeeded. A second trailing dot leaves an empty
//     label and is refused. The undotted name is re-classified with the shared
//     public-host rule, so the host actually dispatched is the one validated.
//   - The path and query keep every byte the operator authored and percent-
//     encode only the bytes above 0x7F (percentEncodeNonASCII). Existing %XX
//     escapes — including ones whose decoded form would change the request
//     target, such as %2F or %2E%2E — reserved characters, and the case of an
//     ASCII host are preserved; the value is never decoded and re-encoded.
//   - A "#fragment" is dropped: it is not part of a request target and the
//     fetcher's urlsplit separates it without sending it. It is never folded
//     into the path.
//
// An already-ASCII URL whose host carries no terminal root dot is returned
// byte-for-byte unchanged, so every value accepted for dispatch before this
// rule still reaches the runner with the same bytes; a single terminal root dot
// is the only ASCII byte this rule removes.
//
// The stored custom_json value keeps its original spelling (PersistedJSON vs
// DispatchParams): only the dispatch payload the runner consumes must be in
// wire form, just as a server-relative /upload/... asset is resolved only in
// the dispatch payload.
func publicURLWireForm(name, value string) (string, error) {
	host, err := brandingURLHost(name, value)
	if err != nil {
		return "", err
	}
	if host == "" {
		return "", fmt.Errorf("%s must be an absolute http(s) URL", name)
	}
	if isNonPublicFetchHost(host) {
		return "", fmt.Errorf("%s must use a public host %q", name, host)
	}
	parsed, err := url.ParseRequestURI(value)
	if err != nil {
		return "", fmt.Errorf("%s has invalid URL %q", name, value)
	}
	if err := validateFetchURLPort(name, parsed.Port()); err != nil {
		return "", err
	}

	// The fetch identity drops exactly one terminal root-label dot. A resolver
	// reads "example.com." and "example.com" as the same host, but the fetcher
	// passes the host bytes to getaddrinfo, the Host header, and
	// ssl.wrap_socket(server_hostname=...), and Python/OpenSSL does not strip
	// the root dot for TLS certificate matching, so the dotted spelling fails
	// against an ordinary certificate naming the undotted host after DNS and
	// TCP succeeded. A second trailing dot is an empty label and was already
	// refused above. The canonicalized name is re-classified here so the host
	// actually dispatched is the one that must pass the public-host rule; the
	// stored value keeps the operator's FQDN spelling.
	wireHost := host
	if strings.HasSuffix(wireHost, ".") {
		wireHost = wireHost[:len(wireHost)-1]
		if isNonPublicFetchHost(wireHost) {
			return "", fmt.Errorf("%s must use a public host %q", name, wireHost)
		}
	}

	if isASCIIText(value) {
		if wireHost == host {
			return value, nil
		}
		// An ASCII URL is otherwise already in wire form: replace only the
		// authority host, keeping the port and every path/query/fragment byte
		// exactly as the operator authored them.
		authorityStart := strings.Index(value, "://") + len("://")
		remainder := value[authorityStart:]
		authorityEnd := strings.IndexAny(remainder, "/?#")
		if authorityEnd < 0 {
			authorityEnd = len(remainder)
		}
		hostPart := wireHost
		if port := parsed.Port(); port != "" {
			hostPart += ":" + port
		}
		return value[:authorityStart] + hostPart + remainder[authorityEnd:], nil
	}

	// Non-ASCII conversion. Rebuild the wire form from the raw value instead of
	// parsed.String(): ParseRequestURI keeps a "#" inside the path, and String()
	// decodes and re-encodes the path, which would rewrite existing escapes and
	// fold a fragment into the path.
	authorityStart := strings.Index(value, "://") + len("://")
	remainder := value[authorityStart:]
	authorityEnd := strings.IndexAny(remainder, "/?#")
	if authorityEnd < 0 {
		authorityEnd = len(remainder)
	}
	hostPart := remainder[:authorityEnd]
	if !isASCIIText(parsed.Hostname()) {
		asciiHost, err := asciiFetchHost(parsed.Hostname())
		if err != nil {
			return "", fmt.Errorf("%s has a host that cannot be sent as an ASCII (IDNA) name: %w", name, err)
		}
		// The conversion can turn a mapped code point into a terminal dot, so
		// the root dot is dropped after conversion and the converted name is
		// re-classified before use.
		if strings.HasSuffix(asciiHost, ".") {
			asciiHost = asciiHost[:len(asciiHost)-1]
		}
		if isNonPublicFetchHost(asciiHost) {
			return "", fmt.Errorf("%s must use a public host %q", name, host)
		}
		hostPart = asciiHost
		if port := parsed.Port(); port != "" {
			hostPart += ":" + port
		}
	} else if wireHost != host {
		hostPart = wireHost
		if port := parsed.Port(); port != "" {
			hostPart += ":" + port
		}
	}
	pathAndQuery := remainder[authorityEnd:]
	if fragmentStart := strings.IndexByte(pathAndQuery, '#'); fragmentStart >= 0 {
		pathAndQuery = pathAndQuery[:fragmentStart]
	}
	path, query := pathAndQuery, ""
	hasQuery := false
	if queryStart := strings.IndexByte(pathAndQuery, '?'); queryStart >= 0 {
		path, query = pathAndQuery[:queryStart], pathAndQuery[queryStart+1:]
		hasQuery = true
	}
	wire := value[:authorityStart] + hostPart + percentEncodeNonASCII(path)
	if hasQuery {
		wire += "?" + percentEncodeNonASCII(query)
	}
	if !isASCIIText(wire) {
		return "", fmt.Errorf("%s cannot be represented as the ASCII form the build workflow sends", name)
	}
	return wire, nil
}

// idnaFetchHostProfile converts a non-ASCII host label to the ASCII wire form
// the fetch target requires. fetch_branding_image.py refuses a raw non-ASCII
// host, so the producer's conversion alone decides which host the runner
// fetches, and a wrong conversion would fetch a different registered domain.
//
// The profile is deliberately non-transitional (IDNA2008 / UTS #46, the form
// registries and browsers resolve today). Transitional processing applies the
// IDNA2003 deviation mappings, so "straße.de" would become "strasse.de" — a
// different registered domain from the "xn--strae-oqa.de" that spelling names.
// The deviation code points (ß, final sigma, ZWJ/ZWNJ) therefore keep their
// non-transitional IDNA2008 form.
//
// This deliberately does not reproduce Python's legacy "<host>".encode("idna")
// codec (IDNA2003/nameprep), which maps those code points instead: the consumer
// never re-converts an ASCII host into a different name — the fetcher sends the
// producer's already ASCII wire form byte-for-byte, and Python's idna codec
// returns an all-ASCII name unchanged (its ASCII fast path) — so the legacy
// mapping must not decide the wire form. A
// code-point sweep over the 974273 hosts Python's legacy codec encodes found
// 1253 single-code-point hosts differing from Python among the 137886 the
// host-plausibility rule admits: 1182 conversions (for example ß -> xn--zca
// against Python's "ss") and 71 refusals.
//
// The permissive label rules stay: STD3 is off because the consumer accepts
// underscores, and the hyphen and joiner checks are off because the consumer
// does not apply them. The residual class refused here though the consumer
// could encode it is 71 single-code-point hosts — the Georgian Asomtavruli
// capitals (U+10A0..U+10C5), U+04C0, Hangul fillers, circled digits and a few
// CJK compatibility code points — where the consumer's nameprep (Unicode 3.2
// data) punycodes them and UTS #46 disallows them. That class cannot be
// reproduced with this IDNA implementation; it fails closed and is documented
// rather than silently rewritten.
var idnaFetchHostProfile = idna.New(
	idna.MapForLookup(),
	idna.StrictDomainName(false),
	idna.Transitional(false),
	idna.CheckHyphens(false),
	idna.CheckJoiners(false),
)

// asciiFetchHost returns the ASCII form of a host name. An already-ASCII host is
// returned unchanged, and inside a mixed host every all-ASCII label keeps its
// spelling: the operator's ASCII labels are already in wire form and are never
// lowercased, remapped, or otherwise rewritten (this also matches the
// consumer's per-label ASCII fast path). A label with non-ASCII characters is
// converted with idnaFetchHostProfile, so the result differs from the input
// only in the converted labels.
func asciiFetchHost(host string) (string, error) {
	if isASCIIText(host) {
		return host, nil
	}
	labels := strings.Split(host, ".")
	for i, label := range labels {
		if isASCIIText(label) {
			continue
		}
		asciiLabel, err := idnaFetchHostProfile.ToASCII(label)
		if err != nil {
			return "", err
		}
		labels[i] = asciiLabel
	}
	return strings.Join(labels, "."), nil
}

// validateFetchURLPort refuses a URL port the workflow fetcher cannot dial. Go's
// net/url accepts any all-digit port, but the runner parses the URL with
// Python's urllib.parse, whose SplitResult.port raises ValueError outside
// 0-65535, so a port such as 65536 or 99999 fails in prepare_branding_assets
// after the build was already dispatched. Port 0 parses in Python but is not a
// dialable destination, so a present port must be an integer in 1..65535. A URL
// without a port is accepted; the caller reports the error as the structured
// invalid_format field error at the API boundaries.
func validateFetchURLPort(name, port string) error {
	if port == "" {
		return nil
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return fmt.Errorf("%s has port %q outside the fetchable range 1-65535", name, port)
	}
	return nil
}

// isASCIIText reports whether value contains only ASCII bytes.
func isASCIIText(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// percentEncodeNonASCII percent-encodes every byte of value outside the ASCII
// range and leaves every ASCII byte — existing %XX escapes and query delimiters
// included — exactly as authored. The bytes of a UTF-8 sequence are encoded one
// by one, which is that sequence's correct percent-encoding.
func percentEncodeNonASCII(value string) string {
	const hexadecimal = "0123456789ABCDEF"
	var builder strings.Builder
	builder.Grow(len(value))
	for i := 0; i < len(value); i++ {
		char := value[i]
		if char < utf8.RuneSelf {
			builder.WriteByte(char)
			continue
		}
		builder.WriteByte('%')
		builder.WriteByte(hexadecimal[char>>4])
		builder.WriteByte(hexadecimal[char&0x0f])
	}
	return builder.String()
}

// hasAlphanumeric reports whether value contains at least one letter or digit.
// It backs the branding-URL usable-host rule: a host made only of punctuation
// has no usable domain, while any host with a letter or digit (DNS name,
// single-label host, IPv4/IPv6 literal, IDN/punycode) is left accepted.
func hasAlphanumeric(value string) bool {
	for _, char := range value {
		if unicode.IsLetter(char) || unicode.IsNumber(char) {
			return true
		}
	}
	return false
}

// validateCompanyName enforces the fork build workflow's company_name length
// cap and control-character rejection at the typed and dispatch boundaries. An
// empty value stays allowed. The control-character rule mirrors
// validateWorkflowValue so a value accepted at the typed boundary cannot fail
// late at the dispatch gate or build time without field-level feedback.
func validateCompanyName(value string) error {
	if len(value) > maxCompanyNameBytes {
		return fmt.Errorf("company_name exceeds %d bytes", maxCompanyNameBytes)
	}
	for _, char := range value {
		if unicode.IsControl(char) {
			return fmt.Errorf("company_name contains unsafe control characters")
		}
	}
	return nil
}

// customBrandingFieldNames is the closed, ordered set of custom_json branding
// fields the typed BuildSpec boundary reads. The migration preflight selects
// and validates exactly these fields so the branding domain stays single-source
// instead of drifting across boundaries.
var customBrandingFieldNames = []string{
	"company_name",
	"download_url",
	"website_url",
	"privacy_policy_url",
	"app_icon_url",
	"app_logo_url",
	"privacy_screen_url",
}

// CustomBrandingFieldNames returns the branding fields the migration preflight
// must inspect. It returns a copy so a caller cannot mutate the shared domain.
func CustomBrandingFieldNames() []string {
	return append([]string(nil), customBrandingFieldNames...)
}

// validateStoredBrandingImageValue applies the stored-data validity rules for a
// branding image field (app_icon_url, app_logo_url, privacy_screen_url): the
// value must be valid UTF-8 with no control characters (validateWorkflowValue),
// within the branding URL cap, free of whitespace, and not a protocol-relative
// path ("//..."). When the value is not a server-relative upload path (it does
// not begin with "/"), it must additionally satisfy the absolute public http(s)
// rule the typed boundary applies to an absolute value, including its
// representability in the ASCII wire form the workflow fetcher sends
// (publicURLWireForm), so a stored value this seam accepts is never rejected
// late with no field-level feedback.
//
// A server-relative "/upload/..." value is valid stored data on its own and
// passes here with no public origin configured. How an origin resolves it is a
// property of the build-spec producer's configuration, not of the stored data;
// requiring a configured origin here would let a deployment configuration
// condition abort the schema-285 data migration. The typed build-spec boundary
// and the dispatch gate still resolve the value against the origin and fail
// closed when a relative asset has no usable origin (see
// absolutizeBrandingImageURL). The whitespace, length, and "//" checks keep this
// seam a superset of the resolved-URL rules the producer applies, so a value
// this seam accepts is never rejected later for a stored-data reason.
func validateStoredBrandingImageValue(name, value string) error {
	if err := validateWorkflowValue(name, value); err != nil {
		return err
	}
	if value == "" {
		return nil
	}
	if len(value) > maxBrandingURLBytes {
		return fmt.Errorf("%s exceeds %d bytes", name, maxBrandingURLBytes)
	}
	if strings.ContainsFunc(value, unicode.IsSpace) {
		return fmt.Errorf("%s must not contain whitespace", name)
	}
	if strings.HasPrefix(value, "/") {
		if strings.HasPrefix(value, "//") {
			return fmt.Errorf("%s has invalid URL %q", name, value)
		}
		return nil
	}
	return validatePublicHTTPURL(name, value)
}

// ValidateStoredCustomBrandingField applies the authoritative stored-data
// branding rules to one present custom_json branding field value. A non-string
// value (including an explicit JSON null) or a string the branding validation
// rejects returns a non-nil error naming the field, so a caller (the migration
// preflight) can fail closed with the same rules the typed and dispatch
// boundaries enforce instead of re-implementing them. The seam is the union of
// the typed-boundary and dispatch-gate rules for each branding field: the URL
// text fields and the image branding keys carry the dispatch control-character
// safety rule (validateWorkflowValue), the URL text fields additionally carry the
// absolute http(s) validateBrandingURL rule, company_name carries
// validateCompanyName (its own control-character and length rule), and the image
// keys carry validateStoredBrandingImageValue.
//
// The seam deliberately inspects only properties of the stored value. It does
// NOT require a configured public origin: resolving a server-relative image
// ("/upload/...") against an origin happens at the build-spec producer boundary
// (absolutizeBrandingImageURL), so the schema-285 preflight aborts only on
// genuinely invalid stored data, not on a deployment lacking a public origin.
func ValidateStoredCustomBrandingField(field string, value any) error {
	stringValue, ok := value.(string)
	if !ok {
		return fmt.Errorf("%s must be a string", field)
	}
	switch field {
	case "website_url", "privacy_policy_url", "download_url":
		if err := validateWorkflowValue(field, stringValue); err != nil {
			return err
		}
		return validateBrandingURL(field, stringValue)
	case "company_name":
		return validateCompanyName(stringValue)
	case "app_icon_url", "app_logo_url", "privacy_screen_url":
		return validateStoredBrandingImageValue(field, stringValue)
	default:
		return fmt.Errorf("unsupported custom branding field %q", field)
	}
}

func validateHost(value string) error {
	if value == "" {
		return fmt.Errorf("invalid host")
	}
	parsed, err := url.Parse("//" + value)
	if err != nil || parsed.Host != value || parsed.Hostname() != value || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("invalid host")
	}
	return nil
}

func optionalString(raw map[string]any, name string) (string, error) {
	value, ok := raw[name]
	if !ok {
		return "", nil
	}
	stringValue, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", name)
	}
	return stringValue, nil
}

func optionalBool(raw map[string]any, name string) (*bool, error) {
	value, ok := raw[name]
	if !ok {
		return nil, nil
	}
	boolValue, ok := value.(bool)
	if !ok {
		return nil, fmt.Errorf("%s must be a boolean", name)
	}
	return &boolValue, nil
}

func validateEnum(name, value string, allowed ...string) error {
	if value == "" {
		return nil
	}
	for _, candidate := range allowed {
		if value == candidate {
			return nil
		}
	}
	return fmt.Errorf("%s has unsupported value %q", name, value)
}

func yn(value bool) string {
	if value {
		return "Y"
	}
	return "N"
}
