package service

import (
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/model"
)

type TagService struct {
}

func (s *TagService) Info(id uint) *model.Tag {
	p := &model.Tag{}
	DB.Where("id = ?", id).First(p)
	return p
}

// InfoByUserIdAndNameAndCollectionIdChecked distinguishes an absent tag from a
// database failure.
func (s *TagService) InfoByUserIdAndNameAndCollectionIdChecked(userid uint, name string, cid uint) (*model.Tag, error) {
	if DB == nil {
		return nil, errors.New("load tag: database is nil")
	}
	var p model.Tag
	err := DB.Where("user_id = ? and name = ? and collection_id = ?", userid, name, cid).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *TagService) InfoByUserIdAndNameAndCollectionId(userid uint, name string, cid uint) *model.Tag {
	p, err := s.InfoByUserIdAndNameAndCollectionIdChecked(userid, name, cid)
	if err != nil || p == nil {
		return &model.Tag{}
	}
	return p
}

// ListByUserIdAndCollectionIdChecked lists a collection's tags in name order
// and distinguishes database errors from an empty result.
func (s *TagService) ListByUserIdAndCollectionIdChecked(userId, cid uint) (*model.TagList, error) {
	return s.ListChecked(1, 1000, func(tx *gorm.DB) {
		tx.Where("user_id = ? and collection_id = ?", userId, cid)
		tx.Order("name asc")
	})
}

// InfoByIdChecked distinguishes an absent tag from a database failure.
func (s *TagService) InfoByIdChecked(id uint) (*model.Tag, error) {
	if DB == nil {
		return nil, errors.New("load tag: database is nil")
	}
	var u model.Tag
	err := DB.Where("id = ?", id).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// InfoByIdAndOwnerChecked loads a tag owned by ownerID and distinguishes an
// absent or foreign-owned row (nil, nil) from a database failure.
func (s *TagService) InfoByIdAndOwnerChecked(ownerID, id uint) (*model.Tag, error) {
	if DB == nil {
		return nil, errors.New("load tag: database is nil")
	}
	var u model.Tag
	err := DB.Where("id = ? AND user_id = ?", id, ownerID).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// InfoById id
func (s *TagService) InfoById(id uint) *model.Tag {
	u, err := s.InfoByIdChecked(id)
	if err != nil || u == nil {
		return &model.Tag{}
	}
	return u
}

// ListChecked distinguishes database errors from an empty directory.
func (s *TagService) ListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.TagList, error) {
	res := &model.TagList{Tags: []*model.Tag{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.Tag{})
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.Tags).Error; err != nil {
		return res, err
	}
	return res, nil
}

// ErrTagCollectionOwnerInvalid rejects a tag whose collection is missing or
// owned by another user.
var ErrTagCollectionOwnerInvalid = errors.New("invalid tag collection owner")

// validateTagCollectionOwner enforces that a non-zero collection exists and
// belongs to the tag's effective owner. The locking read serializes with
// DeleteCollection, which also locks the collection before its tag children.
func validateTagCollectionOwner(db *gorm.DB, userId, collectionId uint) error {
	if collectionId == 0 {
		return nil
	}
	if userId == 0 {
		return ErrTagCollectionOwnerInvalid
	}
	var collection model.AddressBookCollection
	err := db.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id", "user_id").First(&collection, collectionId).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrTagCollectionOwnerInvalid
	}
	if err != nil {
		return fmt.Errorf("load tag collection: %w", err)
	}
	if collection.UserId != userId {
		return ErrTagCollectionOwnerInvalid
	}
	return nil
}

// Create persists a personal tag. A non-zero collection must exist and belong
// to the tag's user so tag ownership cannot cross user boundaries. A supplied
// Collection association is never persisted or allowed to override the
// validated CollectionId.
func (s *TagService) Create(u *model.Tag) error {
	if u == nil || u.Id != 0 {
		return gorm.ErrInvalidData
	}
	if DB == nil {
		return errors.New("create tag: database is nil")
	}
	stored := *u
	stored.Collection = nil
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if err := validateTagCollectionOwner(tx, stored.UserId, stored.CollectionId); err != nil {
			return err
		}
		return tx.Omit(clause.Associations).Create(&stored).Error
	}); err != nil {
		return err
	}
	u.Id = stored.Id
	u.TimeModel = stored.TimeModel
	return nil
}

