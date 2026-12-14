package admin

type ShareRecordQuery struct {
	HistoryRange
	UserId uint `json:"user_id" form:"user_id"`
	PageQuery
	SortQuery
}

type ShareRecordForm struct {
	Id     uint `json:"id" form:"id"`
	UserId uint `json:"user_id" form:"user_id"`
}

type PeerShareRecordBatchDeleteForm struct {
	Ids []uint `json:"ids" validate:"required"`
}
