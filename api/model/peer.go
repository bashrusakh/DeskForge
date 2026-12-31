package model

type Peer struct {
	RowId          uint   `json:"row_id" gorm:"primaryKey;index:idx_peers_org_match,priority:3"`
	Id             string `json:"id"  gorm:"default:'';not null;index;index:idx_peers_org_id,priority:2"`
	OrganizationId uint   `json:"-" gorm:"column:organization_id;default:0;not null;index:idx_peers_org_match,priority:1;index:idx_peers_org_id,priority:1"`
	Cpu            string `json:"cpu"  gorm:"default:'';not null;"`
	Hostname       string `json:"hostname"  gorm:"default:'';not null;"`
	Memory         string `json:"memory"  gorm:"default:'';not null;"`
	Os             string `json:"os"  gorm:"default:'';not null;"`
	Username       string `json:"username"  gorm:"default:'';not null;"`
	Uuid           string `json:"uuid"  gorm:"default:'';not null;index"`
	Version        string `json:"version"  gorm:"default:'';not null;"`
	UserId         uint   `json:"user_id"  gorm:"default:0;not null;index;index:idx_peers_user_assignment,priority:1"`
	User           *User  `json:"user,omitempty"`
	LastOnlineTime int64  `json:"last_online_time"  gorm:"default:0;not null;index:idx_peers_last_online_time"`
	LastOnlineIp   string `json:"last_online_ip"  gorm:"default:'';not null;"`
	LastSysinfoAt  int64  `json:"last_sysinfo_at" gorm:"default:0;not null"`
	// HbbsOnline is the registration's online state in the last complete
	// HBBS registration snapshot. Combined with PresenceSnapshot.SyncedAt it
	// is the device presence (see PeerPresenceAt), never API HTTP activity.
	HbbsOnline bool `json:"hbbs_online" gorm:"default:false;not null"`
	// LastHbbsSeen is the HBBS registration last_seen (unix seconds): when
	// HBBS last accepted a registration from the device, 0 when unknown or
	// gone. It is a derived diagnostic, not the freshness source.
	LastHbbsSeen int64 `json:"last_hbbs_seen" gorm:"default:0;not null"`
	// HbbsStatus is the registration's enabled/disabled status from the last
	// confirmed HBBS answer: 0 enabled, 1 disabled, NULL unknown. It is the
	// HBBS status marker (never API HTTP activity) and uses the same 0/1
	// values as the loopback peer command boundary. It is not a permission by
	// itself. A client must treat the status as unknown when this value is
	// NULL or HbbsStatusAt is 0 (see HbbsStatusKnown).
	HbbsStatus *int `json:"hbbs_status" gorm:"default:null"`
	// HbbsStatusAt is the unix second when HbbsStatus was last confirmed: the
	// snapshot instant when the sync confirmed the registration status, or
	// the read-back instant of the admin status endpoint. 0 means never
	// confirmed; HbbsStatus is then NULL as well.
	HbbsStatusAt int64 `json:"hbbs_status_at" gorm:"default:0;not null"`
	// Presence is the computed presence state of this row at the list
	// snapshot. It is not persisted; see the PeerPresence* values.
	Presence string `json:"presence,omitempty" gorm:"-"`
	// PresenceSnapshotAt is the singleton HBBS snapshot time used to compute
	// Presence. It is not persisted and is set by single-row responses (the
	// admin detail endpoint); list responses report the snapshot once at the
	// list level instead.
	PresenceSnapshotAt int64 `json:"presence_snapshot_at,omitempty" gorm:"-"`
	GroupId            uint  `json:"group_id"  gorm:"default:0;not null;index"`
	// Alias is the administrator display name. It is administrator-owned
	// metadata and is never written by client telemetry (sysinfo, heartbeat,
	// audit) or by the HBBS projection.
	Alias string `json:"alias" gorm:"default:'';not null;index"`
	// Note is free-form administrator metadata about the device, owned by the
	// administrator update contract only. Client telemetry and CSV import
	// never write it.
	Note string `json:"note" gorm:"size:512;default:'';not null"`

	// Guid is the derived HBBS registration GUID in canonical 32-character
	// lower-case hex. It stays NULL until the projection reconciles the row.
	// A pointer keeps NULL distinct from an empty string: SQLite, PostgreSQL
	// and MySQL all allow multiple NULLs under a unique index but not multiple
	// empty strings.
	Guid *string `json:"guid,omitempty" gorm:"default:null;uniqueIndex"`
	// MatchState records the projection's reconciliation result for this row:
	// unreconciled, matched, quarantined, or registration_gone. See the
	// PeerMatchState values.
	MatchState int `json:"match_state" gorm:"default:0;not null;index;index:idx_peers_org_match,priority:2"`
	// QuarantineReason is a short machine-readable reason when MatchState is
	// PeerMatchStateQuarantined, and empty otherwise.
	QuarantineReason string `json:"quarantine_reason" gorm:"size:64;default:'';not null"`
	// AssignmentState is the assignment classification: none (no assigned
	// user), unverified (legacy login-derived owner, not a permission), or
	// verified (administrable; set only by an explicit authoritative
	// action). See the PeerAssignmentState values.
	AssignmentState int `json:"assignment_state" gorm:"default:0;not null;index:idx_peers_user_assignment,priority:2"`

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

// PeerPresenceWindowSeconds is the single presence freshness window: the HBBS
// registration timeout. A presence snapshot at least this old is unknown, so a
// registration reported online stays online at most this long past the
// snapshot. It does not describe API HTTP activity (last_online_time) or
// inventory reports (last_sysinfo_at); those are separate diagnostics.
const PeerPresenceWindowSeconds int64 = 30

type PeerList struct {
	Peers []*Peer `json:"list"`
	Pagination
	SnapshotAt            int64 `json:"snapshot_at,omitempty"`
	PresenceWindowSeconds int64 `json:"presence_window_seconds,omitempty"`
}

// HbbsStatusKnown reports whether the registration status projection carries a
// confirmed value. A NULL marker and a zero confirmation instant both mean
// unknown: clients must never read an absent marker as enabled.
func (p Peer) HbbsStatusKnown() bool {
	return p.HbbsStatus != nil && p.HbbsStatusAt > 0
}
