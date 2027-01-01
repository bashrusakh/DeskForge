package admin

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

type Oauth struct {
}

// Info returns the cached OAuth handoff identified by its short-lived code.
// @Tags Oauth
// @Summary Get cached OAuth handoff data
// @Description Authenticated OAuth handoff lookup by short-lived code.
// @Produce json
// @Param code query string true "OAuth handoff code"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/oauth/info [get]
// @Security token
func (o *Oauth) Info(c *gin.Context) {
	var principal *service.Principal
	if service.OrganizationsFeatureEnabled() {
		resolved, ok := middleware.RequirePrincipal(c, false)
		if !ok {
			return
		}
		principal = resolved
	}
	code := c.Query("code")
	if code == "" {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	v := service.AllService.OauthService.GetOauthCache(code)
	if v == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if principal != nil {
		if v.UserId != 0 && v.UserId != principal.User.Id {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		if v.Action == service.OauthActionTypeBind && v.UserId != principal.User.Id {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
	}
	response.Success(c, v)
}

// ToBind starts an OAuth provider binding flow for the current user.
// @Tags Oauth
// @Summary Start OAuth binding
// @Description Authenticated users receive a short-lived binding code and provider URL.
// @Accept json
// @Produce json
// @Param body body admin.BindOauthForm true "OAuth provider binding payload"
// @Success 200 {object} response.Response{data=map[string]string}
// @Failure 500 {object} response.Response
// @Router /admin/oauth/bind [post]
// @Security token
func (o *Oauth) ToBind(c *gin.Context) {
	if _, ok := adminRequestScope(c); !ok {
		return
	}
	f := &admin.BindOauthForm{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if err := service.AllService.UserService.RequireRecentSession(u.Id, c.GetString("token")); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	_, session := service.AllService.UserService.InfoByAccessToken(c.GetString("token"))

	utr := service.AllService.UserService.UserThirdInfo(u.Id, f.Op)
	if utr.Id > 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "OauthHasBindOtherUser"))
		return
	}
	if service.OrganizationsFeatureEnabled() {
		if _, err := service.AllService.UserService.ValidateOauthLinkedUser(u.Id); err != nil {
			response.Fail(c, 101, response.TranslateMsg(c, "OauthFailed"))
			return
		}
	}

	err, state, verifier, nonce, url := service.AllService.OauthService.BeginAuth(f.Op)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{
		Action: service.OauthActionTypeBind, Op: f.Op, UserId: u.Id,
		Verifier: verifier, Nonce: nonce, SourceSessionID: session.Id,
	}, 5*60)

	response.Success(c, gin.H{
		"code": state,
		"url":  url,
	})
}

// Confirm prepares the cached OAuth identity for binding to the current user.
// @Tags Oauth
// @Summary Confirm OAuth binding
// @Description Authenticated users confirm a short-lived OAuth handoff before binding.
// @Accept json
// @Produce json
// @Param body body admin.OauthConfirmForm true "OAuth confirmation payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/oauth/confirm [post]
// @Security token
func (o *Oauth) Confirm(c *gin.Context) {
	if _, ok := adminRequestScope(c); !ok {
		return
	}
	j := &admin.OauthConfirmForm{}
	err := c.ShouldBindJSON(j)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if j.Code == "" {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	v := service.AllService.OauthService.GetOauthCache(j.Code)
	if !global.Config.App.WebSso || v == nil || v.Op != model.OauthTypeWebauth ||
		v.Action != service.OauthActionTypeLogin || v.UserId != 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "OauthExpired"))
		return
	}
	u := service.AllService.UserService.CurUser(c)
	source, session := service.AllService.UserService.InfoByAccessToken(c.GetString("token"))
	if source.Id != u.Id || session.Id == 0 || session.ExpiredAt <= time.Now().Unix() {
		response.Fail(c, 403, response.TranslateMsg(c, "NeedLogin"))
		return
	}
	if service.OrganizationsFeatureEnabled() && v.SourceSessionID != 0 && v.SourceSessionID != session.Id {
		response.Fail(c, 101, response.TranslateMsg(c, "OauthExpired"))
		return
	}
	v.UserId = u.Id
	v.InheritedAuthenticatedAt = &session.AuthenticatedAt
	v.SourceSessionID = session.Id
	if !service.AllService.OauthService.UpdatePendingOauthLogin(j.Code, v) {
		response.Fail(c, 101, response.TranslateMsg(c, "OauthExpired"))
		return
	}
	response.Success(c, v)
}

