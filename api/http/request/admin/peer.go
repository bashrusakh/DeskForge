package admin

import (
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

type PeerForm struct {
	RowId    uint   `json:"row_id" `
	Id       string `json:"id"`
	Cpu      string `json:"cpu"`
	Hostname string `json:"hostname"`
	Memory   string `json:"memory"`
	Os       string `json:"os"`
	Username string `json:"username"`
	Uuid     string `json:"uuid"`
	Version  string `json:"version"`
	GroupId  uint   `json:"group_id"`
	Alias    string `json:"alias"`
}

// PeerUpdateForm is the administrator-editable device metadata payload. It
// distinguishes omitted optional metadata from an explicit empty string; other
// fields retain the existing non-zero update semantics. Identity, owner,
// device-group and projection state are deliberately absent: the device group
// changes only through the audited assignment endpoint (PeerAssignForm).
type PeerUpdateForm struct {
	RowId    uint    `json:"row_id"`
	Cpu      string  `json:"cpu"`
	Memory   string  `json:"memory"`
	Os       string  `json:"os"`
	Version  string  `json:"version"`
	Hostname *string `json:"hostname"`
	Username *string `json:"username"`
	// Alias is bounded by its 255-byte identifier column and Note by the
	// 512-byte note column: an overlong value is rejected, never truncated.
	Alias *string `json:"alias" validate:"omitempty,max=255"`
	// Note is administrator-owned metadata. The pointer distinguishes an
	// omitted field (keep) from an explicit empty string (clear).
	Note *string `json:"note" validate:"omitempty,max=512"`
}

// ToPeer projects the editable metadata for UpdateAdmin. The row id selects the
// row; hostname, username, alias and note are passed separately because their
// pointers distinguish an omitted field from an explicit clear.
func (f *PeerUpdateForm) ToPeer() *model.Peer {
	return &model.Peer{
		RowId: f.RowId, Cpu: f.Cpu, Memory: f.Memory, Os: f.Os, Version: f.Version,
	}
}

type PeerBatchDeleteForm struct {
	RowIds []uint `json:"row_ids" validate:"required"`
}

// PeerAssignForm is the admin device assignment request. UserId and GroupId
// are pointers so an omitted field keeps the stored value while an explicit 0
// clears it. AssignmentState is not a request field: an explicit non-zero
// UserId verifies the assignment, an explicit 0 unassigns it, and an omitted
// UserId preserves the stored state.
type PeerAssignForm struct {
	RowId   uint  `json:"row_id"`
	UserId  *uint `json:"user_id"`
	GroupId *uint `json:"group_id"`
}

// PeerImportRow is one registration-bound import row: id selects the HBBS
// registration, the remaining fields are editable projection metadata.
// GroupId and Uuid are accepted for legacy CSV payloads and ignored: the
// registration identity is authoritative and device-group assignment goes
// through the audited /peer/assign endpoint.
type PeerImportRow struct {
	Id    string  `json:"id"`
	Alias *string `json:"alias"`
	// GroupId is accepted for legacy CSV payloads and ignored: device-group
	// assignment goes through the audited /peer/assign endpoint.
	GroupId  *uint   `json:"group_id"`
	Hostname *string `json:"hostname"`
	Username *string `json:"username"`
	Cpu      *string `json:"cpu"`
	Memory   *string `json:"memory"`
	Os       *string `json:"os"`
	Version  *string `json:"version"`
	// Uuid is accepted for legacy CSV payloads and ignored: the HBBS
	// registration identity is authoritative.
	Uuid *string `json:"uuid"`
}

// PeerImportForm is the bounded CSV import payload (at most
// service.PeerImportMaxRows rows).
type PeerImportForm struct {
	Rows []PeerImportRow `json:"rows"`
}

// PeerStatusForm is the admin device enable/disable request. Status is the
// HBBS registration status marker: 0 enabled, 1 disabled. It is a pointer so
// an omitted status is rejected instead of silently enabling the device.
type PeerStatusForm struct {
	RowId  uint `json:"row_id"`
	Status *int `json:"status"`
}

type PeerQuery struct {
	PageQuery
	SortQuery
	TimeAgo         int    `json:"time_ago" form:"time_ago"`
	Presence        string `form:"presence" binding:"omitempty,oneof=online offline unknown"`
	Id              string `json:"id" form:"id"`
	Hostname        string `json:"hostname" form:"hostname"`
	Uuids           string `json:"uuids" form:"uuids"`
	Ip              string `json:"ip" form:"ip"`
	Username        string `json:"username" form:"username"`
	Alias           string `json:"alias" form:"alias"`
	GroupId         *uint  `json:"group_id" form:"group_id"`
	MatchState      *int   `json:"match_state" form:"match_state"`
	AssignmentState *int   `json:"assignment_state" form:"assignment_state"`
}

// ApplyPresence restricts the query to the shared HBBS presence contract at
// the list snapshot (see model.PeerPresenceScope). last_online_time is API
// HTTP activity, not transport presence, and is never used here.
func (q PeerQuery) ApplyPresence(tx *gorm.DB, syncedAt, now int64) {
	if q.Presence == "" {
		return
	}
	model.PeerPresenceScope(q.Presence, syncedAt, now)(tx)
}

type SimpleDataQuery struct {
	Ids []string `json:"ids" form:"ids"`
}
