package admin

import (
	"rustdesk-server/api/model"
	"gorm.io/gorm"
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

// PeerUpdateForm distinguishes omitted optional metadata from an explicit
// empty string. Other fields retain the existing non-zero update semantics.
type PeerUpdateForm struct {
	PeerForm
	Hostname *string `json:"hostname"`
	Username *string `json:"username"`
	Alias    *string `json:"alias"`
}

type PeerBatchDeleteForm struct {
	RowIds []uint `json:"row_ids" validate:"required"`
}

// ToPeer
func (f *PeerForm) ToPeer() *model.Peer {
	return &model.Peer{
		RowId:    f.RowId,
		Id:       f.Id,
		Cpu:      f.Cpu,
		Hostname: f.Hostname,
		Memory:   f.Memory,
		Os:       f.Os,
		Username: f.Username,
		Uuid:     f.Uuid,
		Version:  f.Version,
		GroupId:  f.GroupId,
		Alias:    f.Alias,
	}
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

// ApplyPresence uses the same server instant as the list snapshot. A
// missing or future heartbeat is unknown, not a confirmed online device.
func (q PeerQuery) ApplyPresence(tx *gorm.DB, now int64) {
	switch q.Presence {
	case "online":
		tx.Where("last_online_time > ? AND last_online_time <= ?", now-model.PeerPresenceWindowSeconds, now)
	case "offline":
		tx.Where("last_online_time > 0 AND last_online_time <= ?", now-model.PeerPresenceWindowSeconds)
	case "unknown":
		tx.Where("(last_online_time <= 0 OR last_online_time > ?)", now)
	}
}

type SimpleDataQuery struct {
	Ids []string `json:"ids" form:"ids"`
}
