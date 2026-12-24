package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
)

const (
	abPeersTestUserId = uint(7)
	abPeersTestRows   = 2500
)

type abPeersPageResponse struct {
	Total int64 `json:"total"`
	Data  []struct {
		RowId uint   `json:"row_id"`
		Id    string `json:"id"`
	} `json:"data"`
	LicensedDevices int64 `json:"licensed_devices"`
}

// setupAbPeersDB installs one in-memory SQLite database as the address book
// and peer service database for the duration of the test.
func setupAbPeersDB(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.AddressBook{}, &model.Peer{}, &model.PresenceSnapshot{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	previousDB, previousServices := service.DB, service.AllService
	t.Cleanup(func() { service.DB, service.AllService = previousDB, previousServices })
	service.DB = db
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		AddressBookService: &service.AddressBookService{},
		PeerService:        &service.PeerService{},
	}
	return db
}

// setupAbPeersPagination seeds the user's personal book and returns the
// seeded row ids in page order.
func setupAbPeersPagination(t *testing.T) []uint {
	t.Helper()
	db := setupAbPeersDB(t)

	rows := make([]model.AddressBook, abPeersTestRows)
	for i := range rows {
		// Reversed IDs keep alphabetical order different from row_id order, so
		// an ORDER BY id regression cannot pass the walk-order assertion.
		rows[i] = model.AddressBook{
			Id:     fmt.Sprintf("peer-%04d", abPeersTestRows-1-i),
			UserId: abPeersTestUserId,
			Tags:   custom_types.AutoJson("[]"),
		}
	}
	if err := db.CreateInBatches(&rows, 50).Error; err != nil {
		t.Fatalf("seed address book: %v", err)
	}
	decoys := []model.AddressBook{
		{Id: "peer-decoy-other-user", UserId: abPeersTestUserId + 1, Tags: custom_types.AutoJson("[]")},
		{Id: "peer-decoy-other-collection", UserId: abPeersTestUserId, CollectionId: 3, Tags: custom_types.AutoJson("[]")},
	}
	if err := db.Create(&decoys).Error; err != nil {
		t.Fatalf("seed decoys: %v", err)
	}

	var rowIds []uint
	if err := db.Model(&model.AddressBook{}).
		Where("user_id = ? AND collection_id = ?", abPeersTestUserId, 0).
		Order("row_id ASC").Pluck("row_id", &rowIds).Error; err != nil {
		t.Fatalf("read seeded row ids: %v", err)
	}
	if len(rowIds) != abPeersTestRows {
		t.Fatalf("seeded %d rows, want %d", len(rowIds), abPeersTestRows)
	}
	return rowIds
}

// callAbPeers invokes the native peers handler for the personal book of user 7.
func callAbPeers(t *testing.T, query string) (abPeersPageResponse, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/ab/peers?ab=1-7-0"+query, nil)
	c.Set("curUser", &model.User{IdModel: model.IdModel{Id: abPeersTestUserId}, GroupId: 1})
	(&Ab{}).Peers(c)
	c.Writer.WriteHeaderNow()
	if recorder.Code != http.StatusOK {
		t.Fatalf("POST /api/ab/peers%s: status = %d, body = %s", query, recorder.Code, recorder.Body.String())
	}
	if cache := recorder.Header().Get("Cache-Control"); cache != "no-store" {
		t.Fatalf("POST /api/ab/peers%s: Cache-Control = %q, want no-store", query, cache)
	}
	var page abPeersPageResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode address book page: %v (body %s)", err, recorder.Body.String())
	}
	if page.LicensedDevices != 99999 {
		t.Fatalf("POST /api/ab/peers%s: licensed_devices = %d, want 99999", query, page.LicensedDevices)
	}
	if page.Data == nil {
		t.Fatalf("POST /api/ab/peers%s: data is null, want an array: %s", query, recorder.Body.String())
	}
	return page, recorder.Body.String()
}

