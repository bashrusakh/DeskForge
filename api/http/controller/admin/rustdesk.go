package admin

import (
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Rustdesk struct {
}

// Keep socket mutation and its persisted state in the same execution order.
var serverCommandMutation sync.Mutex

type RustdeskCmd struct {
	Cmd    string `json:"cmd"`
	Option string `json:"option"`
	Target string `json:"target"`
}

// CmdList lists the allowlisted RustDesk server commands.
// @Tags Rustdesk
// @Summary List server commands
// @Description Admin-only paginated list of built-in and configured server commands.
// @Produce json
// @Param page query int false "Page number"
// @Param page_size query int false "Number of commands per page"
// @Success 200 {object} response.Response{data=model.ServerCmdList}
// @Failure 500 {object} response.Response
// @Router /admin/rustdesk/cmdList [get]
// @Security token
func (r *Rustdesk) CmdList(c *gin.Context) {
	q := &admin.PageQuery{}
	if err := c.ShouldBindQuery(q); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	res, err := service.AllService.ServerCmdService.ListChecked(q.Page, 9999)
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load command catalog")
		return
	}

	list := make([]*model.ServerCmd, 0)
	list = append(list, model.SysIdServerCmds...)
	list = append(list, model.SysRelayServerCmds...)
	list = append(list, res.ServerCmds...)
	res.ServerCmds = list
	response.Success(c, res)
}

// CmdAuditList — журнал выполненных server-команд, новейшие
// сверху, постранично. Только для просмотра; пишется middleware.ServerCmdAudit.
// CmdAuditList lists recorded server-command executions.
// @Tags Rustdesk
// @Summary List server-command audit records
// @Description Admin-only paginated audit history for server-command executions.
// @Produce json
// @Param page query int false "Page number"
// @Param page_size query int false "Number of audit records per page"
// @Success 200 {object} response.Response{data=model.ServerCmdAuditList}
// @Failure 500 {object} response.Response
// @Router /admin/rustdesk/cmdAuditList [get]
// @Security token
func (r *Rustdesk) CmdAuditList(c *gin.Context) {
	q := &admin.PageQuery{}
	if err := c.ShouldBindQuery(q); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	page := q.Page
	pageSize := q.PageSize
	if pageSize == 0 {
		pageSize = 20
	}
	page, pageSize = model.NormalizePagination(page, pageSize)
	res := &model.ServerCmdAuditList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	global.DB.Model(&model.ServerCmdAudit{}).Count(&res.Total)
	global.DB.Model(&model.ServerCmdAudit{}).
		Order("id desc").
		Scopes(service.Paginate(page, pageSize)).
		Find(&res.ServerCmdAudits)
	response.Success(c, res)
}

// CmdDelete deletes a configured server command.
// @Tags Rustdesk
// @Summary Delete a server command
// @Accept json
// @Produce json
// @Param body body model.ServerCmd true "Server command identifier"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/rustdesk/cmdDelete [post]
// @Security token
func (r *Rustdesk) CmdDelete(c *gin.Context) {
	f := &model.ServerCmd{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}

	ex := service.AllService.ServerCmdService.Info(f.Id)
	if ex.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}

	err := service.AllService.ServerCmdService.Delete(ex)
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}

// CmdCreate creates a configured server command.
// @Tags Rustdesk
// @Summary Create a server command
// @Accept json
// @Produce json
// @Param body body model.ServerCmd true "Server command payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/rustdesk/cmdCreate [post]
// @Security token
func (r *Rustdesk) CmdCreate(c *gin.Context) {
	f := &model.ServerCmd{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	err := service.AllService.ServerCmdService.Create(f)
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}

// CmdUpdate changes a configured server command.
// @Tags Rustdesk
// @Summary Update a server command
// @Accept json
// @Produce json
// @Param body body model.ServerCmd true "Server command update payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/rustdesk/cmdUpdate [post]
// @Security token
func (r *Rustdesk) CmdUpdate(c *gin.Context) {
	f := &model.ServerCmd{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	ex := service.AllService.ServerCmdService.Info(f.Id)
	if ex.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	err := service.AllService.ServerCmdService.Update(f)
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}

// SendCmd sends an allowlisted command to the selected RustDesk server.
// @Tags Rustdesk
// @Summary Send a server command
// @Description Admin-only command execution against the selected ID or relay server.
// @Accept json
// @Produce json
// @Param body body admin.RustdeskCmd true "Server command request"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/rustdesk/sendCmd [post]
// @Security token
func (r *Rustdesk) SendCmd(c *gin.Context) {
	rc := &RustdeskCmd{}
	if err := c.ShouldBindJSON(rc); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if rc.Cmd == "" {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if rc.Target == "" {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if rc.Target != model.ServerCmdTargetIdServer && rc.Target != model.ServerCmdTargetRelayServer {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}

	port := 0
	switch rc.Target {
	case model.ServerCmdTargetIdServer:
		port = global.Config.Admin.IdServerPort - 1
	case model.ServerCmdTargetRelayServer:
		port = global.Config.Admin.RelayServerPort
	}

	command, err := service.ParseServerCommand(rc.Target, rc.Cmd, rc.Option)
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}

	serverCommandMutation.Lock()
	defer serverCommandMutation.Unlock()
	res, err := service.AllService.ServerCmdService.SendCmd(port, command)
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	// Запоминаем применённую set-команду, чтобы восстановить её после
	// рестарта (PersistCommand сам игнорирует read-команды без option).
	if perr := service.AllService.ServerCmdService.PersistCommand(command); perr != nil {
		global.Logger.Warnf("PersistCommand(%s %s): %v", rc.Target, rc.Cmd, perr)
		response.Fail(c, 101, "Command sent, but restart persistence failed; inspect current server state before retrying")
		return
	}
	response.Success(c, res)
}

// ReplayServerCmds — стартап-хук. Переприменяет сохранённые
// server-команды (RELAY_SERVERS / ALWAYS_USE_RELAY / MUST_LOGIN / blocklist и т.п.),
// которые иначе откатываются к env/файлам при рестарте контейнера. Best-effort:
// если hbbs/hbbr ещё не подняли сокет — логируем и идём дальше. Небольшая задержка
// даёт локальным серверам время забиндиться. Должен вызываться из cmd/apimain.go
// ПОСЛЕ AutoMigrate.
func ReplayServerCmds() {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				global.Logger.Errorf("ReplayServerCmds panic: %v", r)
			}
		}()
		time.Sleep(3 * time.Second)
		serverCommandMutation.Lock()
		defer serverCommandMutation.Unlock()
		states := service.AllService.ServerCmdService.AllCmdStates()
		for _, st := range states {
			port := 0
			switch st.Target {
			case model.ServerCmdTargetIdServer:
				port = global.Config.Admin.IdServerPort - 1
			case model.ServerCmdTargetRelayServer:
				port = global.Config.Admin.RelayServerPort
			default:
				continue
			}
			command, err := service.ParseServerCommand(st.Target, st.Cmd, st.Option)
			if err != nil {
				global.Logger.Warnf("ReplayServerCmds: skipping %s %s: %v", st.Target, st.Cmd, err)
				continue
			}
			if _, err := service.AllService.ServerCmdService.SendCmd(port, command); err != nil {
				global.Logger.Warnf("ReplayServerCmds: %s %s failed: %v", st.Target, st.Cmd, err)
			}
		}
	}()
}
