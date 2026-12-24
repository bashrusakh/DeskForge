package admin

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
)

func TestAdminShareRecordListUsesSafeResponse(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer func(db *sql.DB) { _ = db.Close() }(sqlDB)
	if err := db.AutoMigrate(&model.ShareRecord{}); err != nil {
		t.Fatalf("migrate share record: %v", err)
	}
	if err := db.Create(&model.ShareRecord{
		UserId:       8,
		PeerId:       "admin-peer",
		ShareToken:   "admin-share-token",
		PasswordType: "fixed",
		Password:     "admin-password",
		Expire:       1800,
	}).Error; err != nil {
		t.Fatalf("create share record: %v", err)
	}

	previousDB, previousServices := service.DB, service.AllService
	service.DB = db
	service.AllService = &service.Service{ShareRecordService: &service.ShareRecordService{}}
	t.Cleanup(func() {
		service.DB = previousDB
		service.AllService = previousServices
	})

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/admin/share_record/list?page=1&page_size=10", nil)
	(&ShareRecord{}).List(c)
	if recorder.Code != http.StatusOK {
		t.Fatalf("admin share record list status = %d; body=%s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	for _, forbidden := range []string{"admin-share-token", "admin-password", `"share_token"`, `"password_type"`, `"password"`} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("admin share record response exposed %q: %s", forbidden, body)
		}
	}
	for _, expected := range []string{`"user_id":8`, `"peer_id":"admin-peer"`, `"expire":1800`} {
		if !strings.Contains(body, expected) {
			t.Fatalf("admin share record response omitted %q: %s", expected, body)
		}
	}
}

func TestAdminShareRecordExpiryOrder(t *testing.T) {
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
	if err := db.AutoMigrate(&model.ShareRecord{}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name              string
		owner             uint
		created, duration int64
	}{
		{"late", 8, 100, 100},
		{"early", 8, 10, 100},
		{"tie", 8, 90, 20},
		{"forever", 8, 0, 0},
		{"foreign", 9, 0, 1},
		{"invalid", 8, 0, model.MaxShareExpirySeconds + 1},
	} {
		if row.name == "tie" {
			// Legacy SQLite rows may carry a non-UTC offset and fractional
			// seconds. Insert the string directly so the offset-aware expiry
			// expression remains covered after AutoTime writes UTC.
			legacy := start.Add(90*time.Second + 999999999*time.Nanosecond).In(time.FixedZone("test", 11*60*60))
			created := legacy.Format("2006-01-02 15:04:05.999999999-07:00")
			if err := db.Exec(`INSERT INTO share_records
				(user_id, peer_id, share_token, password_type, password, credential_format, expire, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				row.owner, row.name, "secret-"+row.name, "fixed", "password-"+row.name,
				model.ShareCredentialHash, row.duration, created, created).Error; err != nil {
				t.Fatal(err)
			}
			continue
		}
		record := &model.ShareRecord{
			UserId: row.owner, PeerId: row.name, Expire: row.duration,
			ShareToken: "secret-" + row.name, Password: "password-" + row.name,
			TimeModel: model.TimeModel{CreatedAt: custom_types.AutoTime(start.Add(time.Duration(row.created) * time.Second))},
		}
		if err := db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}
	previousDB, previousServices := service.DB, service.AllService
	service.DB = db
	service.AllService = &service.Service{UserService: &service.UserService{}, ShareRecordService: &service.ShareRecordService{}}
	t.Cleanup(func() { service.DB, service.AllService = previousDB, previousServices })

	for _, tc := range []struct {
		direction string
		want      []string
	}{
		{"asc", []string{"early", "tie", "late", "forever", "invalid"}},
		{"desc", []string{"late", "early", "tie", "forever", "invalid"}},
	} {
		var got []string
		for page := 1; page <= 3; page++ {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/admin/share_record/list?user_id=8&page=%d&page_size=2&sort_by=expires_at&sort_order=%s", page, tc.direction), nil)
			(&ShareRecord{}).List(c)
			var envelope struct {
				Code int `json:"code"`
				Data struct {
					Total int `json:"total"`
					List  []struct {
						PeerId    string `json:"peer_id"`
						ExpiresAt *int64 `json:"expires_at"`
					} `json:"list"`
				} `json:"data"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil || recorder.Code != http.StatusOK || envelope.Code != 0 || envelope.Data.Total != 5 {
				t.Fatalf("invalid scoped page: %s (%v)", recorder.Body.String(), err)
			}
			for _, row := range envelope.Data.List {
				got = append(got, row.PeerId)
				switch row.PeerId {
				case "forever", "invalid":
					if row.ExpiresAt != nil {
						t.Fatalf("expected null expiry for %s", row.PeerId)
					}
				default:
					want := start.Unix() + 110
					if row.PeerId == "late" {
						want = start.Unix() + 200
					}
					if row.ExpiresAt == nil || *row.ExpiresAt != want {
						t.Fatalf("unexpected expiry for %s: %v", row.PeerId, row.ExpiresAt)
					}
				}
			}
			for _, forbidden := range []string{"secret-", "password-", `"share_token"`, `"password"`} {
				if strings.Contains(recorder.Body.String(), forbidden) {
					t.Fatalf("credential leaked: %s", recorder.Body.String())
				}
			}
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Fatalf("%s order: got %v want %v", tc.direction, got, tc.want)
		}
	}
}