func TestAbPeersPagination(t *testing.T) {
	seeded := setupAbPeersPagination(t)
	seededSet := make(map[uint]bool, len(seeded))
	for _, rowId := range seeded {
		seededSet[rowId] = true
	}

	// Walk the book the way a client does: pageSize rows at a time until the
	// reported total is covered. Every row must arrive exactly once.
	const pageSize = 100
	pages := (abPeersTestRows + pageSize - 1) / pageSize
	seen := make(map[uint]int, abPeersTestRows)
	walked := make([]uint, 0, abPeersTestRows)
	var delivered int
	var page1, page2 []uint
	for page := 1; page <= pages; page++ {
		res, _ := callAbPeers(t, fmt.Sprintf("&current=%d&pageSize=%d", page, pageSize))
		if res.Total != abPeersTestRows {
			t.Fatalf("page %d: total = %d, want %d", page, res.Total, abPeersTestRows)
		}
		ids := make([]uint, 0, len(res.Data))
		for _, row := range res.Data {
			ids = append(ids, row.RowId)
			walked = append(walked, row.RowId)
			seen[row.RowId]++
			delivered++
		}
		switch page {
		case 1:
			page1 = ids
		case 2:
			page2 = ids
		}
	}
	distinct := len(seen)
	duplicates := delivered - distinct
	// The stock client stops once it has enough rows to cover total.
	clientDelivered := min(delivered, abPeersTestRows)
	clientDuplicates := clientDelivered - distinct
	page2EqualsPage1 := slices.Equal(page1, page2)
	if distinct != abPeersTestRows || duplicates != 0 || page2EqualsPage1 {
		t.Fatalf("paged walk: pages=%d total=%d delivered=%d distinct=%d duplicates=%d client_delivered=%d client_duplicates=%d page2_equals_page1=%v",
			pages, abPeersTestRows, delivered, distinct, duplicates, clientDelivered, clientDuplicates, page2EqualsPage1)
	}
	if clientDuplicates != 0 {
		t.Fatalf("client duplicates = %d, want 0", clientDuplicates)
	}
	// The walk order itself is the contract: row_id ascending, never alphabetical.
	if !slices.Equal(walked, seeded) {
		for i := 0; i < min(len(walked), len(seeded)); i++ {
			if walked[i] != seeded[i] {
				t.Fatalf("walk order differs from seeded row_id order at index %d: got row %d, want row %d", i, walked[i], seeded[i])
			}
		}
		t.Fatalf("walk delivered %d rows, want %d in seeded order", len(walked), len(seeded))
	}
	for _, rowId := range seeded {
		if seen[rowId] != 1 {
			t.Fatalf("seeded row %d delivered %d times, want exactly once", rowId, seen[rowId])
		}
	}
	for rowId := range seen {
		if !seededSet[rowId] {
			t.Fatalf("decoy row %d was delivered", rowId)
		}
	}

	// An unchanged book answers an identical request with identical JSON.
	_, firstBody := callAbPeers(t, "&current=2&pageSize=100")
	_, secondBody := callAbPeers(t, "&current=2&pageSize=100")
	if firstBody != secondBody {
		t.Fatalf("repeated request changed:\n%s\n%s", firstBody, secondBody)
	}

	// Omitted and zero values keep the historical first page of 1000.
	for _, query := range []string{"", "&current=0&pageSize=0"} {
		res, _ := callAbPeers(t, query)
		if res.Total != abPeersTestRows || len(res.Data) != 1000 {
			t.Fatalf("defaults%q: total=%d rows=%d, want total=%d rows=1000", query, res.Total, len(res.Data), abPeersTestRows)
		}
		if res.Data[0].RowId != seeded[0] {
			t.Fatalf("defaults%q: first row = %d, want %d", query, res.Data[0].RowId, seeded[0])
		}
	}

	// A larger page size is clamped to 1000, not rejected.
	if res, _ := callAbPeers(t, "&pageSize=5000"); len(res.Data) != 1000 || res.Data[0].RowId != seeded[0] {
		t.Fatalf("pageSize=5000: rows=%d, want 1000 rows from %d", len(res.Data), seeded[0])
	}

	// A page past the end is empty but keeps the real total.
	if res, body := callAbPeers(t, "&current=26&pageSize=100"); res.Total != abPeersTestRows || len(res.Data) != 0 || !strings.Contains(body, `"data":[]`) {
		t.Fatalf("page 26: total=%d rows=%d body=%s, want total=%d and an empty data array", res.Total, len(res.Data), body, abPeersTestRows)
	}

	// An absurd page must not overflow the offset arithmetic into page 1.
	if strconv.IntSize == 64 {
		if res, _ := callAbPeers(t, "&current=18446744073709551615&pageSize=100"); res.Total != abPeersTestRows || len(res.Data) != 0 {
			t.Fatalf("max page: total=%d rows=%d, want total=%d and no rows", res.Total, len(res.Data), abPeersTestRows)
		}
	}

	// Page 2 starts after exactly one page.
	if res, _ := callAbPeers(t, "&current=2&pageSize=100"); len(res.Data) != pageSize {
		t.Fatalf("page 2: rows=%d, want %d", len(res.Data), pageSize)
	} else if res.Data[0].RowId != seeded[pageSize] {
		t.Fatalf("page 2: first row = %d, want %d", res.Data[0].RowId, seeded[pageSize])
	}
}
