package service

import (
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
	"strings"
)

type AddressBookService struct {
}

func (s *AddressBookService) InfoByUserIdAndId(userid uint, id string) *model.AddressBook {
	p := &model.AddressBook{}
	DB.Where("user_id = ? and id = ?", userid, id).First(p)
	return p
}

func (s *AddressBookService) InfoByUserIdAndIdAndCid(userid uint, id string, cid uint) *model.AddressBook {
	p := &model.AddressBook{}
	DB.Where("user_id = ? and id = ? and collection_id = ?", userid, id, cid).First(p)
	return p
}
func (s *AddressBookService) InfoByRowId(id uint) *model.AddressBook {
	p := &model.AddressBook{}
	DB.Where("row_id = ?", id).First(p)
	return p
}

// InfoByRowIdInScope loads an address-book row only when its owner belongs to
// scope; foreign and absent rows return the same empty struct.
func (s *AddressBookService) InfoByRowIdInScope(scope Scope, id uint) *model.AddressBook {
	p := &model.AddressBook{}
	tx, err := personalScopeQuery(DB.Model(&model.AddressBook{}), scope, "user_id")
	if err != nil {
		return p
	}
	tx.Where("row_id = ?", id).First(p)
	return p
}

// AddAddressBook stores a peer entry under its (user_id, collection_id, id)
// identity.
//
// The address book is a map keyed by peer id in the stock client: a pull keeps
// the last duplicate per id (ab_model.dart) and the client's own add path skips
// an id it already knows. A repeated add therefore means a stale cache or two
// devices racing, not a second contact: this path upserts instead of appending
// a shadow row, and the unique index is the hard guarantee. A blank credential
// keeps the stored secret, matching the update paths; the stock client
// deliberately omits the credential it is not setting.
func (s *AddressBookService) AddAddressBook(u *model.AddressBook) error {
	if u == nil {
		return gorm.ErrInvalidData
	}
	if organizationsFeatureEnabled() {
		scope, err := ownerValidationScope(DB, u.UserId)
		if err != nil {
			return err
		}
		if err := ValidatePeerOrganizationForOwner(DB, scope, u.UserId, u.Id, false); err != nil {
			return err
		}
	}
	return s.addAddressBook(u)
}

// AddAddressBookInScope stores one peer entry after enforcing scope and
// cross-organization peer consistency while organizations are enabled.
func (s *AddressBookService) AddAddressBookInScope(scope Scope, u *model.AddressBook) error {
	if u == nil {
		return gorm.ErrInvalidData
	}
	if organizationsFeatureEnabled() {
		if err := ValidatePeerOrganizationForOwner(DB, scope, u.UserId, u.Id, false); err != nil {
			return err
		}
	}
	return s.addAddressBook(u)
}

func (s *AddressBookService) addAddressBook(u *model.AddressBook) error {
	stored, err := encryptedAddressBook(u)
	if err != nil {
		return err
	}
	// The identity selects the row; a client-supplied row id must not.
	stored.RowId = 0
	updates := make(clause.Set, 0, 14)
	for _, column := range []string{
		"username", "hostname", "alias", "platform", "tags", "force_always_relay",
		"rdp_port", "rdp_username", "online", "login_name", "same_server", "updated_at",
	} {
		updates = append(updates, addressBookExcluded(column))
	}
	if stored.Password != "" {
		updates = append(updates, addressBookExcluded("password"))
	}
	if stored.Hash != "" {
		updates = append(updates, addressBookExcluded("hash"))
	}
	// An update of an existing identity adds no row, so only a first insert
	// consumes the entry quota; the count, check and write share one guarded
	// transaction.
	return withGlobalQuotaMutation(DB, func(tx *gorm.DB, ent Entitlements) error {
		var existing int64
		if err := tx.Model(&model.AddressBook{}).
			Where("user_id = ? AND collection_id = ? AND id = ?", stored.UserId, stored.CollectionId, stored.Id).
			Count(&existing).Error; err != nil {
			return errors.New("failed to save address book entry")
		}
		var additional uint64
		if existing == 0 {
			additional = 1
		}
		if err := checkQuotaAdditionalForDB(ent, tx, model.LicenseQuotaAddressBookEntries, additional); err != nil {
			return err
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "collection_id"}, {Name: "id"}},
			DoUpdates: updates,
		}).Create(stored).Error; err != nil {
			return errors.New("failed to save address book entry")
		}
		// Read back the persisted row: on a conflict the insert-attempt values
		// (a zero id on MySQL, the attempt timestamp) are not the stored ones.
		var persisted model.AddressBook
		if err := tx.Select("row_id", "created_at", "updated_at").
			Where("user_id = ? AND collection_id = ? AND id = ?", stored.UserId, stored.CollectionId, stored.Id).
			First(&persisted).Error; err != nil {
			return errors.New("failed to save address book entry")
		}
		u.RowId, u.TimeModel = persisted.RowId, persisted.TimeModel
		return nil
	})
}

// addressBookExcluded assigns the value the INSERT would have stored, which is
// the portable "excluded" row of an ON CONFLICT ... DO UPDATE.
func addressBookExcluded(column string) clause.Assignment {
	return clause.Assignment{
		Column: clause.Column{Name: column},
		Value:  clause.Column{Table: "excluded", Name: column},
	}
}

// ListChecked distinguishes database errors from an empty directory.
func (s *AddressBookService) ListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.AddressBookList, error) {
	return s.listChecked(GlobalScope(), page, pageSize, where)
}

// ListInScope pages address-book rows whose owner belongs to scope.
func (s *AddressBookService) ListInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.AddressBookList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.listChecked(scope, page, pageSize, where)
}

func (s *AddressBookService) listChecked(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.AddressBookList, error) {
	res := &model.AddressBookList{AddressBooks: []*model.AddressBook{}}
	res.SetRequest(page, pageSize)
	tx, err := personalScopeQuery(DB.Model(&model.AddressBook{}), scope, "user_id")
	if err != nil {
		return nil, err
	}
	tx = excludeForeignPeerEntries(tx, scope)
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.AddressBooks).Error; err != nil {
		return res, err
	}
	return res, nil
}

