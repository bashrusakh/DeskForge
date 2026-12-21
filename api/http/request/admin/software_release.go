package admin

// SoftwareReleaseQuery pages the approved software-release list.
type SoftwareReleaseQuery struct {
	PageQuery
}

// SoftwareReleaseApproveForm approves one completed build for a channel.
// Channel is the opaque capability key: empty allocates a fresh one, while a
// provided key must be an existing channel or a valid token the administrator
// chose deliberately. Replace supersedes an active release of the same client
// template.
type SoftwareReleaseApproveForm struct {
	BuildId uint   `json:"build_id" validate:"required"`
	Channel string `json:"channel" validate:"max=64"`
	Replace bool   `json:"replace"`
}

// SoftwareReleaseRevokeForm revokes the approved release of one
// (channel, platform). Reason is bounded operator context, not a secret.
type SoftwareReleaseRevokeForm struct {
	Channel  string `json:"channel" validate:"required,max=64"`
	Platform string `json:"platform" validate:"required,max=32"`
	Reason   string `json:"reason" validate:"max=255"`
}
