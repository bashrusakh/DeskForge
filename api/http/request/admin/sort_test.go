package admin

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

func TestSortAllowlist(t *testing.T) {
	for _, query := range []SortQuery{
		{SortBy: "username; DROP TABLE users"},
		{SortBy: "password"},
		{SortBy: "username", SortOrder: "desc; DROP TABLE users"},
		{SortOrder: "asc"},
		{SortBy: "status"},
	} {
		if _, err := query.UserOrder(); err == nil {
			t.Errorf("accepted invalid user sort: %+v", query)
		}
	}
	if _, err := (SortQuery{SortBy: "created_at"}).GroupOrder(); err == nil {
		t.Fatal("groups must expose only name sorting")
	}
	if _, err := (SortQuery{SortBy: "version"}).PeerOrder(); err == nil {
		t.Fatal("versions must not be sorted lexically")
	}
}

func TestUserOrderBeforePagination(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatal(err)
	}
	for _, user := range []model.User{
		{Username: "test-d", Nickname: "B"},
		{Username: "test-c", Nickname: "A"},
		{Username: "other", Nickname: "A"},
		{Username: "test-b", Nickname: "A"},
		{Username: "test-a", Nickname: "C"},
	} {
		if err := db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
	}
	order, err := (SortQuery{SortBy: "nickname", SortOrder: "asc"}).UserOrder()
	if err != nil {
		t.Fatal(err)
	}
	for page, want := range [][]string{{"test-c", "test-b"}, {"test-d", "test-a"}} {
		tx := db.Model(&model.User{}).Where("username LIKE ?", "test-%")
		tx.Clauses(order)
		var total int64
		if err := tx.Count(&total).Error; err != nil || total != 4 {
			t.Fatalf("count = %d, err = %v", total, err)
		}
		var rows []model.User
		if err := tx.Offset(page * 2).Limit(2).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != len(want) {
			t.Fatalf("page %d: %+v", page, rows)
		}
		for i, name := range want {
			if rows[i].Username != name {
				t.Fatalf("page %d row %d = %s, want %s", page, i, rows[i].Username, name)
			}
		}
	}
}

func TestPeerOrderUsesNumericTimestampAndStringID(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.Peer{}); err != nil {
		t.Fatal(err)
	}
	for _, peer := range []model.Peer{
		{Id: "9", LastOnlineTime: 9, UserId: 1},
		{Id: "10", LastOnlineTime: 10, UserId: 1},
		{Id: "002", LastOnlineTime: 100, UserId: 1},
		{Id: "foreign", LastOnlineTime: 999, UserId: 2},
	} {
		if err := db.Create(&peer).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		field, direction string
		want []string
	}{
		{"last_online_time", "desc", []string{"002", "10", "9"}},
		{"id", "asc", []string{"002", "10", "9"}},
	} {
		order, err := (SortQuery{SortBy: tc.field, SortOrder: tc.direction}).PeerOrder()
		if err != nil {
			t.Fatal(err)
		}
		var rows []model.Peer
		if err := db.Where("user_id = ?", 1).Clauses(order).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != len(tc.want) {
			t.Fatalf("scope lost: %+v", rows)
		}
		for i, id := range tc.want {
			if rows[i].Id != id {
				t.Fatalf("%s row %d = %s, want %s", tc.field, i, rows[i].Id, id)
			}
		}
	}
}

func TestAddressBookSortFields(t *testing.T) {
	if _, err := (SortQuery{SortBy: "hash"}).AddressBookOrder(); err == nil {
		t.Fatal("stored credentials must not be sortable")
	}
	if _, err := (SortQuery{SortBy: "owner"}).CollectionOrder(false); err == nil {
		t.Fatal("personal collection owner sort must be rejected")
	}
	if _, err := (SortQuery{SortBy: "name"}).TagOrder(); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryOrder(t *testing.T) {
	order, err := (SortQuery{}).HistoryOrder(false, false)
	if err != nil || len(order.Columns) != 2 || order.Columns[0].Column.Name != "created_at" || !order.Columns[0].Desc || order.Columns[1].Column.Name != "id" {
		t.Fatalf("unexpected default history order: %+v, %v", order, err)
	}
	for _, field := range []string{"close_time", "expired_at", "token", "expire"} {
		if _, err := (SortQuery{SortBy: field}).HistoryOrder(false, false); err == nil {
			t.Fatalf("unexpected permitted sort field: %s", field)
		}
	}
	order, err = (SortQuery{SortBy: "expired_at", SortOrder: "asc"}).HistoryOrder(false, true)
	if err != nil || order.Columns[0].Column.Name != "expired_at" || order.Columns[0].Desc {
		t.Fatalf("unexpected expiry order: %+v, %v", order, err)
	}
}

func TestShareRecordOrder(t *testing.T) {
	for _, query := range []SortQuery{
		{SortBy: "expire"}, {SortBy: "share_token"}, {SortBy: "expires_at", SortOrder: "desc; DROP TABLE users"},
	} {
		if _, err := query.ShareRecordOrder(); err == nil {
			t.Fatalf("accepted invalid share sort: %+v", query)
		}
	}
	order, err := (SortQuery{SortBy: "expires_at", SortOrder: "desc"}).ShareRecordOrder()
	if err != nil || len(order.Columns) != 2 || order.Columns[0].Column.Name != "expires_at" || !order.Columns[0].Desc || order.Columns[1].Column.Name != "id" {
		t.Fatalf("unexpected share expiry order: %+v, %v", order, err)
	}
	order, err = (SortQuery{}).ShareRecordOrder()
	if err != nil || order.Columns[0].Column.Name != "created_at" || !order.Columns[0].Desc {
		t.Fatalf("unexpected share default order: %+v, %v", order, err)
	}
}