// AllowedPeerIdsForUser returns the requested device ids present in the
// user's own address-book rows, in request order without duplicates. A blank
// user owns no rows, so a caller without an authenticated account gets none.
// It is the single address-book ownership rule for peer lookups.
func (s *AddressBookService) AllowedPeerIdsForUser(userId uint, requestedIds []string) ([]string, error) {
	return s.allowedPeerIdsForUser(GlobalScope(), userId, requestedIds)
}

// AllowedPeerIdsForUserInScope applies the owner organization predicate for
// personal address-book rows in addition to the actor ownership rule.
func (s *AddressBookService) AllowedPeerIdsForUserInScope(scope Scope, userId uint, requestedIds []string) ([]string, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.allowedPeerIdsForUser(scope, userId, requestedIds)
}

func (s *AddressBookService) allowedPeerIdsForUser(scope Scope, userId uint, requestedIds []string) ([]string, error) {
	allowed := make([]string, 0, len(requestedIds))
	if userId == 0 || len(requestedIds) == 0 {
		return allowed, nil
	}
	var owned []string
	tx, err := personalScopeQuery(DB.Model(&model.AddressBook{}), scope, "user_id")
	if err != nil {
		return nil, err
	}
	tx = excludeForeignPeerEntries(tx, scope)
	if err := tx.
		Distinct().
		Where("user_id = ? AND id IN (?)", userId, requestedIds).
		Pluck("id", &owned).Error; err != nil {
		return nil, err
	}
	ownedSet := make(map[string]struct{}, len(owned))
	for _, id := range owned {
		ownedSet[id] = struct{}{}
	}
	added := make(map[string]struct{}, len(ownedSet))
	for _, id := range requestedIds {
		if _, ok := ownedSet[id]; !ok {
			continue
		}
		if _, ok := added[id]; ok {
			continue
		}
		added[id] = struct{}{}
		allowed = append(allowed, id)
	}
	return allowed, nil
}

// Native peer pages keep the historical 1000-entry response cap as both the
// default and the maximum.
const (
	addressBookPeersDefaultPageSize uint = 1000
	addressBookPeersMaxPageSize     uint = 1000
)

// ListPeersChecked pages a native address book for the peers protocol. It
// keeps the historical 1000-entry default and cap, and orders the page by
// primary key so walking an unchanged book delivers every entry exactly once.
func (s *AddressBookService) ListPeersChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.AddressBookList, error) {
	return s.listPeersChecked(GlobalScope(), page, pageSize, where)
}

// ListPeersInScope pages native address-book peers after applying the owner
// organization predicate to personal-table ownership.
func (s *AddressBookService) ListPeersInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.AddressBookList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.listPeersChecked(scope, page, pageSize, where)
}

func (s *AddressBookService) listPeersChecked(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.AddressBookList, error) {
	res := &model.AddressBookList{AddressBooks: []*model.AddressBook{}}
	if page == 0 {
		page = 1
	}
	if pageSize == 0 {
		pageSize = addressBookPeersDefaultPageSize
	}
	if pageSize > addressBookPeersMaxPageSize {
		pageSize = addressBookPeersMaxPageSize
	}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx, err := personalScopeQuery(DB.Model(&model.AddressBook{}), scope, "user_id")
	if err != nil {
		return nil, err
	}
	tx = excludeForeignPeerEntries(tx, scope)
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	// A page past the end is empty by definition. Returning it before the
	// query also keeps an absurd page from overflowing Paginate's uint offset.
	lastPage := (uint64(res.Total) + uint64(pageSize) - 1) / uint64(pageSize)
	if uint64(page) > lastPage {
		return res, nil
	}
	if err := tx.Order("row_id ASC").Scopes(Paginate(page, pageSize)).Find(&res.AddressBooks).Error; err != nil {
		return res, err
	}
	return res, nil
}

// EntriesByIDsInScope loads every distinct address-book peer id for one owner
// and collection inside scope, returning gorm.ErrRecordNotFound when any id is
// missing or foreign so a flag-on delete batch changes nothing.
func (s *AddressBookService) EntriesByIDsInScope(scope Scope, userId, cid uint, ids []string) ([]*model.AddressBook, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return []*model.AddressBook{}, nil
	}
	tx, err := personalScopeQuery(DB.Model(&model.AddressBook{}), scope, "user_id")
	if err != nil {
		return nil, err
	}
	var rows []*model.AddressBook
	if err := tx.Where("user_id = ? AND collection_id = ? AND id IN (?)", userId, cid, unique).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) != len(unique) {
		return nil, gorm.ErrRecordNotFound
	}
	return rows, nil
}

// MarkDeletedPeerDevices sets the computed Deleted marker on entries whose
// device Id has a gone registration and no matched registration. It is
// response-only and never writes; a lookup error leaves the entries unchanged.
func (s *AddressBookService) MarkDeletedPeerDevices(entries []*model.AddressBook) error {
	return s.MarkDeletedPeerDevicesInScope(GlobalScope(), entries)
}

// MarkDeletedPeerDevicesInScope computes the deleted marker from peer rows in
// scope so a foreign organization's peer state cannot affect an entry.
func (s *AddressBookService) MarkDeletedPeerDevicesInScope(scope Scope, entries []*model.AddressBook) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	ids := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry == nil || entry.Id == "" {
			continue
		}
		if _, ok := seen[entry.Id]; ok {
			continue
		}
		seen[entry.Id] = struct{}{}
		ids = append(ids, entry.Id)
	}
	deleted, err := (&PeerService{}).DeletedPeerIdsInScope(scope, ids)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry != nil {
			entry.Deleted = deleted[entry.Id]
		}
	}
	return nil
}

// FromPeer converts one peer row into a new address-book entry.
func (s *AddressBookService) FromPeer(peer *model.Peer) (a *model.AddressBook) {
	a = &model.AddressBook{}
	a.Id = peer.Id
	a.Username = peer.Username
	a.Hostname = peer.Hostname
	a.UserId = peer.UserId
	a.Platform = s.PlatformFromOs(peer.Os)
	return a
}

