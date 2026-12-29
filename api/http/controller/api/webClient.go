package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	apiReq "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/http/response/api"
	"rustdesk-server/api/service"
)

type WebClient struct {
}

// ServerConfig returns the authenticated web-client server settings and peers.
// @Tags WEBCLIENT
// @Summary Get web-client server configuration
// @Description Returns the ID server, public key, and the current user's web-client peers.
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /server-config [post]
// @Security BearerAuth
func (i *WebClient) ServerConfig(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)

	peers := map[string]*api.WebClientPeerPayload{}
	abs, err := service.AllService.AddressBookService.ListByUserIdAndCollectionId(u.Id, 0, 1, 100)
	if err != nil {
		response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "failed to load peers")
		return
	}
	if service.OrganizationsFeatureEnabled() {
		principal, err := service.RequestScopedPrincipal(c, u)
		if err != nil {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			return
		}
		err = service.AllService.AddressBookService.MarkDeletedPeerDevicesInScope(abs.AddressBooks, principal.Scope)
		if err != nil {
			response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "failed to load peers")
			return
		}
	} else if err := service.AllService.AddressBookService.MarkDeletedPeerDevices(abs.AddressBooks); err != nil {
		response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "failed to load peers")
		return
	}
	for _, ab := range abs.AddressBooks {
		if ab.Deleted {
			continue
		}
		pp := &api.WebClientPeerPayload{}
		pp.FromAddressBook(ab)
		peers[ab.Id] = pp
	}
	response.Success(
		c,
		gin.H{
			"id_server": global.Config.Rustdesk.IdServer,
			"key":       global.Config.Rustdesk.Key,
			"peers":     peers,
		},
	)
}

// SharedPeer peer
// @Tags WEBCLIENT
// @Summary Exchange a web-client share token
// @Description Exchanges a valid share token for server settings and the original peer.tmppwd (legacy base64 hash) or peer.device_password (raw device password) after expiry and peer checks. Rejected tokens or credential authentication failures return a nonzero response code without credentials.
// @Accept  json
// @Produce  json
// @Param body body apiReq.ShareTokenForm true "Share token exchange payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /shared-peer [post]
func (i *WebClient) SharedPeer(c *gin.Context) {
	var req apiReq.ShareTokenForm
	if err := c.ShouldBindJSON(&req); err != nil || req.ShareToken == "" {
		response.Fail(c, 101, "share_token is required")
		return
	}
	sr, ownerScope, err := service.AllService.AddressBookService.ResolveSharedPeerForExchange(req.ShareToken)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrShareExpired):
			response.Fail(c, 101, "share expired")
		case errors.Is(err, service.ErrShareTargetUnavailable):
			response.Fail(c, 101, "peer not found")
		default:
			response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "failed to load peer")
		}
		return
	}
	if sr == nil || sr.Id == 0 {
		response.Fail(c, 101, "share not found")
		return
	}
	// Organization-scoped shares already validated a live, admissible matched
	// registration in ResolveSharedPeerForExchange; the scoped deleted probe
	// would misread a live unassigned peer as deleted when an old organization
	// tombstone shares its id. Global-scope shares keep the legacy check.
	if ownerScope.Global {
		deleted, err := (&service.PeerService{}).DeletedPeerIdsInScope(ownerScope, []string{sr.PeerId})
		if err != nil {
			response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "failed to load peer")
			return
		}
		if deleted[sr.PeerId] {
			response.Fail(c, 101, "peer not found")
			return
		}
	}

	ab := service.AllService.AddressBookService.InfoByUserIdAndId(sr.UserId, sr.PeerId)
	if ab.RowId == 0 {
		response.Fail(c, 101, "peer not found")
		return
	}
	pp := &api.WebClientPeerPayload{}
	if err := pp.FromShareRecord(sr); err != nil {
		response.Fail(c, 101, "failed to load share credentials")
		return
	}
	c.Header("Cache-Control", "no-store")
	pp.Info.Username = ab.Username
	pp.Info.Hostname = ab.Hostname
	response.Success(c, gin.H{
		"id_server": global.Config.Rustdesk.IdServer,
		"key":       global.Config.Rustdesk.Key,
		"peer":      pp,
	})
}
