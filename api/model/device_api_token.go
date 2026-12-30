package model

import (
	"sort"
	"strings"
)

// Device API token vocabulary.
//
// A device API token is the separate credential the stock device
// deployment/assignment endpoints authenticate with. It is not a user
// session: it names no account and is accepted only by the device-token
// middleware, never by the user-session middlewares.
const (
	// DeviceTokenScopeDevicesRead allows reading device state.
	DeviceTokenScopeDevicesRead = "devices:read"
	// DeviceTokenScopeDevicesWrite allows deploying and assigning devices.
	DeviceTokenScopeDevicesWrite = "devices:write"

	// DeviceTokenPrefix marks a device API token secret. The prefix is
	// public shape, not secret material: only the SHA-256 hash is stored.
	DeviceTokenPrefix = "dfd_"

	// DeviceTokenSecretBytes is the random entropy of one secret.
	DeviceTokenSecretBytes = 32
	// DeviceTokenHashHexLength is the length of the stored SHA-256 hex digest.
	DeviceTokenHashHexLength = 64

	// DeviceTokenNameMaxBytes bounds the operator-visible name; it matches
	// the column size.
	DeviceTokenNameMaxBytes = 128
	// DeviceTokenScopesMaxBytes bounds the canonical scope list; it matches
	// the column size.
	DeviceTokenScopesMaxBytes = 255
)

// DeviceTokenScopeValid reports whether scope is a known device API scope.
func DeviceTokenScopeValid(scope string) bool {
	switch scope {
	case DeviceTokenScopeDevicesRead, DeviceTokenScopeDevicesWrite:
		return true
	default:
		return false
	}
}

// CanonicalDeviceTokenScopes validates the requested scopes, removes
// duplicates and returns the stored form: comma-separated values sorted
// lexicographically. ok is false for an empty list, an unknown scope or a
// result that does not fit the column.
func CanonicalDeviceTokenScopes(scopes []string) (canonical string, ok bool) {
	if len(scopes) == 0 {
		return "", false
	}
	unique := make(map[string]struct{}, len(scopes))
	for _, scope := range scopes {
		if !DeviceTokenScopeValid(scope) {
			return "", false
		}
		unique[scope] = struct{}{}
	}
	values := make([]string, 0, len(unique))
	for scope := range unique {
		values = append(values, scope)
	}
	sort.Strings(values)
	canonical = strings.Join(values, ",")
	if len(canonical) > DeviceTokenScopesMaxBytes {
		return "", false
	}
	return canonical, true
}

// ParseDeviceTokenScopes splits a stored canonical scope list. An empty or
// malformed stored value yields only its non-empty parts; authorization still
// requires an exact known scope.
func ParseDeviceTokenScopes(scopes string) []string {
	if scopes == "" {
		return nil
	}
	parts := strings.Split(scopes, ",")
	res := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		res = append(res, part)
	}
	return res
}

// DeviceTokenHasScope reports whether the scope list contains scope.
func DeviceTokenHasScope(scopes []string, scope string) bool {
	for _, value := range scopes {
		if value == scope {
			return true
		}
	}
	return false
}

// DeviceApiToken is one device API credential. Only the SHA-256 hex hash of
// the secret is stored; the secret itself is returned exactly once at creation
// and is never persisted, logged or listed.
//
// Scopes is canonical: comma-separated, sorted, de-duplicated values from the
// DeviceTokenScope constants. ExpiresAt and RevokedAt are Unix seconds; 0
// means no expiry and not revoked respectively. LastUsedAt is throttled
// bookkeeping, not an authorization input.
type DeviceApiToken struct {
	IdModel
	OrganizationId  uint   `json:"organization_id" gorm:"column:organization_id;default:0;not null;index:idx_device_api_tokens_org;index:idx_device_api_tokens_org_revoked,priority:1"`
	Name            string `json:"name" gorm:"size:128;default:'';not null"`
	TokenHash       string `json:"-" gorm:"size:64;default:'';not null;uniqueIndex"`
	Scopes          string `json:"scopes" gorm:"size:255;default:'';not null"`
	CreatedByUserId uint   `json:"created_by_user_id" gorm:"default:0;not null;index"`
	ExpiresAt       int64  `json:"expires_at" gorm:"default:0;not null"`
	RevokedAt       int64  `json:"revoked_at" gorm:"default:0;not null;index:idx_device_api_tokens_org_revoked,priority:2"`
	LastUsedAt      int64  `json:"last_used_at" gorm:"default:0;not null"`
	TimeModel
}

// DeviceApiTokenSafe is the administrative projection. It deliberately has no
// secret or hash field, so a list or detail response cannot disclose either.
type DeviceApiTokenSafe struct {
	Id              uint   `json:"id"`
	Name            string `json:"name"`
	Scopes          string `json:"scopes"`
	CreatedByUserId uint   `json:"created_by_user_id"`
	ExpiresAt       int64  `json:"expires_at"`
	RevokedAt       int64  `json:"revoked_at"`
	LastUsedAt      int64  `json:"last_used_at"`
	TimeModel
}

// Safe returns the token metadata without the stored hash.
func (t *DeviceApiToken) Safe() DeviceApiTokenSafe {
	if t == nil {
		return DeviceApiTokenSafe{}
	}
	return DeviceApiTokenSafe{
		Id:              t.Id,
		Name:            t.Name,
		Scopes:          t.Scopes,
		CreatedByUserId: t.CreatedByUserId,
		ExpiresAt:       t.ExpiresAt,
		RevokedAt:       t.RevokedAt,
		LastUsedAt:      t.LastUsedAt,
		TimeModel:       t.TimeModel,
	}
}

// DeviceApiTokenList is one page of stored tokens. It is never returned
// directly: callers expose Safe().
type DeviceApiTokenList struct {
	DeviceApiTokens []DeviceApiToken `json:"list"`
	Pagination
}

// DeviceApiTokenSafeList is one page of redacted tokens.
type DeviceApiTokenSafeList struct {
	DeviceApiTokens []DeviceApiTokenSafe `json:"list"`
	Pagination
}

// Safe returns the redacted page.
func (l *DeviceApiTokenList) Safe() *DeviceApiTokenSafeList {
	if l == nil {
		return nil
	}
	view := &DeviceApiTokenSafeList{Pagination: l.Pagination}
	if l.DeviceApiTokens != nil {
		view.DeviceApiTokens = make([]DeviceApiTokenSafe, 0, len(l.DeviceApiTokens))
		for i := range l.DeviceApiTokens {
			view.DeviceApiTokens = append(view.DeviceApiTokens, l.DeviceApiTokens[i].Safe())
		}
	}
	return view
}

// DeviceApiTokenCreated is the creation answer: the redacted row plus the
// plaintext secret, which is returned exactly once and never stored.
type DeviceApiTokenCreated struct {
	Token  DeviceApiTokenSafe `json:"token"`
	Secret string             `json:"secret"`
}