// Create inserts one address-book entry under the address_book_entries quota.
func (s *AddressBookService) Create(u *model.AddressBook) error {
	if u == nil {
		return gorm.ErrInvalidData
	}
	if organizationsFeatureEnabled() {
		scope, err := ownerValidationScope(DB, u.UserId)
		if err != nil {
			return err
		}
		if err := ValidatePeerOrganizationForOwner(DB, scope, u.UserId, u.Id, false); err != nil {
			return err
		}
	}
	return s.create(u)
}

// CreateInScope inserts one address-book entry after enforcing the actor scope
// and the flag-on peer organization invariant.
func (s *AddressBookService) CreateInScope(scope Scope, u *model.AddressBook) error {
	if u == nil {
		return gorm.ErrInvalidData
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if organizationsFeatureEnabled() {
		if err := ValidatePeerOrganizationForOwner(DB, scope, u.UserId, u.Id, false); err != nil {
			return err
		}
	}
	return s.create(u)
}

func (s *AddressBookService) create(u *model.AddressBook) error {
	stored, err := encryptedAddressBook(u)
	if err != nil {
		return err
	}
	return withGlobalQuotaMutation(DB, func(tx *gorm.DB, ent Entitlements) error {
		if err := checkQuotaAdditionalForDB(ent, tx, model.LicenseQuotaAddressBookEntries, 1); err != nil {
			return err
		}
		if err := tx.Create(stored).Error; err != nil {
			return errors.New("failed to create address book entry")
		}
		u.RowId = stored.RowId
		u.TimeModel = stored.TimeModel
		return nil
	})
}

type preparedAddressBook struct {
	original *model.AddressBook
	stored   *model.AddressBook
}

// CreateBatch inserts a batch of new address-book entries in one guarded
// transaction. The whole batch is quota-checked before the first insert, so an
// over-quota batch is rejected without partial rows. Entries whose credentials
// cannot be encrypted are counted as failed and skipped; a database error rolls
// the whole transaction back.
func (s *AddressBookService) CreateBatch(entries []*model.AddressBook) (created, failed int, err error) {
	if organizationsFeatureEnabled() {
		for _, entry := range entries {
			if entry == nil {
				continue
			}
			scope, err := ownerValidationScope(DB, entry.UserId)
			if err != nil {
				return 0, 0, err
			}
			if err := ValidatePeerOrganizationForOwner(DB, scope, entry.UserId, entry.Id, false); err != nil {
				return 0, 0, err
			}
		}
	}
	return s.createBatch(entries)
}

// CreateBatchInScope validates every referenced owner and peer before creating
// any row, so a flag-on mixed or foreign batch changes nothing.
func (s *AddressBookService) CreateBatchInScope(scope Scope, entries []*model.AddressBook) (created, failed int, err error) {
	if err := scope.Validate(); err != nil {
		return 0, 0, err
	}
	if organizationsFeatureEnabled() {
		for _, entry := range entries {
			if entry == nil {
				continue
			}
			if err := ValidatePeerOrganizationForOwner(DB, scope, entry.UserId, entry.Id, false); err != nil {
				return 0, 0, err
			}
		}
	}
	return s.createBatch(entries)
}

func (s *AddressBookService) createBatch(entries []*model.AddressBook) (created, failed int, err error) {
	prepared := make([]preparedAddressBook, 0, len(entries))
	for _, entry := range entries {
		stored, encryptErr := encryptedAddressBook(entry)
		if encryptErr != nil {
			failed++
			continue
		}
		prepared = append(prepared, preparedAddressBook{original: entry, stored: stored})
	}
	if len(prepared) == 0 {
		return 0, failed, nil
	}
	err = withGlobalQuotaMutation(DB, func(tx *gorm.DB, ent Entitlements) error {
		if err := checkQuotaAdditionalForDB(ent, tx, model.LicenseQuotaAddressBookEntries, uint64(len(prepared))); err != nil {
			return err
		}
		for i := range prepared {
			if err := tx.Create(prepared[i].stored).Error; err != nil {
				return errors.New("failed to create address book entry")
			}
		}
		for i := range prepared {
			prepared[i].original.RowId = prepared[i].stored.RowId
			prepared[i].original.TimeModel = prepared[i].stored.TimeModel
		}
		return nil
	})
	if err != nil {
		return 0, failed, err
	}
	return len(prepared), failed, nil
}

// encryptedAddressBook copies the write input; only ciphertext reaches GORM.
// Read models retain their stored representation, and protocol responses
// explicitly decrypt only the credential they are authorized to return.
func encryptedAddressBook(u *model.AddressBook) (*model.AddressBook, error) {
	if u == nil {
		return nil, gorm.ErrInvalidData
	}
	stored := *u
	var err error
	stored.Password, err = utils.EncryptSecretValue(u.Password)
	if err != nil {
		return nil, err
	}
	stored.Hash, err = utils.EncryptSecretValue(u.Hash)
	if err != nil {
		return nil, err
	}
	return &stored, nil
}
func (s *AddressBookService) Delete(u *model.AddressBook) error {
	return DB.Delete(u).Error
}

// DeleteInScope deletes one address-book row only when it belongs to scope.
func (s *AddressBookService) DeleteInScope(scope Scope, u *model.AddressBook) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if u == nil || u.RowId == 0 {
		return gorm.ErrInvalidData
	}
	tx, err := personalScopeQuery(DB.Model(&model.AddressBook{}), scope, "user_id")
	if err != nil {
		return err
	}
	var count int64
	if err := tx.Where("row_id = ?", u.RowId).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return gorm.ErrRecordNotFound
	}
	return DB.Delete(u).Error
}

