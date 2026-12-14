package admin

type AuditQuery struct {
	HistoryRange
	PeerId   string `form:"peer_id"`
	FromPeer string `form:"from_peer"`
	PageQuery
	SortQuery
}

type AuditConnLogIds struct {
	Ids []uint `json:"ids" validate:"required"`
}
type AuditFileLogIds struct {
	Ids []uint `json:"ids" validate:"required"`
}
