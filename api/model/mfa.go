package model

// MFAChallenge holds at most one pending login per account. The opaque secret
// returned to the client is stored only as a digest, never as an access token.
type MFAChallenge struct {
	UserId      uint   `gorm:"primaryKey;autoIncrement:false"`
	Digest      string `gorm:"size:64;uniqueIndex;not null"`
	Fingerprint string `gorm:"size:64;not null"`
	ExpiresAt   int64  `gorm:"not null;index:idx_mfa_challenges_expires_at"`
	Client      string
	DeviceId    string
	Uuid        string
	Ip          string
	Type        string
	Platform    string
	// Non-nil for a login delegated by an existing API session, including legacy zero timestamps.
	InheritedAuthenticatedAt *int64
	SourceSessionID          uint
}
