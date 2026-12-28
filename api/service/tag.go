package service

import (
	"errors"
	"fmt"

	"gorm.io/gorm"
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

// Create persists a personal tag. A non-zero collection must exist and belong
// to the tag's user so tag ownership cannot cross user boundaries.
func (s *TagService) Create(u *model.Tag) error {
	if u == nil {
		return gorm.ErrInvalidData
	}
	if DB == nil {
		return errors.New("create tag: database is nil")
	}
	if u.CollectionId > 0 {
		if u.UserId == 0 {
			return ErrTagCollectionOwnerInvalid
		}
		var collection model.AddressBookCollection
		err := DB.Select("id", "user_id").First(&collection, u.CollectionId).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrTagCollectionOwnerInvalid
		}
		if err != nil {
			return fmt.Errorf("load tag collection: %w", err)
		}
		if collection.UserId != u.UserId {
			return ErrTagCollectionOwnerInvalid
		}
	}
	res := DB.Create(u).Error
	return res
}
func (s *TagService) Delete(u *model.Tag) error {
	if DB == nil {
		return errors.New("delete tag: database is nil")
	}
	return DB.Delete(u).Error
}

// Update
func (s *TagService) Update(u *model.Tag) error {
	if DB == nil {
		return errors.New("update tag: database is nil")
	}
	return DB.Model(u).Select("*").Omit("created_at").Updates(u).Error
}
