package model

import (
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// The single device-presence contract. Presence is derived from the last HBBS
// registration snapshot (the PresenceSnapshot singleton, projected onto each
// row as HbbsOnline) and never from API HTTP activity (LastOnlineTime) or
// inventory reports (LastSysinfoAt): those are separate diagnostics. HBBS
// unavailable or a snapshot older than PeerPresenceWindowSeconds is unknown,
// never offline or zero.
const (
	PeerPresenceOnline  = "online"
	PeerPresenceOffline = "offline"
	PeerPresenceUnknown = "unknown"
)

// PresenceSnapshotID is the fixed primary key of the singleton snapshot row.
const PresenceSnapshotID uint = 1

// PresenceSnapshot is the one-row HBBS presence snapshot marker. Row 1 is the
// only row: SyncedAt is the unix second of the last complete registration
// snapshot applied by the projection sync, 0 before the first run. Presence is
// classified against this one record, so every row's staleness follows the
// snapshot, not the row; a steady-state sync still writes this row once per
// run and batches the per-row presence columns that changed.
type PresenceSnapshot struct {
	Id       uint  `json:"id" gorm:"primaryKey;autoIncrement:false"`
	SyncedAt int64 `json:"synced_at" gorm:"not null;default:0"`
}

// PeerPresenceNow is the clock shared by every presence reader (admin list,
// dashboard aggregates and personal list) so they classify at the same server
// instant. Tests replace it to pin the presence boundaries.
var PeerPresenceNow = func() int64 { return time.Now().Unix() }

// PresenceSyncedAt reads the singleton snapshot time, 0 when no snapshot has
// been written yet. Every presence classification in one request uses this
// value, and the response reports it as snapshot_at.
func PresenceSyncedAt(db *gorm.DB) (int64, error) {
	var snapshot PresenceSnapshot
	err := db.Where("id = ?", PresenceSnapshotID).Take(&snapshot).Error
	if err == gorm.ErrRecordNotFound {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return snapshot.SyncedAt, nil
}

// PeerPresenceAt classifies one peer at the request instant now (unix
// seconds), given the singleton snapshot time syncedAt (0 when no snapshot
// exists):
//
//   - online: syncedAt is fresh and HbbsOnline
//   - offline: syncedAt is fresh and not HbbsOnline
//   - unknown: no snapshot, or syncedAt is at least PeerPresenceWindowSeconds old
//
// A fresh snapshot partitions every row exactly (online wins because a row is
// either online or not); a stale snapshot classifies every row unknown, even
// one last reported online.
func PeerPresenceAt(peer Peer, syncedAt, now int64) string {
	if syncedAt <= 0 || syncedAt <= now-PeerPresenceWindowSeconds {
		return PeerPresenceUnknown
	}
	if peer.HbbsOnline {
		return PeerPresenceOnline
	}
	return PeerPresenceOffline
}

// peerPresencePredicate returns the SQL condition selecting one presence state
// at now for a row classified with the snapshot time syncedAt. It is the SQL
// form of PeerPresenceAt, shared by the list filter and the aggregate so they
// cannot drift. An empty or unrecognized state adds no condition.
func peerPresencePredicate(state string, syncedAt, now int64) (string, []any) {
	fresh := syncedAt > 0 && syncedAt > now-PeerPresenceWindowSeconds
	switch state {
	case PeerPresenceOnline:
		if !fresh {
			return "1 = 0", nil
		}
		return "hbbs_online = ?", []any{true}
	case PeerPresenceOffline:
		if !fresh {
			return "1 = 0", nil
		}
		return "hbbs_online = ?", []any{false}
	case PeerPresenceUnknown:
		if fresh {
			return "1 = 0", nil
		}
		return "1 = 1", nil
	default:
		return "", nil
	}
}

// PeerPresenceScope restricts a query to the rows PeerPresenceAt classifies as
// state at now. It is the SQL form of the same contract, so list filters and
// aggregates cannot drift from the row classification. An empty or
// unrecognized state adds no condition.
func PeerPresenceScope(state string, syncedAt, now int64) func(*gorm.DB) *gorm.DB {
	predicate, args := peerPresencePredicate(state, syncedAt, now)
	return func(tx *gorm.DB) *gorm.DB {
		if predicate == "" {
			return tx
		}
		return tx.Where(predicate, args...)
	}
}

// PeerPresenceCounts is the presence partition of the catalog at one snapshot.
type PeerPresenceCounts struct {
	Total   int64 `gorm:"column:total"`
	Online  int64 `gorm:"column:online_count"`
	Offline int64 `gorm:"column:offline_count"`
	Unknown int64 `gorm:"column:unknown_count"`
}

// CountPeerPresence counts the catalog by presence state in one statement
// (conditional aggregation over the same catalog scope). A sync commit cannot
// land between the four counts, so Total = Online+Offline+Unknown always holds,
// and each count equals the corresponding list filter total at the same
// snapshot and instant.
func CountPeerPresence(db *gorm.DB, syncedAt, now int64) (PeerPresenceCounts, error) {
	counts := PeerPresenceCounts{}
	columns := []string{"COUNT(*) AS total"}
	var args []any
	for _, state := range []string{PeerPresenceOnline, PeerPresenceOffline, PeerPresenceUnknown} {
		predicate, predicateArgs := peerPresencePredicate(state, syncedAt, now)
		columns = append(columns, fmt.Sprintf(
			"COALESCE(SUM(CASE WHEN %s THEN 1 ELSE 0 END), 0) AS %s_count",
			predicate, state,
		))
		args = append(args, predicateArgs...)
	}
	err := db.Model(&Peer{}).
		Scopes(PeerCatalogScope()).
		Select(strings.Join(columns, ", "), args...).
		Scan(&counts).Error
	return counts, err
}

// PeerCatalogScope restricts a query to catalog devices: rows whose GUID
// identifies exactly one HBBS registration (MatchState matched). Quarantined,
// unreconciled and registration_gone rows are operator-resolution rows, not
// catalog devices, and are reachable only through an explicit match_state
// filter.
func PeerCatalogScope() func(*gorm.DB) *gorm.DB {
	return func(tx *gorm.DB) *gorm.DB {
		return tx.Where("match_state = ?", PeerMatchStateMatched)
	}
}
