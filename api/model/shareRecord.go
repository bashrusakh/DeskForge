package model

import "time"

// MaxShareExpirySeconds is the largest whole-second duration representable by time.Duration.
const MaxShareExpirySeconds int64 = (1<<63 - 1) / int64(time.Second)

// Share credentials are either a legacy precomputed salted hash (base64) or
// a device password to be hashed by the client when it receives the peer salt.
const (
	ShareCredentialHash     = "hash"
	ShareCredentialPassword = "password"
)

const ShareRecordTokenUniqueIndex = "idx_share_records_share_token"

type ShareRecord struct {
	IdModel
	UserId           uint   `json:"user_id" gorm:"default:0;not null;index"`
	PeerId           string `json:"peer_id" gorm:"default:'';not null;index"`
	ShareToken       string `json:"-" gorm:"default:'';not null;uniqueIndex:idx_share_records_share_token"`
	PasswordType     string `json:"password_type" gorm:"default:'';not null;"`
	Password         string `json:"-" gorm:"type:text;not null;"` // encrypted in storage
	CredentialFormat string `json:"-" gorm:"size:16;not null;default:hash"`
	Expire           int64  `json:"expire" gorm:"default:0;not null;"`
	TimeModel
}

// ValidShareDuration accepts unlimited shares (0) and positive durations
// representable without overflowing time.Duration.
func ValidShareDuration(seconds int64) bool {
	return seconds >= 0 && seconds <= MaxShareExpirySeconds
}

// Expiry returns the finite expiry and whether the record is valid.
// A nil expiry with valid=true denotes an unlimited share.
func (r *ShareRecord) Expiry() (expiry *time.Time, valid bool) {
	if r == nil || !ValidShareDuration(r.Expire) {
		return nil, false
	}
	if r.Expire == 0 {
		return nil, true
	}
	created := time.Time(r.CreatedAt)
	if created.IsZero() {
		return nil, false
	}
	value := created.Add(time.Duration(r.Expire) * time.Second)
	return &value, true
}

// ShareRecordList
type ShareRecordList struct {
	ShareRecords []*ShareRecord `json:"list,omitempty"`
	Pagination
}

// ShareRecordSafe is the response view for administrative and personal share
// record lists. ShareToken, PasswordType, and Password remain available on
// ShareRecord for internal reads and write/input handling, but never cross
// these response boundaries.
type ShareRecordSafe struct {
	Id        uint   `json:"id"`
	UserId    uint   `json:"user_id"`
	PeerId    string `json:"peer_id"`
	Expire    int64  `json:"expire"`
	ExpiresAt *int64 `json:"expires_at"` // Unix seconds; null for unlimited or unavailable expiry.
	TimeModel
}

// ShareRecordSafeList is the paginated response view for share records.
type ShareRecordSafeList struct {
	ShareRecords []*ShareRecordSafe `json:"list,omitempty"`
	Pagination
}

// Safe returns a share record without its bearer token or credentials.
func (r *ShareRecord) Safe() *ShareRecordSafe {
	if r == nil {
		return nil
	}
	var expiresAt *int64
	if expiry, valid := r.Expiry(); valid && expiry != nil {
		value := expiry.Unix()
		expiresAt = &value
	}
	return &ShareRecordSafe{
		Id:        r.Id,
		UserId:    r.UserId,
		PeerId:    r.PeerId,
		Expire:    r.Expire,
		ExpiresAt: expiresAt,
		TimeModel: r.TimeModel,
	}
}

// Safe returns a paginated share-record response without bearer tokens or
// credentials.
func (l *ShareRecordList) Safe() *ShareRecordSafeList {
	if l == nil {
		return nil
	}
	view := &ShareRecordSafeList{Pagination: l.Pagination}
	if l.ShareRecords != nil {
		view.ShareRecords = make([]*ShareRecordSafe, 0, len(l.ShareRecords))
		for _, record := range l.ShareRecords {
			view.ShareRecords = append(view.ShareRecords, record.Safe())
		}
	}
	return view
}
