package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/spf13/cobra"
	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http"
	"rustdesk-server/api/http/controller/admin"
	"rustdesk-server/api/internalcmd"
	"rustdesk-server/api/lib/cache"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/lib/lock"
	"rustdesk-server/api/lib/logger"
	"rustdesk-server/api/lib/orm"
	"rustdesk-server/api/lib/upload"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

// DatabaseVersion 296 adds the offline license and activation-profile tables
// for the L2 entitlement package (commercial mode stays off by default). It was
// 289 before the Device Management integration and is renumbered here.
//
// DatabaseVersion 295 widens the stored audit file columns (path, info) to hold
// the bounded request-side values on MySQL. It was 288 before the Device
// Management integration and is renumbered here.
//
// DatabaseVersion 294 adds the access policy schema for the ACL matrix: the
// AccessPolicy singleton (row 1), the directional UserGroupRule and the
// DeviceGroupGrant. It is a table addition only with no data transform, and it
// does not create the policy row: the row is initialized later from the actual
// MUST_LOGIN value, and an absent or empty AccessPolicy.Unassigned means
// uninitialized, which the evaluator treats as fail-closed for unassigned
// devices.
//
// DatabaseVersion 293 adds the HBBS registration status projection to Peer
// (HbbsStatus, HbbsStatusAt): the status marker the device lifecycle reads
// back and the instant it was confirmed. It is a column addition only with no
// data transform: AutoMigrate adds a NULL marker and a zero instant, so old
// rows stay unknown until the next sync.
//
// DatabaseVersion 292 adds the derived HBBS presence fields to Peer
// (HbbsOnline, LastHbbsSeen) and the PresenceSnapshot singleton table. They
// are written only by the projection sync from one registration snapshot
// instant; 0 means unknown. It is a column/table addition only with no data
// transform: AutoMigrate adds them with their zero default and old rows stay
// unknown until the next sync.
//
// DatabaseVersion 291 adds the server-observed audit table (ServerAudit):
// what a trusted server process actually did, with the operator snapshot, the
// object identity at event time, the observed result and a bounded context.
// It is a new table only with no data transform; the client-reported audit
// tables are unchanged. The 290 audit correlation columns below stay as
// described.
//
// DatabaseVersion 290 adds audit correlation and deduplication columns to
// AuditConn and AuditFile: RegistrationGuid (the HBBS registration GUID the
// client report was correlated with at write time; NULL on rows created before
// this change and never backfilled), Source, Nonce, ConnAuditRef, ConnId (the
// client connection id carried by file events) and a unique
// DedupKey. It is a column addition only with no data transform: AutoMigrate
// adds the columns with their defaults and old rows are not rewritten. The 288
// peer projection below stays gated on crossing 288, so an install already at
// 288 is never rerun by this bump.
//
// 289 added Peer.LastSysinfoAt, the unix seconds of the last
// accepted /api/sysinfo inventory report. It is a column addition only with no
// data transform; AutoMigrate adds the column with its zero default. The 288
// peer projection below stays gated on crossing 288, so an install already at
// 288 is never rerun by this bump.
//
// peerProjectionMigrationVersion 288 derives the peer GUID projection from HBBS
// registrations and records each row's match/assignment state. It is not PR
// #346's rejected 288: that change was withdrawn, and this number is reused
// here only because no accepted schema ever recorded it. The projection
// preflight runs after AutoMigrate and before the version row is written, only
// on the upgrade that crosses 288, so an unreachable or malformed HBBS answer
// leaves the install below 288 and the migration is retried on the next start
// while a later schema bump never reruns it. A fresh install with an empty
// peer table skips the projection entirely.
//
// 287 enforces unique OAuth identities and records the source session of delegated MFA challenges.
// 286 adds account MFA state, login challenges and an absolute login timestamp.
// DatabaseVersion bumped to 285 so the branding preflight below actually runs
// on an install that is already at 284 — the pre-PR tip of `main`. The 283->284
// bump added the preflight but gated it at migration version 284; because
// DatabaseAutoUpdate only calls Migrate when the recorded version is strictly
// lower than DatabaseVersion, a normal install already at 284 never re-entered
// Migrate, so the fail-closed branding check was permanently skipped for
// exactly the population it was written to protect. Moving the branding
// migration version to 285 re-runs Migrate once on every install below 285 and
// then never again.
//
// The 284 bump snapshotted source-preset provenance
// (`preset_id`, `preset_name`) on `custom_builds` at create time and persisted
// the `website_url` and `privacy_policy_url` custom-client branding fields in
// canonical custom_json (issue 80). The branding columns live
// inside custom_json text, so AutoMigrate stays idempotent and no data
// conversion is required; the branding preflight still fails closed when a
// stored row already carries a non-string branding value that the stricter
// typed boundary would later reject. Earlier bump: 283 to enforce one
// CustomPreset per (user_id, name) after an
// explicit duplicate-data preflight. Earlier bump: 282 in
// 2026-08-11 to persist the exact provider
// resolved SHA captured by immutable workflow-tag approval. Earlier bump: 281
// persisted workflow-ref provider
// policy status alongside the operator approval attestation. Earlier bump: 280
// persisted workflow-ref approval
// status. Earlier bump: 279 in 2026-08-10 to persist validated producer
// manifest provenance for deterministic handoff exports. Earlier bump: 278
// persisted the exact workflow
// dispatch selector separately from the resolved execution SHA. Earlier bump:
// 277 added release asset provenance.
// Earlier bump: 276 added the service-generated
// publication digest on custom builds. Earlier bump: 275 added the publication
// marker. Earlier bump: 274 added immutable
// version/build-ref identity fields on `custom_builds` (PR5 / Phase 5). Earlier bump: 273 added
// immutable GitHub build provenance fields (PR4 / Phase 4). Earlier bumps: 272
// `server_cmd_states` for persisting admin server-command state across
// restarts, 271 `server_cmd_audits`, 270
// `download_key_expires_at` on `custom_builds` for capability-URL expiry,
// 269 `github_run_id` for restart-safe GitHub Actions polling.
// AutoMigrate is idempotent so all tables/columns are still created.
const (
	// 296 adds the offline license and activation-profile tables for the L2
	// entitlement package (commercial mode stays off by default). It was 289
	// before the Device Management integration and is renumbered here.
	DatabaseVersion                         = 296
	customPresetUniqueIndexMigrationVersion = 283
	customBrandingFieldsMigrationVersion    = 285
	peerProjectionMigrationVersion          = 288
)

