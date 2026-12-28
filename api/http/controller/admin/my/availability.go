package my

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/http/response"
)

func respondMyDatabaseUnavailable(c *gin.Context) {
	response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
}

// respondMyOwnedMutationError maps an expected missing/foreign not-found denial
// to ItemNotFound and every other error to the bounded availability response.
func respondMyOwnedMutationError(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	respondMyDatabaseUnavailable(c)
}