// UpdateByMapInScope applies a metadata update only when both the row and its
// owner belong to scope.
func (s *AddressBookService) UpdateByMapInScope(scope Scope, u *model.AddressBook, data map[string]interface{}) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if u == nil || u.RowId == 0 {
		return gorm.ErrInvalidData
	}
	tx, err := personalScopeQuery(DB.Model(&model.AddressBook{}), scope, "user_id")
	if err != nil {
		return err
	}
	var count int64
	if err := tx.Where("row_id = ?", u.RowId).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return gorm.ErrRecordNotFound
	}
	if organizationsFeatureEnabled() {
		if err := ValidatePeerOrganizationForOwner(DB, scope, u.UserId, u.Id, false); err != nil {
			return err
		}
	}
	return s.UpdateByMap(u, data)
}

// UpdateByMap
func (s *AddressBookService) UpdateByMap(u *model.AddressBook, data map[string]interface{}) error {
	if u == nil || u.RowId == 0 {
		return gorm.ErrInvalidData
	}
	if organizationsFeatureEnabled() && u.UserId > 0 && u.Id != "" {
		scope, err := ownerValidationScope(DB, u.UserId)
		if err != nil {
			return err
		}
		if err := ValidatePeerOrganizationForOwner(DB, scope, u.UserId, u.Id, false); err != nil {
			return err
		}
	}
	updates := make(map[string]interface{}, len(data))
	for key, value := range data {
		switch key {
		case "password", "hash":
			plain, ok := value.(string)
			if !ok {
				return gorm.ErrInvalidData
			}
			encrypted, err := utils.EncryptSecretValue(plain)
			if err != nil {
				return err
			}
			updates[key] = encrypted
		case "username", "hostname", "platform", "alias":
			text, ok := value.(string)
			if !ok {
				return gorm.ErrInvalidData
			}
			updates[key] = text
		case "tags":
			encoded, ok := value.([]byte)
			if !ok {
				return gorm.ErrInvalidData
			}
			updates[key] = encoded
		default:
			return gorm.ErrInvalidData
		}
	}
	if err := DB.Model(u).Where("id = ? AND user_id = ? AND collection_id = ?", u.Id, u.UserId, u.CollectionId).Updates(updates).Error; err != nil {
		return errors.New("failed to update address book entry")
	}
	return nil
}

// UpdateAll
func (s *AddressBookService) UpdateAll(u *model.AddressBook) error {
	if u != nil && organizationsFeatureEnabled() && u.UserId > 0 && u.Id != "" {
		scope, err := ownerValidationScope(DB, u.UserId)
		if err != nil {
			return err
		}
		if err := ValidatePeerOrganizationForOwner(DB, scope, u.UserId, u.Id, false); err != nil {
			return err
		}
	}
	return s.updateAll(u, 0)
}

// UpdateAllInScope validates the target peer organization against the actor
// scope before applying an administrative full-row update.
func (s *AddressBookService) UpdateAllInScope(scope Scope, u *model.AddressBook) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if u != nil && organizationsFeatureEnabled() && u.UserId > 0 && u.Id != "" {
		if err := ValidatePeerOrganizationForOwner(DB, scope, u.UserId, u.Id, false); err != nil {
			return err
		}
	}
	return s.updateAll(u, 0)
}

// UpdateOwned preserves the owner check at the locked write boundary.
func (s *AddressBookService) UpdateOwned(u *model.AddressBook, owner uint) error {
	if owner == 0 || u == nil || u.UserId != owner {
		return gorm.ErrInvalidData
	}
	if organizationsFeatureEnabled() {
		scope, err := ownerValidationScope(DB, owner)
		if err != nil {
			return err
		}
		if err := ValidatePeerOrganizationForOwner(DB, scope, owner, u.Id, false); err != nil {
			return err
		}
	}
	return s.updateAll(u, owner)
}

// UpdateOwnedInScope preserves the owner check and enforces the actor scope and
// peer organization consistency at the write boundary.
func (s *AddressBookService) UpdateOwnedInScope(scope Scope, u *model.AddressBook, owner uint) error {
	if owner == 0 || u == nil || u.UserId != owner {
		return gorm.ErrInvalidData
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if organizationsFeatureEnabled() {
		if err := ValidatePeerOrganizationForOwner(DB, scope, owner, u.Id, false); err != nil {
			return err
		}
	}
	return s.updateAll(u, owner)
}

func (s *AddressBookService) updateAll(u *model.AddressBook, owner uint) error {
	if u == nil || u.RowId == 0 {
		return gorm.ErrInvalidData
	}
	stored, err := encryptedAddressBook(u)
	if err != nil {
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var existing model.AddressBook
		query := tx.Select("row_id", "id", "user_id", "collection_id").Clauses(clause.Locking{Strength: "UPDATE"})
		if owner != 0 {
			query = query.Where("user_id = ?", owner)
		}
		if err := query.First(&existing, "row_id = ?", u.RowId).Error; err != nil {
			return errors.New("failed to find address book entry")
		}
		// Blank fields preserve credentials only within the original identity.
		// Moving a contact or changing its device ID must not transfer a secret.
		omit := []string{"created_at"}
		if existing.Id == u.Id && existing.UserId == u.UserId && existing.CollectionId == u.CollectionId {
			if u.Password == "" {
				omit = append(omit, "password")
			}
			if u.Hash == "" {
				omit = append(omit, "hash")
			}
		}
		if err := tx.Model(stored).Select("*").Omit(omit...).Updates(stored).Error; err != nil {
			return errors.New("failed to update address book entry")
		}
		return nil
	})
}

// ShareByWebClient
func (s *AddressBookService) ShareByWebClient(m *model.ShareRecord) error {
	if m == nil || !model.ValidShareDuration(m.Expire) {
		return errors.New("invalid share duration")
	}
	if organizationsFeatureEnabled() {
		scope, err := ownerValidationScope(DB, m.UserId)
		if err != nil {
			return err
		}
		return s.shareByWebClientInScope(scope, m)
	}
	return s.createWebClientShare(m)
}

