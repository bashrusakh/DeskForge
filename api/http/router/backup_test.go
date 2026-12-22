package router

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

const backupRoutePassword = "route test password"

// backupTestPublicKey is canonical base64 for a 32-byte Ed25519 public key.
const backupTestPublicKey = "AwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwM="

type backupRouteFixture struct {
	router         *gin.Engine
	db             *gorm.DB
	admin          *model.User
	adminRecent    string
	adminStale     string
	regular        string
	regularAccount *model.User
}

// newBackupRouteFixture builds a disposable deployment: a real SQLite API
// database on disk, a native data directory with a key pair and database, and
// the authenticated admin route stack.
func newBackupRouteFixture(t *testing.T, enabled bool) *backupRouteFixture {
	t.Helper()
	t.Chdir(t.TempDir())
	for _, dir := range []string{"data", "native", "resources/public/upload", "logs"} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	db, err := gorm.Open(
		sqlite.Open(filepath.Join("data", "rustdeskapi.db")+"?_journal_mode=WAL&_busy_timeout=5000"),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
	)
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.ServerAudit{}); err != nil {
		t.Fatal(err)
	}

	native, err := gorm.Open(
		sqlite.Open(filepath.Join("native", "db_v2.sqlite3")),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := native.Exec("CREATE TABLE peer (id TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	nativeSQL, err := native.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := nativeSQL.Close(); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"native/id_ed25519":                "PRIVATE-KEY",
		"native/id_ed25519.pub":            backupTestPublicKey,
		"config.yaml":                      "lang: en\n",
		"logs/api.log":                     "log line\n",
		"resources/public/upload/logo.png": "png",
	} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DB_URL", "")

	oldDB, oldServices, oldServiceConfig := service.DB, service.AllService, service.Config
	oldServiceLogger, oldServiceJwt := service.Logger, service.Jwt
	oldGlobalDB, oldGlobalConfig, oldConfigPath := global.DB, global.Config, global.ConfigPath
	oldLimiter, oldLocalizer, oldGlobalLogger := global.RateLimiter, global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config = oldDB, oldServices, oldServiceConfig
		service.Logger, service.Jwt = oldServiceLogger, oldServiceJwt
		global.DB, global.Config, global.ConfigPath = oldGlobalDB, oldGlobalConfig, oldConfigPath
		global.RateLimiter, global.Localizer, global.Logger = oldLimiter, oldLocalizer, oldGlobalLogger
	})

	global.Config = config.Config{
		App:      config.App{TokenExpire: time.Hour},
		Backup:   config.Backup{Enabled: enabled},
		Rustdesk: config.Rustdesk{KeyFile: "native/id_ed25519.pub"},
		Gin:      config.Gin{ResourcesPath: "resources"},
		Logger:   config.Logger{Path: "logs/api.log"},
		Gorm:     config.Gorm{Type: config.TypeSqlite},
	}
	global.ConfigPath = "config.yaml"
	global.DB = db
	global.RateLimiter = nil
	global.Logger = logger.Discard()
	service.DB = db
	service.Config = &global.Config
	service.Logger = global.Logger
	service.Jwt = jwt.NewJwt("backup-route-test", time.Hour)
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		ServerAuditService: &service.ServerAuditService{},
		AppService:         &service.AppService{},
		BackupService:      &service.BackupService{},
	}

	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NoAccess", Other: "No access"},
		&i18n.Message{ID: "NeedLogin", Other: "Need login"},
		&i18n.Message{ID: "TooManyRequests", Other: "Too many requests"},
	); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }

	adminFlag := true
	admin := &model.User{Username: "admin", IsAdmin: &adminFlag, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(admin).Error; err != nil {
		t.Fatal(err)
	}
	regularFlag := false
	regular := &model.User{Username: "regular", IsAdmin: &regularFlag, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(regular).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	for _, token := range []*model.UserToken{
		{UserId: admin.Id, Token: "admin-recent", ExpiredAt: now + 3600, AuthenticatedAt: now},
		{UserId: admin.Id, Token: "admin-stale", ExpiredAt: now + 3600, AuthenticatedAt: now - 3600},
		{UserId: regular.Id, Token: "regular-recent", ExpiredAt: now + 3600, AuthenticatedAt: now},
	} {
		if err := db.Create(token).Error; err != nil {
			t.Fatal(err)
		}
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	// Model the production chain (api/http/http.go): gin.Recovery() is
	// installed there, so a test without it can hide a panic-based bug.
	engine.Use(gin.Recovery())
	group := engine.Group("/api/admin")
	group.Use(middleware.BackendUserAuth())
	BackupBind(group)
	return &backupRouteFixture{
		router:         engine,
		db:             db,
		admin:          admin,
		adminRecent:    "admin-recent",
		adminStale:     "admin-stale",
		regular:        "regular-recent",
		regularAccount: regular,
	}
}

func (f *backupRouteFixture) request(method, token, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, "/api/admin/backup", reader)
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("api-token", token)
	}
	f.router.ServeHTTP(recorder, request)
	return recorder
}

