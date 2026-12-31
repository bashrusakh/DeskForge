package admin

import (
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"strconv"
)

type LoginLog struct {
}

func (ct *LoginLog) Detail(c *gin.Context) {
	id := c.Param("id")
	iid, _ := strconv.Atoi(id)
	u := service.AllService.LoginLogService.InfoById(uint(iid))
	if u.Id > 0 {
		response.Success(c, u)
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	return
}

// List
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the login-log list"
// @Param page_size query int false "Number of login-log records per page"
// @Param user_id query int false "ID"
// @Param created_from query string false "Inclusive creation time (RFC3339)" format(date-time)
// @Param created_to query string false "Exclusive creation time (RFC3339)" format(date-time)
// @Param sort_by query string false "Sort field: created_at"
// @Param sort_order query string false "Sort direction: asc, desc (default with no sort field)"
// @Success 200 {object} response.Response{data=model.LoginLogList}
// @Failure 500 {object} response.Response
// @Router /admin/login_log/list [get]
// @Security token
func (ct *LoginLog) List(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	loginLogListInScope(c, scope)
}

// loginLogListInScope renders the login history visible in scope with the
// shared range, user and soft-delete filters.
func loginLogListInScope(c *gin.Context, scope service.Scope) {
	query := &admin.LoginLogQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	from, to, err := query.Bounds()
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	order, err := query.HistoryOrder(false, false)
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	res, err := service.AllService.LoginLogService.ListChecked(scope, query.Page, query.PageSize, func(tx *gorm.DB) {
		admin.ApplyHistoryRange(tx, from, to)
		if query.UserId > 0 {
			tx.Where("user_id = ?", query.UserId)
		}
		tx.Where("is_deleted = ?", model.IsDeletedNo)
		tx.Clauses(order)
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load login history")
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
// @Param body body model.LoginLog true "Login log deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/login_log/delete [post]
// @Security token
func (ct *LoginLog) Delete(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	f := &model.LoginLog{}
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
	if err := service.AllService.LoginLogService.Delete(scope, id); err != nil {
		if failAdminValidation(c, err) {
			return
		}
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}

// BatchDelete
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.LoginLogIds true "Login log ID batch deletion payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/login_log/batchDelete [post]
// @Security token
func (ct *LoginLog) BatchDelete(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	f := &admin.LoginLogIds{}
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

	if err := service.AllService.LoginLogService.BatchDelete(scope, f.Ids); err != nil {
		if failAdminValidation(c, err) {
			return
		}
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}