// ShareByWebClientInScope enforces the actor scope and the flag-on owner/peer
// organization invariant before creating a share token.
func (s *AddressBookService) ShareByWebClientInScope(scope Scope, m *model.ShareRecord) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if m == nil || !model.ValidShareDuration(m.Expire) {
		return errors.New("invalid share duration")
	}
	if organizationsFeatureEnabled() {
		if err := ValidatePeerOrganizationForOwner(DB, scope, m.UserId, m.PeerId, true); err != nil {
			return err
		}
	}
	return s.createWebClientShare(m)
}

func (s *AddressBookService) shareByWebClientInScope(scope Scope, m *model.ShareRecord) error {
	if organizationsFeatureEnabled() {
		if err := ValidatePeerOrganizationForOwner(DB, scope, m.UserId, m.PeerId, true); err != nil {
			return err
		}
	}
	return s.createWebClientShare(m)
}

func (s *AddressBookService) createWebClientShare(m *model.ShareRecord) error {
	record := *m
	record.ShareToken = uuid.New().String()
	if err := (&ShareRecordService{}).Create(&record); err != nil {
		return err
	}
	*m = record
	return nil
}

// SharedPeer
func (s *AddressBookService) SharedPeer(shareToken string) *model.ShareRecord {
	m := &model.ShareRecord{}
	if err := DB.Where("share_token = ?", shareToken).First(m).Error; err != nil {
		return nil
	}
	if organizationsFeatureEnabled() {
		if _, err := s.ValidateSharedPeerOrganization(m); err != nil {
			return nil
		}
	}
	return m
}

// PlatformFromOs
func (s *AddressBookService) PlatformFromOs(os string) string {
	if strings.Contains(os, "Android") || strings.Contains(os, "android") {
		return "Android"
	}
	if strings.Contains(os, "Windows") || strings.Contains(os, "windows") {
		return "Windows"
	}
	if strings.Contains(os, "Linux") || strings.Contains(os, "linux") {
		return "Linux"
	}
	if strings.Contains(os, "mac") || strings.Contains(os, "Mac") {
		return "Mac OS"
	}
	return ""
}

// ListByUserIdAndCollectionId pages one user's collection and reports query
// errors so callers do not present a failed load as an empty book.
func (s *AddressBookService) ListByUserIdAndCollectionId(userId, cid, page, pageSize uint) (*model.AddressBookList, error) {
	return s.ListChecked(page, pageSize, func(tx *gorm.DB) {
		tx.Where("user_id = ? and collection_id = ?", userId, cid)
	})
}

// ListCollectionChecked distinguishes database errors from an empty directory.
func (s *AddressBookService) ListCollectionChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.AddressBookCollectionList, error) {
	return s.listCollectionChecked(GlobalScope(), page, pageSize, where)
}

// ListCollectionInScope pages collections whose owner belongs to scope.
func (s *AddressBookService) ListCollectionInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.AddressBookCollectionList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.listCollectionChecked(scope, page, pageSize, where)
}

func (s *AddressBookService) listCollectionChecked(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.AddressBookCollectionList, error) {
	res := &model.AddressBookCollectionList{AddressBookCollection: []*model.AddressBookCollection{}}
	res.SetRequest(page, pageSize)
	tx, err := personalScopeQuery(DB.Model(&model.AddressBookCollection{}), scope, "user_id")
	if err != nil {
		return nil, err
	}
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.AddressBookCollection).Error; err != nil {
		return res, err
	}
	return res, nil
}

// ListCollectionByIdsChecked loads collections by primary key and reports
// database failures.
func (s *AddressBookService) ListCollectionByIdsChecked(ids []uint) ([]*model.AddressBookCollection, error) {
	return s.listCollectionByIds(GlobalScope(), ids)
}

// ListCollectionByIdsInScope loads collections whose owner user belongs to
// scope; foreign and org=0 collections are excluded.
func (s *AddressBookService) ListCollectionByIdsInScope(scope Scope, ids []uint) ([]*model.AddressBookCollection, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.listCollectionByIds(scope, ids)
}