func backupRouteEnvelope(t *testing.T, recorder *httptest.ResponseRecorder) (code int, message string) {
	t.Helper()
	var body struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not the JSON envelope: %v: %s", err, recorder.Body.String())
	}
	return body.Code, body.Message
}

func TestBackupRouteAccess(t *testing.T) {
	fixture := newBackupRouteFixture(t, true)

	t.Run("disabled returns 404", func(t *testing.T) {
		global.Config.Backup.Enabled = false
		t.Cleanup(func() { global.Config.Backup.Enabled = true })
		recorder := fixture.request(http.MethodGet, fixture.adminRecent, "")
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404: %s", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("non-admin is denied", func(t *testing.T) {
		recorder := fixture.request(http.MethodGet, fixture.regular, "")
		// Admin privilege denials keep the legacy HTTP-200 envelope.
		if code, _ := backupRouteEnvelope(t, recorder); code != http.StatusForbidden {
			t.Fatalf("envelope code = %d, want 403: %s", code, recorder.Body.String())
		}
	})

	t.Run("admin without recent login is denied", func(t *testing.T) {
		recorder := fixture.request(http.MethodGet, fixture.adminStale, "")
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403: %s", recorder.Code, recorder.Body.String())
		}
		if _, message := backupRouteEnvelope(t, recorder); message != "RecentLoginRequired" {
			t.Fatalf("message = %q", message)
		}
	})

	t.Run("invalid password is rejected before streaming", func(t *testing.T) {
		for _, password := range []string{
			"too-short",
			strings.Repeat("c", service.BackupPasswordMaxBytes+1),
		} {
			body, err := json.Marshal(map[string]string{"password": password})
			if err != nil {
				t.Fatal(err)
			}
			recorder := fixture.request(http.MethodPost, fixture.adminRecent, string(body))
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("password length %d: status = %d, want 400: %s", len(password), recorder.Code, recorder.Body.String())
			}
			if bytes.Contains(recorder.Body.Bytes(), []byte(password)) {
				t.Fatal("rejection echoed the password")
			}
		}
	})

	t.Run("admin downloads a plain backup", func(t *testing.T) {
		recorder := fixture.request(http.MethodGet, fixture.adminRecent, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
		}
		if got := recorder.Header().Get("Content-Type"); got != "application/zip" {
			t.Fatalf("Content-Type = %q", got)
		}
		if got := recorder.Header().Get("Content-Disposition"); !strings.HasPrefix(got, `attachment; filename="deskforge-backup-`) || !strings.HasSuffix(got, `.zip"`) {
			t.Fatalf("Content-Disposition = %q", got)
		}
		if got := recorder.Header().Get("X-DeskForge-Backup-Encrypted"); got != "false" {
			t.Fatalf("encryption header = %q", got)
		}
		if recorder.Header().Get("Content-Length") == "" {
			t.Fatal("complete archive was served without Content-Length")
		}
		if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", got)
		}
		assertBackupRouteZip(t, recorder.Body.Bytes())
	})

	t.Run("admin downloads an encrypted backup", func(t *testing.T) {
		recorder := fixture.request(http.MethodPost, fixture.adminRecent, `{"password":"`+backupRoutePassword+`"}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
		}
		if got := recorder.Header().Get("Content-Type"); got != "application/octet-stream" {
			t.Fatalf("Content-Type = %q", got)
		}
		if got := recorder.Header().Get("Content-Disposition"); !strings.HasSuffix(got, `.zip.age"`) {
			t.Fatalf("Content-Disposition = %q", got)
		}
		if got := recorder.Header().Get("X-DeskForge-Backup-Encrypted"); got != "true" {
			t.Fatalf("encryption header = %q", got)
		}
		if bytes.Contains(recorder.Body.Bytes(), []byte(backupRoutePassword)) {
			t.Fatal("response contains the password")
		}
		identity, err := age.NewScryptIdentity(backupRoutePassword)
		if err != nil {
			t.Fatal(err)
		}
		reader, err := age.Decrypt(bytes.NewReader(recorder.Body.Bytes()), identity)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		assertBackupRouteZip(t, plain)
	})

	t.Run("successful exports are audited without secrets", func(t *testing.T) {
		var rows []model.ServerAudit
		if err := fixture.db.Where("action = ?", model.ServerAuditActionBackupExport).Order("id").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 {
			t.Fatalf("audit rows = %d, want one per export", len(rows))
		}
		for _, row := range rows {
			if row.OperatorUserId != fixture.admin.Id || row.Result != model.ServerAuditResultSuccess {
				t.Fatalf("audit row = %+v", row)
			}
			for _, secret := range []string{backupRoutePassword, "PRIVATE-KEY", "route test"} {
				if strings.Contains(row.Context, secret) {
					t.Fatalf("audit context leaked %q: %q", secret, row.Context)
				}
			}
			if !strings.Contains(row.Context, "engine=sqlite") ||
				!strings.Contains(row.Context, "encrypted=") ||
				!strings.Contains(row.Context, "bytes=") ||
				!strings.Contains(row.Context, "entries=") {
				t.Fatalf("audit context = %q", row.Context)
			}
		}
	})

	t.Run("range and conditional requests get the full archive", func(t *testing.T) {
		// Each request regenerates a non-byte-stable archive, so a 206, 304 or
		// resumed body could stitch two different archives together.
		future := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
		for name, headers := range map[string]map[string]string{
			"range":             {"Range": "bytes=0-9"},
			"if-range":          {"Range": "bytes=0-9", "If-Range": `"any-validator"`},
			"if-modified-since": {"If-Modified-Since": future},
			"if-none-match":     {"If-None-Match": `"any-validator"`},
		} {
			t.Run(name, func(t *testing.T) {
				recorder := httptest.NewRecorder()
				request := httptest.NewRequest(http.MethodGet, "/api/admin/backup", nil)
				request.Header.Set("api-token", fixture.adminRecent)
				for header, value := range headers {
					request.Header.Set(header, value)
				}
				fixture.router.ServeHTTP(recorder, request)
				if recorder.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", recorder.Code)
				}
				if got := recorder.Header().Get("Content-Range"); got != "" {
					t.Fatalf("Content-Range = %q, a partial response was served", got)
				}
				if got := recorder.Header().Get("Content-Length"); got != strconv.Itoa(recorder.Body.Len()) {
					t.Fatalf("Content-Length = %q, body = %d bytes", got, recorder.Body.Len())
				}
				assertBackupRouteZip(t, recorder.Body.Bytes())
			})
		}
	})

	t.Run("concurrent export is rejected with 409", func(t *testing.T) {
		// Hold an exclusive lock on the native database so the first export
		// stays inside Prepare while it owns the export lock. Its private
		// temporary directory appearing in TMPDIR proves the lock is held.
		lockDB, err := gorm.Open(
			sqlite.Open(filepath.Join("native", "db_v2.sqlite3")),
			&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
		)
		if err != nil {
			t.Fatal(err)
		}
		lockSQL, err := lockDB.DB()
		if err != nil {
			t.Fatal(err)
		}
		lockSQL.SetMaxOpenConns(1)
		if err := lockDB.Exec("BEGIN EXCLUSIVE").Error; err != nil {
			t.Fatal(err)
		}
		released := false
		release := func() {
			if released {
				return
			}
			released = true
			_ = lockDB.Exec("ROLLBACK").Error
			_ = lockSQL.Close()
		}
		defer release()

		tempRoot := filepath.Join("data", service.BackupStagingDirName)
		if err := os.MkdirAll(tempRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		first := httptest.NewRequest(http.MethodGet, "/api/admin/backup", nil)
		first.Header.Set("api-token", fixture.adminRecent)
		done := make(chan struct{})
		go func() {
			defer close(done)
			fixture.router.ServeHTTP(httptest.NewRecorder(), first)
		}()
		deadline := time.Now().Add(5 * time.Second)
		for {
			entries, readErr := os.ReadDir(tempRoot)
			if readErr != nil {
				t.Fatal(readErr)
			}
			started := false
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), "export-") {
					started = true
				}
			}
			if started {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the first export did not start")
			}
			time.Sleep(5 * time.Millisecond)
		}

		recorder := fixture.request(http.MethodGet, fixture.adminRecent, "")
		if recorder.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409", recorder.Code)
		}
		if code, _ := backupRouteEnvelope(t, recorder); code != http.StatusConflict {
			t.Fatalf("envelope code = %d, want 409: %s", code, recorder.Body.String())
		}
		var row model.ServerAudit
		if err := fixture.db.Where("action = ?", model.ServerAuditActionBackupExport).Order("id desc").First(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.Result != model.ServerAuditResultFailure || !strings.Contains(row.Context, "reason=busy") {
			t.Fatalf("busy audit row = %+v (context %q)", row, row.Context)
		}
		release()
		<-done
	})

	t.Run("late generation failure returns JSON without a partial archive", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses file permissions")
		}
		// An unreadable configuration file fails the export near the middle,
		// after several entries were already written to the temporary archive.
		if err := os.Chmod("config.yaml", 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod("config.yaml", 0o600) })
		recorder := fixture.request(http.MethodGet, fixture.adminRecent, "")
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", recorder.Code)
		}
		if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
			t.Fatalf("Content-Type = %q, want the JSON envelope", got)
		}
		if bytes.HasPrefix(recorder.Body.Bytes(), []byte("PK")) {
			t.Fatal("a partial archive was delivered")
		}
		if code, _ := backupRouteEnvelope(t, recorder); code != http.StatusServiceUnavailable {
			t.Fatalf("envelope code = %d: %s", code, recorder.Body.String())
		}
		leftovers, err := filepath.Glob(filepath.Join("data", service.BackupStagingDirName, "serve-*"))
		if err != nil {
			t.Fatal(err)
		}
		if len(leftovers) != 0 {
			t.Fatalf("temporary archive was not removed: %v", leftovers)
		}
		var row model.ServerAudit
		if err := fixture.db.Where("action = ?", model.ServerAuditActionBackupExport).Order("id desc").First(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.Result != model.ServerAuditResultFailure || !strings.Contains(row.Context, "reason=export_failed") {
			t.Fatalf("failure audit row = %+v (context %q)", row, row.Context)
		}
	})

	t.Run("failed export is audited", func(t *testing.T) {
		if err := os.Remove("native/id_ed25519"); err != nil {
			t.Fatal(err)
		}
		recorder := fixture.request(http.MethodGet, fixture.adminRecent, "")
		// Setup failures happen before streaming, so the client still gets the
		// JSON envelope with a non-2xx status instead of an empty 200 archive.
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503: %s", recorder.Code, recorder.Body.String())
		}
		if code, _ := backupRouteEnvelope(t, recorder); code != http.StatusServiceUnavailable {
			t.Fatalf("envelope code = %d: %s", code, recorder.Body.String())
		}
		if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
			t.Fatalf("Content-Type = %q, want the JSON envelope", got)
		}
		var row model.ServerAudit
		if err := fixture.db.Where("action = ?", model.ServerAuditActionBackupExport).Order("id desc").First(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.Result != model.ServerAuditResultFailure || !strings.Contains(row.Context, "reason=setup_failed") {
			t.Fatalf("failure audit row = %+v (context %q)", row, row.Context)
		}
	})
}