var errDuplicateCustomPresetNames = errors.New("duplicate custom preset owner/name rows")

var errInvalidCustomBrandingFields = errors.New("non-string custom branding field values")

// peerProjectionSource returns the HBBS registration source used by the
// one-shot GUID projection. Tests replace it with a fake.
var peerProjectionSource = func() service.RegistrationSource {
	return service.ServerCmdRegistrationSource{Cmd: &service.ServerCmdService{}}
}

// @title API
// @version 1.0
// @description
// @basePath /api
// @securityDefinitions.apikey token
// @in header
// @name api-token
// @securitydefinitions.apikey BearerAuth
// @in header
// @name Authorization

var rootCmd = &cobra.Command{
	Use:   "apimain",
	Short: "RUSTDESK API SERVER",
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		return InitGlobal()
	},
	Run: func(cmd *cobra.Command, args []string) {
		// Возобновить поллинг in-flight GitHub-сборок после рестарта.
		// Запускается ПОСЛЕ AutoMigrate — иначе колонки github_run_id может ещё не быть.
		admin.ResumePendingPolls()
		// Переприменяем сохранённые server-команды (relay/aur/ml/blocklist),
		// иначе они откатываются к env/файлам при рестарте.
		admin.ReplayServerCmds()
		startPeerProjectionSync()
		startInternalCmdListener()
		// Rebuild the license state from stored fields (never from memory):
		// raise the clock watermark, recompute the state snapshot and prime
		// the entitlement cache. A failure must not stop the server; the
		// evaluator then fails closed on its own.
		if err := service.AllService.LicenseService.Recover(); err != nil {
			global.Logger.Errorf("license recovery failed: %v", err)
		}
		logMFAPolicy()
		// Bounded audit retention and dead-row purge. Retention is disabled
		// unless audit.retention-days is explicitly positive.
		service.StartMaintenance(service.MaintenanceOptions{
			AuditRetentionDays: global.Config.Audit.RetentionDays,
		})
		global.Logger.Info("API SERVER START")
		http.ApiInit()
	},
}

