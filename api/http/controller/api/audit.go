package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"rustdesk-server/api/global"
	request "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Audit struct {
}

// failAuditClaim maps a claim-resolver error to the audit endpoint contract:
// an identity mismatch or malformed claim is 400 (final for the client), an
// unreachable HBBS is a retryable 503, and a local failure is 500. An unknown
// registration is also 503: it can be the registration race, and the client
// may see the registration on a later attempt; it never falsely confirms a
// report that was not stored. No branch writes an audit row.
func failAuditClaim(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrPeerClaimRegistrationNotFound):
		// Retryable: the debug line carries no identifiers.
		if global.Logger != nil {
			global.Logger.Debug("audit: registration not found; returning retryable 503")
		}
		c.Status(http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrPeerClaimIdentityMismatch),
		errors.Is(err, service.ErrPeerClaimInvalid):
		c.Status(http.StatusBadRequest)
	case errors.Is(err, service.ErrPeerClaimUnavailable):
		c.Status(http.StatusServiceUnavailable)
	default:
		c.Status(http.StatusInternalServerError)
	}
}

// failAuditRecord maps a store error to the audit endpoint contract: a
// close/update event that matches no open row is 404, more than one candidate
// is 409 (nothing was written), and any other failure is 500. The stock client
// retries 5xx, 408 and 429 and treats every other 4xx as final.
func failAuditRecord(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrAuditNoMatch):
		c.Status(http.StatusNotFound)
	case errors.Is(err, service.ErrAuditAmbiguous):
		c.Status(http.StatusConflict)
	default:
		c.Status(http.StatusInternalServerError)
	}
}

// AuditConn
// @Tags
// @Summary
// @Description Client-reported connection audit. The report is correlated with the HBBS registration for id/uuid; nonce and conn_audit_ref are optional printable ASCII references of at most 128 bytes. A stored event and an already-recorded duplicate return an empty 200 body. An unknown registration or an unreachable HBBS returns 503 for retry; a mismatched UUID or malformed claim/reference is 400. A nonce makes a "new" event idempotent; close/update affect only the single open row matching the resolved GUID, conn_id and payload UUID bytes. A non-empty payload session id selects open rows carrying it; when none does, open rows with an empty stored session id (the stock client's pre-login "new" event) are candidates, and rows carrying a different non-empty session id are never matched. Without a payload session id every open matching row is a candidate. Exactly one candidate is required: no match is 404, an ambiguous candidate set (including several empty-session rows) is 409 and writes nothing, a store failure is 500.
// @Accept  json
// @Produce  json
// @Param body body request.AuditConnForm true "Audit connection form payload"
// @Success 200 {string} string ""
// @Failure 400 {string} string ""
// @Failure 404 {string} string ""
// @Failure 409 {string} string ""
// @Failure 500 {string} string ""
// @Failure 503 {string} string ""
// @Router /audit/conn [post]
func (a *Audit) AuditConn(c *gin.Context) {
	af := &request.AuditConnForm{}
	err := c.ShouldBindBodyWith(af, binding.JSON)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	// Reject unusable references before any HBBS lookup or write.
	if err := service.ValidateAuditRefs(af.Nonce, af.ConnAuditRef); err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	if err := service.ValidateAuditConnId(af.ConnId); err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	claim, err := service.AllService.PeerService.ResolveClaim(af.Id, af.Uuid)
	if err != nil {
		failAuditClaim(c, err)
		return
	}
	ac := af.ToAuditConn()
	guid := claim.Registration.Guid
	ac.RegistrationGuid = &guid
	ac.Source = model.AuditSourceClient
	if err := service.AllService.AuditService.RecordAuditConn(ac); err != nil {
		failAuditRecord(c, err)
		return
	}
	// The stock client treats success as a 2xx status with an empty body.
	c.Status(http.StatusOK)
}

// AuditFile
// @Tags
// @Summary
// @Description Client-reported file audit. Correlation, reference bounds, deduplication and response mapping follow /audit/conn: the row is stored under the resolved registration GUID with a client source marker and the client conn_id, which is always part of the dedup key (zero included). A stored event and an already-recorded duplicate return an empty 200 body; an unknown registration or unreachable HBBS returns 503; a mismatched UUID, malformed claim/reference or negative conn_id is 400.
// @Accept  json
// @Produce  json
// @Param body body request.AuditFileForm true "Audit file form payload"
// @Success 200 {string} string ""
// @Failure 400 {string} string ""
// @Failure 500 {string} string ""
// @Failure 503 {string} string ""
// @Router /audit/file [post]
func (a *Audit) AuditFile(c *gin.Context) {
	aff := &request.AuditFileForm{}
	err := c.ShouldBindBodyWith(aff, binding.JSON)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if err := service.ValidateAuditRefs(aff.Nonce, aff.ConnAuditRef); err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	if err := service.ValidateAuditConnId(aff.ConnId); err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	claim, err := service.AllService.PeerService.ResolveClaim(aff.Id, aff.Uuid)
	if err != nil {
		failAuditClaim(c, err)
		return
	}
	af := aff.ToAuditFile()
	guid := claim.Registration.Guid
	af.RegistrationGuid = &guid
	af.Source = model.AuditSourceClient
	if err := service.AllService.AuditService.RecordAuditFile(af); err != nil {
		failAuditRecord(c, err)
		return
	}
	// The stock client treats success as a 2xx status with an empty body.
	c.Status(http.StatusOK)
}
