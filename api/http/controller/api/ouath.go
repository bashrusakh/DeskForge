package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	apiResp "rustdesk-server/api/http/response/api"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Oauth struct {
}

// OidcAuth starts an OIDC authorization flow and returns its state code and URL.
// @Tags Oauth
// @Summary Start OIDC authorization
// @Description Starts OIDC authorization and returns the provider URL with the state code used by the follow-up query.
// @Accept  json
// @Produce  json
// @Success 200 {object} map[string]string "Authorization state code and provider URL"
// @Failure 400 {object} response.ErrorResponse "OIDC authorization could not be started"
// @Router /oidc/auth [post]
func (o *Oauth) OidcAuth(c *gin.Context) {
	f := &api.OidcAuthRequest{}
	err := c.ShouldBindJSON(&f)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	oauthService := service.AllService.OauthService

	err, state, verifier, nonce, url := oauthService.BeginAuth(f.Op)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{
		Action:     service.OauthActionTypeLogin,
		Id:         f.Id,
		Op:         f.Op,
		Uuid:       f.Uuid,
		DeviceName: f.DeviceInfo.Name,
		DeviceOs:   f.DeviceInfo.Os,
		DeviceType: f.DeviceInfo.Type,
		Verifier:   verifier,
		Nonce:      nonce,
	}, 5*60)
	//fmt.Println("code url", code, url)
	c.JSON(http.StatusOK, gin.H{
		"code": state,
		"url":  url,
	})
}

func (o *Oauth) OidcAuthQueryPre(c *gin.Context, adminResponse bool) (*model.User, *model.UserToken, string) {
	var u *model.User
	q := &api.OidcAuthQuery{}

	if err := c.ShouldBindQuery(q); err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+": "+err.Error())
		return nil, nil, ""
	}

	//  OAuth
	v, claimed := service.AllService.OauthService.ClaimOauthLogin(q.Code)
	if v == nil || v.Action != service.OauthActionTypeLogin {
		response.Error(c, response.TranslateMsg(c, "OauthExpired"))
		return nil, nil, ""
	}

	//  UserId  0пјЊ
	if !claimed {
		//fix: 1.4.2 webclient oidc
		c.JSON(http.StatusOK, gin.H{"message": "Authorization in progress, please login and bind", "error": "No authed oidc is found"})
		return nil, nil, ""
	}

	// Provider-backed handoffs revalidate linked-account eligibility at
	// completion; Web SSO handoffs are authorized by their source session.
	if service.OrganizationsFeatureEnabled() && v.Op != model.OauthTypeWebauth {
		linked, err := service.AllService.UserService.ValidateOauthLinkedUser(v.UserId)
		if err != nil {
			response.Error(c, response.TranslateMsg(c, "LoginFailed"))
			return nil, nil, ""
		}
		u = linked
	} else {
		u = service.AllService.UserService.InfoById(v.UserId)
	}
	if u == nil || u.Id == 0 || !service.AllService.UserService.CheckUserEnable(u) {
		response.Error(c, response.TranslateMsg(c, "UserNotFound"))
		return nil, nil, ""
	}

	beginLogin := service.AllService.UserService.BeginLoginWithInheritedAuth
	if adminResponse {
		beginLogin = service.AllService.UserService.BeginAdminLogin
	}
	ut, challenge, err := beginLogin(u, &model.LoginLog{
		UserId:   u.Id,
		Client:   v.DeviceType,
		DeviceId: v.Id,
		Uuid:     v.Uuid,
		Ip:       c.ClientIP(),
		Type:     model.LoginLogTypeOauth,
		Platform: v.DeviceOs,
	}, v.InheritedAuthenticatedAt, v.SourceSessionID)

	if err != nil {
		if errors.Is(err, service.ErrMFAEnrollmentRequired) || errors.Is(err, service.ErrMFAEnrollmentUnavailable) {
			if adminResponse {
				response.Fail(c, http.StatusLocked, err.Error())
			} else {
				response.Error(c, err.Error())
			}
			return nil, nil, ""
		}
		if errors.Is(err, service.ErrMFABlocked) {
			message := response.TranslateMsg(c, "MFATemporarilyBlocked")
			if adminResponse {
				response.Fail(c, http.StatusLocked, message)
			} else {
				response.Error(c, message)
			}
			return nil, nil, ""
		}
		response.Error(c, response.TranslateMsg(c, "LoginFailed"))
		return nil, nil, ""
	}

	return u, ut, challenge
}