// BindConfirm completes OAuth binding for the current user.
// @Tags Oauth
// @Summary Complete OAuth binding
// @Description Authenticated users attach the confirmed OAuth identity to their account.
// @Accept json
// @Produce json
// @Param body body admin.OauthConfirmForm true "OAuth confirmation payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/oauth/bindConfirm [post]
// @Security token
func (o *Oauth) BindConfirm(c *gin.Context) {
	if _, ok := adminRequestScope(c); !ok {
		return
	}
	j := &admin.OauthConfirmForm{}
	err := c.ShouldBindJSON(j)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if j.Code == "" {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	user := service.AllService.UserService.CurUser(c)
	source, session := service.AllService.UserService.InfoByAccessToken(c.GetString("token"))
	if source.Id != user.Id || session.Id == 0 || session.ExpiredAt <= time.Now().Unix() {
		response.Fail(c, 403, response.TranslateMsg(c, "NeedLogin"))
		return
	}
	if service.OrganizationsFeatureEnabled() {
		if cached := service.AllService.OauthService.GetOauthCache(j.Code); cached != nil {
			if cached.UserId != 0 || (cached.SourceSessionID != 0 && cached.SourceSessionID != session.Id) {
				response.Fail(c, 101, response.TranslateMsg(c, "OauthExpired"))
				return
			}
		}
	}
	if err := service.AllService.UserService.RequireRecentSession(user.Id, c.GetString("token")); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	oauthCache, err := service.AllService.OauthService.BindPendingOauthLogin(j.Code, user.Id, session)
	if errors.Is(err, service.ErrOauthHandoffExpired) {
		response.Fail(c, 101, response.TranslateMsg(c, "OauthExpired"))
		return
	}
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "BindFail"))
		return
	}
	response.Success(c, oauthCache)
}

