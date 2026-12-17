package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
	requstform "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/service"
)

type SwitchGrant struct {
}

// maxSwitchGrantBodyBytes bounds the unauthenticated switch-grant body before
// it is bound. The four fields are small; 16 KiB is far above any real request.
const maxSwitchGrantBodyBytes int64 = 16 << 10

// SwitchGrantAnswer is the stock client contract answer. ServerTime is
// present only when the client should retry once with a fresh timestamp.
type SwitchGrantAnswer struct {
	Accepted   bool   `json:"accepted"`
	ServerTime *int64 `json:"server_time,omitempty"`
}

// Grant registers one switch code so a later punch/relay admission can present
// it. It is the stock client's unauthenticated path: the request proves itself
// with an Ed25519 signature by the device key HBBS already registered.
//
// @Tags System
// @Summary
// @Description Answers {"accepted":true} on success, {"accepted":false} for an unknown id, unusable key, bad signature or malformed field, and {"accepted":false,"server_time":<now>} when the timestamp is outside the 300 s window. The verifier is kept in memory for 10 minutes and never persisted.
// @Accept  json
// @Produce  json
// @Param body body requstform.SwitchGrantForm true "Switch grant registration"
// @Success 200 {object} SwitchGrantAnswer
// @Failure 429 {string} string "Rate limit exceeded; Retry-After carries the wait"
// @Router /switch-grant [post]
func (s *SwitchGrant) Grant(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSwitchGrantBodyBytes)
	f := &requstform.SwitchGrantForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		// The client ignores the HTTP status, so keep the contract shape.
		c.JSON(http.StatusOK, SwitchGrantAnswer{})
		return
	}
	result := service.RegisterSwitchGrant(f.Id, f.SwitchCodeVerifier, f.Timestamp, f.Signature)
	c.JSON(http.StatusOK, SwitchGrantAnswer{Accepted: result.Accepted, ServerTime: result.ServerTime})
}
