package admin

type AuditQuery struct {
	HistoryRange
	PeerId   string `form:"peer_id"`
	FromPeer string `form:"from_peer"`
	// Guid matches the stored registration GUID exactly. An empty value does
	// not filter.
	Guid string `form:"guid"`
	// Source matches the reporter marker (for example "client") exactly.
	Source string `form:"source"`
	PageQuery
	SortQuery
}

type AuditConnLogIds struct {
	Ids []uint `json:"ids" validate:"required"`
}
type AuditFileLogIds struct {
	Ids []uint `json:"ids" validate:"required"`
}
