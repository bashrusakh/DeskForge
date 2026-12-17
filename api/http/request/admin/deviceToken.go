package admin

// DeviceTokenQuery pages the administrator device-token list.
type DeviceTokenQuery struct {
	PageQuery
}

// DeviceTokenCreateForm creates one device API token. Scopes is the requested
// subset of devices:read and devices:write; the stored form is canonical.
// ExpiresAt is Unix seconds, 0 for no expiry; a value at or before now is
// rejected because the token would be dead immediately.
type DeviceTokenCreateForm struct {
	Name      string   `json:"name" validate:"required,max=128"`
	Scopes    []string `json:"scopes" validate:"required,min=1,dive,oneof=devices:read devices:write"`
	ExpiresAt int64    `json:"expires_at" validate:"gte=0"`
}

// DeviceTokenRevokeForm names the token to revoke.
type DeviceTokenRevokeForm struct {
	Id uint `json:"id" validate:"required"`
}