// TestBackupRestoreServesAuthenticatedAdminRequest proves a restored database
// is a working API database, not merely an equal file: the admin route stack
// authenticates a token read from it.
func TestBackupRestoreServesAuthenticatedAdminRequest(t *testing.T) {
	fixture := newBackupRouteFixture(t, true)
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	paths := service.BackupPaths{
		APIDataDir:     filepath.Join(root, "data"),
		APIDBPath:      filepath.Join(root, "data", "rustdeskapi.db"),
		NativeDataDir:  filepath.Join(root, "native"),
		NativeDBPath:   filepath.Join(root, "native", "db_v2.sqlite3"),
		UploadsDir:     filepath.Join(root, "resources", "public", "upload"),
		ArtifactsDir:   filepath.Join(root, "rdgen-data"),
		DeploymentDir:  filepath.Join(root, "deployment"),
		ConfigFile:     filepath.Join(root, "config.yaml"),
		PublicKeyFile:  filepath.Join(root, "native", "id_ed25519.pub"),
		PrivateKeyFile: filepath.Join(root, "native", "id_ed25519"),
		LoggerPath:     filepath.Join(root, "logs", "api.log"),
		DatabaseEngine: config.TypeSqlite,
	}
	var archive bytes.Buffer
	if _, err := (&service.BackupService{}).Export(service.BackupRequest{
		Writer:      &archive,
		Paths:       paths,
		DB:          fixture.db,
		Environment: []string{"SECRET=value"},
		AppVersion:  "",
		AppCommit:   "",
	}); err != nil {
		t.Fatalf("export: %v", err)
	}
	archivePath := filepath.Join(root, "restore-archive.zip")
	if err := os.WriteFile(archivePath, archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := fixture.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll("data"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("data", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := (&service.BackupService{}).Restore(service.BackupRestoreOptions{
		ArchivePath: archivePath,
		Paths:       paths,
		Config:      &global.Config,
		ConfigFile:  "config.yaml",
		Stdout:      io.Discard,
	}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	restored, err := gorm.Open(
		sqlite.Open(filepath.Join("data", "rustdeskapi.db")),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
	)
	if err != nil {
		t.Fatalf("open restored database: %v", err)
	}
	restoredSQL, err := restored.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restoredSQL.Close() })
	global.DB = restored
	service.DB = restored

	recorder := fixture.request(http.MethodGet, fixture.adminRecent, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("authenticated admin request against the restored database: status = %d: %s", recorder.Code, recorder.Body.String())
	}
	assertBackupRouteZip(t, recorder.Body.Bytes())
}

func assertBackupRouteZip(t *testing.T, data []byte) {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("response is not a ZIP: %v", err)
	}
	if len(reader.File) == 0 || reader.File[len(reader.File)-1].Name != service.BackupManifestName {
		t.Fatal("manifest is not the last archive entry")
	}
}