// Unbind removes the current user's OAuth provider binding.
// @Tags Oauth
// @Summary Unbind OAuth provider
// @Description Authenticated users remove one OAuth provider binding from their account.
// @Accept json
// @Produce json
// @Param body body admin.UnBindOauthForm true "OAuth provider unbinding payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/oauth/unbind [post]
// @Security token
func (o *Oauth) Unbind(c *gin.Context) {
	if _, ok := adminRequestScope(c); !ok {
		return
	}
	f := &admin.UnBindOauthForm{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if err := service.AllService.UserService.RequireRecentSession(u.Id, c.GetString("token")); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	utr := service.AllService.UserService.UserThirdInfo(u.Id, f.Op)
	if utr.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	err = service.AllService.OauthService.UnbindOauthUserFromSession(u.Id, c.GetString("token"), f.Op)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Detail Oauth
// @Tags Oauth
// @Summary Oauth
// @Description Oauth
// @Accept  json
// @Produce  json
// @Param id path int true "ID"
// @Success 200 {object} response.Response{data=model.Oauth}
// @Failure 500 {object} response.Response
// @Router /admin/oauth/detail/{id} [get]
// @Security token
func (o *Oauth) Detail(c *gin.Context) {
	id := c.Param("id")
	iid, _ := strconv.Atoi(id)
	u, err := service.AllService.OauthService.MetadataById(uint(iid))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load providers")
		return
	}
	response.Success(c, u)
}

// Create Oauth
// @Tags Oauth
// @Summary Oauth
// @Description Oauth
// @Accept  json
// @Produce  json
// @Param body body admin.OauthForm true "Oauth"
// @Success 200 {object} response.Response{data=model.Oauth}
// @Failure 500 {object} response.Response
// @Router /admin/oauth/create [post]
// @Security token
func (o *Oauth) Create(c *gin.Context) {
	f := &admin.OauthForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.ClientSecret == "" {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := f.ToOauth()
	err := u.FormatOauthInfo()
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	_, err = service.AllService.OauthService.MetadataByOp(u.Op)
	if err == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemExists"))
		return
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		response.FailStatus(c, 500, 500, "failed to load providers")
		return
	}
	err = service.AllService.OauthService.Create(u)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// List
// @Tags Oauth
// @Summary Oauth
// @Description Oauth
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the OAuth provider list"
// @Param page_size query int false "Number of OAuth providers per page"
// @Success 200 {object} response.Response{data=model.OauthList}
// @Failure 500 {object} response.Response
// @Router /admin/oauth/list [get]
// @Security token
func (o *Oauth) List(c *gin.Context) {
	query := &admin.PageQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	res, err := service.AllService.OauthService.ListChecked(query.Page, query.PageSize, nil)
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load providers")
		return
	}
	response.Success(c, res)
}

// Update
// @Tags Oauth
// @Summary Oauth
// @Description Oauth
// @Accept  json
// @Produce  json
// @Param body body admin.OauthForm true "Oauth"
// @Success 200 {object} response.Response{data=model.OauthList}
// @Failure 500 {object} response.Response
// @Router /admin/oauth/update [post]
// @Security token
func (o *Oauth) Update(c *gin.Context) {
	f := &admin.OauthForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	svc := service.AllService.OauthService
	lookup := svc.MetadataById
	if f.ClientSecret == "" {
		lookup = svc.InfoById
	}
	existing, err := lookup(f.Id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if err != nil {
		var keyErr *utils.SecretEncryptionKeyError
		var ciphertextErr *utils.SecretCiphertextError
		messageID := "SystemError"
		switch {
		case errors.As(err, &keyErr):
			messageID = "OAuthInstallationKeyMissing"
		case errors.As(err, &ciphertextErr):
			messageID = "OAuthStoredSecretUnreadable"
		}
		response.FailStatus(c, 500, 500, response.TranslateMsg(c, messageID))
		return
	}
	// The response intentionally never returns the secret. An empty update
	// leaves the stored secret intact; GORM Updates skips zero-value strings.
	if f.ClientSecret == "" && existing.ClientSecret == "" {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	u := f.ToOauth()
	err = svc.Update(u)
	if err != nil {
		var keyErr *utils.SecretEncryptionKeyError
		if errors.As(err, &keyErr) {
			response.Fail(c, 101, response.TranslateMsg(c, "OAuthInstallationKeyMissing"))
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Delete
// @Tags Oauth
// @Summary Oauth
// @Description Oauth
// @Accept  json
// @Produce  json
// @Param body body admin.OauthForm true "Oauth"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/oauth/delete [post]
// @Security token
func (o *Oauth) Delete(c *gin.Context) {
	f := &admin.OauthForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	id := f.Id
	errList := global.Validator.ValidVar(c, id, "required,gt=0")
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u, err := service.AllService.OauthService.MetadataById(f.Id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load providers")
		return
	}
	// Не удаляем провайдер, если через него привязаны аккаунты —
	// иначе у этих пользователей пропадёт способ входа. Сначала отвязать.
	bound, err := service.AllService.OauthService.CountBoundUsers(u.Op)
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load provider bindings")
		return
	}
	if bound > 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+
			fmt.Sprintf("%d account(s) are linked to this OAuth provider; unlink them before deleting", bound))
		return
	}
	if err := service.AllService.OauthService.Delete(u); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}