// Report security posture once per server start, not on local maintenance commands.
// Policy and individual enrollment are distinct: a disabled policy does not
// imply that no account has enrolled voluntarily.
func logMFAPolicy() {
	if global.Config.App.RequireAdminMFA {
		global.Logger.Info("Administrator 2FA enforcement enabled")
	} else {
		// One warning record keeps the log metadata outside the banner.
		global.Logger.Warn("\n" +
			"============================================================\n" +
			"SECURITY WARNING: ADMINISTRATOR 2FA ENFORCEMENT IS DISABLED\n" +
			"Administrator accounts without an enrolled factor may sign in without 2FA.\n" +
			"ACTION REQUIRED: configure SECRET_ENCRYPTION_KEY and HTTPS, then set RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true and recreate the container.\n" +
			"============================================================")
	}
	if !utils.HasSecretEncryptionKey() {
		global.Logger.Warn("SECRET_ENCRYPTION_KEY is not configured; 2FA enrollment and encrypted factor verification are unavailable")
	}
}

var resetPwdCmd = &cobra.Command{
	Use:     "reset-admin-pwd [pwd]",
	Example: "reset-admin-pwd 123456",
	Short:   "Reset Admin Password",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		pwd := args[0]
		admin := service.AllService.UserService.InfoById(1)
		if admin.Id == 0 {
			global.Logger.Warn("user not found! ")
			return
		}
		err := service.AllService.UserService.UpdatePassword(admin, pwd)
		if err != nil {
			global.Logger.Error("reset password fail! ", err)
			return
		}
		global.Logger.Info("reset password success! ")
	},
}
var resetMFACmd = &cobra.Command{
	Use:   "reset-2fa [username]",
	Short: "Reset an account's 2FA and revoke its sessions (local recovery)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := service.AllService.UserService.ResetMFA(args[0]); err != nil {
			return fmt.Errorf("reset 2FA failed: %w", err)
		}
		global.Logger.WithField("username", args[0]).Info("Account 2FA reset; sessions revoked")
		return nil
	},
}

var unlockMFACmd = &cobra.Command{
	Use:   "unlock-2fa [username]",
	Short: "Clear an account's 2FA lockout without disabling its factor (local recovery)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := service.AllService.UserService.UnlockMFA(args[0]); err != nil {
			return fmt.Errorf("unlock 2FA failed: %w", err)
		}
		global.Logger.WithField("username", args[0]).Info("Account 2FA lockout cleared")
		return nil
	},
}

var resetUserPwdCmd = &cobra.Command{
	Use:     "reset-pwd [userId] [pwd]",
	Example: "reset-pwd 2 123456",
	Short:   "Reset User Password",
	Args:    cobra.ExactArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		userId := args[0]
		pwd := args[1]
		uid, err := strconv.Atoi(userId)
		if err != nil {
			global.Logger.Warn("userId must be int!")
			return
		}
		if uid <= 0 {
			global.Logger.Warn("userId must be greater than 0! ")
			return
		}
		u := service.AllService.UserService.InfoById(uint(uid))
		if u.Id == 0 {
			global.Logger.Warn("user not found! ")
			return
		}
		err = service.AllService.UserService.UpdatePassword(u, pwd)
		if err != nil {
			global.Logger.Warn("reset password fail! ", err)
			return
		}
		global.Logger.Info("reset password success!")
	},
}

func init() {
	rootCmd.PersistentFlags().StringVarP(&global.ConfigPath, "config", "c", "./conf/config.yaml", "choose config file")
	rootCmd.AddCommand(resetPwdCmd, resetUserPwdCmd, resetMFACmd, unlockMFACmd)
}
func main() {
	if err := rootCmd.Execute(); err != nil {
		global.Logger.Error(err)
		os.Exit(1)
	}
}