// Update persists administrative tag changes by primary key. Association
// values are ignored, collection ownership is checked for the effective owner
// and final collection, and a vanished row reports not found.
func (s *TagService) Update(u *model.Tag) error {
	if u == nil || u.Id == 0 {
		return gorm.ErrInvalidData
	}
	if DB == nil {
		return errors.New("update tag: database is nil")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var precheck model.Tag
		if err := tx.Select("id").Where("id = ?", u.Id).First(&precheck).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
		if err := validateTagCollectionOwner(tx, u.UserId, u.CollectionId); err != nil {
			return err
		}
		var existing model.Tag
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", u.Id).First(&existing).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
		res := tx.Model(&model.Tag{}).
			Where("id = ?", u.Id).
			Updates(map[string]interface{}{
				"name":          u.Name,
				"user_id":       u.UserId,
				"color":         u.Color,
				"collection_id": u.CollectionId,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			return nil
		}
		if res.RowsAffected > 1 {
			return gorm.ErrRecordNotFound
		}
		// MySQL reports changed rows, not matched rows: verify the stored row
		// with a locking read and compare the requested final state instead of
		// trusting a possibly stale snapshot re-read.
		var current model.Tag
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id", "name", "user_id", "color", "collection_id").
			Where("id = ?", u.Id).First(&current).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
		if current.Name != u.Name || current.UserId != u.UserId ||
			current.Color != u.Color || current.CollectionId != u.CollectionId {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// UpdateOwned applies personal tag changes under an owner-scoped write. The
// owner predicate is part of the UPDATE statement itself, and any collection
// move must target a collection owned by ownerID.
func (s *TagService) UpdateOwned(u *model.Tag, ownerID uint) error {
	if u == nil || u.Id == 0 || ownerID == 0 || u.UserId != ownerID {
		return gorm.ErrInvalidData
	}
	return s.updateOwnedTag(u, ownerID, nil)
}

// UpdateOwnedInCollection applies address-book tag changes without allowing
// the tag to leave its owner or collection.
func (s *TagService) UpdateOwnedInCollection(u *model.Tag, ownerID, collectionID uint) error {
	if u == nil || u.Id == 0 || ownerID == 0 || u.UserId != ownerID || u.CollectionId != collectionID {
		return gorm.ErrInvalidData
	}
	scope := collectionID
	return s.updateOwnedTag(u, ownerID, &scope)
}

func (s *TagService) updateOwnedTag(u *model.Tag, ownerID uint, collectionScope *uint) error {
	if DB == nil {
		return errors.New("update tag: database is nil")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		finalCollectionID := u.CollectionId
		if collectionScope != nil {
			finalCollectionID = *collectionScope
		}
		scoped := func() *gorm.DB {
			query := tx.Where("id = ? AND user_id = ?", u.Id, ownerID)
			if collectionScope != nil {
				query = query.Where("collection_id = ?", *collectionScope)
			}
			return query
		}
		var precheck model.Tag
		if err := scoped().Select("id").First(&precheck).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
		if err := validateTagCollectionOwner(tx, ownerID, finalCollectionID); err != nil {
			return err
		}
		var existing model.Tag
		if err := scoped().Clauses(clause.Locking{Strength: "UPDATE"}).First(&existing).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
		updates := map[string]interface{}{
			"name":  u.Name,
			"color": u.Color,
		}
		write := tx.Model(&model.Tag{}).Where("id = ? AND user_id = ?", u.Id, ownerID)
		if collectionScope != nil {
			write = write.Where("collection_id = ?", *collectionScope)
		} else {
			updates["collection_id"] = u.CollectionId
		}
		res := write.Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			return nil
		}
		if res.RowsAffected > 1 {
			return gorm.ErrRecordNotFound
		}
		// MySQL reports changed rows, not matched rows: verify the owner-scoped
		// row with a locking read so only a real no-op succeeds.
		var current model.Tag
		if err := scoped().Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id", "name", "color", "user_id", "collection_id").First(&current).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
		if current.Name != u.Name || current.Color != u.Color ||
			(collectionScope == nil && current.CollectionId != u.CollectionId) {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// Delete removes a tag by primary key for administrative callers. A vanished
// row reports not found.
func (s *TagService) Delete(u *model.Tag) error {
	if u == nil || u.Id == 0 {
		return gorm.ErrInvalidData
	}
	if DB == nil {
		return errors.New("delete tag: database is nil")
	}
	res := DB.Where("id = ?", u.Id).Delete(&model.Tag{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// DeleteOwned removes one tag owned by ownerID under an owner-scoped delete.
func (s *TagService) DeleteOwned(ownerID, id uint) error {
	return s.deleteOwnedTag(ownerID, nil, id)
}

// DeleteOwnedInCollection removes one tag inside an owner's collection.
func (s *TagService) DeleteOwnedInCollection(ownerID, collectionID, id uint) error {
	scope := collectionID
	return s.deleteOwnedTag(ownerID, &scope, id)
}

func (s *TagService) deleteOwnedTag(ownerID uint, collectionScope *uint, id uint) error {
	if DB == nil {
		return errors.New("delete tag: database is nil")
	}
	if ownerID == 0 || id == 0 {
		return gorm.ErrRecordNotFound
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		query := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND user_id = ?", id, ownerID)
		if collectionScope != nil {
			query = query.Where("collection_id = ?", *collectionScope)
		}
		var existing model.Tag
		if err := query.First(&existing).Error; err != nil {
			return err
		}
		deletion := tx.Where("id = ? AND user_id = ?", id, ownerID)
		if collectionScope != nil {
			deletion = deletion.Where("collection_id = ?", *collectionScope)
		}
		res := deletion.Delete(&model.Tag{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}
