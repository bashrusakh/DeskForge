package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
)

// The matrix pins the API timestamp storage convention on every supported
// engine: a stored instant is the same instant on the way back, and it is
// serialized as RFC3339 UTC. The engine set follows the repository's
// external-database convention: SQLite always runs, MySQL and PostgreSQL run
// when their disposable DSN is configured.
type utcMatrixEngine struct {
	name string
	env  string
	open func(string) gorm.Dialector
}

func utcMatrixEngines(t *testing.T) []utcMatrixEngine {
	t.Helper()
	return []utcMatrixEngine{
		{"sqlite", "", func(string) gorm.Dialector {
			return sqlite.Open(filepath.Join(t.TempDir(), "utc-matrix.db"))
		}},
		{"mysql", "DESKFORGE_TEST_MYSQL_DSN", func(dsn string) gorm.Dialector {
			return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
		}},
		{"postgresql", "DESKFORGE_TEST_POSTGRES_DSN", postgres.Open},
	}
}

// utcMatrixModels are the tables the matrix touches: timestamp columns, the
// share-record expiry, the login history, the dashboard aggregates and the
// retention targets.
var utcMatrixModels = []any{
	&model.ShareRecord{}, &model.LoginLog{}, &model.User{}, &model.Group{},
	&model.Peer{}, &model.PresenceSnapshot{},
	&model.AuditConn{}, &model.AuditFile{}, &model.ServerCmdAudit{}, &model.ServerAudit{},
	&model.UserToken{}, &model.MFAChallenge{}, &model.DeviceDeployment{},
}

// utcMatrixOwnedTables are the tables the matrix writes to or purges. They
// start empty in every run; the tables it only reads (the dashboard catalog)
// keep their rows, so a concurrent suite on the same database is not
// disturbed.
var utcMatrixOwnedTables = []any{
	&model.ShareRecord{}, &model.LoginLog{},
	&model.AuditConn{}, &model.AuditFile{}, &model.ServerCmdAudit{}, &model.ServerAudit{},
	&model.UserToken{}, &model.MFAChallenge{}, &model.DeviceDeployment{},
}

// utcMatrixInstant is the instant inside the reference zone's transition that
// the round-trip and placeholder cases use.
var utcMatrixInstant = time.Date(2026, 3, 29, 1, 30, 0, 0, time.UTC)

// utcMatrixWindowRows are the login-log instants around the reference zone's
// daylight-saving transition (Europe/Berlin switches to summer time at 01:00
// UTC on 2026-03-29). A window around it proves that bounds are compared as
// instants and not as wall-clock strings.
var utcMatrixWindowRows = []struct {
	device  string
	created time.Time
}{
	{"before", time.Date(2026, 3, 29, 0, 59, 59, 0, time.UTC)},
	{"from", time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC)},
	{"inside", utcMatrixInstant},
	{"to", time.Date(2026, 3, 29, 2, 0, 0, 0, time.UTC)},
	{"after", time.Date(2026, 3, 29, 2, 0, 1, 0, time.UTC)},
}