func InitGlobal() error {

	global.Viper = config.Init(&global.Config, global.ConfigPath)

	global.Logger = logger.New(&logger.Config{
		Path:         global.Config.Logger.Path,
		Level:        global.Config.Logger.Level,
		ReportCaller: global.Config.Logger.ReportCaller,
	})

	global.InitI18n()

	//redis
	global.Redis = redis.NewClient(&redis.Options{
		Protocol: 2,
		Addr:     global.Config.Redis.Addr,
		Password: global.Config.Redis.Password,
		DB:       global.Config.Redis.Db,
	})

	//cache
	if global.Config.Cache.Type == cache.TypeFile {
		fc := cache.NewFileCache()
		fc.SetDir(global.Config.Cache.FileDir)
		global.Cache = fc
	} else if global.Config.Cache.Type == cache.TypeRedis {
		global.Cache = cache.NewRedis(&redis.Options{
			Protocol: 2,
			Addr:     global.Config.Cache.RedisAddr,
			Password: global.Config.Cache.RedisPwd,
			DB:       global.Config.Cache.RedisDb,
		})
	}
	//gorm
	if global.Config.Gorm.Type == config.TypeMysql {

		dsn := fmt.Sprintf("%s:%s@(%s)/%s?charset=utf8mb4&parseTime=True&loc=Local&tls=%s",
			global.Config.Mysql.Username,
			global.Config.Mysql.Password,
			global.Config.Mysql.Addr,
			global.Config.Mysql.Dbname,
			global.Config.Mysql.Tls,
		)

		global.DB = orm.NewMysql(&orm.MysqlConfig{
			Dsn:          dsn,
			MaxIdleConns: global.Config.Gorm.MaxIdleConns,
			MaxOpenConns: global.Config.Gorm.MaxOpenConns,
		}, global.Logger)
	} else if global.Config.Gorm.Type == config.TypePostgresql {
		dsn := fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s TimeZone=%s",
			global.Config.Postgresql.Host,
			global.Config.Postgresql.Port,
			global.Config.Postgresql.User,
			global.Config.Postgresql.Password,
			global.Config.Postgresql.Dbname,
			global.Config.Postgresql.Sslmode,
			global.Config.Postgresql.TimeZone,
		)
		global.DB = orm.NewPostgresql(&orm.PostgresqlConfig{
			Dsn:          dsn,
			MaxIdleConns: global.Config.Gorm.MaxIdleConns,
			MaxOpenConns: global.Config.Gorm.MaxOpenConns,
		}, global.Logger)
	} else {
		//sqlite
		global.DB = orm.NewSqlite(&orm.SqliteConfig{
			MaxIdleConns: global.Config.Gorm.MaxIdleConns,
			MaxOpenConns: global.Config.Gorm.MaxOpenConns,
		}, global.Logger)
	}

	//validator
	global.ApiInitValidator()

	//oss
	global.Oss = &upload.Oss{
		AccessKeyId:     global.Config.Oss.AccessKeyId,
		AccessKeySecret: global.Config.Oss.AccessKeySecret,
		Host:            global.Config.Oss.Host,
		CallbackUrl:     global.Config.Oss.CallbackUrl,
		ExpireTime:      global.Config.Oss.ExpireTime,
		MaxByte:         global.Config.Oss.MaxByte,
	}

	//jwt
	//fmt.Println(global.Config.Jwt.PrivateKey)
	global.Jwt = jwt.NewJwt(global.Config.Jwt.Key, global.Config.Jwt.ExpireDuration)
	//locker
	global.Lock = lock.NewLocal()

	//service
	service.New(&global.Config, global.DB, global.Logger, global.Jwt, global.Lock)

	global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{
		CaptchaThreshold: global.Config.App.CaptchaThreshold,
		BanThreshold:     global.Config.App.BanThreshold,
		AttemptsWindow:   10 * time.Minute,
		BanDuration:      30 * time.Minute,
	})
	global.LoginLimiter.RegisterProvider(utils.B64StringCaptchaProvider{})

	// Endpoint-class request limits (proxied by IP, separately keyed by
	// authenticated account and capped process-wide; separate from the login
	// captcha/ban limiter above). Zero config values select protective
	// defaults; see docs/DEPLOYMENT.md.
	global.RateLimiter = utils.NewRateLimiter(utils.RateLimitConfig{
		Disable:          global.Config.App.RateLimit.Disable,
		Window:           global.Config.App.RateLimit.Window,
		MaxEntries:       global.Config.App.RateLimit.MaxEntries,
		Public:           global.Config.App.RateLimit.Public,
		User:             global.Config.App.RateLimit.User,
		Admin:            global.Config.App.RateLimit.Admin,
		Sensitive:        global.Config.App.RateLimit.Sensitive,
		UserPerUser:      global.Config.App.RateLimit.PerUser.User,
		AdminPerUser:     global.Config.App.RateLimit.PerUser.Admin,
		SensitivePerUser: global.Config.App.RateLimit.PerUser.Sensitive,
		GlobalPublic:     global.Config.App.RateLimit.Global.Public,
		GlobalUser:       global.Config.App.RateLimit.Global.User,
		GlobalAdmin:      global.Config.App.RateLimit.Global.Admin,
		GlobalSensitive:  global.Config.App.RateLimit.Global.Sensitive,
	})

	if err := DatabaseAutoUpdate(); err != nil {
		return err
	}

	return nil
}

