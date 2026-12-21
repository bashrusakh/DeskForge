package middleware

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

const auditParamsMaxLen = 2000

// auditBodyMaxLen independently bounds the body ServerCmdAudit buffers, even
// if the global BodyLimit were disabled by configuration. Server-command
// payloads are small JSON objects.
const auditBodyMaxLen = 1 << 20

// ServerCmdAudit — middleware журналирования админских server-команд.
// Ставится ПОСЛЕ авторизации (curUser уже в контексте) на
// мутирующие маршруты /rustdesk/*. Пишет запись после обработки: кто, метод,
// путь, тело запроса (усечённое), IP и итоговый HTTP-статус.
func ServerCmdAudit() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Считываем тело и кладём обратно, чтобы хендлер тоже его прочитал.
		// Чтение ограничено auditBodyMaxLen (и глобальным BodyLimit): тело
		// никогда не буферизуется без границы.
		var bodyCopy []byte
		if c.Request.Body != nil {
			var err error
			bodyCopy, err = io.ReadAll(io.LimitReader(c.Request.Body, auditBodyMaxLen+1))
			c.Request.Body = io.NopCloser(bytes.NewReader(bodyCopy))
			var maxErr *http.MaxBytesError
			switch {
			case errors.As(err, &maxErr) || len(bodyCopy) > auditBodyMaxLen:
				response.FailStatus(c, http.StatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge,
					localizedMessage(c, "RequestTooLarge", "request body too large"))
				c.Abort()
				return
			case err != nil:
				response.FailStatus(c, http.StatusBadRequest, http.StatusBadRequest,
					localizedMessage(c, "ParamsError", "params validation failed"))
				c.Abort()
				return
			}
		}

		c.Next()

		params := string(bodyCopy)
		if len(params) > auditParamsMaxLen {
			params = params[:auditParamsMaxLen] + "...(truncated)"
		}

		var userId uint
		var username string
		if u := service.AllService.UserService.CurUser(c); u != nil {
			userId = u.Id
			username = u.Username
		}

		entry := &model.ServerCmdAudit{
			UserId:   userId,
			Username: username,
			Method:   c.Request.Method,
			Path:     c.FullPath(),
			Params:   params,
			Ip:       c.ClientIP(),
			Status:   c.Writer.Status(),
		}
		if err := global.DB.Create(entry).Error; err != nil {
			global.Logger.Warn(fmt.Sprintf("ServerCmdAudit: failed to record %s %s: %v",
				entry.Method, entry.Path, err))
		}
	}
}
