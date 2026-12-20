package admin

// ServerAuditQuery selects server-observed audit rows. OperatorUserId is a
// pointer so an explicit 0 selects system actions while an absent value does
// not filter. The creation range is parsed by the shared HistoryRange helper.
type ServerAuditQuery struct {
	HistoryRange
	OperatorUserId *uint  `form:"operator_user_id"`
	Action         string `form:"action"`
	ObjectGuid     string `form:"object_guid"`
	ObjectId       string `form:"object_id"`
	Result         string `form:"result"`
	SortOrder      string `form:"sort_order"`
	PageQuery
}

// ServerAuditId is the single-row deletion payload.
type ServerAuditId struct {
	Id uint `json:"id"`
}

// ServerAuditLogIds is the batch deletion payload.
type ServerAuditLogIds struct {
	Ids []uint `json:"ids" validate:"required"`
}