func DatabaseAutoUpdate() error {
	version := DatabaseVersion

	db := global.DB

	if global.Config.Gorm.Type == config.TypeMysql {
		//пјЊ
		dbName := db.Migrator().CurrentDatabase()
		if dbName == "" {
			dbName = global.Config.Mysql.Dbname
			//  DSN пјЊ
			dsnWithoutDB := fmt.Sprintf("%s:%s@(%s)/%s?charset=utf8mb4&parseTime=True&loc=Local",
				global.Config.Mysql.Username,
				global.Config.Mysql.Password,
				global.Config.Mysql.Addr,
				"",
			)

			dbWithoutDB := orm.NewMysql(&orm.MysqlConfig{
				Dsn: dsnWithoutDB,
			}, global.Logger)
			//  *sql.DB пјЊ
			sqlDBWithoutDB, err := dbWithoutDB.DB()
			if err != nil {
				global.Logger.Errorf(" *sql.DB : %v", err)
				return err
			}
			defer func() {
				if err := sqlDBWithoutDB.Close(); err != nil {
					global.Logger.Errorf(": %v", err)
				}
			}()

			err = dbWithoutDB.Exec("CREATE DATABASE IF NOT EXISTS " + dbName + " DEFAULT CHARSET utf8mb4").Error
			if err != nil {
				global.Logger.Error(err)
				return err
			}
		}
	}

	if !db.Migrator().HasTable(&model.Version{}) {
		if err := Migrate(uint(version)); err != nil {
			return err
		}
	} else {
		//version
		var v model.Version
		db.Last(&v)
		if v.Version < uint(version) {
			if err := Migrate(uint(version)); err != nil {
				return err
			}
		}

		// 245
		if v.Version < 245 {
			//oauths  oauth_type  op
			db.Exec("update oauths set oauth_type = op")
			db.Exec("update oauths set issuer = 'https://accounts.google.com' where op = 'google'")
			db.Exec("update user_thirds set oauth_type = third_type, op = third_type")
			//emailgoogle
			uts := make([]model.UserThird, 0)
			db.Where("oauth_type = ?", "google").Find(&uts)
			for _, ut := range uts {
				if ut.UserId > 0 {
					db.Model(&model.User{}).Where("id = ?", ut.UserId).Update("email", ut.OpenId)
				}
			}
		}
		if v.Version < 246 {
			db.Exec("update oauths set issuer = 'https://accounts.google.com' where op = 'google' and issuer is null")
		}
	}
	return nil
}

