package my

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func newMyLegacyDenialFixture(t *testing.T) *myAddressBookFixture {
	t.Helper()
	f := newMyAddressBookFixture(t, false)
	service.AllService.TagService = &service.TagService{}
	return f
}

type myLegacyDenialCase struct {
	name    string
	op      string
	foreign bool
}

func myLegacyDenialCases() []myLegacyDenialCase {
	return []myLegacyDenialCase{
		{name: "update foreign", op: "update", foreign: true},
		{name: "update missing", op: "update"},
		{name: "delete foreign", op: "delete", foreign: true},
		{name: "delete missing", op: "delete"},
	}
}

func assertMyLegacyDenialResponse(t *testing.T, res myListCallResponse, foreign bool) {
	t.Helper()
	wantMessage := "Item not found"
	if foreign {
		wantMessage = "No access"
	}
	if res.Status != http.StatusOK || res.Code != 101 || res.Message != wantMessage {
		t.Fatalf("response = %+v, want status 200 code 101 message %q", res, wantMessage)
	}
}

func armMyLegacyQueryMutation(t *testing.T, db *gorm.DB, armed *bool, table, keyColumn string, id, newOwnerID uint, remove bool) {
	t.Helper()
	name := fmt.Sprintf("test:my_legacy_query_mutation_%s_%d", table, id)
	callback := func(tx *gorm.DB) {
		if !*armed {
			return
		}
		*armed = false
		query := tx.Session(&gorm.Session{NewDB: true})
		var err error
		if remove {
			err = query.Exec("DELETE FROM "+table+" WHERE "+keyColumn+" = ?", id).Error
		} else {
			err = query.Exec("UPDATE "+table+" SET user_id = ? WHERE "+keyColumn+" = ?",
				newOwnerID, id).Error
		}
		if err != nil {
			_ = tx.AddError(err)
		}
	}
	if err := db.Callback().Query().After("gorm:query").Register(name, callback); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

func TestMyTagFlagOffLegacyDenials(t *testing.T) {
	const missingID uint = 999999
	for _, tc := range myLegacyDenialCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := newMyLegacyDenialFixture(t)
			id := missingID
			if tc.foreign {
				tag := &model.Tag{UserId: f.other.Id, Name: "foreign", Color: 4}
				if err := f.db.Create(tag).Error; err != nil {
					t.Fatal(err)
				}
				id = tag.Id
			}
			var res myListCallResponse
			if tc.op == "update" {
				res = callMyListHandler(t, f.caller, (&Tag{}).Update,
					fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"hijacked","color":9}`, id, f.caller.Id))
			} else {
				res = callMyListHandler(t, f.caller, (&Tag{}).Delete, fmt.Sprintf(`{"id":%d}`, id))
			}
			assertMyLegacyDenialResponse(t, res, tc.foreign)
			if tc.foreign {
				var stored model.Tag
				if err := f.db.First(&stored, id).Error; err != nil {
					t.Fatalf("foreign tag was removed: %v", err)
				}
				if stored.UserId != f.other.Id || stored.Name != "foreign" || stored.Color != 4 {
					t.Fatalf("foreign tag changed: %+v", stored)
				}
			}
		})
	}
}

func TestMyTagFlagOffLegacyDenialLookupFailureIsBounded(t *testing.T) {
	for _, op := range []string{"update", "delete"} {
		t.Run(op, func(t *testing.T) {
			f := newMyLegacyDenialFixture(t)
			tagQueries := 0
			const callbackName = "test:my_tag_legacy_denial_lookup_failure"
			if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				table := tx.Statement.Table
				if tx.Statement.Schema != nil {
					table = tx.Statement.Schema.Table
				}
				if table != "tags" {
					return
				}
				tagQueries++
				if tagQueries == 2 {
					_ = tx.AddError(errors.New("injected legacy lookup failure"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })

			const missingID uint = 999999
			var res myListCallResponse
			if op == "update" {
				res = callMyListHandler(t, f.caller, (&Tag{}).Update,
					fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"hijacked","color":9}`, missingID, f.caller.Id))
			} else {
				res = callMyListHandler(t, f.caller, (&Tag{}).Delete, fmt.Sprintf(`{"id":%d}`, missingID))
			}
			if tagQueries != 2 {
				t.Fatalf("tag queries = %d, want ownership lookup plus failed legacy lookup", tagQueries)
			}
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Operation failed" {
				t.Fatalf("%s legacy lookup failure response = %+v, want bounded Operation failed", op, res)
			}
			for _, forbidden := range []string{"record not found", "Item not found", "injected legacy lookup failure"} {
				if strings.Contains(res.Message, forbidden) {
					t.Fatalf("%s legacy lookup failure response leaked %q: %+v", op, forbidden, res)
				}
			}
		})
	}
}

func TestMyAddressBookFlagOffLegacyDenials(t *testing.T) {
	const missingID uint = 999999
	for _, tc := range myLegacyDenialCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := newMyLegacyDenialFixture(t)
			id := missingID
			if tc.foreign {
				row := &model.AddressBook{Id: "foreign-book", UserId: f.other.Id, Alias: "before"}
				if err := f.db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
				id = row.RowId
			}
			var res myListCallResponse
			if tc.op == "update" {
				res = callMyListHandler(t, f.caller, (&AddressBook{}).Update,
					fmt.Sprintf(`{"row_id":%d,"id":"book","user_id":%d,"alias":"hijacked"}`, id, f.caller.Id))
			} else {
				res = callMyListHandler(t, f.caller, (&AddressBook{}).Delete, fmt.Sprintf(`{"row_id":%d}`, id))
			}
			assertMyLegacyDenialResponse(t, res, tc.foreign)
			if tc.foreign {
				var stored model.AddressBook
				if err := f.db.First(&stored, id).Error; err != nil {
					t.Fatalf("foreign address-book row was removed: %v", err)
				}
				if stored.UserId != f.other.Id || stored.Alias != "before" {
					t.Fatalf("foreign address-book row changed: %+v", stored)
				}
			}
		})
	}
}

