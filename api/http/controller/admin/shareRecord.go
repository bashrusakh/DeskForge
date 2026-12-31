package admin

import (
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

type ShareRecord struct {
}

// List
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param user_id query int false "ID"
// @Param page query int false "Page number for share records"
// @Param page_size query int false "Number of share records per page"
// @Param created_from query string false "Inclusive creation time (RFC3339)" format(date-time)
// @Param created_to query string false "Exclusive creation time (RFC3339)" format(date-time)
// @Param sort_by query string false "Sort field: created_at, expires_at"
// @Param sort_order query string false "Sort direction: asc, desc (default with no sort field)"
// @Success 200 {object} response.Response{data=model.ShareRecordSafeList} "Redacted share-record list envelope"
// @Failure 500 {object} response.Response
// @Router /admin/share_record/list [get]
// @Security token
func (sr *ShareRecord) List(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	query := &admin.ShareRecordQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	from, to, err := query.Bounds()
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	order, err := query.ShareRecordOrder()
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	res, err := service.AllService.ShareRecordService.ListSafeInScope(scope, query.Page, query.PageSize, order, func(tx *gorm.DB) {
		admin.ApplyHistoryRange(tx, from, to)
		if query.UserId > 0 {
			tx.Where("user_id = ?", query.UserId)
		}
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load history")
		return
	}
	response.Success(c, res)
}

// Delete
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.ShareRecordForm true "Share record deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/share_record/delete [post]
// @Security token
func (sr *ShareRecord) Delete(c *gin.Context) {
	if _, ok := adminRequestScope(c); !ok {
		return
	}
	f := &admin.ShareRecordForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	id := f.Id
	errList := global.Validator.ValidVar(c, id, "required,gt=0")
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	i := service.AllService.ShareRecordService.InfoById(f.Id)
	if i.Id > 0 {
		err := service.AllService.ShareRecordService.Delete(i)
		if err == nil {
			response.Success(c, nil)
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
}

// BatchDelete
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.PeerShareRecordBatchDeleteForm true "id"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/share_record/batchDelete [post]
// @Security token
func (sr *ShareRecord) BatchDelete(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	f := &admin.PeerShareRecordBatchDeleteForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if err := admin.CheckBatchIDs(len(f.Ids)); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	if len(f.Ids) == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	var err error
	if service.OrganizationsFeatureEnabled() {
		err = service.AllService.ShareRecordService.BatchDeleteInScope(scope, f.Ids)
	} else {
		err = service.AllService.ShareRecordService.BatchDelete(f.Ids)
	}
	if err != nil {
		if service.OrganizationsFeatureEnabled() && failAdminValidation(c, err) {
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}