func migrateSchemaAndRecordVersion(db *gorm.DB, version uint, migrate func(*gorm.DB) error) error {
	if err := preflightCustomPresetUniqueIndex(db, version); err != nil {
		return fmt.Errorf("custom preset unique index preflight: %w", err)
	}
	if err := preflightCustomBuildBrandingFields(db, version); err != nil {
		return fmt.Errorf("custom branding fields preflight: %w", err)
	}
	if version >= 287 && db.Migrator().HasTable(&model.UserThird{}) && db.Migrator().HasColumn(&model.UserThird{}, "op") {
		var duplicates []struct{ Count int64 }
		if err := db.Model(&model.UserThird{}).Select("COUNT(*) AS count").
			Group("op, open_id").Having("COUNT(*) > 1").Limit(1).Find(&duplicates).Error; err != nil {
			return fmt.Errorf("OAuth identity uniqueness preflight: %w", err)
		}
		if len(duplicates) != 0 {
			return errors.New("duplicate OAuth identities; resolve conflicting bindings before migration")
		}
	}
	if err := migrate(db); err != nil {
		return fmt.Errorf("auto migrate: %w", err)
	}
	if err := db.Create(&model.Version{Version: version}).Error; err != nil {
		return fmt.Errorf("record database version %d: %w", version, err)
	}
	return nil
}

// preflightCustomBuildBrandingFields fails closed before the version bump that
// makes the custom-client branding fields canonical custom_json fields: an
// existing row carrying any branding field the typed BuildSpec boundary reads
// with a value that boundary would later reject — a non-string value (only
// reachable outside the storage allowlist), including an explicit JSON null
// (which the typed field reader treats like any other non-string, while decoding
// still distinguishes it from an absent key), or a string the shared branding
// rules refuse — stops the migration instead of recording success over unusable
// storage. The preflight checks stored-data validity only: resolving a
// server-relative image against a public origin is the build-spec producer's
// concern, so a deployment without a configured public origin does not abort the
// migration. The branding field set and its rules stay single-source in service so
// this preflight cannot drift from the typed/dispatch boundaries, and only
// branding fields are inspected so unrelated legacy fields keep their own
// boundaries. Encrypted rows remain opaque and are skipped. Rows are streamed
// and inspected from their decoded JSON rather than through a raw-text prefilter:
// a branding key written with JSON \uXXXX escapes decodes to the branding name
// the typed boundary reads but would not match a literal text search, so a
// text prefilter could pass a row the typed boundary later rejects. Streaming
// also keeps a large custom_builds table (one row per historical build) memory
// bounded.
func preflightCustomBuildBrandingFields(db *gorm.DB, version uint) error {
	if version < customBrandingFieldsMigrationVersion {
		return nil
	}
	brandingFields := service.CustomBrandingFieldNames()
	for _, table := range []struct {
		name  string
		model any
	}{
		{name: "custom_builds", model: &model.CustomBuild{}},
		{name: "custom_presets", model: &model.CustomPreset{}},
	} {
		if !db.Migrator().HasTable(table.model) {
			continue
		}
		if !db.Migrator().HasColumn(table.model, "custom_json") {
			// A table created before custom_json existed carries no such
			// row data to check; AutoMigrate adds the column afterwards.
			continue
		}
		if err := preflightCustomBuildBrandingFieldRows(db, table.name, table.model, brandingFields); err != nil {
			return err
		}
	}
	return nil
}