func (s *AddressBookService) listCollectionByIds(scope Scope, ids []uint) ([]*model.AddressBookCollection, error) {
	var res []*model.AddressBookCollection
	tx, err := personalScopeQuery(DB.Model(&model.AddressBookCollection{}), scope, "user_id")
	if err != nil {
		return nil, err
	}
	if err := tx.Where("id in ?", ids).Find(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// ListCollectionByUserIdChecked pages one user's collections and reports
// database failures.
func (s *AddressBookService) ListCollectionByUserIdChecked(userId uint) (*model.AddressBookCollectionList, error) {
	return s.listCollectionByUserId(GlobalScope(), userId)
}

// ListCollectionByUserIdInScope pages one user's collections only when the
// owner belongs to scope.
func (s *AddressBookService) ListCollectionByUserIdInScope(scope Scope, userId uint) (*model.AddressBookCollectionList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.listCollectionByUserId(scope, userId)
}

func (s *AddressBookService) listCollectionByUserId(scope Scope, userId uint) (*model.AddressBookCollectionList, error) {
	return s.listCollectionChecked(scope, 1, 100, func(tx *gorm.DB) {
		tx.Where("user_id = ?", userId)
	})
}
func (s *AddressBookService) CollectionInfoById(id uint) *model.AddressBookCollection {
	p := &model.AddressBookCollection{}
	DB.Where("id = ?", id).First(p)
	return p
}

// CollectionReadRulesChecked returns the personal and group read rules that
// apply to a user and reports database failures.
func (s *AddressBookService) CollectionReadRulesChecked(user *model.User) ([]*model.AddressBookCollectionRule, error) {
	if organizationsFeatureEnabled() {
		scope, err := derivedScopeForActor(user)
		if err != nil {
			if errors.Is(err, ErrOrgContextDenied) || errors.Is(err, ErrOrgScopeRequired) ||
				errors.Is(err, ErrOrganizationDisabled) || errors.Is(err, ErrScopeInvalid) {
				return []*model.AddressBookCollectionRule{}, nil
			}
			return nil, err
		}
		return s.collectionReadRules(scope, user)
	}
	return s.collectionReadRules(GlobalScope(), user)
}

// CollectionReadRulesInScope returns only read rules whose collection owner
// and grantee belong to the actor's organization; cross-organization and
// organization-0 rules are inert.
func (s *AddressBookService) CollectionReadRulesInScope(scope Scope, user *model.User) ([]*model.AddressBookCollectionRule, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.collectionReadRules(scope, user)
}

func (s *AddressBookService) collectionReadRules(scope Scope, user *model.User) ([]*model.AddressBookCollectionRule, error) {
	if user == nil {
		if scope.Global {
			return nil, gorm.ErrInvalidData
		}
		return []*model.AddressBookCollectionRule{}, nil
	}
	var personalRules []*model.AddressBookCollectionRule
	if err := DB.Model(&model.AddressBookCollectionRule{}).
		Where("type = ? and to_id = ? and rule > 0", model.ShareAddressBookRuleTypePersonal, user.Id).
		Find(&personalRules).Error; err != nil {
		return nil, err
	}
	var groupRules []*model.AddressBookCollectionRule
	if err := DB.Model(&model.AddressBookCollectionRule{}).
		Where("type = ? and to_id = ? and rule > 0", model.ShareAddressBookRuleTypeGroup, user.GroupId).
		Find(&groupRules).Error; err != nil {
		return nil, err
	}
	res := make([]*model.AddressBookCollectionRule, 0, len(personalRules)+len(groupRules))
	res = append(res, personalRules...)
	res = append(res, groupRules...)
	if scope.Global {
		return res, nil
	}
	if user.OrganizationId != scope.OrgId || isGlobalStaffRole(effectiveUserRole(user)) {
		return []*model.AddressBookCollectionRule{}, nil
	}
	return s.filterScopedCollectionRules(scope, res)
}

func (s *AddressBookService) filterScopedCollectionRules(scope Scope, rules []*model.AddressBookCollectionRule) ([]*model.AddressBookCollectionRule, error) {
	res := make([]*model.AddressBookCollectionRule, 0, len(rules))
	if len(rules) == 0 {
		return res, nil
	}
	collectionIDs := make([]uint, 0, len(rules))
	groupIDs := make([]uint, 0, len(rules))
	seenCollection := map[uint]struct{}{}
	seenGroup := map[uint]struct{}{}
	for _, rule := range rules {
		if rule == nil {
			continue
		}
		if _, ok := seenCollection[rule.CollectionId]; !ok {
			seenCollection[rule.CollectionId] = struct{}{}
			collectionIDs = append(collectionIDs, rule.CollectionId)
		}
		if rule.Type == model.ShareAddressBookRuleTypeGroup {
			if _, ok := seenGroup[rule.ToId]; !ok {
				seenGroup[rule.ToId] = struct{}{}
				groupIDs = append(groupIDs, rule.ToId)
			}
		}
	}
	collections, err := s.listCollectionByIds(scope, collectionIDs)
	if err != nil {
		return nil, err
	}
	collectionOwners := make(map[uint]uint, len(collections))
	for _, collection := range collections {
		if collection != nil {
			collectionOwners[collection.Id] = collection.UserId
		}
	}
	allowedGroups := make(map[uint]struct{}, len(groupIDs))
	if len(groupIDs) > 0 {
		var groups []model.Group
		if err := DB.Where("id IN (?) AND organization_id = ?", groupIDs, scope.OrgId).
			Find(&groups).Error; err != nil {
			return nil, err
		}
		for _, group := range groups {
			allowedGroups[group.Id] = struct{}{}
		}
	}
	for _, rule := range rules {
		if rule == nil {
			continue
		}
		ownerID, ok := collectionOwners[rule.CollectionId]
		if !ok || ownerID != rule.UserId {
			continue
		}
		if rule.Type == model.ShareAddressBookRuleTypeGroup {
			if _, ok := allowedGroups[rule.ToId]; !ok {
				continue
			}
		}
		res = append(res, rule)
	}
	return res, nil
}

func (s *AddressBookService) UserMaxRule(user *model.User, uid, cid uint) int {
	if organizationsFeatureEnabled() {
		scope, err := derivedScopeForActor(user)
		if err != nil {
			return 0
		}
		return s.userMaxRule(scope, user, uid, cid)
	}
	return s.userMaxRule(GlobalScope(), user, uid, cid)
}

// UserMaxRuleInScope evaluates a user's read/write/full-control rule inside
// scope; cross-organization and organization-0 collections or rules are inert.
func (s *AddressBookService) UserMaxRuleInScope(scope Scope, user *model.User, uid, cid uint) int {
	if err := scope.Validate(); err != nil {
		return 0
	}
	return s.userMaxRule(scope, user, uid, cid)
}

func (s *AddressBookService) userMaxRule(scope Scope, user *model.User, uid, cid uint) int {
	if user == nil {
		return 0
	}
	if scope.Global {
		if user.Id == uid {
			return model.ShareAddressBookRuleRuleFullControl
		}
		max := 0
		personalRules := &model.AddressBookCollectionRule{}
		tx := DB.Model(personalRules)
		tx.Where("type = ? and collection_id = ? and to_id = ?", model.ShareAddressBookRuleTypePersonal, cid, user.Id).First(&personalRules)
		if personalRules.Id != 0 {
			max = personalRules.Rule
			if max == model.ShareAddressBookRuleRuleFullControl {
				return max
			}
		}
		groupRules := &model.AddressBookCollectionRule{}
		tx2 := DB.Model(groupRules)
		tx2.Where("type = ? and collection_id = ? and to_id = ?", model.ShareAddressBookRuleTypeGroup, cid, user.GroupId).First(&groupRules)
		if groupRules.Id != 0 {
			if groupRules.Rule > max {
				max = groupRules.Rule
			}
			if max == model.ShareAddressBookRuleRuleFullControl {
				return max
			}
		}
		return max
	}
	if user.OrganizationId != scope.OrgId || isGlobalStaffRole(effectiveUserRole(user)) {
		return 0
	}
	if cid == 0 {
		if user.Id == uid {
			return model.ShareAddressBookRuleRuleFullControl
		}
		return 0
	}
	var collection model.AddressBookCollection
	if err := DB.Where("id = ? AND user_id = ?", cid, uid).First(&collection).Error; err != nil {
		return 0
	}
	owner, err := loadUserInScope(DB, scope, uid)
	if err != nil || owner.OrganizationId != scope.OrgId || isGlobalStaffRole(effectiveUserRole(owner)) {
		return 0
	}
	if user.Id == uid {
		return model.ShareAddressBookRuleRuleFullControl
	}
	max := 0
	personalRules := &model.AddressBookCollectionRule{}
	if err := DB.Model(personalRules).
		Where("type = ? and collection_id = ? and to_id = ? and user_id = ? and rule > 0",
			model.ShareAddressBookRuleTypePersonal, cid, user.Id, uid).
		First(&personalRules).Error; err == nil && personalRules.Id != 0 {
		max = personalRules.Rule
		if max == model.ShareAddressBookRuleRuleFullControl {
			return max
		}
	}
	if user.GroupId != 0 {
		var group model.Group
		if err := DB.Where("id = ? AND organization_id = ?", user.GroupId, scope.OrgId).First(&group).Error; err == nil {
			groupRules := &model.AddressBookCollectionRule{}
			if err := DB.Model(groupRules).
				Where("type = ? and collection_id = ? and to_id = ? and user_id = ? and rule > 0",
					model.ShareAddressBookRuleTypeGroup, cid, user.GroupId, uid).
				First(&groupRules).Error; err == nil && groupRules.Id != 0 {
				if groupRules.Rule > max {
					max = groupRules.Rule
				}
			}
		}
	}
	return max
}

func (s *AddressBookService) CheckUserReadPrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleRead
}
func (s *AddressBookService) CheckUserReadPrivilegeInScope(scope Scope, user *model.User, uid, cid uint) bool {
	return s.UserMaxRuleInScope(scope, user, uid, cid) >= model.ShareAddressBookRuleRuleRead
}
func (s *AddressBookService) CheckUserWritePrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleReadWrite
}
func (s *AddressBookService) CheckUserWritePrivilegeInScope(scope Scope, user *model.User, uid, cid uint) bool {
	return s.UserMaxRuleInScope(scope, user, uid, cid) >= model.ShareAddressBookRuleRuleReadWrite
}
func (s *AddressBookService) CheckUserFullControlPrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleFullControl
}
func (s *AddressBookService) CheckUserFullControlPrivilegeInScope(scope Scope, user *model.User, uid, cid uint) bool {
	return s.UserMaxRuleInScope(scope, user, uid, cid) >= model.ShareAddressBookRuleRuleFullControl
}

