package service

import (
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/model"
	"strings"
)

type AddressBookService struct {
}

func (s *AddressBookService) Info(id string) *model.AddressBook {
	p := &model.AddressBook{}
	DB.Where("id = ?", id).First(p)
	return p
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
func (s *AddressBookService) ListByUserId(userId, page, pageSize uint) (res *model.AddressBookList) {
	res = s.List(page, pageSize, func(tx *gorm.DB) {
		tx.Where("user_id = ?", userId)
	})
	return
}
func (s *AddressBookService) ListByUserIds(userIds []uint, page, pageSize uint) (res *model.AddressBookList) {
	res = s.List(page, pageSize, func(tx *gorm.DB) {
		tx.Where("user_id in (?)", userIds)
	})
	return
}

// AddAddressBook inserts one entry through the quota-enforcing Create.
func (s *AddressBookService) AddAddressBook(ab *model.AddressBook) error {
	return s.Create(ab)
}

// UpdateAddressBook syncs one user's address book.
//
// The whole sync - read, quota count and write - is serialized by the quota
// lock, and the quota is counted before the write transaction starts: counting
// through the global pool after Begin would wait forever for the connection the
// transaction itself holds on a one-connection deployment. Every entry that does
// not exist yet is a new row, so an over-quota sync is rejected as a whole
// instead of truncated.
func (s *AddressBookService) UpdateAddressBook(abs []*model.AddressBook, userId uint) error {
	return license().WithQuotaLock(func(check func(name string, additional uint64) error) error {
		var dbABs []*model.AddressBook
		if err := DB.Where("user_id = ?", userId).Find(&dbABs).Error; err != nil {
			return err
		}
		aBIds := make(map[string]*model.AddressBook)
		for _, ab := range abs {
			aBIds[ab.Id] = ab
		}
		dbABIds := make(map[string]*model.AddressBook)
		for _, dbAb := range dbABs {
			dbABIds[dbAb.Id] = dbAb
		}
		newEntries := 0
		for id := range aBIds {
			if _, ok := dbABIds[id]; !ok {
				newEntries++
			}
		}
		if newEntries > 0 {
			if err := check(model.LicenseQuotaAddressBookEntries, uint64(newEntries)); err != nil {
				return err
			}
		}
		return DB.Transaction(func(tx *gorm.DB) error {
			for id, ab := range aBIds {
				dbAB, ok := dbABIds[id]
				ab.UserId = userId
				if !ok {
					if ab.Platform == "" || ab.Username == "" || ab.Hostname == "" {
						// Resolve the peer through the transaction: with one
						// connection, using the global pool here would wait for
						// the connection the transaction holds.
						peer := &model.Peer{}
						if err := tx.Where("id = ?", ab.Id).Limit(1).Find(peer).Error; err != nil {
							return err
						}
						if peer.RowId != 0 {
							ab.Platform = s.PlatformFromOs(peer.Os)
							ab.Username = peer.Username
							ab.Hostname = peer.Hostname
						}
					}
					if err := tx.Create(ab).Error; err != nil {
						return err
					}
				} else {
					// Normal response DTOs intentionally omit stored credentials. When a
					// client sends back such a typed address-book snapshot, preserve the
					// existing values rather than clearing them because they were not
					// user-authored in this update.
					if ab.Password == "" {
						ab.Password = dbAB.Password
					}
					if ab.Hash == "" {
						ab.Hash = dbAB.Hash
					}
					if err := tx.Model(&model.AddressBook{}).Where("row_id = ?", dbAB.RowId).Updates(ab).Error; err != nil {
						return err
					}
				}
			}
			for id, dbAB := range dbABIds {
				if _, ok := aBIds[id]; !ok {
					if err := tx.Delete(dbAB).Error; err != nil {
						return err
					}
				}
			}
			return nil
		})
	})
}

func (s *AddressBookService) List(page, pageSize uint, where func(tx *gorm.DB)) *model.AddressBookList {
	res, _ := s.ListChecked(page, pageSize, where)
	return res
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
	return license().WithQuotas([]string{model.LicenseQuotaAddressBookEntries}, func() error {
		return DB.Create(u).Error
	})
}
func (s *AddressBookService) Delete(u *model.AddressBook) error {
	return DB.Delete(u).Error
}

// Update
func (s *AddressBookService) Update(u *model.AddressBook) error {
	return DB.Model(u).Updates(u).Error
}

// UpdateByMap
func (s *AddressBookService) UpdateByMap(u *model.AddressBook, data map[string]interface{}) error {
	return DB.Model(u).Updates(data).Error
}

// UpdateAll
func (s *AddressBookService) UpdateAll(u *model.AddressBook) error {
	if u == nil {
		return gorm.ErrInvalidData
	}
	var existing model.AddressBook
	if err := DB.Where("row_id = ?", u.RowId).First(&existing).Error; err != nil {
		return err
	}
	// Safe response DTOs omit credentials. Treat empty credential fields as
	// "unchanged" at this typed write boundary so editing a redacted row does
	// not destroy its stored password/hash.
	if u.Password == "" {
		u.Password = existing.Password
	}
	if u.Hash == "" {
		u.Hash = existing.Hash
	}
	return DB.Model(u).Select("*").Omit("created_at").Updates(u).Error
}

// ShareByWebClient
func (s *AddressBookService) ShareByWebClient(m *model.ShareRecord) error {
	if m == nil || !model.ValidShareDuration(m.Expire) {
		return errors.New("invalid share duration")
	}
	m.ShareToken = uuid.New().String()
	return DB.Create(m).Error
}

// SharedPeer
func (s *AddressBookService) SharedPeer(shareToken string) *model.ShareRecord {
	m := &model.ShareRecord{}
	DB.Where("share_token = ?", shareToken).First(m)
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
func (s *AddressBookService) ListByUserIdAndCollectionId(userId, cid, page, pageSize uint) (res *model.AddressBookList) {
	res = s.List(page, pageSize, func(tx *gorm.DB) {
		tx.Where("user_id = ? and collection_id = ?", userId, cid)
	})
	return
}
func (s *AddressBookService) ListCollection(page, pageSize uint, where func(tx *gorm.DB)) *model.AddressBookCollectionList {
	res, _ := s.ListCollectionChecked(page, pageSize, where)
	return res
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
func (s *AddressBookService) ListCollectionByIds(ids []uint) (res []*model.AddressBookCollection) {
	DB.Where("id in ?", ids).Find(&res)
	return res
}

func (s *AddressBookService) ListCollectionByUserId(userId uint) (res *model.AddressBookCollectionList) {
	res = s.ListCollection(1, 100, func(tx *gorm.DB) {
		tx.Where("user_id = ?", userId)
	})
	return
}
func (s *AddressBookService) CollectionInfoById(id uint) *model.AddressBookCollection {
	p := &model.AddressBookCollection{}
	DB.Where("id = ?", id).First(p)
	return p
}

func (s *AddressBookService) CollectionReadRules(user *model.User) (res []*model.AddressBookCollectionRule) {
	// personalRules
	var personalRules []*model.AddressBookCollectionRule
	tx2 := DB.Model(&model.AddressBookCollectionRule{})
	tx2.Where("type = ? and to_id = ? and rule > 0", model.ShareAddressBookRuleTypePersonal, user.Id).Find(&personalRules)
	res = append(res, personalRules...)

	//group
	var groupRules []*model.AddressBookCollectionRule
	tx3 := DB.Model(&model.AddressBookCollectionRule{})
	tx3.Where("type = ? and to_id = ? and rule > 0", model.ShareAddressBookRuleTypeGroup, user.GroupId).Find(&groupRules)
	res = append(res, groupRules...)
	return
}

func (s *AddressBookService) UserMaxRule(user *model.User, uid, cid uint) int {
	// ismy?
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

func (s *AddressBookService) CheckUserReadPrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleRead
}
func (s *AddressBookService) CheckUserWritePrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleReadWrite
}
func (s *AddressBookService) CheckUserFullControlPrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleFullControl
}

func (s *AddressBookService) CreateCollection(t *model.AddressBookCollection) error {
	return DB.Create(t).Error
}

func (s *AddressBookService) UpdateCollection(t *model.AddressBookCollection) error {
	return DB.Model(t).Updates(t).Error
}

func (s *AddressBookService) DeleteCollection(t *model.AddressBookCollection) error {
	//гЂЃпјЊ
	tx := DB.Begin()
	tx.Where("collection_id = ?", t.Id).Delete(&model.AddressBookCollectionRule{})
	tx.Where("collection_id = ?", t.Id).Delete(&model.AddressBook{})
	tx.Delete(t)
	return tx.Commit().Error
}

func (s *AddressBookService) RuleInfoById(u uint) *model.AddressBookCollectionRule {
	p := &model.AddressBookCollectionRule{}
	DB.Where("id = ?", u).First(p)
	return p
}
func (s *AddressBookService) RulePersonalInfoByToIdAndCid(toid, cid uint) *model.AddressBookCollectionRule {
	return s.RuleInfoByToIdAndCid(model.ShareAddressBookRuleTypePersonal, toid, cid)
}
func (s *AddressBookService) RuleInfoByToIdAndCid(t int, toid, cid uint) *model.AddressBookCollectionRule {
	p := &model.AddressBookCollectionRule{}
	DB.Where("type = ? and to_id = ? and collection_id = ?", t, toid, cid).First(p)
	return p
}
func (s *AddressBookService) CreateRule(t *model.AddressBookCollectionRule) error {
	return DB.Create(t).Error
}

func (s *AddressBookService) ListRules(page uint, size uint, f func(tx *gorm.DB)) *model.AddressBookCollectionRuleList {
	res, _ := s.ListRulesChecked(page, size, f)
	return res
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
	return DB.Model(t).Updates(t).Error
}

func (s *AddressBookService) DeleteRule(t *model.AddressBookCollectionRule) error {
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
