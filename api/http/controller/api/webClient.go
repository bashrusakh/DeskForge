package api

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	u := service.AllService.UserService.CurUser(c)

	peers := map[string]*api.WebClientPeerPayload{}
	abs, err := service.AllService.AddressBookService.ListInScope(scope, 1, 100, func(tx *gorm.DB) {
		tx.Where("user_id = ? and collection_id = ?", u.Id, 0)
	})
	if err != nil {
		response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "failed to load peers")
		return
	}
	if err := service.AllService.AddressBookService.MarkDeletedPeerDevicesInScope(scope, abs.AddressBooks); err != nil {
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
	sr := service.AllService.AddressBookService.SharedPeer(req.ShareToken)
	if sr == nil || sr.Id == 0 {
		response.Fail(c, 101, "share not found")
		return
	}
	expiry, valid := sr.Expiry()
	if !valid || (expiry != nil && expiry.Before(time.Now())) {
		response.Fail(c, 101, "share expired")
		return
	}
	deletedScope := service.GlobalScope()
	if service.OrganizationsFeatureEnabled() {
		ownerOrg, err := service.AllService.AddressBookService.ValidateSharedPeerOrganization(sr)
		if err != nil {
			response.Fail(c, 101, "share not found")
			return
		}
		if ownerOrg > 0 {
			ownerScope, scopeErr := service.OrgScope(ownerOrg)
			if scopeErr != nil {
				response.Fail(c, 101, "share not found")
				return
			}
			deletedScope = ownerScope
		}
	}
	deleted, err := (&service.PeerService{}).DeletedPeerIdsInScope(deletedScope, []string{sr.PeerId})
	if err != nil {
		response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "failed to load peer")
		return
	}
	if deleted[sr.PeerId] {
		response.Fail(c, 101, "peer not found")
		return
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