// preflightCustomBuildBrandingFieldRows streams one table's rows and fails
// closed on the first decoded branding field value the shared branding seam
// rejects. It selects only the row identity and custom_json text so a large
// table is iterated without loading every row into memory.
func preflightCustomBuildBrandingFieldRows(db *gorm.DB, tableName string, tableModel any, brandingFields []string) error {
	rows, err := db.Model(tableModel).Select("id", "custom_json").Rows()
	if err != nil {
		return fmt.Errorf("query stored custom branding values in %s: %w", tableName, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uint
		var storedJSON sql.NullString
		if err := rows.Scan(&id, &storedJSON); err != nil {
			return fmt.Errorf("scan stored custom branding value in %s: %w", tableName, err)
		}
		stored := storedJSON.String
		if utils.IsEncryptedSecret(stored) {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(stored), &decoded); err != nil {
			continue
		}
		for _, field := range brandingFields {
			value, ok := decoded[field]
			if !ok {
				continue
			}
			if err := service.ValidateStoredCustomBrandingField(field, value); err != nil {
				return fmt.Errorf("%w: %s row %d field %q: %v", errInvalidCustomBrandingFields, tableName, id, field, err)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate stored custom branding values in %s: %w", tableName, err)
	}
	return nil
}

// preflightPeerProjection derives the peer GUID projection exactly once, on
// the upgrade that crosses version 288. It compares the last recorded Version
// row with the target so a later schema bump (for example 288 -> 289) never
// clears and rewrites GUIDs, recomputes assignment state, or re-acquires the
// HBBS dependency. It skips a fresh install whose peer table is empty, and
// fails closed (so the version is not recorded and the migration is retried)
// when HBBS is unreachable or a page is malformed. It never blocks on rows
// alone: an unreadable HBBS answer is an operational retry, not a data verdict.
func preflightPeerProjection(db *gorm.DB, version uint) error {
	if version < peerProjectionMigrationVersion {
		return nil
	}
	if db.Migrator().HasTable(&model.Version{}) {
		var recorded model.Version
		err := db.Last(&recorded).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("peer GUID projection: read recorded version: %w", err)
		}
		if err == nil && recorded.Version >= peerProjectionMigrationVersion {
			return nil
		}
	}
	if !db.Migrator().HasTable(&model.Peer{}) {
		return nil
	}
	var count int64
	if err := db.Model(&model.Peer{}).Count(&count).Error; err != nil {
		return fmt.Errorf("peer GUID projection: count peers: %w", err)
	}
	if count == 0 {
		return nil
	}
	report, err := service.MigratePeerProjection(db, peerProjectionSource())
	if err != nil {
		return fmt.Errorf(
			"peer GUID projection: %w (database version %d not recorded; retry after HBBS is reachable)",
			err, version,
		)
	}
	global.Logger.Info("peer GUID projection: ", report.Log)
	return nil
}

// peerProjectionSyncInterval is how often the HBBS registration projection is
// reconciled after startup. The catalog projection may lag HBBS by up to one
// interval.
const peerProjectionSyncInterval = 10 * time.Second

// peerProjectionSyncLock keeps a slow HBBS read from overlapping the next
// tick; a run that cannot take it is skipped, not queued.
var peerProjectionSyncLock sync.Mutex

// startPeerProjectionSync reconciles the peer projection once and then on
// every tick. It is started only by rootCmd.Run, never by a CLI maintenance
// command. A failure (for example HBBS not reachable yet) is logged and
// retried on the next tick; it never stops the API process.
func startPeerProjectionSync() {
	go func() {
		syncPeerProjectionOnce()
		ticker := time.NewTicker(peerProjectionSyncInterval)
		defer ticker.Stop()
		for range ticker.C {
			syncPeerProjectionOnce()
		}
	}()
}

// syncPeerProjectionOnce runs at most one synchronization at a time.
func syncPeerProjectionOnce() {
	if !peerProjectionSyncLock.TryLock() {
		return
	}
	defer peerProjectionSyncLock.Unlock()
	report, err := service.SyncPeerProjection(global.DB, peerProjectionSource())
	if err != nil {
		global.Logger.Error("peer projection sync: ", err)
		return
	}
	// A steady state tick performs one presence-snapshot update and no
	// peer-row writes; keep it out of the info log.
	if report.Created+report.Updated+report.Gone > 0 {
		global.Logger.Info("peer projection sync: ", report.Log)
		return
	}
	global.Logger.Debug("peer projection sync: ", report.Log)
}

// startInternalCmdListener serves the loopback-only policy channel HBBS uses
// for registration-continuity decisions. It is started only by rootCmd.Run,
// never by a CLI maintenance command. A bind failure is logged and the API
// keeps running: the management plane stays usable and HBBS fails closed when
// the policy answer is unavailable.
func startInternalCmdListener() {
	port := global.Config.Admin.InternalPort
	listener, err := internalcmd.Listen(port)
	if err != nil {
		global.Logger.Errorf(
			"INTERNAL POLICY LISTENER UNAVAILABLE on %s:%d: %v; HBBS registration-continuity queries will fail closed",
			internalcmd.LoopbackHost, port, err,
		)
		return
	}
	server := internalcmd.NewServer(&service.PolicyHandler{}, global.Logger)
	go func() {
		if err := server.Serve(listener); err != nil {
			global.Logger.Error("internal policy listener stopped: ", err)
		}
	}()
}

func preflightCustomPresetUniqueIndex(db *gorm.DB, version uint) error {
	if version < customPresetUniqueIndexMigrationVersion ||
		!db.Migrator().HasTable(&model.CustomPreset{}) ||
		db.Migrator().HasIndex(&model.CustomPreset{}, model.CustomPresetUserNameUniqueIndex) {
		return nil
	}

	type duplicateGroup struct {
		Count int64 `gorm:"column:count"`
	}
	var duplicateGroups []duplicateGroup
	if err := db.Model(&model.CustomPreset{}).
		Select("COUNT(*) AS count").
		Group("user_id, name").
		Having("COUNT(*) > ?", 1).
		Limit(1).
		Find(&duplicateGroups).Error; err != nil {
		return fmt.Errorf("query duplicate custom preset owner/name groups: %w", err)
	}
	if len(duplicateGroups) > 0 {
		return fmt.Errorf("%w: a group contains %d rows", errDuplicateCustomPresetNames, duplicateGroups[0].Count)
	}
	return nil
}

// allModels is the complete persisted model set, in the order the startup
// migration creates it. It is shared with the cross-engine integration test
// (database_engines_integration_test.go) so the MySQL/PostgreSQL runs exercise
// exactly what a real startup migrates.
func allModels() []any {
	return []any{
		&model.Version{},
		&model.User{},
		&model.UserToken{},
		&model.MFAChallenge{},
		&model.Tag{},
		&model.AddressBook{},
		&model.Peer{},
		&model.Group{},
		&model.UserThird{},
		&model.Oauth{},
		&model.LoginLog{},
		&model.ShareRecord{},
		&model.AuditConn{},
		&model.AuditFile{},
		&model.ServerAudit{},
		&model.AddressBookCollection{},
		&model.AddressBookCollectionRule{},
		&model.ServerCmd{},
		&model.DeviceGroup{},
		&model.AccessPolicy{},
		&model.UserGroupRule{},
		&model.DeviceGroupGrant{},
		&model.CustomBuild{},
		&model.CustomPreset{},
		&model.GithubBuildConfig{},
		&model.ServerCmdAudit{},
		&model.ServerCmdState{},
		&model.PresenceSnapshot{},
		&model.License{},
		&model.LicenseActivation{},
	}
}

// migrateAllModels runs the production AutoMigrate over every persisted model.
func migrateAllModels(db *gorm.DB) error {
	return db.AutoMigrate(allModels()...)
}

func Migrate(version uint) error {
	global.Logger.Info("Migrating....", version)
	err := migrateSchemaAndRecordVersion(global.DB, version, func(db *gorm.DB) error {
		if err := migrateAllModels(db); err != nil {
			return err
		}
		return preflightPeerProjection(db, version)
	})
	if err != nil {
		global.Logger.Error("migrate err :=>", err)
		return err
	}

	var vc int64
	global.DB.Model(&model.Version{}).Count(&vc)
	if vc == 1 {
		group := &model.Group{
			Name: "Default Group",
			Type: model.GroupTypeDefault,
		}
		service.AllService.GroupService.Create(group)

		groupShare := &model.Group{
			Name: "Share Group",
			Type: model.GroupTypeShare,
		}
		service.AllService.GroupService.Create(groupShare)
		//true
		is_admin := true
		admin := &model.User{
			Username: "admin",
			Nickname: "Admin",
			Status:   model.COMMON_STATUS_ENABLE,
			IsAdmin:  &is_admin,
			GroupId:  1,
		}

		pwd := utils.RandomString(8)
		global.Logger.Info("Admin Password Is: ", pwd)
		var err error
		admin.Password, err = utils.EncryptPassword(pwd)
		if err != nil {
			global.Logger.Fatalf("failed to generate admin password: %v", err)
		}
		global.DB.Create(admin)
	}
	return nil
}