// OidcAuthQuery exchanges a completed OIDC authorization state for a login token.
// @Tags Oauth
// @Summary Complete OIDC authorization
// @Description Exchanges the OIDC state code and provider callback values for the Rust client login response.
// @Produce  json
// @Success 200 {object} apiResp.LoginRes
// @Failure 400 {object} response.ErrorResponse "OIDC authorization query failed"
// @Router /oidc/auth-query [get]
func (o *Oauth) OidcAuthQuery(c *gin.Context) {
	u, ut, challenge := o.OidcAuthQueryPre(c, false)
	if challenge != "" {
		writeMFAChallenge(c, u, challenge)
		return
	}
	if u == nil || ut == nil {
		return
	}
	c.JSON(http.StatusOK, apiResp.LoginRes{
		AccessToken: ut.Token,
		Type:        "access_token",
		User:        *(&apiResp.UserPayload{}).FromUser(u),
	})
}

// OauthCallback handles the provider callback for the canonical GET /oidc/callback route.
// @Tags Oauth
// @Summary Handle the OIDC provider callback
// @Description Renders the success/failure HTML result pages or redirects to the admin OAuth binding/app route. This handler is registered only for the canonical GET /oidc/callback route.
// @Produce text/html
// @Success 200 {string} string "Rendered OAuth success or failure HTML page"
// @Success 302 {string} string "Redirect to the admin OAuth binding or app route"
// @Header 302 {string} Location "Admin OAuth binding or app redirect target"
// @Router /oidc/callback [get]
func (o *Oauth) OauthCallback(c *gin.Context) {
	state := c.Query("state")
	if state == "" {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
			"message":     "ParamIsEmpty",
			"sub_message": "state",
		})
		return
	}
	cacheKey := state
	oauthService := service.AllService.OauthService

	oauthCache := oauthService.GetOauthCache(cacheKey)
	if oauthCache == nil {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
			"message": "OauthExpired",
		})
		return
	}
	nonce := oauthCache.Nonce
	op := oauthCache.Op
	action := oauthCache.Action
	verifier := oauthCache.Verifier
	var user *model.User

	code := c.Query("code")
	err, oauthUser := oauthService.Callback(code, verifier, op, nonce)
	if err != nil {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
			"message":     "OauthFailed",
			"sub_message": err.Error(),
		})
		return
	}
	userId := oauthCache.UserId
	openid := oauthUser.OpenId
	if action == service.OauthActionTypeBind {

		//fmt.Println("bind", ty, userData)
		// openid
		utr := oauthService.UserThirdInfo(op, openid)
		if utr.UserId > 0 {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "OauthHasBindOtherUser",
			})
			return
		}

		user = service.AllService.UserService.InfoById(userId)
		if user == nil {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "ItemNotFound",
			})
			return
		}

		err := oauthService.CompleteOauthBinding(cacheKey, oauthUser)
		if err != nil {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "BindFail",
			})
			return
		}
		c.HTML(http.StatusOK, "oauth_success.html", gin.H{
			"message": "BindSuccess",
		})
		return

	} else if action == service.OauthActionTypeLogin {

		if userId != 0 {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "OauthHasBeenSuccess",
			})
			return
		}
		if service.OrganizationsFeatureEnabled() {
			if utr := oauthService.UserThirdInfo(op, openid); utr.Id != 0 {
				user, err = service.AllService.UserService.ValidateOauthLinkedUser(utr.UserId)
				if err != nil {
					c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
						"message": service.ErrOauthLoginDenied.Error(),
					})
					return
				}
			}
		} else {
			user = service.AllService.UserService.InfoByOauthId(op, openid)
		}
		if user == nil {
			oauthConfig, err := oauthService.MetadataByOp(op)
			if err != nil {
				c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
					"message": "OauthFailed",
				})
				return
			}
			if oauthConfig.AutoRegister == nil || !*oauthConfig.AutoRegister {
				//c.String(http.StatusInternalServerError, "пјЊ")
				oauthCache.UpdateFromOauthUser(oauthUser)
				if !oauthService.UpdatePendingOauthLogin(cacheKey, oauthCache) {
					c.HTML(http.StatusOK, "oauth_fail.html", gin.H{"message": "OauthExpired"})
					return
				}
				c.Redirect(http.StatusFound, "/admin/#/oauth/bind/"+cacheKey)
				return
			}

			err, user = service.AllService.UserService.RegisterByOauth(oauthUser, op)
			if err != nil {
				c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
					"message": err.Error(),
				})
				return
			}
		}
		oauthCache.UserId = user.Id
		if !oauthService.UpdatePendingOauthLogin(cacheKey, oauthCache) {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{"message": "OauthExpired"})
			return
		}
		// webadminпјЊwebadmin
		if oauthCache.DeviceType == model.LoginLogClientWebAdmin {
			/*service.AllService.UserService.Login(u, &model.LoginLog{
				UserId:   u.Id,
				Client:   "webadmin",
				Uuid:     "", //must be empty
				Ip:       c.ClientIP(),
				Type:     model.LoginLogTypeOauth,
				Platform: oauthService.DeviceOs,
			})*/
			c.Redirect(http.StatusFound, "/admin/#/")
			return
		}
		c.HTML(http.StatusOK, "oauth_success.html", gin.H{
			"message": "OauthSuccess",
		})
		return
	} else {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
			"message": "ParamsError",
		})
		return
	}

}

