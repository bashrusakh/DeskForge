package response

import (
	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"net/http"
	"rustdesk-server/api/global"
)

type Response struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data"`
}

// ErrorField is a machine-readable per-field validation reason. `code` is a
// stable localization identifier (for example "required" or "invalid_format");
// it never contains the submitted field value.
type ErrorField struct {
	Field string `json:"field"`
	Code  string `json:"code"`
}

// ErrorData is the optional non-nil error payload. Fields is omitted from the
// envelope unless at least one per-field reason is present.
type ErrorData struct {
	Fields []ErrorField `json:"fields,omitempty"`
}
type DataResponse struct {
	Total uint        `json:"total"`
	Data  interface{} `json:"data"`
}

type ErrorResponse struct {
	Error string `json:"error"`
}

func SendResponse(c *gin.Context, code int, message string, data interface{}) {
	c.JSON(http.StatusOK, Response{
		code, message, data,
	})
}

func Success(c *gin.Context, data interface{}) {
	SendResponse(c, 0, "success", data)
}

func Fail(c *gin.Context, code int, message string) {
	SendResponse(c, code, message, nil)
}

// FailStatus keeps the standard response envelope while allowing callers to
// return an HTTP status other than the legacy 200 used by Fail.
func FailStatus(c *gin.Context, status, code int, message string) {
	c.JSON(status, Response{
		Code:    code,
		Message: message,
		Data:    nil,
	})
}

// FailValidation keeps the standard envelope and attaches machine-readable
// per-field reasons so a client can localize and highlight specific fields.
// `data` stays nil when no field is present, preserving the legacy shape.
func FailValidation(c *gin.Context, status, code int, message string, fields ...ErrorField) {
	var data any
	if len(fields) > 0 {
		data = ErrorData{Fields: fields}
	}
	c.JSON(status, Response{
		Code:    code,
		Message: message,
		Data:    data,
	})
}

func Error(c *gin.Context, message string) {
	c.JSON(http.StatusBadRequest, ErrorResponse{
		Error: message,
	})
}

type ServerConfigResponse struct {
	IdServer    string `json:"id_server"`
	Key         string `json:"key"`
	RelayServer string `json:"relay_server"`
	ApiServer   string `json:"api_server"`
}

func TranslateMsg(c *gin.Context, messageId string) string {
	localizer := global.Localizer(c.GetHeader("Accept-Language"))
	errMsg, err := localizer.LocalizeMessage(&i18n.Message{
		ID: messageId,
	})
	if err != nil {
		global.Logger.Warn("LocalizeMessage Error: " + err.Error())
		errMsg = messageId
	}
	return errMsg
}