func (s *AddressBookService) CreateCollection(t *model.AddressBookCollection) error {
	if organizationsFeatureEnabled() {
		if t == nil || t.Id != 0 || t.UserId == 0 {
			return gorm.ErrInvalidData
		}
		scope, err := ownerValidationScope(DB, t.UserId)
		if err != nil {
			return err
		}
		if _, err := loadUserInScope(DB, scope, t.UserId); err != nil {
			return err
		}
	}
	return DB.Create(t).Error
}

func (s *AddressBookService) UpdateCollection(t *model.AddressBookCollection) error {
	if organizationsFeatureEnabled() {
		if t == nil || t.Id == 0 {
			return gorm.ErrInvalidData
		}
		var existing model.AddressBookCollection
		if err := DB.First(&existing, t.Id).Error; err != nil {
			return err
		}
		ownerID := t.UserId
		if ownerID == 0 {
			ownerID = existing.UserId
		}
		scope, err := ownerValidationScope(DB, ownerID)
		if err != nil {
			return err
		}
		if _, err := loadUserInScope(DB, scope, ownerID); err != nil {
			return err
		}
	}
	return DB.Model(t).Updates(t).Error
}

// CreateCollectionInScope validates that the owner belongs to scope before
// inserting a collection.
func (s *AddressBookService) CreateCollectionInScope(scope Scope, t *model.AddressBookCollection) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if t == nil || t.UserId == 0 {
		return gorm.ErrInvalidData
	}
	if _, err := loadUserInScope(DB, scope, t.UserId); err != nil {
		return err
	}
	return s.CreateCollection(t)
}

// UpdateCollectionInScope validates that the existing collection and its owner
// belong to scope before applying the update.
func (s *AddressBookService) UpdateCollectionInScope(scope Scope, t *model.AddressBookCollection) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if t == nil || t.Id == 0 {
		return gorm.ErrInvalidData
	}
	tx, err := personalScopeQuery(DB.Model(&model.AddressBookCollection{}), scope, "user_id")
	if err != nil {
		return err
	}
	var existing model.AddressBookCollection
	if err := tx.Where("id = ?", t.Id).First(&existing).Error; err != nil {
		return err
	}
	ownerID := t.UserId
	if ownerID == 0 {
		ownerID = existing.UserId
	}
	if _, err := loadUserInScope(DB, scope, ownerID); err != nil {
		return err
	}
	return s.UpdateCollection(t)
}

// DeleteCollectionInScope verifies the collection owner belongs to scope before
// cascading the delete.
func (s *AddressBookService) DeleteCollectionInScope(scope Scope, t *model.AddressBookCollection) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if t == nil || t.Id == 0 {
		return gorm.ErrInvalidData
	}
	tx, err := personalScopeQuery(DB.Model(&model.AddressBookCollection{}), scope, "user_id")
	if err != nil {
		return err
	}
	var count int64
	if err := tx.Where("id = ?", t.Id).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return gorm.ErrRecordNotFound
	}
	return s.DeleteCollection(t)
}

func (s *AddressBookService) DeleteCollection(t *model.AddressBookCollection) error {
	if t == nil || t.Id == 0 {
		return gorm.ErrInvalidData
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("collection_id = ?", t.Id).Delete(&model.AddressBookCollectionRule{}).Error; err != nil {
			return err
		}
		if err := tx.Where("collection_id = ?", t.Id).Delete(&model.AddressBook{}).Error; err != nil {
			return err
		}
		if err := tx.Where("collection_id = ?", t.Id).Delete(&model.Tag{}).Error; err != nil {
			return err
		}
		return tx.Delete(t).Error
	})
}

