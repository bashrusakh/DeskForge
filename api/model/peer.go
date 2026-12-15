package model

type Peer struct {
	RowId          uint   `json:"row_id" gorm:"primaryKey;"`
	Id             string `json:"id"  gorm:"default:'';not null;index"`
	Cpu            string `json:"cpu"  gorm:"default:'';not null;"`
	Hostname       string `json:"hostname"  gorm:"default:'';not null;"`
	Memory         string `json:"memory"  gorm:"default:'';not null;"`
	Os             string `json:"os"  gorm:"default:'';not null;"`
	Username       string `json:"username"  gorm:"default:'';not null;"`
	Uuid           string `json:"uuid"  gorm:"default:'';not null;index"`
	Version        string `json:"version"  gorm:"default:'';not null;"`
	UserId         uint   `json:"user_id"  gorm:"default:0;not null;index"`
	User           *User  `json:"user,omitempty"`
	LastOnlineTime int64  `json:"last_online_time"  gorm:"default:0;not null;"`
	LastOnlineIp   string `json:"last_online_ip"  gorm:"default:'';not null;"`
	LastSysinfoAt  int64  `json:"last_sysinfo_at" gorm:"default:0;not null"`
	GroupId        uint   `json:"group_id"  gorm:"default:0;not null;index"`
	Alias          string `json:"alias" gorm:"default:'';not null;index"`

	// Guid is the derived HBBS registration GUID in canonical 32-character
	// lower-case hex. It stays NULL until the projection reconciles the row.
	// A pointer keeps NULL distinct from an empty string: SQLite, PostgreSQL
	// and MySQL all allow multiple NULLs under a unique index but not multiple
	// empty strings.
	Guid *string `json:"guid,omitempty" gorm:"default:null;uniqueIndex"`
	// MatchState records the projection's reconciliation result for this row:
	// unreconciled, matched, quarantined, or registration_gone. See the
	// PeerMatchState values.
	MatchState int `json:"match_state" gorm:"default:0;not null;index"`
	// QuarantineReason is a short machine-readable reason when MatchState is
	// PeerMatchStateQuarantined, and empty otherwise.
	QuarantineReason string `json:"quarantine_reason" gorm:"size:64;default:'';not null"`
	// AssignmentState is the assignment classification: none (no assigned
	// user), unverified (legacy login-derived owner, not a permission), or
	// verified (administrable; set only by an explicit authoritative
	// action). See the PeerAssignmentState values.
	AssignmentState int `json:"assignment_state" gorm:"default:0;not null"`

	TimeModel
}

// Peer match states for the derived HBBS GUID projection.
const (
	// PeerMatchStateUnreconciled is a legacy row the projection has not
	// reconciled yet (also the zero value of a new row).
	PeerMatchStateUnreconciled = 0
	// PeerMatchStateMatched means Guid identifies exactly one unambiguous
	// HBBS registration.
	PeerMatchStateMatched = 1
	// PeerMatchStateQuarantined means the row could not be matched
	// unambiguously. QuarantineReason says why and Guid stays NULL.
	PeerMatchStateQuarantined = 2
	// PeerMatchStateRegistrationGone means HBBS no longer has this
	// registration. The row keeps its metadata and history but is not a
	// catalog device; a later complete snapshot containing the same GUID
	// restores it to matched.
	PeerMatchStateRegistrationGone = 3
)

// Peer assignment states. UserId is retained for compatibility, but a legacy
// login-derived owner is not proof that the device is assigned to that user.
//
// ACL and authorization checks must also require a matched registration
// (Guid non-NULL and MatchState == PeerMatchStateMatched) before considering
// any assignment state, so a quarantined row is denied regardless of the
// state stored here. PeerAssignmentStateUnverified is neither a permission
// nor "unassigned": ACL must deny it and must never fall through to the
// global default policy for an unassigned device.
const (
	// PeerAssignmentStateNone means no user is assigned to the row.
	PeerAssignmentStateNone = 0
	// PeerAssignmentStateUnverified is a migrated legacy assignment
	// (user_id > 0 at migration time). It is not a permission.
	PeerAssignmentStateUnverified = 1
	// PeerAssignmentStateVerified is an administrable assignment. Only an
	// explicit authoritative action may set it; the one-shot GUID
	// projection never does.
	PeerAssignmentStateVerified = 2
)

// PeerPresenceWindowSeconds matches the device directory's existing
// 60-second last-seen threshold, not the dashboard's five-minute metric.
const PeerPresenceWindowSeconds int64 = 60

type PeerList struct {
	Peers []*Peer `json:"list"`
	Pagination
	SnapshotAt int64 `json:"snapshot_at,omitempty"`
	PresenceWindowSeconds int64 `json:"presence_window_seconds,omitempty"`
}