// openUTCMatrixDB opens one engine of the matrix with a disposable schema and
// routes the service and global handles at it.
func openUTCMatrixDB(t *testing.T, engine utcMatrixEngine) *gorm.DB {
	t.Helper()
	dsn := ""
	if engine.env != "" {
		dsn = os.Getenv(engine.env)
		if dsn == "" {
			t.Skip("external test database not configured")
		}
	}
	db, err := gorm.Open(engine.open(dsn), &gorm.Config{
		Logger:                                   logger.Default.LogMode(logger.Silent),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		t.Fatalf("open %s: %v", engine.name, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get %s handle: %v", engine.name, err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if engine.name != "sqlite" {
		sqlDB.SetMaxOpenConns(1)
		if err := db.Migrator().DropTable(utcMatrixOwnedTables...); err != nil {
			t.Fatalf("drop matrix tables on %s: %v", engine.name, err)
		}
	}
	if err := db.AutoMigrate(utcMatrixModels...); err != nil {
		t.Fatalf("migrate matrix tables on %s: %v", engine.name, err)
	}
	previousGlobal, previousService, previousAll := global.DB, service.DB, service.AllService
	global.DB, service.DB = db, db
	service.AllService = &service.Service{
		LoginLogService:    &service.LoginLogService{},
		ShareRecordService: &service.ShareRecordService{},
	}
	t.Cleanup(func() {
		global.DB, service.DB, service.AllService = previousGlobal, previousService, previousAll
	})
	return db
}

// seedUTCMatrixLoginLog writes one login log with an explicit creation
// instant.
func seedUTCMatrixLoginLog(t *testing.T, db *gorm.DB, device string, created time.Time) *model.LoginLog {
	t.Helper()
	row := &model.LoginLog{
		UserId:    1,
		Client:    model.LoginLogClientWebAdmin,
		DeviceId:  device,
		TimeModel: model.TimeModel{CreatedAt: custom_types.AutoTime(created)},
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("create login log %q: %v", device, err)
	}
	return row
}

// seedUTCMatrixPlaceholderLoginLog writes a login log whose creation instant
// is missing, the way a migrated or imported row can carry it.
func seedUTCMatrixPlaceholderLoginLog(t *testing.T, db *gorm.DB, device string) *model.LoginLog {
	t.Helper()
	row := seedUTCMatrixLoginLog(t, db, device, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if err := db.Model(&model.LoginLog{}).Where("id = ?", row.Id).UpdateColumn("created_at", nil).Error; err != nil {
		t.Fatalf("clear created_at of %q: %v", device, err)
	}
	return row
}

// seedUTCMatrixShareRecord writes one share record with an explicit creation
// instant and share duration.
func seedUTCMatrixShareRecord(t *testing.T, db *gorm.DB, peer string, created time.Time, expire int64) *model.ShareRecord {
	t.Helper()
	record := &model.ShareRecord{
		UserId:           8,
		PeerId:           peer,
		ShareToken:       "token-" + peer,
		PasswordType:     "fixed",
		Password:         "secret-" + peer,
		CredentialFormat: model.ShareCredentialHash,
		Expire:           expire,
		TimeModel:        model.TimeModel{CreatedAt: custom_types.AutoTime(created)},
	}
	if err := db.Create(record).Error; err != nil {
		t.Fatalf("create share record %q: %v", peer, err)
	}
	return record
}

// utcMatrixListedRow is the shared shape of the admin list rows the matrix
// reads.
type utcMatrixListedRow struct {
	PeerId    string `json:"peer_id"`
	DeviceId  string `json:"device_id"`
	CreatedAt string `json:"created_at"`
	ExpiresAt *int64 `json:"expires_at"`
}

// utcMatrixListResponse is the shared envelope of the admin list endpoints.
type utcMatrixListResponse struct {
	Code int `json:"code"`
	Data struct {
		Total int64                `json:"total"`
		List  []utcMatrixListedRow `json:"list"`
	} `json:"data"`
}

// utcMatrixList calls an admin list endpoint and decodes its envelope.
func utcMatrixList(t *testing.T, path string, handle func(*gin.Context), query string) utcMatrixListResponse {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, path+"?"+query, nil)
	handle(c)
	var envelope utcMatrixListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode %s list: %v (%s)", path, err, recorder.Body.String())
	}
	if recorder.Code != http.StatusOK || envelope.Code != 0 {
		t.Fatalf("%s list failed: %s", path, recorder.Body.String())
	}
	return envelope
}

// utcMatrixDashboardStats calls the admin dashboard and decodes its counters.
func utcMatrixDashboardStats(t *testing.T) map[string]int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/admin/dashboard/stats", nil)
	(&Dashboard{}).Stats(c)
	var envelope struct {
		Code int              `json:"code"`
		Data map[string]int64 `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode dashboard stats: %v (%s)", err, recorder.Body.String())
	}
	if recorder.Code != http.StatusOK || envelope.Code != 0 {
		t.Fatalf("dashboard stats failed: %s", recorder.Body.String())
	}
	return envelope.Data
}

// TestUTCTimestampMatrixHostTimeZoneDoesNotChangeStorage proves the
// host-process side of the storage convention: an instant the ORM generates
// from the process clock is stored and read back as the same UTC instant,
// whatever time zone the process itself runs in. The matrix opens GORM
// directly, so the generated instant carries the process's local zone and the
// storage layer is what has to normalize it.
func TestUTCTimestampMatrixHostTimeZoneDoesNotChangeStorage(t *testing.T) {
	t.Logf("matrix host time zone: %s", time.Local)
	// The script pins the host time zone for this phase. When it does, the
	// test process must really run in it: a host without the time zone data
	// would keep the process in its own zone and the phase would prove
	// nothing.
	if want := os.Getenv("DESKFORGE_TEST_HOST_TIME_ZONE"); want != "" {
		if got := time.Local.String(); got != want {
			t.Fatalf("host time zone = %q, want %q", got, want)
		}
	}
	for _, engine := range utcMatrixEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openUTCMatrixDB(t, engine)
			before := time.Now().UTC()
			row := &model.LoginLog{UserId: 1, Client: model.LoginLogClientWebAdmin, DeviceId: "host-zone"}
			if err := db.Create(row).Error; err != nil {
				t.Fatalf("create login log: %v", err)
			}
			after := time.Now().UTC()

			var got model.LoginLog
			if err := db.First(&got, row.Id).Error; err != nil {
				t.Fatalf("load login log: %v", err)
			}
			stamp := time.Time(got.CreatedAt)
			if stamp.Before(before.Add(-time.Second)) || stamp.After(after.Add(time.Second)) {
				t.Fatalf("created_at = %v, want the instant the ORM generated (%v..%v)", stamp, before, after)
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("marshal login log: %v", err)
			}
			// The API serializes the read-back instant in UTC, so the response
			// has to carry that instant as an RFC3339 UTC string.
			if want := `"created_at":"` + stamp.UTC().Format(time.RFC3339) + `"`; !strings.Contains(string(encoded), want) {
				t.Fatalf("serialized login log = %s, want %s", encoded, want)
			}
		})
	}
}

// TestUTCTimestampMatrixRoundTrip proves that a written instant is the same
// instant on the way back and that it is serialized as RFC3339 UTC.
func TestUTCTimestampMatrixRoundTrip(t *testing.T) {
	for _, engine := range utcMatrixEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openUTCMatrixDB(t, engine)
			row := seedUTCMatrixLoginLog(t, db, "round-trip", utcMatrixInstant)

			var got model.LoginLog
			if err := db.First(&got, row.Id).Error; err != nil {
				t.Fatalf("load login log: %v", err)
			}
			stamp := time.Time(got.CreatedAt)
			if !stamp.Equal(utcMatrixInstant) {
				t.Fatalf("created_at = %v, want %v", stamp, utcMatrixInstant)
			}
			if _, offset := stamp.Zone(); offset != 0 {
				t.Fatalf("created_at zone offset = %d, want 0", offset)
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("marshal login log: %v", err)
			}
			if !strings.Contains(string(encoded), `"created_at":"2026-03-29T01:30:00Z"`) {
				t.Fatalf("serialized login log = %s, want an RFC3339 UTC timestamp", encoded)
			}
		})
	}
}

// TestUTCTimestampMatrixSessionZoneIsUTC proves that the session and the
// timestamp scan zone of the API connection is UTC, even when the database
// server's own default zone is not.
func TestUTCTimestampMatrixSessionZoneIsUTC(t *testing.T) {
	for _, engine := range utcMatrixEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openUTCMatrixDB(t, engine)
			var zone string
			switch engine.name {
			case "postgresql":
				if err := db.Raw("SHOW timezone").Scan(&zone).Error; err != nil {
					t.Fatalf("read session time zone: %v", err)
				}
			case "mysql":
				if err := db.Raw("SELECT @@session.time_zone").Scan(&zone).Error; err != nil {
					t.Fatalf("read session time zone: %v", err)
				}
			default:
				// SQLite has no server time zone.
				return
			}
			if zone != "UTC" && zone != "+00:00" {
				t.Fatalf("session time zone = %q, want UTC", zone)
			}
		})
	}
}

// TestUTCTimestampMatrixHistoryRange proves that created_from/created_to
// select exactly the rows of the requested window, with bounds given in a
// non-UTC offset around a daylight-saving transition.
func TestUTCTimestampMatrixHistoryRange(t *testing.T) {
	for _, engine := range utcMatrixEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openUTCMatrixDB(t, engine)
			for _, row := range utcMatrixWindowRows {
				seedUTCMatrixLoginLog(t, db, row.device, row.created)
			}
			// 02:00+01:00 is 01:00Z, 04:00+02:00 is 02:00Z: the window starts
			// and ends inside the reference zone's transition.
			envelope := utcMatrixList(t, "/admin/login_log/list", (&LoginLog{}).List,
				"created_from=2026-03-29T02%3A00%3A00%2B01%3A00&created_to=2026-03-29T04%3A00%3A00%2B02%3A00")
			if envelope.Data.Total != 2 {
				t.Fatalf("history range total = %d, want 2 (%v)", envelope.Data.Total, envelope.Data.List)
			}
			var devices []string
			for _, row := range envelope.Data.List {
				devices = append(devices, row.DeviceId)
				if row.CreatedAt != "2026-03-29T01:00:00Z" && row.CreatedAt != "2026-03-29T01:30:00Z" {
					t.Fatalf("history row created_at = %q, want a UTC timestamp inside the window", row.CreatedAt)
				}
			}
			sort.Strings(devices)
			if strings.Join(devices, ",") != "from,inside" {
				t.Fatalf("history range rows = %v, want the inclusive start and the row inside the window", devices)
			}
		})
	}
}

// TestUTCTimestampMatrixDashboardRecentLoginWindow proves that the dashboard's
// 24-hour window counts exactly the logins inside it.
func TestUTCTimestampMatrixDashboardRecentLoginWindow(t *testing.T) {
	for _, engine := range utcMatrixEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openUTCMatrixDB(t, engine)
			now := time.Now().UTC()
			seedUTCMatrixLoginLog(t, db, "recent", now.Add(-time.Hour))
			seedUTCMatrixLoginLog(t, db, "recent-edge", now.Add(-23*time.Hour))
			seedUTCMatrixLoginLog(t, db, "old", now.Add(-25*time.Hour))

			stats := utcMatrixDashboardStats(t)
			if stats["total_logins"] != 3 {
				t.Fatalf("total_logins = %d, want 3", stats["total_logins"])
			}
			if stats["recent_logins"] != 2 {
				t.Fatalf("recent_logins = %d, want 2 (the two logins inside the 24h window)", stats["recent_logins"])
			}
		})
	}
}

// TestUTCMimestampMatrixRetentionCutoff proves that the audit/login retention
// purge deletes exactly the rows older than the cutoff.
func TestUTCTimestampMatrixRetentionCutoff(t *testing.T) {
	for _, engine := range utcMatrixEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openUTCMatrixDB(t, engine)
			now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
			old := seedUTCMatrixLoginLog(t, db, "old", now.Add(-31*24*time.Hour))
			cutoff := seedUTCMatrixLoginLog(t, db, "cutoff", now.Add(-30*24*time.Hour))
			recent := seedUTCMatrixLoginLog(t, db, "recent", now.Add(-29*24*time.Hour))

			maintenance := service.StartMaintenance(service.MaintenanceOptions{
				AuditRetentionDays: 30,
				Now:                func() time.Time { return now },
			})
			maintenance.Stop()

			for _, row := range []*model.LoginLog{old, cutoff, recent} {
				var count int64
				if err := db.Model(&model.LoginLog{}).Where("id = ?", row.Id).Count(&count).Error; err != nil {
					t.Fatalf("count login log %q: %v", row.DeviceId, err)
				}
				want := int64(1)
				if row.DeviceId == "old" {
					want = 0
				}
				if count != want {
					t.Fatalf("login log %q rows = %d, want %d", row.DeviceId, count, want)
				}
			}
		})
	}
}

// TestUTCTimestampMatrixShareExpiryOrdering proves that the share-record
// expiry order is stable across pages, that a missing expiry sorts last in
// both directions and that the order does not depend on the zone.
func TestUTCTimestampMatrixShareExpiryOrdering(t *testing.T) {
	for _, engine := range utcMatrixEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openUTCMatrixDB(t, engine)
			start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			for _, row := range []struct {
				peer    string
				created time.Time
				expire  int64
			}{
				{"early", start.Add(10 * time.Second), 100},
				{"late", start.Add(100 * time.Second), 100},
				{"tie", start.Add(90 * time.Second), 20},
				{"forever", start, 0},
			} {
				seedUTCMatrixShareRecord(t, db, row.peer, row.created, row.expire)
			}
			for _, tc := range []struct {
				direction string
				want      []string
			}{
				{"asc", []string{"early", "tie", "late", "forever"}},
				{"desc", []string{"late", "early", "tie", "forever"}},
			} {
				var got []string
				for page := 1; page <= 2; page++ {
					envelope := utcMatrixList(t, "/admin/share_record/list", (&ShareRecord{}).List,
						fmt.Sprintf("user_id=8&page=%d&page_size=2&sort_by=expires_at&sort_order=%s", page, tc.direction))
					for _, row := range envelope.Data.List {
						got = append(got, row.PeerId)
						switch row.PeerId {
						case "forever":
							if row.ExpiresAt != nil {
								t.Fatalf("unlimited share expiry = %v, want null", *row.ExpiresAt)
							}
						default:
							if row.ExpiresAt == nil {
								t.Fatalf("share %q has no expiry", row.PeerId)
							}
							want := start.Unix() + 110
							if row.PeerId == "late" {
								want = start.Unix() + 200
							}
							if *row.ExpiresAt != want {
								t.Fatalf("share %q expiry = %d, want %d", row.PeerId, *row.ExpiresAt, want)
							}
						}
					}
				}
				if strings.Join(got, ",") != strings.Join(tc.want, ",") {
					t.Fatalf("%s order = %v, want %v", tc.direction, got, tc.want)
				}
			}
		})
	}
}

// TestUTCTimestampMatrixPlaceholderTimestamps proves that a row with a
// missing creation instant breaks neither the time filters, nor the dashboard
// window, nor the share-record expiry order.
func TestUTCTimestampMatrixPlaceholderTimestamps(t *testing.T) {
	for _, engine := range utcMatrixEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openUTCMatrixDB(t, engine)
			seedUTCMatrixPlaceholderLoginLog(t, db, "placeholder")
			seedUTCMatrixLoginLog(t, db, "inside", utcMatrixInstant)

			envelope := utcMatrixList(t, "/admin/login_log/list", (&LoginLog{}).List,
				"created_from=2026-03-29T02%3A00%3A00%2B01%3A00&created_to=2026-03-29T04%3A00%3A00%2B02%3A00")
			if envelope.Data.Total != 1 || len(envelope.Data.List) != 1 || envelope.Data.List[0].DeviceId != "inside" {
				t.Fatalf("history range selected %+v, want only the row with an instant", envelope.Data.List)
			}

			stats := utcMatrixDashboardStats(t)
			if stats["total_logins"] != 2 {
				t.Fatalf("total_logins = %d, want 2 (the placeholder row is a login)", stats["total_logins"])
			}
			if stats["recent_logins"] != 0 {
				t.Fatalf("recent_logins = %d, want 0 (a row without an instant is not inside the window)", stats["recent_logins"])
			}

			record := seedUTCMatrixShareRecord(t, db, "placeholder", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 0)
			if err := db.Model(&model.ShareRecord{}).Where("id = ?", record.Id).UpdateColumn("created_at", nil).Error; err != nil {
				t.Fatalf("clear created_at of the share record: %v", err)
			}
			ordered := utcMatrixList(t, "/admin/share_record/list", (&ShareRecord{}).List,
				"user_id=8&page=1&page_size=10&sort_by=expires_at&sort_order=asc")
			if len(ordered.Data.List) != 1 || ordered.Data.List[0].PeerId != "placeholder" {
				t.Fatalf("share record list = %+v, want only the placeholder row", ordered.Data.List)
			}
			if ordered.Data.List[0].ExpiresAt != nil {
				t.Fatalf("placeholder expiry = %v, want null", *ordered.Data.List[0].ExpiresAt)
			}
		})
	}
}
