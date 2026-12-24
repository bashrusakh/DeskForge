package model

import "rustdesk-server/api/model/custom_types"

// AddressBookPeerUniqueIndex is the identity of an address-book peer row: one
// row per (user_id, collection_id, id). The peer id alone is not an identity -
// the same device may be filed in the personal book (collection 0) and in
// several shared collections - and a row is never shared between users.
const AddressBookPeerUniqueIndex = "idx_address_books_user_id_collection_id_id"

// final String id;
// String hash; // personal ab hash password
// String password; // shared ab password
// String username; // pc username
// String hostname;
// String platform;
// String alias;
// List<dynamic> tags;
// bool forceAlwaysRelay = false;
// String rdpPort;
// String rdpUsername;
// bool online = false;
// String loginName; //login username
// bool? sameServer;

// AddressBook Personal
type AddressBook struct {
	RowId            uint                   `gorm:"primaryKey" json:"row_id"`
	Id               string                 `json:"id" gorm:"default:0;not null;index;uniqueIndex:idx_address_books_user_id_collection_id_id,priority:3"`
	Username         string                 `json:"username" gorm:"default:'';not null;"`
	Password         string                 `json:"-" gorm:"type:text;not null;"` // encrypted in storage
	Hostname         string                 `json:"hostname" gorm:"default:'';not null;"`
	Alias            string                 `json:"alias" gorm:"default:'';not null;"`
	Platform         string                 `json:"platform" gorm:"default:'';not null;"`
	Tags             custom_types.AutoJson  `json:"tags" gorm:"not null;" swaggertype:"array,string"`
	Hash             string                 `json:"-" gorm:"type:text;not null;"` // encrypted in storage
	UserId           uint                   `json:"user_id" gorm:"default:0;not null;index;uniqueIndex:idx_address_books_user_id_collection_id_id,priority:1"`
	ForceAlwaysRelay bool                   `json:"forceAlwaysRelay" gorm:"default:0;not null;"`
	RdpPort          string                 `json:"rdpPort" gorm:"default:'';not null;"`
	RdpUsername      string                 `json:"rdpUsername" gorm:"default:'';not null;"`
	Online           bool                   `json:"online" gorm:"default:0;not null;"`
	LoginName        string                 `json:"loginName" gorm:"default:'';not null;"`
	SameServer       bool                   `json:"sameServer" gorm:"default:0;not null;"`
	CollectionId     uint                   `json:"collection_id" gorm:"default:0;not null;index;uniqueIndex:idx_address_books_user_id_collection_id_id,priority:2"`
	Collection       *AddressBookCollection `json:"collection,omitempty"`
	// Deleted is computed per response from the peer projection: true when the
	// device's registration is gone and no matched row exists. Never persisted.
	Deleted bool `json:"deleted,omitempty" gorm:"-"`
	TimeModel
}

type AddressBookList struct {
	AddressBooks []*AddressBook `json:"list"`
	Pagination
}

// AddressBookSafe is the normal response view. Password and Hash are stored
// credentials used by typed write/protocol flows and are intentionally absent
// from this DTO; all unrelated address-book metadata remains available.
type AddressBookSafe struct {
	RowId            uint                   `json:"row_id"`
	Id               string                 `json:"id"`
	Username         string                 `json:"username"`
	Hostname         string                 `json:"hostname"`
	Alias            string                 `json:"alias"`
	Platform         string                 `json:"platform"`
	Tags             custom_types.AutoJson  `json:"tags" gorm:"not null;" swaggertype:"array,string"`
	UserId           uint                   `json:"user_id"`
	ForceAlwaysRelay bool                   `json:"forceAlwaysRelay"`
	RdpPort          string                 `json:"rdpPort"`
	RdpUsername      string                 `json:"rdpUsername"`
	Online           bool                   `json:"online"`
	Deleted          bool                   `json:"deleted,omitempty"`
	LoginName        string                 `json:"loginName"`
	SameServer       bool                   `json:"sameServer"`
	CollectionId     uint                   `json:"collection_id"`
	Collection       *AddressBookCollection `json:"collection,omitempty"`
	TimeModel
}

type AddressBookSafeList struct {
	AddressBooks []*AddressBookSafe `json:"list"`
	Pagination
}

// Safe returns the response-only address-book view without stored credentials.
func (a *AddressBook) Safe() *AddressBookSafe {
	if a == nil {
		return nil
	}
	return &AddressBookSafe{
		RowId:            a.RowId,
		Id:               a.Id,
		Username:         a.Username,
		Hostname:         a.Hostname,
		Alias:            a.Alias,
		Platform:         a.Platform,
		Tags:             a.Tags,
		UserId:           a.UserId,
		ForceAlwaysRelay: a.ForceAlwaysRelay,
		RdpPort:          a.RdpPort,
		RdpUsername:      a.RdpUsername,
		Online:           a.Online,
		Deleted:          a.Deleted,
		LoginName:        a.LoginName,
		SameServer:       a.SameServer,
		CollectionId:     a.CollectionId,
		Collection:       a.Collection,
		TimeModel:        a.TimeModel,
	}
}

// Safe returns a paginated response-only address-book view.
func (l *AddressBookList) Safe() *AddressBookSafeList {
	if l == nil {
		return nil
	}
	view := &AddressBookSafeList{Pagination: l.Pagination}
	if l.AddressBooks != nil {
		view.AddressBooks = make([]*AddressBookSafe, 0, len(l.AddressBooks))
		for _, addressBook := range l.AddressBooks {
			view.AddressBooks = append(view.AddressBooks, addressBook.Safe())
		}
	}
	return view
}

type AddressBookCollection struct {
	IdModel
	UserId uint   `json:"user_id" gorm:"default:0;not null;index"`
	Name   string `json:"name" gorm:"default:'';not null;" validate:"required"`
	TimeModel
}
type AddressBookCollectionList struct {
	AddressBookCollection []*AddressBookCollection `json:"list"`
	Pagination
}

const AddressBookCollectionRuleUniqueIndex = "idx_ab_rules_type_coll_to"

type AddressBookCollectionRule struct {
	IdModel
	UserId       uint `json:"user_id" gorm:"default:0;not null;index:idx_ab_rules_user_collection,priority:1"`
	CollectionId uint `json:"collection_id" gorm:"default:0;not null;index;uniqueIndex:idx_ab_rules_type_coll_to,priority:2;index:idx_ab_rules_user_collection,priority:2" validate:"required"`
	Rule         int  `json:"rule" gorm:"default:0;not null;index:idx_ab_rules_type_to_rule,priority:3" validate:"required,gte=1,lte=3"`                                                  // 0:  1:  2:   3:
	Type         int  `json:"type" gorm:"default:1;not null;index:idx_ab_rules_type_to_rule,priority:1;uniqueIndex:idx_ab_rules_type_coll_to,priority:1" validate:"required,gte=1,lte=2"` // 1:  2:
	ToId         uint `json:"to_id" gorm:"default:0;not null;index:idx_ab_rules_type_to_rule,priority:2;uniqueIndex:idx_ab_rules_type_coll_to,priority:3" validate:"required,gt=0"`
	TimeModel
}
type AddressBookCollectionRuleList struct {
	AddressBookCollectionRule []*AddressBookCollectionRule `json:"list"`
	Pagination
}

const (
	ShareAddressBookRuleTypePersonal = 1
	ShareAddressBookRuleTypeGroup    = 2
)
const (
	ShareAddressBookRuleRuleRead        = 1
	ShareAddressBookRuleRuleReadWrite   = 2
	ShareAddressBookRuleRuleFullControl = 3
)
