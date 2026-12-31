package service

import (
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
func (s *TagService) InfoByUserIdAndNameAndCollectionId(userid uint, name string, cid uint) *model.Tag {
	p := &model.Tag{}
	DB.Where("user_id = ? and name = ? and collection_id = ?", userid, name, cid).First(p)
	return p
}

// ListByUserIdAndCollectionIdChecked lists a collection's tags in name order
// and distinguishes database errors from an empty result.
func (s *TagService) ListByUserIdAndCollectionIdChecked(userId, cid uint) (*model.TagList, error) {
	return s.listByUserIdAndCollectionId(GlobalScope(), userId, cid)
}

// ListByUserIdAndCollectionIdInScope lists collection tags whose owner belongs
// to scope.
func (s *TagService) ListByUserIdAndCollectionIdInScope(scope Scope, userId, cid uint) (*model.TagList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.listByUserIdAndCollectionId(scope, userId, cid)
}

func (s *TagService) listByUserIdAndCollectionId(scope Scope, userId, cid uint) (*model.TagList, error) {
	return s.listChecked(scope, 1, 1000, func(tx *gorm.DB) {
		tx.Where("user_id = ? and collection_id = ?", userId, cid)
		tx.Order("name asc")
	})
}

// InfoById id
func (s *TagService) InfoById(id uint) *model.Tag {
	u := &model.Tag{}
	DB.Where("id = ?", id).First(u)
	return u
}

// ListChecked distinguishes database errors from an empty directory.
func (s *TagService) ListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.TagList, error) {
	return s.listChecked(GlobalScope(), page, pageSize, where)
}

// ListInScope pages tags whose owner belongs to scope.
func (s *TagService) ListInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.TagList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return s.listChecked(scope, page, pageSize, where)
}

func (s *TagService) listChecked(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.TagList, error) {
	res := &model.TagList{Tags: []*model.Tag{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx, err := personalScopeQuery(DB.Model(&model.Tag{}), scope, "user_id")
	if err != nil {
		return nil, err
	}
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

// Create
func (s *TagService) Create(u *model.Tag) error {
	if organizationsFeatureEnabled() {
		if err := validateTagForWrite(u, 0); err != nil {
			return err
		}
	}
	res := DB.Create(u).Error
	return res
}

// CreateInScope validates the owner inside scope before inserting a tag.
func (s *TagService) CreateInScope(scope Scope, u *model.Tag) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if u == nil || u.UserId == 0 {
		return gorm.ErrInvalidData
	}
	if _, err := loadUserInScope(DB, scope, u.UserId); err != nil {
		return err
	}
	return s.Create(u)
}

// UpdateInScope validates the existing tag and target owner inside scope.
func (s *TagService) UpdateInScope(scope Scope, u *model.Tag) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if u == nil || u.Id == 0 {
		return gorm.ErrInvalidData
	}
	tx, err := personalScopeQuery(DB.Model(&model.Tag{}), scope, "user_id")
	if err != nil {
		return err
	}
	var existing model.Tag
	if err := tx.Where("id = ?", u.Id).First(&existing).Error; err != nil {
		return err
	}
	if u.UserId != 0 {
		if _, err := loadUserInScope(DB, scope, u.UserId); err != nil {
			return err
		}
	}
	return s.Update(u)
}

// DeleteInScope verifies the tag row and owner belong to scope before delete.
func (s *TagService) DeleteInScope(scope Scope, u *model.Tag) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if u == nil || u.Id == 0 {
		return gorm.ErrInvalidData
	}
	tx, err := personalScopeQuery(DB.Model(&model.Tag{}), scope, "user_id")
	if err != nil {
		return err
	}
	var count int64
	if err := tx.Where("id = ?", u.Id).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return gorm.ErrRecordNotFound
	}
	return s.Delete(u)
}

// TagsByNamesInScope loads every distinct tag name for one owner and
// collection inside scope; a missing or foreign name rejects the whole batch.
func (s *TagService) TagsByNamesInScope(scope Scope, userId, cid uint, names []string) ([]*model.Tag, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	unique := make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		unique = append(unique, name)
	}
	if len(unique) == 0 {
		return []*model.Tag{}, nil
	}
	tx, err := personalScopeQuery(DB.Model(&model.Tag{}), scope, "user_id")
	if err != nil {
		return nil, err
	}
	var rows []*model.Tag
	if err := tx.Where("user_id = ? AND collection_id = ? AND name IN (?)", userId, cid, unique).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) != len(unique) {
		return nil, gorm.ErrRecordNotFound
	}
	return rows, nil
}

func (s *TagService) Delete(u *model.Tag) error {
	return DB.Delete(u).Error
}

// Update
func (s *TagService) Update(u *model.Tag) error {
	if organizationsFeatureEnabled() {
		if err := validateTagForWrite(u, u.Id); err != nil {
			return err
		}
	}
	return DB.Model(u).Select("*").Omit("created_at").Updates(u).Error
}

func validateTagForWrite(u *model.Tag, existingID uint) error {
	if u == nil {
		return gorm.ErrInvalidData
	}
	ownerID := u.UserId
	if ownerID == 0 && existingID != 0 {
		var existing model.Tag
		if err := DB.Select("id", "user_id").First(&existing, existingID).Error; err != nil {
			return err
		}
		ownerID = existing.UserId
	}
	if ownerID == 0 {
		return gorm.ErrInvalidData
	}
	var owner model.User
	if err := DB.Select("id", "organization_id").First(&owner, ownerID).Error; err != nil {
		return err
	}
	if u.CollectionId > 0 {
		var collection model.AddressBookCollection
		if err := DB.Select("id", "user_id").First(&collection, u.CollectionId).Error; err != nil {
			return err
		}
		if collection.UserId != ownerID {
			return gorm.ErrInvalidData
		}
	}
	return nil
}