func (s *AddressBookService) RuleInfoById(u uint) *model.AddressBookCollectionRule {
	p := &model.AddressBookCollectionRule{}
	DB.Where("id = ?", u).First(p)
	return p
}
func (s *AddressBookService) RuleInfoByToIdAndCid(t int, toid, cid uint) *model.AddressBookCollectionRule {
	p := &model.AddressBookCollectionRule{}
	DB.Where("type = ? and to_id = ? and collection_id = ?", t, toid, cid).First(p)
	return p
}
func (s *AddressBookService) CreateRule(t *model.AddressBookCollectionRule) error {
	if organizationsFeatureEnabled() {
		if t == nil || t.UserId == 0 {
			return ErrRuleOrganizationInvalid
		}
		scope, err := ownerValidationScope(DB, t.UserId)
		if err != nil {
			return err
		}
		return s.CreateRuleInScope(scope, t)
	}
	return DB.Create(t).Error
}

// CreateRuleInScope enforces the flag-on same-organization sharing invariants
// and the actor scope before inserting a collection rule.
func (s *AddressBookService) CreateRuleInScope(scope Scope, t *model.AddressBookCollectionRule) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if organizationsFeatureEnabled() {
		if err := validateCollectionRuleForShare(DB, scope, t); err != nil {
			return err
		}
	}
	return DB.Create(t).Error
}

func (s *AddressBookService) ListRulesChecked(page, size uint, f func(tx *gorm.DB)) (*model.AddressBookCollectionRuleList, error) {
	return s.listRulesChecked(GlobalScope(), page, size, f)
}

// ListRulesInScope pages collection rules whose owner belongs to scope.
func (s *AddressBookService) ListRulesInScope(scope Scope, page, size uint, f func(tx *gorm.DB)) (*model.AddressBookCollectionRuleList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.listRulesChecked(scope, page, size, f)
}

func (s *AddressBookService) listRulesChecked(scope Scope, page, size uint, f func(tx *gorm.DB)) (*model.AddressBookCollectionRuleList, error) {
	res := &model.AddressBookCollectionRuleList{AddressBookCollectionRule: []*model.AddressBookCollectionRule{}}
	res.SetRequest(page, size)
	tx, err := personalScopeQuery(DB.Model(&model.AddressBookCollectionRule{}), scope, "user_id")
	if err != nil {
		return nil, err
	}
	if f != nil {
		f(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, size)).Find(&res.AddressBookCollectionRule).Error; err != nil {
		return res, err
	}
	return res, nil
}

func (s *AddressBookService) UpdateRule(t *model.AddressBookCollectionRule) error {
	if organizationsFeatureEnabled() {
		if t == nil || t.Id == 0 || t.UserId == 0 {
			return ErrRuleOrganizationInvalid
		}
		scope, err := ownerValidationScope(DB, t.UserId)
		if err != nil {
			return err
		}
		return s.UpdateRuleInScope(scope, t)
	}
	return DB.Model(t).Updates(t).Error
}

// UpdateRuleInScope validates the existing rule owner and the same-organization
// sharing invariants before updating a rule.
func (s *AddressBookService) UpdateRuleInScope(scope Scope, t *model.AddressBookCollectionRule) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if organizationsFeatureEnabled() {
		if t == nil || t.Id == 0 {
			return ErrRuleOrganizationInvalid
		}
		var existing model.AddressBookCollectionRule
		tx, err := personalScopeQuery(DB.Model(&model.AddressBookCollectionRule{}), scope, "user_id")
		if err != nil {
			return err
		}
		if err := tx.Where("id = ?", t.Id).First(&existing).Error; err != nil {
			return err
		}
		if existing.UserId != t.UserId {
			return ErrRuleOrganizationInvalid
		}
		if err := validateCollectionRuleForShare(DB, scope, t); err != nil {
			return err
		}
	}
	return DB.Model(t).Updates(t).Error
}

func (s *AddressBookService) DeleteRule(t *model.AddressBookCollectionRule) error {
	return DB.Delete(t).Error
}

// DeleteRuleInScope verifies the rule owner belongs to scope before deleting.
func (s *AddressBookService) DeleteRuleInScope(scope Scope, t *model.AddressBookCollectionRule) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if t == nil || t.Id == 0 {
		return gorm.ErrInvalidData
	}
	tx, err := personalScopeQuery(DB.Model(&model.AddressBookCollectionRule{}), scope, "user_id")
	if err != nil {
		return err
	}
	var count int64
	if err := tx.Where("id = ?", t.Id).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return gorm.ErrRecordNotFound
	}
	return DB.Delete(t).Error
}

// CheckCollectionOwner Collection
func (s *AddressBookService) CheckCollectionOwner(uid uint, cid uint) bool {
	p := s.CollectionInfoById(cid)
	return p.UserId == uid
}

func (s *AddressBookService) BatchUpdateTags(abs []*model.AddressBook, tags []string) error {
	ids := make([]uint, 0)
	for _, ab := range abs {
		ids = append(ids, ab.RowId)
	}
	tagsv, _ := json.Marshal(tags)
	return DB.Model(&model.AddressBook{}).Where("row_id in ?", ids).Update("tags", tagsv).Error
}

// JoinCollectionSortOwner is used only for the admin collection owner sort.
// A left join keeps collections whose owner no longer exists in the result.
func JoinCollectionSortOwner(tx *gorm.DB) {
	tx.Joins("LEFT JOIN ? AS ? ON ? = ?",
		clause.Table{Name: tx.NamingStrategy.TableName("User")},
		clause.Table{Name: "sort_owner"},
		clause.Column{Table: "sort_owner", Name: "id"},
		clause.Column{Table: clause.CurrentTable, Name: "user_id"},
	)
}