type MessageParams struct {
	Lang  string `json:"lang" form:"lang"`
	Title string `json:"title" form:"title"`
	Msg   string `json:"msg" form:"msg"`
}

// Message returns localized JavaScript assignments for OAuth/OIDC pages.
// @Tags Oauth
// @Summary Get localized OAuth message script
// @Description Returns JavaScript with localized title and message assignments when the corresponding query parameters are supplied.
// @Produce application/javascript
// @Param lang query string false "Localization language"
// @Param title query string false "Localized title message ID"
// @Param msg query string false "Localized body message ID"
// @Success 200 {string} string "JavaScript response"
// @Router /oidc/msg [get]
func (o *Oauth) Message(c *gin.Context) {
	mp := &MessageParams{}
	if err := c.ShouldBindQuery(mp); err != nil {
		return
	}
	localizer := global.Localizer(mp.Lang)
	// Emit values via encoding/json so that any character in the localized
	// string (apostrophes, line breaks, NUL, control chars, future
	// user-controlled text) ends up as a valid JS string literal. Earlier
	// versions concatenated raw strings into single-quoted literals, which
	// is a JS-injection sink waiting for the first translation containing a
	// quote — or for someone to route caller-controlled text into mp.Title /
	// mp.Msg.
	var sb strings.Builder
	if mp.Title != "" {
		title, err := localizer.LocalizeMessage(&i18n.Message{ID: mp.Title})
		if err == nil {
			if b, mErr := json.Marshal(title); mErr == nil {
				sb.WriteString(";title=")
				sb.Write(b)
				sb.WriteString(";")
			}
		}
	}
	if mp.Msg != "" {
		msg, err := localizer.LocalizeMessage(&i18n.Message{ID: mp.Msg})
		if err == nil {
			if b, mErr := json.Marshal(msg); mErr == nil {
				sb.WriteString("msg=")
				sb.Write(b)
				sb.WriteString(";")
			}
		}
	}

	c.Header("Content-Type", "application/javascript")
	c.String(http.StatusOK, sb.String())
}
