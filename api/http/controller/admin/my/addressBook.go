package my

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type AddressBook struct{}

// respondMyAddressBookMutationError keeps flag-on database failures bounded
// while retaining the legacy flag-off missing/foreign distinction.
func respondMyAddressBookMutationError(c *gin.Context, err error, ownerID, rowID uint) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if service.OrganizationsFeatureEnabled() {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		ex, lookupErr := service.AllService.AddressBookService.InfoByRowIdChecked(rowID)
		if lookupErr != nil || ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		if ex.UserId != ownerID {
			response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if errors.Is(err, gorm.ErrInvalidData) || errors.Is(err, service.ErrAddressBookCollectionOwnerInvalid) {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if errors.Is(err, service.ErrAddressBookEntryExists) {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemExists"))
		return
	}
	if service.OrganizationsFeatureEnabled() {
		respondMyDatabaseUnavailable(c)
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
}

// myAddressBookCreateErrorID maps bounded address-book create failures to a
// localized message id, or "" for other errors.
func myAddressBookCreateErrorID(err error) string {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return "ItemNotFound"
	case errors.Is(err, gorm.ErrInvalidData), errors.Is(err, service.ErrAddressBookCollectionOwnerInvalid):
		return "ParamsError"
	case errors.Is(err, service.ErrAddressBookEntryExists):
		return "ItemExists"
	default:
		return ""
	}
}

// respondMyAddressBookCreateError maps bounded address-book create failures
// while preserving flag-on availability and flag-off legacy error behavior.
func respondMyAddressBookCreateError(c *gin.Context, err error) {
	if response.FailEntitlement(c, err) {
		return
	}
	if id := myAddressBookCreateErrorID(err); id != "" {
		response.Fail(c, 101, response.TranslateMsg(c, id))
		return
	}
	if service.OrganizationsFeatureEnabled() {
		respondMyDatabaseUnavailable(c)
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
}

// List
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the personal address book list"
// @Param page_size query int false "Number of personal address book entries per page"
// @Param user_id query int false "id"
// @Param id query string false "Device ID filter"
// @Param username query string false "Username filter"
// @Param hostname query string false "Hostname filter"
// @Param collection_id query int false "Filter by address book collection ID"
// @Param sort_by query string false "Sort field: alias, id, hostname"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.AddressBookSafeList} "Redacted personal address-book list envelope"
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book/list [get]
// @Security token
func (ct *AddressBook) List(c *gin.Context) {
	query := &admin.AddressBookQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	query.UserId = int(u.Id)
	order, err := query.AddressBookOrder()
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	res, err := service.AllService.AddressBookService.ListChecked(query.Page, query.PageSize, func(tx *gorm.DB) {

		tx.Preload("Collection", func(txc *gorm.DB) *gorm.DB {
			return txc.Select("id,name").Where("user_id = ?", query.UserId)
		})
		if query.Id != "" {
			tx.Where("id like ?", "%"+query.Id+"%")
		}
		tx.Where("user_id = ?", query.UserId)
		if query.Username != "" {
			tx.Where("username like ?", "%"+query.Username+"%")
		}
		if query.Hostname != "" {
			tx.Where("hostname like ?", "%"+query.Hostname+"%")
		}
		if query.CollectionId != nil && *query.CollectionId >= 0 {
			tx.Where("collection_id = ?", query.CollectionId)
		}
		tx.Clauses(order)
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}
	var markErr error
	if service.OrganizationsFeatureEnabled() {
		principal, err := service.RequestScopedPrincipal(c, u)
		if err != nil {
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			return
		}
		markErr = service.AllService.AddressBookService.MarkDeletedPeerDevicesInScope(res.AddressBooks, principal.Scope)
	} else {
		markErr = service.AllService.AddressBookService.MarkDeletedPeerDevices(res.AddressBooks)
	}
	if markErr != nil {
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}

	abCIds := make([]uint, 0)
	for _, ab := range res.AddressBooks {
		abCIds = append(abCIds, ab.CollectionId)
	}
	response.Success(c, res.Safe())
}

// Create
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.AddressBookForm true "Personal address book entry form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book/create [post]
// @Security token
func (ct *AddressBook) Create(c *gin.Context) {
	f := &admin.AddressBookForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	t := f.ToAddressBook()
	u := service.AllService.UserService.CurUser(c)
	t.UserId = u.Id
	if t.CollectionId > 0 {
		owner, err := service.AllService.AddressBookService.CheckCollectionOwnerChecked(t.UserId, t.CollectionId)
		if err != nil {
			if service.OrganizationsFeatureEnabled() {
				response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
				return
			}
			owner = false
		}
		if !owner {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			return
		}
	}

	ex, lookupErr := service.AllService.AddressBookService.InfoByUserIdAndIdAndCidChecked(t.UserId, t.Id, t.CollectionId)
	if lookupErr != nil {
		if service.OrganizationsFeatureEnabled() {
			response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
			return
		}
		ex = nil
	}
	if ex != nil && ex.RowId > 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemExists"))
		return
	}

	err := service.AllService.AddressBookService.Create(t)
	if err != nil {
		respondMyAddressBookCreateError(c, err)
		return
	}
	response.Success(c, nil)
}

// Update
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.AddressBookForm true "Personal address book entry update form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book/update [post]
// @Security token
func (ct *AddressBook) Update(c *gin.Context) {
	f := &admin.AddressBookForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if f.RowId == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if f.UserId != u.Id {
		response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
		return
	}

	var ex *model.AddressBook
	var lookupErr error
	if service.OrganizationsFeatureEnabled() {
		ex, lookupErr = service.AllService.AddressBookService.InfoByRowIdAndOwnerChecked(u.Id, f.RowId)
		if lookupErr != nil {
			respondMyDatabaseUnavailable(c)
			return
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
	} else {
		ex, lookupErr = service.AllService.AddressBookService.InfoByRowIdChecked(f.RowId)
		if lookupErr != nil {
			ex = nil
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		if ex.UserId != u.Id {
			response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
			return
		}
	}
	t := f.ToAddressBook()
	if t.CollectionId > 0 {
		owner, err := service.AllService.AddressBookService.CheckCollectionOwnerChecked(t.UserId, t.CollectionId)
		if err != nil {
			if service.OrganizationsFeatureEnabled() {
				response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
				return
			}
			owner = false
		}
		if !owner {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			return
		}
	}
	err := service.AllService.AddressBookService.UpdateOwned(t, u.Id)
	if err != nil {
		respondMyAddressBookMutationError(c, err, u.Id, f.RowId)
		return
	}
	response.Success(c, nil)
}

// Delete
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.AddressBookForm true "Personal address book entry deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book/delete [post]
// @Security token
func (ct *AddressBook) Delete(c *gin.Context) {
	f := &admin.AddressBookForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	id := f.RowId
	errList := global.Validator.ValidVar(c, id, "required,gt=0")
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := service.AllService.UserService.CurUser(c)
	var ex *model.AddressBook
	var lookupErr error
	if service.OrganizationsFeatureEnabled() {
		ex, lookupErr = service.AllService.AddressBookService.InfoByRowIdAndOwnerChecked(u.Id, f.RowId)
		if lookupErr != nil {
			respondMyDatabaseUnavailable(c)
			return
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
	} else {
		ex, lookupErr = service.AllService.AddressBookService.InfoByRowIdChecked(f.RowId)
		if lookupErr != nil {
			ex = nil
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		if ex.UserId != u.Id {
			response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
			return
		}
	}
	err := service.AllService.AddressBookService.DeleteOwned(ex, u.Id)
	if err == nil {
		response.Success(c, nil)
		return
	}
	respondMyAddressBookMutationError(c, err, u.Id, f.RowId)
	return
}

// BatchCreateFromPeers
// @Tags
// @Summary
// @Description Personal batch creation of address-book entries from the current user's peers.
// @Accept  json
// @Produce  json
// @Param body body admin.BatchCreateFromPeersForm true "Peer IDs and address-book destination payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book/batchCreateFromPeers [post]
// @Security token
func (ct *AddressBook) BatchCreateFromPeers(c *gin.Context) {
	f := &admin.BatchCreateFromPeersForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)

	if f.CollectionId != 0 {
		var collection *model.AddressBookCollection
		var lookupErr error
		if service.OrganizationsFeatureEnabled() {
			collection, lookupErr = service.AllService.AddressBookService.CollectionInfoByIdAndOwnerChecked(u.Id, f.CollectionId)
			if lookupErr != nil {
				respondMyDatabaseUnavailable(c)
				return
			}
			if collection == nil {
				response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
				return
			}
		} else {
			collection, lookupErr = service.AllService.AddressBookService.CollectionInfoByIdChecked(f.CollectionId)
			if lookupErr != nil {
				collection = nil
			}
			if collection == nil {
				response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
				return
			}
			if collection.UserId != u.Id {
				response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
				return
			}
		}
	}
	if len(f.PeerIds) == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if err := admin.CheckBatchIDs(len(f.PeerIds)); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	pl := int64(len(f.PeerIds))
	peers, err := service.AllService.PeerService.ListChecked(1, uint(pl), func(tx *gorm.DB) {
		tx.Scopes(model.PeerCatalogScope())
		tx.Where("assignment_state = ?", model.PeerAssignmentStateVerified)
		tx.Where("row_id in ?", f.PeerIds)
		tx.Where("user_id = ?", u.Id)
	})
	if err != nil {
		if service.OrganizationsFeatureEnabled() {
			response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
			return
		}
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}
	if peers.Total == 0 || pl != peers.Total {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}

	tags, _ := json.Marshal(f.Tags)
	flagOn := service.OrganizationsFeatureEnabled()
	candidates := make([]*model.AddressBook, 0, len(peers.Peers))
	for _, peer := range peers.Peers {
		ab := service.AllService.AddressBookService.FromPeer(peer)
		ab.Tags = tags
		ab.CollectionId = f.CollectionId
		ex, lookupErr := service.AllService.AddressBookService.InfoByUserIdAndIdAndCidChecked(u.Id, ab.Id, ab.CollectionId)
		if lookupErr != nil {
			if flagOn {
				response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
				return
			}
			ex = nil
		}
		if ex != nil && ex.RowId != 0 {
			continue
		}
		candidates = append(candidates, ab)
	}
	if err := service.AllService.LicenseService.CheckQuotaAdditional(model.LicenseQuotaAddressBookEntries, uint64(len(candidates))); err != nil {
		response.FailEntitlementOrInternal(c, err)
		return
	}
	if flagOn {
		if err := service.AllService.AddressBookService.CreateBatch(candidates); err != nil {
			respondMyAddressBookCreateError(c, err)
			return
		}
	} else {
		for _, ab := range candidates {
			if err := service.AllService.AddressBookService.Create(ab); err != nil {
				if response.FailEntitlement(c, err) {
					return
				}
				if id := myAddressBookCreateErrorID(err); id != "" {
					response.Fail(c, 101, response.TranslateMsg(c, id))
					return
				}
				response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed"))
				return
			}
		}
	}
	response.Success(c, nil)
}

// BatchUpdateTags changes tags for the current user's address-book entries.
// @Tags AddressBook
// @Summary Update personal address-book tags
// @Description Authenticated users may update tags on their own address-book entries.
// @Accept json
// @Produce json
// @Param body body admin.BatchUpdateTagsForm true "Address-book tag update payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book/batchUpdateTags [post]
// @Security token
func (ct *AddressBook) BatchUpdateTags(c *gin.Context) {
	f := &admin.BatchUpdateTagsForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)

	if err := admin.CheckBatchIDs(len(f.RowIds)); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	if service.OrganizationsFeatureEnabled() {
		if err := service.AllService.AddressBookService.BatchUpdateTagsOwned(u.Id, f.RowIds, f.Tags); err != nil {
			respondMyOwnedMutationError(c, err)
			return
		}
		response.Success(c, nil)
		return
	}
	abs, err := service.AllService.AddressBookService.ListChecked(1, admin.MaxBatchIDs, func(tx *gorm.DB) {
		tx.Where("row_id in ?", f.RowIds)
		tx.Where("user_id = ?", u.Id)
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}
	if abs.Total == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	err = service.AllService.AddressBookService.BatchUpdateTags(abs.AddressBooks, f.Tags)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}
