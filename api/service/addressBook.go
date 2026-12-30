package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
	"sort"
	"strings"
	"time"
)

type AddressBookService struct {
}

func (s *AddressBookService) InfoByUserIdAndId(userid uint, id string) *model.AddressBook {
	p := &model.AddressBook{}
	DB.Where("user_id = ? and id = ?", userid, id).First(p)
	return p
}

func (s *AddressBookService) InfoByUserIdAndIdAndCid(userid uint, id string, cid uint) *model.AddressBook {
	p, err := s.InfoByUserIdAndIdAndCidChecked(userid, id, cid)
	if err != nil || p == nil {
		return &model.AddressBook{}
	}
	return p
}

// InfoByUserIdAndIdAndCidChecked distinguishes an absent entry from a
// database failure.
func (s *AddressBookService) InfoByUserIdAndIdAndCidChecked(userid uint, id string, cid uint) (*model.AddressBook, error) {
	if DB == nil {
		return nil, errors.New("load address book entry: database is nil")
	}
	var p model.AddressBook
	err := DB.Where("user_id = ? and id = ? and collection_id = ?", userid, id, cid).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// InfoByRowIdChecked distinguishes an absent row from a database failure.
func (s *AddressBookService) InfoByRowIdChecked(id uint) (*model.AddressBook, error) {
	if DB == nil {
		return nil, errors.New("load address book entry: database is nil")
	}
	var p model.AddressBook
	err := DB.Where("row_id = ?", id).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// InfoByRowIdAndOwnerChecked loads one address-book row owned by ownerID and
// distinguishes an absent or foreign-owned row (nil, nil) from a database
// failure.
func (s *AddressBookService) InfoByRowIdAndOwnerChecked(ownerID, id uint) (*model.AddressBook, error) {
	if DB == nil {
		return nil, errors.New("load address book entry: database is nil")
	}
	var p model.AddressBook
	err := DB.Where("row_id = ? AND user_id = ?", id, ownerID).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *AddressBookService) InfoByRowId(id uint) *model.AddressBook {
	p, err := s.InfoByRowIdChecked(id)
	if err != nil || p == nil {
		return &model.AddressBook{}
	}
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
	// consumes the entry quota; the count and the write share the quota lock.
	// The quota check runs before the transaction because counting through the
	// global pool while the transaction holds a single-connection pool would
	// deadlock.
	return license().WithQuotaLock(func(check func(name string, additional uint64) error) error {
		if DB == nil {
			return errors.New("failed to save address book entry")
		}
		var existing int64
		if err := DB.Model(&model.AddressBook{}).
			Where("user_id = ? AND collection_id = ? AND id = ?", stored.UserId, stored.CollectionId, stored.Id).
			Count(&existing).Error; err != nil {
			return errors.New("failed to save address book entry")
		}
		var additional uint64
		if existing == 0 {
			additional = 1
		}
		if err := check(model.LicenseQuotaAddressBookEntries, additional); err != nil {
			return err
		}
		return DB.Transaction(func(tx *gorm.DB) error {
			if err := lockAddressBookOwner(tx, stored.UserId); err != nil {
				return err
			}
			if err := lockAddressBookEntryCollections(tx, stored); err != nil {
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
	res := &model.AddressBookList{AddressBooks: []*model.AddressBook{}}
	res.SetRequest(page, pageSize)
	tx := DB.Model(&model.AddressBook{})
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
	allowed := make([]string, 0, len(requestedIds))
	if userId == 0 || len(requestedIds) == 0 {
		return allowed, nil
	}
	var owned []string
	if err := DB.Model(&model.AddressBook{}).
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
	tx := DB.Model(&model.AddressBook{})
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

// MarkDeletedPeerDevices sets the computed Deleted marker on entries whose
// device Id has a gone registration and no matched registration. It is
// response-only and never writes; a lookup error leaves the entries unchanged.
func (s *AddressBookService) MarkDeletedPeerDevices(entries []*model.AddressBook) error {
	return s.markDeletedPeerDevices(entries, func(ids []string) (map[string]bool, error) {
		return (&PeerService{}).DeletedPeerIds(ids)
	})
}

// MarkDeletedPeerDevicesInScope computes the Deleted marker using only peer
// rows attributed to scope.
func (s *AddressBookService) MarkDeletedPeerDevicesInScope(entries []*model.AddressBook, scope Scope) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return s.markDeletedPeerDevices(entries, func(ids []string) (map[string]bool, error) {
		return (&PeerService{}).DeletedPeerIdsInScope(scope, ids)
	})
}

func (s *AddressBookService) markDeletedPeerDevices(entries []*model.AddressBook, lookup func([]string) (map[string]bool, error)) error {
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
	deleted, err := lookup(ids)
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

// ErrAddressBookEntryExists reports a duplicate address-book identity conflict.
var ErrAddressBookEntryExists = errors.New("address book entry exists")

// ErrAddressBookCollectionRuleExists reports a duplicate collection-rule
// conflict.
var ErrAddressBookCollectionRuleExists = errors.New("address book collection rule exists")

// ErrAddressBookCollectionInvalid rejects an invalid collection write input.
var ErrAddressBookCollectionInvalid = errors.New("invalid address book collection")

// ErrAddressBookCollectionOwnerInvalid rejects an address-book write whose
// collection is missing or owned by another user.
var ErrAddressBookCollectionOwnerInvalid = errors.New("invalid address book collection owner")

type addressBookConflictError struct {
	sentinel error
	cause    error
}

func (e *addressBookConflictError) Error() string { return e.sentinel.Error() }

func (e *addressBookConflictError) Unwrap() error { return e.cause }

func (e *addressBookConflictError) Is(target error) bool { return target == e.sentinel }

// addressBookConflict preserves the driver error for callers that detect unique
// violations while exposing one bounded typed conflict to controllers.
func addressBookConflict(sentinel, err error) error {
	if err == nil || !isDuplicateKeyError(err) {
		return err
	}
	return &addressBookConflictError{sentinel: sentinel, cause: err}
}

// Create inserts one address-book entry under the address_book_entries quota.
func (s *AddressBookService) Create(u *model.AddressBook) error {
	return license().WithQuotas([]string{model.LicenseQuotaAddressBookEntries}, func() error {
		stored, err := encryptedAddressBook(u)
		if err != nil {
			return err
		}
		if DB == nil {
			return errors.New("create address book entry: database is nil")
		}
		return DB.Transaction(func(tx *gorm.DB) error {
			if err := lockAddressBookOwner(tx, stored.UserId); err != nil {
				return err
			}
			if err := lockAddressBookEntryCollections(tx, stored); err != nil {
				return err
			}
			if err := tx.Create(stored).Error; err != nil {
				if isDuplicateKeyError(err) {
					return addressBookConflict(ErrAddressBookEntryExists, err)
				}
				return errors.New("failed to create address book entry")
			}
			u.RowId = stored.RowId
			u.TimeModel = stored.TimeModel
			return nil
		})
	})
}

// CreateBatch creates all entries atomically under the address-book entry
// quota. A failure in any row rolls back the whole batch.
func (s *AddressBookService) CreateBatch(entries []*model.AddressBook) error {
	if len(entries) == 0 {
		return nil
	}
	for _, entry := range entries {
		if entry == nil {
			return gorm.ErrInvalidData
		}
	}
	units := map[string]uint64{model.LicenseQuotaAddressBookEntries: uint64(len(entries))}
	return license().WithQuotasAdditional(units, func() error {
		if DB == nil {
			return errors.New("create address book entry: database is nil")
		}
		ownerIDs := make([]uint, 0, len(entries))
		seen := make(map[uint]struct{}, len(entries))
		for _, u := range entries {
			if u.UserId == 0 {
				continue
			}
			if _, ok := seen[u.UserId]; ok {
				continue
			}
			seen[u.UserId] = struct{}{}
			ownerIDs = append(ownerIDs, u.UserId)
		}
		ownerOrganizations, err := addressBookOwnerOrganizations(DB, ownerIDs)
		if err != nil {
			return err
		}
		return DB.Transaction(func(tx *gorm.DB) error {
			if err := lockAddressBookOwners(tx, ownerIDs, ownerOrganizations); err != nil {
				return err
			}
			if err := lockAddressBookEntryCollections(tx, entries...); err != nil {
				return err
			}
			for _, u := range entries {
				stored, err := encryptedAddressBook(u)
				if err != nil {
					return err
				}
				if err := tx.Create(stored).Error; err != nil {
					if isDuplicateKeyError(err) {
						return addressBookConflict(ErrAddressBookEntryExists, err)
					}
					return errors.New("failed to create address book entry")
				}
				u.RowId = stored.RowId
				u.TimeModel = stored.TimeModel
			}
			return nil
		})
	})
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

// Delete removes one address-book row by primary key and owner. The owner
// predicate is part of the DELETE statement itself so a concurrent ownership
// change cannot delete another owner's row.
func (s *AddressBookService) Delete(u *model.AddressBook) error {
	if u == nil || u.RowId == 0 || u.UserId == 0 {
		return gorm.ErrInvalidData
	}
	return s.deleteOwnedRow(u.RowId, u.UserId, nil, nil)
}

// DeleteOwned removes one address-book row owned by ownerID.
func (s *AddressBookService) DeleteOwned(u *model.AddressBook, owner uint) error {
	if u == nil || u.RowId == 0 || owner == 0 {
		return gorm.ErrInvalidData
	}
	return s.deleteOwnedRow(u.RowId, owner, nil, nil)
}

// DeleteInCollection removes one address-book row owned by ownerID inside
// collectionID and addressed by device id. The device id and collection
// predicates are part of the DELETE statement so a concurrent rename or
// collection move cannot delete a row the caller did not address.
func (s *AddressBookService) DeleteInCollection(u *model.AddressBook, owner, collectionID uint) error {
	if u == nil || u.RowId == 0 || owner == 0 || u.Id == "" {
		return gorm.ErrInvalidData
	}
	return s.deleteOwnedRow(u.RowId, owner, &u.Id, &collectionID)
}

func (s *AddressBookService) deleteOwnedRow(rowID, owner uint, deviceID *string, collectionScope *uint) error {
	if DB == nil {
		return errors.New("delete address book entry: database is nil")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		query := tx.Where("row_id = ? AND user_id = ?", rowID, owner)
		if deviceID != nil {
			query = query.Where("id = ?", *deviceID)
		}
		if collectionScope != nil {
			query = query.Where("collection_id = ?", *collectionScope)
		}
		res := query.Delete(&model.AddressBook{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// UpdateByMap
func (s *AddressBookService) UpdateByMap(u *model.AddressBook, data map[string]interface{}) error {
	if u == nil || u.RowId == 0 {
		return gorm.ErrInvalidData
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
	if len(updates) == 0 {
		return nil
	}
	ownedRow := DB.Model(&model.AddressBook{}).
		Where("row_id = ? AND id = ? AND user_id = ? AND collection_id = ?", u.RowId, u.Id, u.UserId, u.CollectionId)
	res := DB.Model(u).Where("id = ? AND user_id = ? AND collection_id = ?", u.Id, u.UserId, u.CollectionId).Updates(updates)
	if res.Error != nil {
		return errors.New("failed to update address book entry")
	}
	if res.RowsAffected == 1 {
		return nil
	}
	if res.RowsAffected > 1 {
		return gorm.ErrRecordNotFound
	}
	// MySQL reports changed rows, not matched rows: verify the scoped row still
	// exists before treating zero affected rows as a no-op.
	var count int64
	if err := ownedRow.Count(&count).Error; err != nil {
		return errors.New("failed to update address book entry")
	}
	if count == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// UpdateAll
func (s *AddressBookService) UpdateAll(u *model.AddressBook) error {
	return s.updateAll(u, 0)
}

// UpdateOwned preserves the owner check at the locked write boundary.
func (s *AddressBookService) UpdateOwned(u *model.AddressBook, owner uint) error {
	if owner == 0 || u == nil || u.UserId != owner {
		return gorm.ErrInvalidData
	}
	return s.updateAll(u, owner)
}

func (s *AddressBookService) updateAll(u *model.AddressBook, owner uint) error {
	if DB == nil {
		return errors.New("update address book entry: database is nil")
	}
	if u == nil || u.RowId == 0 {
		return gorm.ErrInvalidData
	}
	stored, err := encryptedAddressBook(u)
	if err != nil {
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		// Lock the target collection before the address-book row, matching
		// DeleteCollection's collection-then-children lock order. The owner is
		// validated against the final locked row owner below.
		var collection model.AddressBookCollection
		collectionFound := false
		var collectionErr error
		if stored.CollectionId > 0 {
			err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Select("id", "user_id").First(&collection, stored.CollectionId).Error
			switch {
			case err == nil:
				collectionFound = true
			case errors.Is(err, gorm.ErrRecordNotFound):
			default:
				collectionErr = fmt.Errorf("load address book collection: %w", err)
			}
		}
		var existing model.AddressBook
		query := tx.Select("row_id", "id", "user_id", "collection_id").Clauses(clause.Locking{Strength: "UPDATE"})
		if owner != 0 {
			query = query.Where("user_id = ?", owner)
		}
		if err := query.First(&existing, "row_id = ?", u.RowId).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return errors.New("failed to find address book entry")
		}
		// An omitted/zero owner preserves the stored owner instead of writing
		// an ownerless row whose later owner-scoped delete is invalid.
		if stored.UserId == 0 {
			stored.UserId = existing.UserId
		}
		if stored.CollectionId > 0 {
			if collectionErr != nil {
				return collectionErr
			}
			if !collectionFound || collection.UserId != stored.UserId {
				return ErrAddressBookCollectionOwnerInvalid
			}
		}
		// Blank fields preserve credentials only within the original identity.
		// Moving a contact or changing its device ID must not transfer a secret.
		omit := []string{"created_at"}
		if existing.Id == stored.Id && existing.UserId == stored.UserId && existing.CollectionId == stored.CollectionId {
			if u.Password == "" {
				omit = append(omit, "password")
			}
			if u.Hash == "" {
				omit = append(omit, "hash")
			}
		}
		write := tx.Model(stored).Where("row_id = ?", u.RowId)
		if owner != 0 {
			write = write.Where("user_id = ?", owner)
		}
		res := write.Select("*").Omit(omit...).Updates(stored)
		if res.Error != nil {
			if isDuplicateKeyError(res.Error) {
				return addressBookConflict(ErrAddressBookEntryExists, res.Error)
			}
			return errors.New("failed to update address book entry")
		}
		if res.RowsAffected == 1 {
			return nil
		}
		if res.RowsAffected > 1 {
			return gorm.ErrRecordNotFound
		}
		// MySQL reports changed rows, not matched rows: verify the scoped row
		// still exists before treating zero affected rows as a no-op.
		var count int64
		check := tx.Model(&model.AddressBook{}).Where("row_id = ?", u.RowId)
		if owner != 0 {
			check = check.Where("user_id = ?", owner)
		}
		if err := check.Count(&count).Error; err != nil {
			return errors.New("failed to update address book entry")
		}
		if count == 0 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// ErrShareOwnerUnavailable rejects share creation when the owner is missing,
// disabled, not a valid organization member or belongs to a disabled
// organization. Its text never carries owner details.
var ErrShareOwnerUnavailable = errors.New("share owner unavailable")

// ErrShareTargetUnavailable rejects a web-share whose current target is not
// admissible for an organization-scoped share. Its text never carries peer,
// owner or policy details.
var ErrShareTargetUnavailable = errors.New("share target unavailable")

// ErrShareTargetLookupFailed reports a bounded database or live HBBS
// availability failure while checking a share target.
var ErrShareTargetLookupFailed = errors.New("share target lookup failed")

// ErrShareExpired rejects an expired or invalid-duration share capability.
var ErrShareExpired = errors.New("share expired")

// ShareByWebClient creates one web-share capability. With organization
// isolation enabled the owner must be an active enabled account: a non-global
// owner must be a valid member of an enabled organization and its target must
// currently be admissible, while a global-staff owner creates a server-level
// legacy capability.
func (s *AddressBookService) ShareByWebClient(m *model.ShareRecord) error {
	if m == nil || !model.ValidShareDuration(m.Expire) {
		return errors.New("invalid share duration")
	}
	if organizationsFeatureEnabled() {
		scope, ok, err := shareOwnerScope(DB, m.UserId)
		if err != nil {
			return ErrShareTargetLookupFailed
		}
		if !ok {
			return ErrShareOwnerUnavailable
		}
		if !scope.Global {
			if err := validateSharedPeerTarget(DB, scope, m.PeerId); err != nil {
				return err
			}
		}
	}
	record := *m
	record.ShareToken = uuid.New().String()
	if err := (&ShareRecordService{}).Create(&record); err != nil {
		return err
	}
	*m = record
	return nil
}

// SharedPeer resolves a share capability, including current target
// admissibility when organization isolation applies.
func (s *AddressBookService) SharedPeer(shareToken string) *model.ShareRecord {
	record, _, err := s.ResolveSharedPeerForExchange(shareToken)
	if err != nil {
		return nil
	}
	return record
}

// SharedPeerScope resolves a share capability and the owner scope used for
// organization-isolated peer checks. With the feature off, or for a global
// staff owner, it returns the legacy global scope; otherwise it returns the
// owner organization. Organization-scoped capabilities are revalidated
// against the current target state.
func (s *AddressBookService) SharedPeerScope(shareToken string) (*model.ShareRecord, Scope) {
	record, scope, err := s.ResolveSharedPeerForExchange(shareToken)
	if err != nil {
		return nil, Scope{}
	}
	return record, scope
}

// ResolveSharedPeerForExchange resolves a share capability for redemption: it
// validates the owner scope, expiry and current target admissibility for
// organization-scoped shares. A share record stores only the peer id, so
// eligibility always follows the current live registration and policy state.
// A nil record with nil error is an unknown token or unavailable owner.
func (s *AddressBookService) ResolveSharedPeerForExchange(shareToken string) (*model.ShareRecord, Scope, error) {
	m := &model.ShareRecord{}
	if DB == nil {
		return nil, Scope{}, ErrShareTargetLookupFailed
	}
	if err := DB.Where("share_token = ?", shareToken).First(m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, Scope{}, nil
		}
		return nil, Scope{}, ErrShareTargetLookupFailed
	}
	featureOn := organizationsFeatureEnabled()
	scope := GlobalScope()
	if featureOn {
		var ok bool
		var err error
		scope, ok, err = shareOwnerScope(DB, m.UserId)
		if err != nil {
			return nil, Scope{}, ErrShareTargetLookupFailed
		}
		if !ok {
			return nil, Scope{}, nil
		}
	}
	expiry, valid := m.Expiry()
	if !valid || (expiry != nil && expiry.Before(time.Now())) {
		return nil, Scope{}, ErrShareExpired
	}
	if featureOn && !scope.Global {
		if err := validateSharedPeerTarget(DB, scope, m.PeerId); err != nil {
			return nil, Scope{}, err
		}
	}
	return m, scope, nil
}

// validateSharedPeerTarget requires one live matched registration with a GUID
// and validates its attribution for an organization scope: a managed device
// must belong to that enabled organization, while a genuinely unassigned
// device requires the active global policy to allow anonymous access and live
// HBBS MUST_LOGIN to be off.
func validateSharedPeerTarget(db *gorm.DB, scope Scope, peerID string) error {
	if db == nil {
		return ErrShareTargetLookupFailed
	}
	if err := scope.Validate(); err != nil {
		return ErrShareTargetUnavailable
	}
	if scope.Global {
		return nil
	}
	if _, err := loadEnabledOrganization(scopeSubqueryDB(db), scope.OrgId); err != nil {
		if errors.Is(err, ErrOrgContextDenied) {
			return ErrShareTargetUnavailable
		}
		return ErrShareTargetLookupFailed
	}
	if peerID == "" {
		return ErrShareTargetUnavailable
	}
	var peers []model.Peer
	if err := scopeSubqueryDB(db).
		Select("row_id", "id", "guid", "match_state", "user_id", "group_id", "assignment_state").
		Where("id = ?", peerID).Find(&peers).Error; err != nil {
		return ErrShareTargetLookupFailed
	}
	var matched *model.Peer
	for i := range peers {
		if peers[i].MatchState != model.PeerMatchStateMatched {
			continue
		}
		if matched != nil {
			return ErrShareTargetUnavailable
		}
		matched = &peers[i]
	}
	if matched == nil || matched.Guid == nil || strings.TrimSpace(*matched.Guid) == "" {
		return ErrShareTargetUnavailable
	}
	switch matched.AssignmentState {
	case model.PeerAssignmentStateNone:
		if matched.UserId != 0 {
			return ErrShareTargetUnavailable
		}
		if matched.GroupId != 0 {
			return requirePeerDeviceGroupInOrg(db, matched.GroupId, scope.OrgId)
		}
		var access *AccessService
		if AllService != nil {
			access = AllService.AccessService
		}
		allowed, err := access.unassignedAnonymousAllowed(db)
		if err != nil {
			return ErrShareTargetLookupFailed
		}
		if !allowed {
			return ErrShareTargetUnavailable
		}
		return nil
	case model.PeerAssignmentStateVerified:
		if matched.UserId == 0 {
			return ErrShareTargetUnavailable
		}
		var owner model.User
		err := scopeSubqueryDB(db).
			Select("id", "role", "organization_id", "org_role").
			First(&owner, matched.UserId).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrShareTargetUnavailable
		}
		if err != nil {
			return ErrShareTargetLookupFailed
		}
		ownerOrg, err := orgMembershipOrgID(db, &owner)
		if err != nil {
			return ErrShareTargetLookupFailed
		}
		if ownerOrg != scope.OrgId {
			return ErrShareTargetUnavailable
		}
		if matched.GroupId != 0 {
			return requirePeerDeviceGroupInOrg(db, matched.GroupId, scope.OrgId)
		}
		return nil
	default:
		return ErrShareTargetUnavailable
	}
}

func requirePeerDeviceGroupInOrg(db *gorm.DB, groupID, orgID uint) error {
	groupOrg, err := deviceGroupOrganizationID(db, groupID)
	if err != nil {
		return ErrShareTargetLookupFailed
	}
	if groupOrg != orgID {
		return ErrShareTargetUnavailable
	}
	return nil
}

// shareOwnerScope resolves the capability scope of a share owner. With the
// feature enabled an active enabled global-staff account gets the legacy global
// scope; a non-global owner must be a valid member of an existing enabled
// organization.
func shareOwnerScope(db *gorm.DB, userID uint) (Scope, bool, error) {
	if db == nil || userID == 0 {
		return Scope{}, false, nil
	}
	var user model.User
	err := db.Select("id", "role", "organization_id", "org_role", "status").
		First(&user, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Scope{}, false, nil
	}
	if err != nil {
		return Scope{}, false, err
	}
	if user.Status != model.COMMON_STATUS_ENABLE {
		return Scope{}, false, nil
	}
	if isGlobalStaffRole(effectiveUserRole(&user)) {
		return GlobalScope(), true, nil
	}
	if user.OrganizationId == 0 || !validOrganizationRole(user.OrgRole) {
		return Scope{}, false, nil
	}
	if _, err := loadEnabledOrganization(scopeSubqueryDB(db), user.OrganizationId); err != nil {
		if errors.Is(err, ErrOrgContextDenied) {
			return Scope{}, false, nil
		}
		return Scope{}, false, err
	}
	return Scope{OrgId: user.OrganizationId}, true, nil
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
	res := &model.AddressBookCollectionList{AddressBookCollection: []*model.AddressBookCollection{}}
	res.SetRequest(page, pageSize)
	tx := DB.Model(&model.AddressBookCollection{})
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
	var res []*model.AddressBookCollection
	if err := DB.Where("id in ?", ids).Find(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// ListCollectionByIdsCheckedInScope loads collections inside scope. A foreign
// owner's collection is never returned.
func (s *AddressBookService) ListCollectionByIdsCheckedInScope(scope Scope, ids []uint) ([]*model.AddressBookCollection, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return s.ListCollectionByIdsChecked(ids)
	}
	tx, err := ScopedUserOwnedQuery(scopeSubqueryDB(DB).Model(&model.AddressBookCollection{}), scope, "address_book_collections")
	if err != nil {
		return nil, err
	}
	var res []*model.AddressBookCollection
	if err := tx.Where("id in ?", ids).Find(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// ListCollectionByUserIdChecked pages one user's collections and reports
// database failures.
func (s *AddressBookService) ListCollectionByUserIdChecked(userId uint) (*model.AddressBookCollectionList, error) {
	return s.ListCollectionChecked(1, 100, func(tx *gorm.DB) {
		tx.Where("user_id = ?", userId)
	})
}

// CollectionInfoByIdChecked distinguishes an absent collection from a database
// failure.
func (s *AddressBookService) CollectionInfoByIdChecked(id uint) (*model.AddressBookCollection, error) {
	if DB == nil {
		return nil, errors.New("load address book collection: database is nil")
	}
	var p model.AddressBookCollection
	err := DB.Where("id = ?", id).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// CollectionInfoByIdAndOwnerChecked loads one collection owned by ownerID and
// distinguishes an absent or foreign-owned row (nil, nil) from a database
// failure.
func (s *AddressBookService) CollectionInfoByIdAndOwnerChecked(ownerID, id uint) (*model.AddressBookCollection, error) {
	if DB == nil {
		return nil, errors.New("load address book collection: database is nil")
	}
	var p model.AddressBookCollection
	err := DB.Where("id = ? AND user_id = ?", id, ownerID).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *AddressBookService) CollectionInfoById(id uint) *model.AddressBookCollection {
	p, err := s.CollectionInfoByIdChecked(id)
	if err != nil || p == nil {
		return &model.AddressBookCollection{}
	}
	return p
}

// CollectionReadRulesChecked returns the personal and group read rules that
// apply to a user and reports database failures. With organization isolation
// enabled, rules whose owner, collection or target is outside the user's
// enabled organization are excluded.
func (s *AddressBookService) CollectionReadRulesChecked(user *model.User) ([]*model.AddressBookCollectionRule, error) {
	if organizationsFeatureEnabled() {
		return s.collectionReadRulesCheckedInOrg(user)
	}
	return s.collectionReadRulesCheckedLegacy(user)
}

// CollectionReadRulesCheckedForPrincipal returns the read rules for an already
// resolved request principal without reloading the account or organization.
func (s *AddressBookService) CollectionReadRulesCheckedForPrincipal(principal *ScopedPrincipal) ([]*model.AddressBookCollectionRule, error) {
	if principal == nil || principal.User == nil || principal.User.Id == 0 {
		return nil, ErrOrgContextDenied
	}
	if !organizationsFeatureEnabled() {
		return s.collectionReadRulesCheckedLegacy(principal.User)
	}
	if !validScopedPrincipal(principal) {
		return nil, ErrScopeInvalid
	}
	if principal.Scope.Global {
		return s.collectionReadRulesCheckedLegacy(principal.User)
	}
	orgID := principal.Scope.OrgId
	res := make([]*model.AddressBookCollectionRule, 0)
	var personalRules []*model.AddressBookCollectionRule
	if err := orgValidAddressBookRuleQuery(DB, orgID).
		Where("type = ? AND to_id = ? AND rule > 0", model.ShareAddressBookRuleTypePersonal, principal.User.Id).
		Find(&personalRules).Error; err != nil {
		return nil, err
	}
	res = append(res, personalRules...)
	if principal.User.GroupId != 0 {
		groupOrg, err := groupOrganizationID(DB, principal.User.GroupId)
		if err != nil {
			return nil, err
		}
		if groupOrg == orgID {
			var groupRules []*model.AddressBookCollectionRule
			if err := orgValidAddressBookRuleQuery(DB, orgID).
				Where("type = ? AND to_id = ? AND rule > 0", model.ShareAddressBookRuleTypeGroup, principal.User.GroupId).
				Find(&groupRules).Error; err != nil {
				return nil, err
			}
			res = append(res, groupRules...)
		}
	}
	return res, nil
}

func (s *AddressBookService) collectionReadRulesCheckedLegacy(user *model.User) ([]*model.AddressBookCollectionRule, error) {
	// personalRules
	var personalRules []*model.AddressBookCollectionRule
	if err := DB.Model(&model.AddressBookCollectionRule{}).
		Where("type = ? and to_id = ? and rule > 0", model.ShareAddressBookRuleTypePersonal, user.Id).
		Find(&personalRules).Error; err != nil {
		return nil, err
	}
	var res []*model.AddressBookCollectionRule
	res = append(res, personalRules...)

	//group
	var groupRules []*model.AddressBookCollectionRule
	if err := DB.Model(&model.AddressBookCollectionRule{}).
		Where("type = ? and to_id = ? and rule > 0", model.ShareAddressBookRuleTypeGroup, user.GroupId).
		Find(&groupRules).Error; err != nil {
		return nil, err
	}
	res = append(res, groupRules...)
	return res, nil
}

func (s *AddressBookService) collectionReadRulesCheckedInOrg(user *model.User) ([]*model.AddressBookCollectionRule, error) {
	res := make([]*model.AddressBookCollectionRule, 0)
	if user == nil || user.Id == 0 {
		return res, nil
	}
	principal, err := ResolveScopedPrincipal(DB, user.Id)
	if err != nil {
		if IsOrgScopeDenial(err) {
			return res, nil
		}
		return nil, err
	}
	if !validScopedPrincipal(principal) {
		return res, nil
	}
	return s.CollectionReadRulesCheckedForPrincipal(principal)
}

func activeOrgMemberIDSubquery(db *gorm.DB, orgID uint) *gorm.DB {
	return orgMemberQuery(scopeSubqueryDB(db).Model(&model.User{}).Select("id"), orgID).
		Where("status = ?", model.COMMON_STATUS_ENABLE)
}

func orgValidAddressBookRuleQuery(db *gorm.DB, orgID uint) *gorm.DB {
	ownerCollections := scopeSubqueryDB(db).Model(&model.AddressBookCollection{}).Select("id").
		Where("user_id = address_book_collection_rules.user_id")
	return scopeSubqueryDB(db).Model(&model.AddressBookCollectionRule{}).
		Where("user_id IN (?)", activeOrgMemberIDSubquery(db, orgID)).
		Where("collection_id IN (?)", ownerCollections).
		Where("((type = ? AND to_id IN (?)) OR (type = ? AND to_id IN (?)))",
			model.ShareAddressBookRuleTypePersonal, orgMemberIDSubquery(db, orgID),
			model.ShareAddressBookRuleTypeGroup, orgGroupIDSubquery(db, orgID))
}

func (s *AddressBookService) UserMaxRule(user *model.User, uid, cid uint) int {
	if organizationsFeatureEnabled() {
		return s.userMaxRuleInOrg(user, uid, cid)
	}
	return s.userMaxRuleLegacy(user, uid, cid)
}

// UserMaxRuleForPrincipal evaluates the rule for an already resolved request
// principal and propagates database failures instead of collapsing them to 0.
func (s *AddressBookService) UserMaxRuleForPrincipal(principal *ScopedPrincipal, uid, cid uint) (int, error) {
	if principal == nil || principal.User == nil || principal.User.Id == 0 {
		return 0, ErrOrgContextDenied
	}
	if !organizationsFeatureEnabled() {
		return s.userMaxRuleLegacyChecked(principal.User, uid, cid)
	}
	if !validScopedPrincipal(principal) {
		return 0, ErrScopeInvalid
	}
	if principal.User.Id == uid {
		return model.ShareAddressBookRuleRuleFullControl, nil
	}
	if cid == 0 {
		return 0, nil
	}
	if principal.Scope.Global {
		return s.userMaxRuleLegacyChecked(principal.User, uid, cid)
	}
	orgID := principal.Scope.OrgId
	owner, err := ActiveOrgMember(DB, orgID, uid)
	if err != nil {
		if IsOrgScopeDenial(err) {
			return 0, nil
		}
		return 0, err
	}
	if owner == nil || owner.Id != uid {
		return 0, nil
	}
	var collection model.AddressBookCollection
	if err := scopeSubqueryDB(DB).Select("id", "user_id").
		Where("id = ? AND user_id = ?", cid, uid).First(&collection).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, nil
		}
		return 0, err
	}
	max := 0
	var personal model.AddressBookCollectionRule
	err = orgValidAddressBookRuleQuery(DB, orgID).
		Where("collection_id = ? AND type = ? AND to_id = ? AND user_id = ?",
			cid, model.ShareAddressBookRuleTypePersonal, principal.User.Id, uid).
		First(&personal).Error
	if err == nil {
		max = personal.Rule
		if max == model.ShareAddressBookRuleRuleFullControl {
			return max, nil
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}
	if principal.User.GroupId == 0 {
		return max, nil
	}
	groupOrg, err := groupOrganizationID(DB, principal.User.GroupId)
	if err != nil {
		return 0, err
	}
	if groupOrg != orgID {
		return max, nil
	}
	var groupRule model.AddressBookCollectionRule
	err = orgValidAddressBookRuleQuery(DB, orgID).
		Where("collection_id = ? AND type = ? AND to_id = ? AND user_id = ?",
			cid, model.ShareAddressBookRuleTypeGroup, principal.User.GroupId, uid).
		First(&groupRule).Error
	if err == nil {
		if groupRule.Rule > max {
			max = groupRule.Rule
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}
	return max, nil
}

func (s *AddressBookService) userMaxRuleLegacyChecked(user *model.User, uid, cid uint) (int, error) {
	if user == nil {
		return 0, nil
	}
	if user.Id == uid {
		return model.ShareAddressBookRuleRuleFullControl, nil
	}
	max := 0
	var personalRules model.AddressBookCollectionRule
	err := DB.Model(&model.AddressBookCollectionRule{}).
		Where("type = ? and collection_id = ? and to_id = ?", model.ShareAddressBookRuleTypePersonal, cid, user.Id).
		First(&personalRules).Error
	if err == nil {
		if personalRules.Id != 0 {
			max = personalRules.Rule
			if max == model.ShareAddressBookRuleRuleFullControl {
				return max, nil
			}
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}
	var groupRules model.AddressBookCollectionRule
	err = DB.Model(&model.AddressBookCollectionRule{}).
		Where("type = ? and collection_id = ? and to_id = ?", model.ShareAddressBookRuleTypeGroup, cid, user.GroupId).
		First(&groupRules).Error
	if err == nil {
		if groupRules.Id != 0 && groupRules.Rule > max {
			max = groupRules.Rule
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}
	return max, nil
}

func (s *AddressBookService) userMaxRuleLegacy(user *model.User, uid, cid uint) int {
	max, _ := s.userMaxRuleLegacyChecked(user, uid, cid)
	return max
}

func (s *AddressBookService) userMaxRuleInOrg(user *model.User, uid, cid uint) int {
	if user == nil {
		return 0
	}
	if user.Id == uid {
		return model.ShareAddressBookRuleRuleFullControl
	}
	if cid == 0 {
		return 0
	}
	principal, err := ResolveScopedPrincipal(DB, user.Id)
	if err != nil {
		return 0
	}
	max, err := s.UserMaxRuleForPrincipal(principal, uid, cid)
	if err != nil {
		return 0
	}
	return max
}

func (s *AddressBookService) CheckUserReadPrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleRead
}
func (s *AddressBookService) CheckUserWritePrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleReadWrite
}
func (s *AddressBookService) CheckUserFullControlPrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleFullControl
}

// CheckUserReadPrivilegeForPrincipal checks a read privilege for an already
// resolved request principal and propagates database failures.
func (s *AddressBookService) CheckUserReadPrivilegeForPrincipal(principal *ScopedPrincipal, uid, cid uint) (bool, error) {
	rule, err := s.UserMaxRuleForPrincipal(principal, uid, cid)
	if err != nil {
		return false, err
	}
	return rule >= model.ShareAddressBookRuleRuleRead, nil
}

// CheckUserWritePrivilegeForPrincipal checks a write privilege for an already
// resolved request principal and propagates database failures.
func (s *AddressBookService) CheckUserWritePrivilegeForPrincipal(principal *ScopedPrincipal, uid, cid uint) (bool, error) {
	rule, err := s.UserMaxRuleForPrincipal(principal, uid, cid)
	if err != nil {
		return false, err
	}
	return rule >= model.ShareAddressBookRuleRuleReadWrite, nil
}

// CheckUserFullControlPrivilegeForPrincipal checks a full-control privilege for
// an already resolved request principal and propagates database failures.
func (s *AddressBookService) CheckUserFullControlPrivilegeForPrincipal(principal *ScopedPrincipal, uid, cid uint) (bool, error) {
	rule, err := s.UserMaxRuleForPrincipal(principal, uid, cid)
	if err != nil {
		return false, err
	}
	return rule >= model.ShareAddressBookRuleRuleFullControl, nil
}

func (s *AddressBookService) CreateCollection(t *model.AddressBookCollection) error {
	if t == nil {
		return gorm.ErrInvalidData
	}
	if organizationsFeatureEnabled() && t.Id != 0 {
		return ErrAddressBookCollectionInvalid
	}
	if DB == nil {
		return errors.New("create address book collection: database is nil")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := lockAddressBookOwner(tx, t.UserId); err != nil {
			return err
		}
		return tx.Create(t).Error
	})
}

// UpdateCollection renames an existing collection. Ownership is immutable:
// only name is written, so a supplied user_id cannot transfer the collection or
// move its data to another organization.
func (s *AddressBookService) UpdateCollection(t *model.AddressBookCollection) error {
	if t == nil || t.Id == 0 {
		return gorm.ErrInvalidData
	}
	return s.updateCollectionName(t, 0)
}

// UpdateCollectionOwned renames one collection owned by ownerID. The owner
// predicate is part of both the locked read and the UPDATE statement.
func (s *AddressBookService) UpdateCollectionOwned(t *model.AddressBookCollection, owner uint) error {
	if t == nil || t.Id == 0 || owner == 0 {
		return gorm.ErrInvalidData
	}
	return s.updateCollectionName(t, owner)
}

func (s *AddressBookService) updateCollectionName(t *model.AddressBookCollection, owner uint) error {
	if DB == nil {
		return errors.New("update address book collection: database is nil")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var existing model.AddressBookCollection
		query := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id", "user_id", "name").Where("id = ?", t.Id)
		if owner != 0 {
			query = query.Where("user_id = ?", owner)
		}
		if err := query.First(&existing).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
		write := tx.Model(&model.AddressBookCollection{}).Where("id = ?", t.Id)
		if owner != 0 {
			write = write.Where("user_id = ?", owner)
		}
		res := write.Update("name", t.Name)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			var current model.AddressBookCollection
			if err := tx.Select("id", "user_id", "name").Where("id = ?", t.Id).
				First(&current).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return gorm.ErrRecordNotFound
				}
				return err
			}
			if (owner != 0 && current.UserId != owner) || current.Name != t.Name {
				return gorm.ErrRecordNotFound
			}
		}
		return nil
	})
}

func (s *AddressBookService) DeleteCollection(t *model.AddressBookCollection) error {
	if t == nil || t.Id == 0 {
		return gorm.ErrInvalidData
	}
	return s.deleteCollection(t.Id, t.UserId)
}

// DeleteCollectionOwned removes one collection and its owner-scoped children
// for ownerID in one transaction. The collection owner predicate is part of
// both the locked read and the final DELETE statement.
func (s *AddressBookService) DeleteCollectionOwned(t *model.AddressBookCollection, owner uint) error {
	if t == nil || t.Id == 0 || owner == 0 {
		return gorm.ErrInvalidData
	}
	return s.deleteCollection(t.Id, owner)
}

func (s *AddressBookService) deleteCollection(id, owner uint) error {
	if DB == nil {
		return errors.New("delete address book collection: database is nil")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var existing model.AddressBookCollection
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "user_id").
			Where("id = ? AND user_id = ?", id, owner).First(&existing).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
		if err := tx.Where("collection_id = ? AND user_id = ?", id, owner).
			Delete(&model.AddressBookCollectionRule{}).Error; err != nil {
			return err
		}
		if err := tx.Where("collection_id = ? AND user_id = ?", id, owner).
			Delete(&model.AddressBook{}).Error; err != nil {
			return err
		}
		if err := tx.Where("collection_id = ? AND user_id = ?", id, owner).
			Delete(&model.Tag{}).Error; err != nil {
			return err
		}
		res := tx.Where("id = ? AND user_id = ?", id, owner).Delete(&model.AddressBookCollection{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// addressBookOwnerOrganizations loads the organization ids used to lock owner
// organizations before the transaction reads mutable role fields. The read
// runs outside the transaction so it does not establish an earlier snapshot.
func addressBookOwnerOrganizations(db *gorm.DB, ownerIDs []uint) (map[uint]uint, error) {
	organizations := make(map[uint]uint, len(ownerIDs))
	const ownerQueryBatchSize = 500
	for start := 0; start < len(ownerIDs); start += ownerQueryBatchSize {
		end := start + ownerQueryBatchSize
		if end > len(ownerIDs) {
			end = len(ownerIDs)
		}
		var owners []model.User
		if err := db.Select("id", "organization_id").
			Where("id IN ?", ownerIDs[start:end]).Find(&owners).Error; err != nil {
			return nil, err
		}
		for _, owner := range owners {
			organizations[owner.Id] = owner.OrganizationId
		}
	}
	return organizations, nil
}

// lockAddressBookOwners locks the owners' organization rows in ascending id
// order, then all current global administrator rows ascending by id, and only
// then reads mutable role fields and locks distinct owners in canonical user
// order. Role mutations lock the same global administrator set before changing
// a role, so concurrent promotions cannot invert the owner lock order.
func lockAddressBookOwners(tx *gorm.DB, ownerIDs []uint, ownerOrganizations map[uint]uint) error {
	if tx == nil {
		return errors.New("lock address book owners: database is nil")
	}
	if len(ownerIDs) == 0 {
		return nil
	}
	organizationIDs := make([]uint, 0, len(ownerIDs))
	seenOrganizations := make(map[uint]struct{}, len(ownerIDs))
	for _, ownerID := range ownerIDs {
		organizationID := ownerOrganizations[ownerID]
		if organizationID == 0 {
			continue
		}
		if _, ok := seenOrganizations[organizationID]; ok {
			continue
		}
		seenOrganizations[organizationID] = struct{}{}
		organizationIDs = append(organizationIDs, organizationID)
	}
	sort.Slice(organizationIDs, func(i, j int) bool { return organizationIDs[i] < organizationIDs[j] })
	for _, organizationID := range organizationIDs {
		var org model.Organization
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id").
			First(&org, organizationID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return err
		}
	}
	var globalAdmins []model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").
		Where("role = ?", model.RoleAdmin).Order("id ASC").
		Find(&globalAdmins).Error; err != nil {
		return err
	}
	roles := make(map[uint]model.User, len(ownerIDs))
	const ownerQueryBatchSize = 500
	for start := 0; start < len(ownerIDs); start += ownerQueryBatchSize {
		end := start + ownerQueryBatchSize
		if end > len(ownerIDs) {
			end = len(ownerIDs)
		}
		var owners []model.User
		if err := tx.Select("id", "role", "org_role").
			Where("id IN ?", ownerIDs[start:end]).Find(&owners).Error; err != nil {
			return err
		}
		for _, owner := range owners {
			roles[owner.Id] = owner
		}
	}
	ordered := append([]uint(nil), ownerIDs...)
	sort.Slice(ordered, func(i, j int) bool {
		left, right := roles[ordered[i]], roles[ordered[j]]
		leftRank := userRowLockPriority(left.Role, left.OrgRole)
		rightRank := userRowLockPriority(right.Role, right.OrgRole)
		if leftRank != rightRank {
			return leftRank < rightRank
		}
		return ordered[i] < ordered[j]
	})
	for _, ownerID := range ordered {
		if err := lockAddressBookOwner(tx, ownerID); err != nil {
			return err
		}
	}
	return nil
}

// lockAddressBookEntryCollections locks every referenced non-zero collection
// in ascending primary-key order after the owner locks and verifies that each
// collection still exists and belongs to the entry's final owner. DeleteCollection
// takes the same collection lock before deleting children, so a write cannot
// leave a dangling collection_id after the controller precheck.
func lockAddressBookEntryCollections(tx *gorm.DB, entries ...*model.AddressBook) error {
	if tx == nil {
		return errors.New("lock address book collections: database is nil")
	}
	collectionIDs := make([]uint, 0, len(entries))
	seen := make(map[uint]struct{}, len(entries))
	for _, entry := range entries {
		if entry == nil || entry.CollectionId == 0 {
			continue
		}
		if _, ok := seen[entry.CollectionId]; ok {
			continue
		}
		seen[entry.CollectionId] = struct{}{}
		collectionIDs = append(collectionIDs, entry.CollectionId)
	}
	sort.Slice(collectionIDs, func(i, j int) bool { return collectionIDs[i] < collectionIDs[j] })
	owners := make(map[uint]uint, len(collectionIDs))
	for _, collectionID := range collectionIDs {
		var collection model.AddressBookCollection
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id", "user_id").
			Where("id = ?", collectionID).
			First(&collection).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrAddressBookCollectionOwnerInvalid
		}
		if err != nil {
			return err
		}
		owners[collectionID] = collection.UserId
	}
	for _, entry := range entries {
		if entry == nil || entry.CollectionId == 0 {
			continue
		}
		owner, ok := owners[entry.CollectionId]
		if !ok || owner != entry.UserId {
			return ErrAddressBookCollectionOwnerInvalid
		}
	}
	return nil
}

// lockAddressBookOwner locks the owner account row before any address-book
// collection, rule or entry write, sharing account deletion's user-then-
// collection lock order. A zero owner (legacy ownerless rows) has no account
// row to serialize on.
func lockAddressBookOwner(tx *gorm.DB, userID uint) error {
	if tx == nil {
		return errors.New("lock address book owner: database is nil")
	}
	if userID == 0 {
		return nil
	}
	var owner model.User
	return tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id").
		First(&owner, userID).Error
}

// lockUserAddressBookCollections locks userID's collections in ascending id
// order by primary key after a plain id read, so account deletion does not lock
// secondary-index entries before primary-key rows.
func lockUserAddressBookCollections(tx *gorm.DB, userID uint) error {
	if tx == nil {
		return errors.New("lock address book collections: database is nil")
	}
	if userID == 0 {
		return nil
	}
	var ids []uint
	if err := tx.Model(&model.AddressBookCollection{}).
		Where("user_id = ?", userID).
		Order("id ASC").
		Pluck("id", &ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		var locked model.AddressBookCollection
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id").
			Where("id = ?", id).
			First(&locked).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// RuleInfoByIdChecked distinguishes an absent rule from a database failure.
func (s *AddressBookService) RuleInfoByIdChecked(id uint) (*model.AddressBookCollectionRule, error) {
	if DB == nil {
		return nil, errors.New("load address book collection rule: database is nil")
	}
	var p model.AddressBookCollectionRule
	err := DB.Where("id = ?", id).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// RuleInfoByIdAndOwnerChecked loads one collection rule owned by ownerID and
// distinguishes an absent or foreign-owned row (nil, nil) from a database
// failure.
func (s *AddressBookService) RuleInfoByIdAndOwnerChecked(ownerID, id uint) (*model.AddressBookCollectionRule, error) {
	if DB == nil {
		return nil, errors.New("load address book collection rule: database is nil")
	}
	var p model.AddressBookCollectionRule
	err := DB.Where("id = ? AND user_id = ?", id, ownerID).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *AddressBookService) RuleInfoById(u uint) *model.AddressBookCollectionRule {
	p, err := s.RuleInfoByIdChecked(u)
	if err != nil || p == nil {
		return &model.AddressBookCollectionRule{}
	}
	return p
}

// RuleInfoByToIdAndCidChecked distinguishes an absent duplicate rule from a
// database failure.
func (s *AddressBookService) RuleInfoByToIdAndCidChecked(t int, toid, cid uint) (*model.AddressBookCollectionRule, error) {
	if DB == nil {
		return nil, errors.New("load address book collection rule: database is nil")
	}
	var p model.AddressBookCollectionRule
	err := DB.Where("type = ? and to_id = ? and collection_id = ?", t, toid, cid).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *AddressBookService) RuleInfoByToIdAndCid(t int, toid, cid uint) *model.AddressBookCollectionRule {
	p, err := s.RuleInfoByToIdAndCidChecked(t, toid, cid)
	if err != nil || p == nil {
		return &model.AddressBookCollectionRule{}
	}
	return p
}

// ErrAddressBookCollectionRuleInvalid rejects a rule whose collection owner or
// target does not satisfy the organization boundary.
var ErrAddressBookCollectionRuleInvalid = errors.New("invalid address book collection rule")

// ValidateAddressBookCollectionRuleWrite checks organization boundaries for a
// rule create/update when organization isolation is enabled; global-staff
// owners keep legacy existence-only validation.
func ValidateAddressBookCollectionRuleWrite(tx *gorm.DB, rule *model.AddressBookCollectionRule) error {
	if !organizationsFeatureEnabled() {
		return nil
	}
	_, _, err := prepareRuleWrite(tx, rule, false)
	return err
}

// addressBookRuleOwner resolves a persisted rule owner. Global staff are the
// legacy personal namespace (organization ignored); any other owner must be a
// valid member of an existing enabled organization.
func addressBookRuleOwner(tx *gorm.DB, userID uint) (orgID uint, globalStaff bool, ok bool, err error) {
	if tx == nil || userID == 0 {
		return 0, false, false, nil
	}
	var user model.User
	err = scopeSubqueryDB(tx).Select("id", "role", "organization_id", "org_role").
		First(&user, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, false, false, nil
	}
	if err != nil {
		return 0, false, false, err
	}
	if isGlobalStaffRole(effectiveUserRole(&user)) {
		return 0, true, true, nil
	}
	if user.OrganizationId == 0 || !validOrganizationRole(user.OrgRole) {
		return 0, false, false, nil
	}
	if _, err := loadEnabledOrganization(scopeSubqueryDB(tx), user.OrganizationId); err != nil {
		if errors.Is(err, ErrOrgContextDenied) {
			return 0, false, false, nil
		}
		return 0, false, false, err
	}
	return user.OrganizationId, false, true, nil
}

func addressBookMemberOrg(tx *gorm.DB, userID uint) (uint, bool, error) {
	orgID, globalStaff, ok, err := addressBookRuleOwner(tx, userID)
	if err != nil || !ok || globalStaff {
		return 0, false, err
	}
	return orgID, true, nil
}

func validateAddressBookRuleCollection(tx *gorm.DB, rule *model.AddressBookCollectionRule, lock bool) error {
	if rule.CollectionId == 0 {
		return ErrAddressBookCollectionRuleInvalid
	}
	var collection model.AddressBookCollection
	query := scopeSubqueryDB(tx).Select("id", "user_id")
	if lock {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := query.Where("id = ?", rule.CollectionId).First(&collection).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrAddressBookCollectionRuleInvalid
		}
		return err
	}
	if collection.UserId != rule.UserId {
		return ErrAddressBookCollectionRuleInvalid
	}
	return nil
}

func validateAddressBookRuleFieldsOrg(tx *gorm.DB, rule *model.AddressBookCollectionRule, ownerOrg uint, lockCollections bool) error {
	if err := validateAddressBookRuleCollection(tx, rule, lockCollections); err != nil {
		return err
	}
	switch rule.Type {
	case model.ShareAddressBookRuleTypePersonal:
		if rule.ToId == 0 {
			return gorm.ErrRecordNotFound
		}
		targetOrg, ok, err := addressBookMemberOrg(tx, rule.ToId)
		if err != nil {
			return err
		}
		if !ok || targetOrg != ownerOrg {
			return gorm.ErrRecordNotFound
		}
	case model.ShareAddressBookRuleTypeGroup:
		if rule.ToId == 0 {
			return gorm.ErrRecordNotFound
		}
		var group model.Group
		if err := scopeSubqueryDB(tx).Select("id", "organization_id").
			Where("id = ?", rule.ToId).First(&group).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
		if ownerOrg == 0 || group.OrganizationId != ownerOrg {
			return gorm.ErrRecordNotFound
		}
	default:
		return ErrAddressBookCollectionRuleInvalid
	}
	return nil
}

// validateAddressBookRuleFieldsGlobalStaff applies the legacy existence checks
// for a global-staff rule owner: the collection must exist and belong to the
// owner, and a personal target user or target group must exist. Organization
// equality constraints are skipped for the legacy global-staff namespace.
func validateAddressBookRuleFieldsGlobalStaff(tx *gorm.DB, rule *model.AddressBookCollectionRule, lockCollections bool) error {
	if err := validateAddressBookRuleCollection(tx, rule, lockCollections); err != nil {
		return err
	}
	switch rule.Type {
	case model.ShareAddressBookRuleTypePersonal:
		if rule.ToId == 0 {
			return gorm.ErrRecordNotFound
		}
		var user model.User
		if err := scopeSubqueryDB(tx).Select("id").
			Where("id = ?", rule.ToId).First(&user).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
	case model.ShareAddressBookRuleTypeGroup:
		if rule.ToId == 0 {
			return gorm.ErrRecordNotFound
		}
		var group model.Group
		if err := scopeSubqueryDB(tx).Select("id").
			Where("id = ?", rule.ToId).First(&group).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
	default:
		return ErrAddressBookCollectionRuleInvalid
	}
	return nil
}

func applyRuleUpdateFields(rule model.AddressBookCollectionRule, existing *model.AddressBookCollectionRule) model.AddressBookCollectionRule {
	effective := rule
	if existing == nil {
		return effective
	}
	if effective.UserId == 0 {
		effective.UserId = existing.UserId
	}
	if effective.CollectionId == 0 {
		effective.CollectionId = existing.CollectionId
	}
	if effective.Rule == 0 {
		effective.Rule = existing.Rule
	}
	if effective.Type == 0 {
		effective.Type = existing.Type
	}
	if effective.ToId == 0 {
		effective.ToId = existing.ToId
	}
	return effective
}

// lockRuleCollections locks every referenced collection in ascending id order
// before any existing-rule locking read, matching DeleteCollection's
// collection-then-children lock order.
func lockRuleCollections(tx *gorm.DB, ids ...uint) error {
	unique := make([]uint, 0, len(ids))
	seen := make(map[uint]struct{}, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	sort.Slice(unique, func(i, j int) bool { return unique[i] < unique[j] })
	for _, id := range unique {
		var collection model.AddressBookCollection
		err := scopeSubqueryDB(tx).Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id").Where("id = ?", id).First(&collection).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func prepareRuleWrite(tx *gorm.DB, rule *model.AddressBookCollectionRule, lockCollections bool) (*model.AddressBookCollectionRule, model.AddressBookCollectionRule, error) {
	if tx == nil || rule == nil {
		return nil, model.AddressBookCollectionRule{}, ErrAddressBookCollectionRuleInvalid
	}
	var existing *model.AddressBookCollectionRule
	if rule.Id > 0 {
		var row model.AddressBookCollectionRule
		if err := scopeSubqueryDB(tx).Where("id = ?", rule.Id).First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, model.AddressBookCollectionRule{}, gorm.ErrRecordNotFound
			}
			return nil, model.AddressBookCollectionRule{}, err
		}
		existing = &row
	}
	effective := applyRuleUpdateFields(*rule, existing)
	if lockCollections {
		initialCollections := make(map[uint]struct{}, 2)
		var ids []uint
		if existing != nil && existing.CollectionId != 0 {
			initialCollections[existing.CollectionId] = struct{}{}
			ids = append(ids, existing.CollectionId)
		}
		if effective.CollectionId != 0 {
			initialCollections[effective.CollectionId] = struct{}{}
			ids = append(ids, effective.CollectionId)
		}
		if err := lockRuleCollections(tx, ids...); err != nil {
			return nil, model.AddressBookCollectionRule{}, err
		}
		if existing != nil {
			var locked model.AddressBookCollectionRule
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ?", rule.Id).First(&locked).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil, model.AddressBookCollectionRule{}, gorm.ErrRecordNotFound
				}
				return nil, model.AddressBookCollectionRule{}, err
			}
			if locked.CollectionId != 0 {
				if _, ok := initialCollections[locked.CollectionId]; !ok {
					return nil, model.AddressBookCollectionRule{}, ErrAddressBookCollectionRuleInvalid
				}
			}
			existing = &locked
			effective = applyRuleUpdateFields(*rule, existing)
		}
	}
	if err := validateRuleWriteState(tx, rule, existing, effective, lockCollections); err != nil {
		return nil, model.AddressBookCollectionRule{}, err
	}
	return existing, effective, nil
}

func validateRuleWriteState(tx *gorm.DB, rule *model.AddressBookCollectionRule, existing *model.AddressBookCollectionRule, effective model.AddressBookCollectionRule, lockCollections bool) error {
	if existing != nil && rule.UserId != 0 && rule.UserId != existing.UserId {
		return ErrAddressBookCollectionRuleInvalid
	}
	if effective.UserId == 0 {
		return ErrAddressBookCollectionRuleInvalid
	}
	ownerOrg, ownerGlobalStaff, ownerOK, err := addressBookRuleOwner(tx, effective.UserId)
	if err != nil {
		return err
	}
	if !ownerOK {
		return gorm.ErrRecordNotFound
	}
	if existing != nil {
		existingOwnerOrg, existingGlobalStaff, existingOK, err := addressBookRuleOwner(tx, existing.UserId)
		if err != nil {
			return err
		}
		if !existingOK || existingGlobalStaff != ownerGlobalStaff || existingOwnerOrg != ownerOrg {
			return ErrAddressBookCollectionRuleInvalid
		}
	}
	if ownerGlobalStaff {
		if existing != nil {
			if err := validateAddressBookRuleFieldsGlobalStaff(tx, existing, lockCollections); err != nil {
				return err
			}
		}
		return validateAddressBookRuleFieldsGlobalStaff(tx, &effective, lockCollections)
	}
	if existing != nil {
		if err := validateAddressBookRuleFieldsOrg(tx, existing, ownerOrg, lockCollections); err != nil {
			return err
		}
	}
	return validateAddressBookRuleFieldsOrg(tx, &effective, ownerOrg, lockCollections)
}

func writeRuleUpdate(tx *gorm.DB, t *model.AddressBookCollectionRule, existing *model.AddressBookCollectionRule, effective model.AddressBookCollectionRule) error {
	res := tx.Model(t).Where("user_id = ?", existing.UserId).Updates(t)
	if res.Error != nil {
		return addressBookConflict(ErrAddressBookCollectionRuleExists, res.Error)
	}
	if res.RowsAffected == 1 {
		return nil
	}
	if res.RowsAffected > 1 {
		return gorm.ErrRecordNotFound
	}
	// MySQL reports changed rows: verify the still-present row with a locking
	// read and compare the final state instead of trusting a stale snapshot.
	var current model.AddressBookCollectionRule
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id", "user_id", "collection_id", "rule", "type", "to_id").
		Where("id = ?", t.Id).First(&current).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return gorm.ErrRecordNotFound
	}
	if err != nil {
		return err
	}
	if current.UserId != effective.UserId || current.CollectionId != effective.CollectionId ||
		current.Rule != effective.Rule || current.Type != effective.Type || current.ToId != effective.ToId {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (s *AddressBookService) CreateRule(t *model.AddressBookCollectionRule) error {
	if DB == nil {
		return errors.New("create address book collection rule: database is nil")
	}
	if t == nil || t.Id != 0 {
		return ErrAddressBookCollectionRuleInvalid
	}
	flagOn := organizationsFeatureEnabled()
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := lockAddressBookOwner(tx, t.UserId); err != nil {
			return err
		}
		if flagOn {
			if _, _, err := prepareRuleWrite(tx, t, true); err != nil {
				return err
			}
		}
		return addressBookConflict(ErrAddressBookCollectionRuleExists, tx.Create(t).Error)
	})
}

func (s *AddressBookService) ListRulesChecked(page, size uint, f func(tx *gorm.DB)) (*model.AddressBookCollectionRuleList, error) {
	res := &model.AddressBookCollectionRuleList{AddressBookCollectionRule: []*model.AddressBookCollectionRule{}}
	res.SetRequest(page, size)
	tx := DB.Model(&model.AddressBookCollectionRule{})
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
	if DB == nil {
		return errors.New("update address book collection rule: database is nil")
	}
	if t == nil {
		return ErrAddressBookCollectionRuleInvalid
	}
	if t.Id == 0 {
		return ErrAddressBookCollectionRuleInvalid
	}
	if !organizationsFeatureEnabled() {
		return DB.Transaction(func(tx *gorm.DB) error {
			var existing model.AddressBookCollectionRule
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ?", t.Id).First(&existing).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return gorm.ErrRecordNotFound
				}
				return err
			}
			effective := applyRuleUpdateFields(*t, &existing)
			return writeRuleUpdate(tx, t, &existing, effective)
		})
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		existing, effective, err := prepareRuleWrite(tx, t, true)
		if err != nil {
			return err
		}
		return writeRuleUpdate(tx, t, existing, effective)
	})
}

func (s *AddressBookService) DeleteRule(t *model.AddressBookCollectionRule) error {
	if DB == nil {
		return errors.New("delete address book collection rule: database is nil")
	}
	return DB.Delete(t).Error
}

// CheckCollectionOwnerChecked distinguishes a missing or foreign collection
// (false, nil) from a database failure.
func (s *AddressBookService) CheckCollectionOwnerChecked(uid uint, cid uint) (bool, error) {
	if DB == nil {
		return false, errors.New("check collection owner: database is nil")
	}
	p, err := s.CollectionInfoByIdChecked(cid)
	if err != nil {
		return false, err
	}
	if p == nil {
		return false, nil
	}
	return p.UserId == uid, nil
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

// BatchUpdateTagsOwned updates tags for the caller's owned rows and rejects the
// whole batch without mutating anything when any distinct requested row is
// foreign or missing.
func (s *AddressBookService) BatchUpdateTagsOwned(ownerID uint, rowIds []uint, tags []string) error {
	if DB == nil {
		return errors.New("update address book tags: database is nil")
	}
	unique := make([]uint, 0, len(rowIds))
	seen := make(map[uint]struct{}, len(rowIds))
	for _, id := range rowIds {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return gorm.ErrRecordNotFound
	}
	tagsv, err := json.Marshal(tags)
	if err != nil {
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var rows []model.AddressBook
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("row_id").
			Where("user_id = ? AND row_id IN ?", ownerID, unique).
			Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) != len(unique) {
			return gorm.ErrRecordNotFound
		}
		return tx.Model(&model.AddressBook{}).
			Where("user_id = ? AND row_id IN ?", ownerID, unique).
			Update("tags", tagsv).Error
	})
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
