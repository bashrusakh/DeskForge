package admin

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

type AddressBook struct {
}

// respondAdminAddressBookCreateError maps bounded address-book create failures
// while preserving flag-on availability and flag-off legacy error behavior.
func respondAdminAddressBookCreateError(c *gin.Context, err error) {
	if response.FailEntitlement(c, err) {
		return
	}
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	case errors.Is(err, gorm.ErrInvalidData), errors.Is(err, service.ErrAddressBookCollectionOwnerInvalid):
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
	case errors.Is(err, service.ErrAddressBookEntryExists):
		response.Fail(c, 101, response.TranslateMsg(c, "ItemExists"))
	default:
		if service.OrganizationsFeatureEnabled() {
			response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
	}
}

// Create
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.AddressBookForm true "Address book entry form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/address_book/create [post]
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
	if t.UserId == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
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
		respondAdminAddressBookCreateError(c, err)
		return
	}
	response.Success(c, nil)
}

// uniqueBatchUserIDs preserves first-seen order and one entry per owner.
func uniqueBatchUserIDs(ids []uint) []uint {
	seen := make(map[uint]struct{}, len(ids))
	unique := make([]uint, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	return unique
}

// BatchCreate
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.AddressBookForm true "Address book batch-create form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/address_book/batchCreate [post]
// @Security token
func (ct *AddressBook) BatchCreate(c *gin.Context) {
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
	ul := len(f.UserIds)

	if ul == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if err := admin.CheckBatchIDs(ul); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	f.UserIds = uniqueBatchUserIDs(f.UserIds)
	if len(f.UserIds) > 1 {
		f.Tags = []string{}
		f.CollectionId = 0
	}

	/*for _, fu := range f.UserIds {
		if fu == 0 {
			continue
		}
		for _, ft := range f.Tags {
			exTag := service.AllService.TagService.InfoByUserIdAndNameAndCollectionId(fu, ft, 0)
			if exTag.Id == 0 {
				service.AllService.TagService.Create(&model.Tag{
					UserId: fu,
					Name:   ft,
				})
			}
		}
	}*/
	ts := f.ToAddressBooks()
	skipped, failed := 0, 0
	candidates := make([]*model.AddressBook, 0, len(ts))
	flagOn := service.OrganizationsFeatureEnabled()
	for _, t := range ts {
		if t.UserId == 0 {
			failed++
			continue
		}
		if t.CollectionId > 0 {
			owner, err := service.AllService.AddressBookService.CheckCollectionOwnerChecked(t.UserId, t.CollectionId)
			if err != nil {
				if flagOn {
					response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
					return
				}
				failed++
				continue
			}
			if !owner {
				failed++
				continue
			}
		}
		ex, lookupErr := service.AllService.AddressBookService.InfoByUserIdAndIdAndCidChecked(t.UserId, t.Id, t.CollectionId)
		if lookupErr != nil {
			if flagOn {
				response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
				return
			}
			ex = nil
		}
		if ex != nil && ex.RowId != 0 {
			skipped++
			continue
		}
		candidates = append(candidates, t)
	}
	// Reject the whole batch before writing when it would exceed the quota:
	// a partial batch would be silent truncation.
	if err := service.AllService.LicenseService.CheckQuotaAdditional(model.LicenseQuotaAddressBookEntries, uint64(len(candidates))); err != nil {
		response.FailEntitlementOrInternal(c, err)
		return
	}
	created := 0
	if flagOn {
		if err := service.AllService.AddressBookService.CreateBatch(candidates); err != nil {
			respondAdminAddressBookCreateError(c, err)
			return
		}
		created = len(candidates)
	} else {
		for _, t := range candidates {
			if err := service.AllService.AddressBookService.Create(t); err != nil {
				if response.FailEntitlement(c, err) {
					return
				}
				failed++
			} else {
				created++
			}
		}
	}

	response.Success(c, gin.H{"created": created, "skipped": skipped, "failed": failed})
}

// List
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the address book list"
// @Param page_size query int false "Number of entries per address book page"
// @Param user_id query int false "id"
// @Param is_my query int false "Filter for address books owned by the current user"
// @Param id query string false "Device ID filter"
// @Param username query string false "Username filter"
// @Param hostname query string false "Hostname filter"
// @Param collection_id query int false "Filter by address book collection ID"
// @Param sort_by query string false "Sort field: alias, id, hostname"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.AddressBookSafeList} "Redacted address-book list envelope"
// @Failure 500 {object} response.Response
// @Router /admin/address_book/list [get]
// @Security token
func (ct *AddressBook) List(c *gin.Context) {
	query := &admin.AddressBookQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	order, err := query.AddressBookOrder()
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	res, err := service.AllService.AddressBookService.ListChecked(query.Page, query.PageSize, func(tx *gorm.DB) {
		tx.Preload("Collection", func(txc *gorm.DB) *gorm.DB {
			return txc.Select("id,name")
		})
		if query.Id != "" {
			tx.Where("id like ?", "%"+query.Id+"%")
		}
		if query.UserId > 0 {
			tx.Where("user_id = ?", query.UserId)
		}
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
	if err := service.AllService.AddressBookService.MarkDeletedPeerDevices(res.AddressBooks); err != nil {
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}

	abCIds := make([]uint, 0)
	for _, ab := range res.AddressBooks {
		abCIds = append(abCIds, ab.CollectionId)
	}
	response.Success(c, res.Safe())
}

// Update
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.AddressBookForm true "Address book entry update form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/address_book/update [post]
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
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	ex, lookupErr := service.AllService.AddressBookService.InfoByRowIdChecked(f.RowId)
	if lookupErr != nil {
		if service.OrganizationsFeatureEnabled() {
			response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
			return
		}
		ex = nil
	}
	if ex == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	t := f.ToAddressBook()
	effectiveOwner := t.UserId
	if effectiveOwner == 0 {
		effectiveOwner = ex.UserId
	}
	if t.CollectionId > 0 {
		owner, err := service.AllService.AddressBookService.CheckCollectionOwnerChecked(effectiveOwner, t.CollectionId)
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
	err := service.AllService.AddressBookService.UpdateAll(t)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		if errors.Is(err, service.ErrAddressBookEntryExists) {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemExists"))
			return
		}
		if errors.Is(err, service.ErrAddressBookCollectionOwnerInvalid) {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			return
		}
		if service.OrganizationsFeatureEnabled() {
			response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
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
// @Param body body admin.AddressBookForm true "Address book entry deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/address_book/delete [post]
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
	t, lookupErr := service.AllService.AddressBookService.InfoByRowIdChecked(f.RowId)
	if lookupErr != nil {
		if service.OrganizationsFeatureEnabled() {
			response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
			return
		}
		t = nil
	}
	if t == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	err := service.AllService.AddressBookService.Delete(t)
	if err == nil {
		response.Success(c, nil)
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if service.OrganizationsFeatureEnabled() {
		response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
}

// ShareByWebClient
// @Tags
// @Summary
// @Description Authenticated web-client share route; requires the admin API token but not AdminPrivilege.
// @Accept  json
// @Produce  json
// @Param body body admin.ShareByWebClientForm true "Web client address book sharing form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/address_book/shareByWebClient [post]
// @Security token
func (ct *AddressBook) ShareByWebClient(c *gin.Context) {
	f := &admin.ShareByWebClientForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}

	u := service.AllService.UserService.CurUser(c)
	ab := service.AllService.AddressBookService.InfoByUserIdAndId(u.Id, f.Id)
	if ab.RowId == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	m := f.ToShareRecord()
	m.UserId = u.Id
	err := service.AllService.AddressBookService.ShareByWebClient(m)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, &gin.H{
		"share_token": m.ShareToken,
	})
}

// BatchCreateFromPeers
// @Tags
// @Summary
// @Description Batch creation of address-book entries from existing peers for administrators and operators.
// @Accept  json
// @Produce  json
// @Param body body admin.BatchCreateFromPeersForm true "Peer IDs and address-book destination payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/address_book/batchCreateFromPeers [post]
// @Security token
func (ct *AddressBook) BatchCreateFromPeers(c *gin.Context) {
	f := &admin.BatchCreateFromPeersForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	if f.UserId == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}

	if f.CollectionId != 0 {
		collection, lookupErr := service.AllService.AddressBookService.CollectionInfoByIdChecked(f.CollectionId)
		if lookupErr != nil {
			if service.OrganizationsFeatureEnabled() {
				response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
				return
			}
			collection = nil
		}
		if collection == nil || collection.UserId != f.UserId {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
	}

	pl := int64(len(f.PeerIds))
	if pl == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if err := admin.CheckBatchIDs(len(f.PeerIds)); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	peers, err := service.AllService.PeerService.ListChecked(1, uint(pl), func(tx *gorm.DB) {
		tx.Where("row_id in ?", f.PeerIds)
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
	skipped := 0
	flagOn := service.OrganizationsFeatureEnabled()
	candidates := make([]*model.AddressBook, 0, len(peers.Peers))
	for _, peer := range peers.Peers {
		ab := service.AllService.AddressBookService.FromPeer(peer)
		ab.Tags = tags
		ab.CollectionId = f.CollectionId
		ab.UserId = f.UserId
		ex, lookupErr := service.AllService.AddressBookService.InfoByUserIdAndIdAndCidChecked(f.UserId, ab.Id, ab.CollectionId)
		if lookupErr != nil {
			if flagOn {
				response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
				return
			}
			ex = nil
		}
		if ex != nil && ex.RowId != 0 {
			skipped++
			continue
		}
		candidates = append(candidates, ab)
	}
	if err := service.AllService.LicenseService.CheckQuotaAdditional(model.LicenseQuotaAddressBookEntries, uint64(len(candidates))); err != nil {
		response.FailEntitlementOrInternal(c, err)
		return
	}
	created, failed := 0, 0
	if flagOn {
		if err := service.AllService.AddressBookService.CreateBatch(candidates); err != nil {
			respondAdminAddressBookCreateError(c, err)
			return
		}
		created = len(candidates)
	} else {
		for _, ab := range candidates {
			if err := service.AllService.AddressBookService.Create(ab); err != nil {
				if response.FailEntitlement(c, err) {
					return
				}
				if errors.Is(err, service.ErrAddressBookEntryExists) {
					failed++
					continue
				}
				failed++
			} else {
				created++
			}
		}
	}
	response.Success(c, gin.H{"created": created, "skipped": skipped, "failed": failed})
}