func TestMyAddressBookFlagOffLegacyRaceDenials(t *testing.T) {
	for _, tc := range []struct {
		name     string
		op       string
		reassign bool
	}{
		{name: "update reassigned", op: "update", reassign: true},
		{name: "update removed", op: "update"},
		{name: "delete reassigned", op: "delete", reassign: true},
		{name: "delete removed", op: "delete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMyLegacyDenialFixture(t)
			row := &model.AddressBook{Id: "owned-book", UserId: f.caller.Id, Alias: "before"}
			if err := f.db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			armed := false
			armMyLegacyQueryMutation(t, f.db, &armed, "address_books", "row_id",
				row.RowId, f.other.Id, !tc.reassign)
			armed = true
			var res myListCallResponse
			if tc.op == "update" {
				res = callMyListHandler(t, f.caller, (&AddressBook{}).Update,
					fmt.Sprintf(`{"row_id":%d,"id":"owned-book","user_id":%d,"alias":"hijacked"}`,
						row.RowId, f.caller.Id))
			} else {
				res = callMyListHandler(t, f.caller, (&AddressBook{}).Delete,
					fmt.Sprintf(`{"row_id":%d}`, row.RowId))
			}
			if armed {
				t.Fatal("precheck query mutation did not run")
			}
			assertMyLegacyDenialResponse(t, res, tc.reassign)
			var stored model.AddressBook
			err := f.db.First(&stored, row.RowId).Error
			if tc.reassign {
				if err != nil {
					t.Fatalf("reassigned foreign row was removed: %v", err)
				}
				if stored.UserId != f.other.Id || stored.Alias != "before" {
					t.Fatalf("reassigned foreign row changed: %+v", stored)
				}
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("removed row still present or lookup failed: %+v err=%v", stored, err)
			}
		})
	}
}

func TestMyCollectionFlagOffLegacyRaceDenials(t *testing.T) {
	for _, tc := range []struct {
		name     string
		op       string
		reassign bool
	}{
		{name: "update reassigned", op: "update", reassign: true},
		{name: "update removed", op: "update"},
		{name: "delete reassigned", op: "delete", reassign: true},
		{name: "delete removed", op: "delete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMyLegacyDenialFixture(t)
			collection := &model.AddressBookCollection{UserId: f.caller.Id, Name: "owned"}
			if err := f.db.Create(collection).Error; err != nil {
				t.Fatal(err)
			}
			armed := false
			armMyLegacyQueryMutation(t, f.db, &armed, "address_book_collections", "id",
				collection.Id, f.other.Id, !tc.reassign)
			armed = true
			var res myListCallResponse
			if tc.op == "update" {
				res = callMyListHandler(t, f.caller, (&AddressBookCollection{}).Update,
					fmt.Sprintf(`{"id":%d,"name":"hijacked"}`, collection.Id))
			} else {
				res = callMyListHandler(t, f.caller, (&AddressBookCollection{}).Delete,
					fmt.Sprintf(`{"id":%d}`, collection.Id))
			}
			if armed {
				t.Fatal("precheck query mutation did not run")
			}
			assertMyLegacyDenialResponse(t, res, tc.reassign)
			var stored model.AddressBookCollection
			err := f.db.First(&stored, collection.Id).Error
			if tc.reassign {
				if err != nil {
					t.Fatalf("reassigned foreign collection was removed: %v", err)
				}
				if stored.UserId != f.other.Id || stored.Name != "owned" {
					t.Fatalf("reassigned foreign collection changed: %+v", stored)
				}
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("removed collection still present or lookup failed: %+v err=%v", stored, err)
			}
		})
	}
}

func TestMyCollectionFlagOffLegacyDenials(t *testing.T) {
	const missingID uint = 999999
	for _, tc := range myLegacyDenialCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := newMyLegacyDenialFixture(t)
			id := missingID
			if tc.foreign {
				collection := &model.AddressBookCollection{UserId: f.other.Id, Name: "foreign"}
				if err := f.db.Create(collection).Error; err != nil {
					t.Fatal(err)
				}
				id = collection.Id
			}
			var res myListCallResponse
			if tc.op == "update" {
				res = callMyListHandler(t, f.caller, (&AddressBookCollection{}).Update,
					fmt.Sprintf(`{"id":%d,"name":"hijacked"}`, id))
			} else {
				res = callMyListHandler(t, f.caller, (&AddressBookCollection{}).Delete,
					fmt.Sprintf(`{"id":%d}`, id))
			}
			assertMyLegacyDenialResponse(t, res, tc.foreign)
			if tc.foreign {
				var stored model.AddressBookCollection
				if err := f.db.First(&stored, id).Error; err != nil {
					t.Fatalf("foreign collection was removed: %v", err)
				}
				if stored.UserId != f.other.Id || stored.Name != "foreign" {
					t.Fatalf("foreign collection changed: %+v", stored)
				}
			}
		})
	}
}
