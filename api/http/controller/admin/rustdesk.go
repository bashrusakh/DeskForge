package admin

import (
	"fmt"
	"os"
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

// Test seams over the service send call and startup replay delay. The defaults
// preserve the production service call and replay timing.
var (
	sendServerCommand = func(port int, target, cmd, option string) (string, error) {
		if command, err := service.ParseServerCommand(target, cmd, option); err == nil {
			return service.AllService.ServerCmdService.SendCmd(port, command)
		}
		return service.AllService.ServerCmdService.SendRaw(port, cmd, option)
	}
	replayServerCmdsDelay = 3 * time.Second
)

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
	if q.PageSize == 0 {
		q.PageSize = 20
	}
	page, pageSize := model.NormalizePagination(q.Page, q.PageSize)
	res := &model.ServerCmdAuditList{ServerCmdAudits: []*model.ServerCmdAudit{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := global.DB.Model(&model.ServerCmdAudit{})
	if err := tx.Count(&res.Total).Error; err != nil {
		response.FailStatus(c, 500, 500, "failed to load command audit history")
		return
	}
	if err := tx.Order("id desc").
		Offset(int((page - 1) * pageSize)).
		Limit(int(pageSize)).
		Find(&res.ServerCmdAudits).Error; err != nil {
		response.FailStatus(c, 500, 500, "failed to load command audit history")
		return
	}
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

	managed := os.Getenv("DESKFORGE_NATIVE_STARTUP") == "1"

	serverCommandMutation.Lock()
	defer serverCommandMutation.Unlock()
	svc := service.AllService.ServerCmdService
	// Persist before delivery in the bundled deployment. A daemon can exit
	// immediately after replying; its replacement must see the saved policy.
	cmd, option, mutation := service.NativeStartupMutation(rc.Target, rc.Cmd, rc.Option)
	if mutation && (cmd == "rs" || cmd == "relay-servers") {
		if os.Getenv("DESKFORGE_DOMAIN") != "" {
			response.Fail(c, 101, "Relay configuration is managed by standalone deployment")
			return
		}
		if err := service.ValidateRelayList(option); err != nil {
			response.Fail(c, 101, err.Error())
			return
		}
	}
	if managed {
		if mutation {
			if err := service.ValidateNativeStartupMutation(cmd, option); err != nil {
				response.Fail(c, 101, err.Error())
				return
			}
		}
		// The typed grammar is the merged send contract: validate before any
		// persistence so a rejected command is never recorded.
		if _, err := service.ParseServerCommand(rc.Target, rc.Cmd, rc.Option); err != nil {
			response.Fail(c, 101, err.Error())
			return
		}
		if mutation {
			if err := svc.PersistCmd(rc.Target, cmd, option); err != nil {
				global.Logger.Warn(fmt.Sprintf("PersistCmd(%s %s): %v", rc.Target, cmd, err))
				response.Fail(c, 101, "Policy persistence failed; command was not sent")
				return
			}
		}
	}
	res, err := sendServerCommand(port, rc.Target, rc.Cmd, rc.Option)
	if err != nil {
		if managed && mutation {
			response.Fail(c, 101, "Policy saved, but live application failed or is unknown; inspect current state before retrying")
		} else {
			response.Fail(c, 101, err.Error())
		}
		return
	}
	if !managed {
		// Legacy manually launched API servers retain the old replay mechanism.
		persistCmd, persistOption := rc.Cmd, rc.Option
		if mutation && (cmd == "rs" || cmd == "relay-servers") {
			persistCmd, persistOption = cmd, option
		}
		if perr := svc.PersistCmd(rc.Target, persistCmd, persistOption); perr != nil {
			global.Logger.Warn(fmt.Sprintf("PersistCmd(%s %s): %v", rc.Target, rc.Cmd, perr))
			response.Fail(c, 101, "Command sent, but restart persistence failed; inspect current server state before retrying")
			return
		}
	}
	response.Success(c, res)
}

// ReplayServerCmds — стартап-хук. Переприменяет сохранённые
// server-команды (RELAY_SERVERS / ALWAYS_USE_RELAY / MUST_LOGIN / blocklist и т.п.),
// которые иначе откатываются к env/файлам при рестарте контейнера. Best-effort:
// если hbbs/hbbr ещё не подняли сокет — логируем и идём дальше. Небольшая задержка
// даёт локальным серверам время забиндиться. Должен вызываться из cmd/apimain.go
// ПОСЛЕ AutoMigrate.
//
// The returned channel is closed when the replay goroutine has finished
// (including after a panic or a failed command). It is closed without the
// startup delay when there is nothing to replay, so a caller that must read a
// daemon value the replay can change (MUST_LOGIN) can order its read after it.
func ReplayServerCmds() <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				global.Logger.Error(fmt.Sprintf("ReplayServerCmds panic: %v", r))
			}
		}()
		states, err := service.AllService.ServerCmdService.AllCmdStates()
		if err != nil {
			global.Logger.Error(fmt.Sprintf("ReplayServerCmds: failed to load server commands: %v", err))
			return
		}
		if len(states) == 0 {
			return
		}
		time.Sleep(replayServerCmdsDelay)
		serverCommandMutation.Lock()
		defer serverCommandMutation.Unlock()
		for _, st := range states {
			if os.Getenv("DESKFORGE_DOMAIN") != "" && st.Target == model.ServerCmdTargetIdServer && (st.Cmd == "rs" || st.Cmd == "relay-servers") {
				continue
			}
			// relay-grant is internal to HBBS and never admin-sendable; a row
			// persisted by an older version must not be replayed into HBBR.
			if st.Cmd == "relay-grant" {
				global.Logger.Warn("ReplayServerCmds: skipping relay-grant")
				continue
			}
			port := 0
			switch st.Target {
			case model.ServerCmdTargetIdServer:
				port = global.Config.Admin.IdServerPort - 1
			case model.ServerCmdTargetRelayServer:
				port = global.Config.Admin.RelayServerPort
			default:
				continue
			}
			if _, err := sendServerCommand(port, st.Target, st.Cmd, st.Option); err != nil {
				global.Logger.Warn(fmt.Sprintf("ReplayServerCmds: %s %s failed: %v", st.Target, st.Cmd, err))
			}
		}
	}()
	return done
}
