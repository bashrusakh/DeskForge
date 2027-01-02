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

	"github.com/spf13/cobra"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/cmd/backupcmd"
	"rustdesk-server/api/cmd/configdoctor"
	"rustdesk-server/api/cmd/dbinit"
	"rustdesk-server/api/cmd/restorecmd"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http"
	"rustdesk-server/api/http/controller/admin"
	"rustdesk-server/api/internalcmd"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/lib/lock"
	"rustdesk-server/api/lib/logger"
	"rustdesk-server/api/lib/orm"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

// DatabaseVersion 314 adds the organization data-plane schema and canonical
// identity keys. DDL runs outside the transaction through AutoMigrate because
// MySQL implicitly commits DDL: peers gains organization_id plus
// idx_peers_org_match and idx_peers_org_id; users gains nullable username_key
// and email_key (varchar 72, hidden from JSON), email_link_eligible (not null
// default false), unique idx_users_username_key, idx_users_org_email_key and
// idx_users_org_role_status (the existing unique users.username index stays);
// groups, device_groups and device_api_tokens gain their composite org
// indexes; mutation_guards is created and the "global" row is seeded
// idempotently. A second marker-gated (organization_data_backfill_v314)
// backfill runs in the same transaction as the markers and version: it
// attributes only organization_id = 0 rows (peers by ordered verified-owner /
// group rules with owner/group conflict before group fallback, legacy groups
// and device_groups to the default organization, self-service users whose
// group is 0 or default and assigns the default group when group is 0,
// login_logs to the user's organization, client audit rows by unique peer
// registration GUID, device tokens to the default organization, deployments to
// the default organization except a deployment id matching a peer in another
// organization) and marks historical non-empty emails email_link_eligible.
// server_audits and personal tables stay unchanged. EnsureIdentityKeys runs on
// every startup outside the versions gate in a two-phase transaction:
// canonical username collisions leave all rows of the collision group NULL,
// stale keys are recomputed, and email keys apply only to eligible non-empty
// emails; flag-off failures are logged and ignored, flag-on failures stop
// startup. Flag-on startup repeats the default-organization attribution for
// rows created after 314 (never peers), clears non-canonical organization
// membership from global-staff rows while preserving group_id, logs
// conflicting deployments and normalized counts, and fails closed on
// unresolved self-service org=0 accounts, missing username keys or a missing
// mutation guard row; email duplicates do not fail startup.
// Fresh installs get the default organization, its groups, the global admin
// (organization_id = 0, org_role = empty, username_key computed) and the guard
// row. Downgrade is additive: an older binary ignores the new columns/tables
// and writes NULL keys, email_link_eligible = false and peers
// organization_id = 0; re-upgrade repairs username keys but does not restore
// peer organizations from owner/group and keeps historical eligibility. A
// flag-on downgrade is unsafe; use flag-off or restore a backup.
//
// DatabaseVersion 313 adds the organizations root table and additive
// organization_id columns with short indexes on groups, device_groups, users
// (+ org_role), login_logs, audit_conns, audit_files, server_audits,
// device_api_tokens and device_deployments; schema 314 later adds
// peers.organization_id and supersedes the v1 derived peer attribution. Schema
// DDL runs outside the transaction because MySQL implicitly commits DDL. A
// marker-gated
// (organization_backfill_v313) backfill runs in ONE transaction together with
// the marker row and the version: it inserts the default organization without
// an explicit id (LastInsertId), attributes legacy rows to it, and sets
// users.org_role = 'org_member' for backfilled self-service accounts; global
// staff (admin/operator/auditor) stay organization_id = 0 with empty org_role and
// are excluded from org lists. A failure inside the gate rolls back all data
// and the marker. Fresh installs get the default organization, its
// default/share groups and the global admin with `organization_id = 0` and
// an empty org_role. The 313 marker means the 313 backfill itself never
// retroactively re-attributes rows created after it; the separate marker-gated
// 314 backfill and the idempotent flag-on startup attribution are explicit
// documented exceptions. Downgrade is additive: an older binary ignores the
// new columns and tables; rows created after a downgrade stay
// organization_id = 0 and are NOT auto-attributed by the 313 backfill on
// re-upgrade because the marker exists (schema 314 has its own rules above).
//
// DatabaseVersion 312 enforces database uniqueness constraints and
// conflict-safe server-command state writes. AddressBookCollectionRule is
// unique on (type, collection_id, to_id) via idx_ab_rules_type_coll_to;
// UserToken.Token and ShareRecord.ShareToken become unique indexes. Duplicate
// rows fail closed in preflight (naming the duplicate count) before any DDL,
// preserving existing rows and schema. ServerCmdState gains IdentityKey
// (SHA-256 hex canonical row identity, unique): relay-list add/remove rows
// include canonical list, direction and exact option, generic add/remove rows
// include exact command and option, and replace rows are unique per target and
// canonical command ignoring option. Existing server_cmd_states rows are
// backfilled in Go with exact-case classification and exact duplicates are
// deduplicated keeping the highest id (last replay value for replace rows),
// logging the removed count; the column is added before AutoMigrate so the
// unique index can be created. Existing non-unique indexes are dropped only
// after preflight passes so AutoMigrate recreates them as unique. Fresh
// installs get all columns/indexes from AutoMigrate; retries are idempotent.
//
// DatabaseVersion 311 adds indexes only, with no data transform: login-log
// list/range and retention lookups, created_at indexes on audit_conns,
// audit_files and server_cmd_audits, the audit_conns open-report match
// (registration_guid, conn_id, close_time), user_tokens.expired_at and
// mfa_challenges.expires_at cleanup, address-book collection-rule ACL/list
// lookups, and low-churn peer assignment and last-online lookups. Model tags
// declare the non-created_at indexes; ensureHotPathIndexes creates the
// indexes on embedded TimeModel.CreatedAt idempotently after AutoMigrate.
// Existing rows are unchanged.
//
// DatabaseVersion 310 adds SoftwareRelease, the administrator-approved client
// version advertised per (channel, platform) with its immutable approval
// snapshot. It is a new-table addition only with no data transform: an
// existing installation keeps its behavior until an administrator approves a
// release, and no successful build is advertised by itself.
//
// DatabaseVersion 309 replaces the single users.is_admin flag with an explicit
// users.role ("admin", "operator", "auditor" or "self-service"). Existing
// admins keep full access and everyone else becomes self-service; the legacy
// column is dropped after the data is copied, so role is the only stored
// source of privilege. The native client's is_admin field is derived from it.
//
// DatabaseVersion 308 gives an address-book peer row one identity,
// (user_id, collection_id, id), enforced by a unique index. The address book
// is a map keyed by peer id (the stock client keeps the last duplicate per
// id), and /api/ab/peer/add now upserts that row instead of appending shadow
// copies. Existing duplicates are collapsed deterministically before the
// index is created: the highest row_id of each group survives, because it is
// the newest write and the row the upsert resolves to. It is renumbered from
// 306 because main already recorded 306 (license tables) and 307 (audit text
// widening); a database already at 307 must enter Migrate once more, or the
// dedupe and the unique index would never run on it.
//
// DatabaseVersion 307 widens the stored audit file columns (path, info) to
// text so MySQL holds the bounded request-side values (path up to 1024 bytes,
// info up to 4096 bytes) that strict mode rejects on varchar(256). It is a
// column-type widening only with no data transform; existing rows are kept.
// It was 295 before the Device Management integration and is renumbered here
// after main's 306.
//
// DatabaseVersion 306 adds the offline license and activation-profile tables
// for the commercial layer: License (the single applied license row with its
// evaluated state snapshot and clock watermark) and LicenseActivation (the
// explicit activation profile). It is a new-table addition only with no data
// transform; the default profile is "off", so an existing installation keeps
// its behavior.
//
// DatabaseVersion 305 adds DeviceDeployment, the pending identity deployment of
// one peer id (one row per id, consumed once by the deploy-policy registration
// check), and AccessPolicy.RequireDeployment, the gate that requires it for NEW
// registrations. It is a table and column addition only with no data transform:
// AutoMigrate adds the table and the false-default column, so existing
// registrations keep working and enabling the gate later does not cancel them.
//
// DatabaseVersion 304 adds DeviceApiToken, the separate credential for the
// stock device deployment/assignment endpoints. It is a new table only with no
// data transform: the row stores a SHA-256 hash and the scope list, never the
// secret. Administration lives under /api/admin/device_token; the device
// endpoints themselves are a later package.
//
// DatabaseVersion 303 adds Peer.Note, the administrator-owned free-form
// device note. It is a column addition only with no data transform:
// AutoMigrate adds it with its empty default, so existing rows keep their data
// and the 295 projection gate below stays gated on crossing 295.
//
// DatabaseVersion 302 adds AccessPolicy.SwitchBypass, the opt-in that lets a
// live switch grant convert pure permission denials into an allow. It is a
// column addition only with no data transform: AutoMigrate adds it with its
// false default, so existing rows keep today's decisions unchanged. The
// singleton row is initialized from the actual HBBS MUST_LOGIN value and the
// access admin API edits only its unassigned mode; switch_bypass stays
// read-only by decision.
//
// DatabaseVersion 301 adds the access policy schema for the ACL matrix: the
// AccessPolicy singleton (row 1), the directional UserGroupRule and the
// DeviceGroupGrant. It is a table addition only with no data transform, and it
// does not create the policy row: the row is initialized later from the actual
// MUST_LOGIN value, and an absent or empty AccessPolicy.Unassigned means
// uninitialized, which the evaluator treats as fail-closed for unassigned
// devices.
//
// DatabaseVersion 300 adds the HBBS registration status projection to Peer
// (HbbsStatus, HbbsStatusAt): the status marker the device lifecycle reads
// back and the instant it was confirmed. It is a column addition only with no
// data transform: AutoMigrate adds a NULL marker and a zero instant, so old
// rows stay unknown until the next sync.
//
// DatabaseVersion 299 adds the derived HBBS presence fields to Peer
// (HbbsOnline, LastHbbsSeen) and the PresenceSnapshot singleton table. They
// are written only by the projection sync from one registration snapshot
// instant; 0 means unknown. It is a column/table addition only with no data
// transform: AutoMigrate adds them with their zero default and old rows stay
// unknown until the next sync.
//
// DatabaseVersion 298 adds the server-observed audit table (ServerAudit):
// what a trusted server process actually did, with the operator snapshot, the
// object identity at event time, the observed result and a bounded context.
// It is a new table only with no data transform; the client-reported audit
// tables are unchanged. The 297 audit correlation columns below stay as
// described.
//
// DatabaseVersion 297 adds audit correlation and deduplication columns to
// AuditConn and AuditFile: RegistrationGuid (the HBBS registration GUID the
// client report was correlated with at write time; NULL on rows created before
// this change and never backfilled), Source, Nonce, ConnAuditRef, ConnId (the
// client connection id carried by file events) and a unique
// DedupKey. It is a column addition only with no data transform: AutoMigrate
// adds the columns with their defaults and old rows are not rewritten. The 295
// peer projection below stays gated on crossing 295, so an install already at
// 295 is never rerun by this bump.
//
// 296 added Peer.LastSysinfoAt, the unix seconds of the last
// accepted /api/sysinfo inventory report. It is a column addition only with no
// data transform; AutoMigrate adds the column with its zero default. The 295
// peer projection below stays gated on crossing 295, so an install already at
// 295 is never rerun by this bump.
//
// peerProjectionMigrationVersion 295 derives the peer GUID projection from HBBS
// registrations and records each row's match/assignment state. It was
// renumbered from 288 when main's recorded migrations took 288-294; it is not
// PR #346's rejected 288, which was withdrawn. The schema migration never
// contacts HBBS: crossing 295 records pending state in data_migrations, and the
// serving startup gate (migrateStartupPeerProjection) waits for HBBS, runs the
// projection once and records completion in the same transaction. A failed
// projection leaves the pending marker and stops API startup; the next start
// retries it. An install already at 295 or above is never rerun, and a fresh
// install with an empty peer table completes trivially without HBBS.
//
// 293 widens protocol-bound credentials for authenticated encryption at rest.
// 292 drops the unused Builder workflow_filename configuration column.
// 291 adds durable completion tracking for the one-time legacy credential
// migration so later starts skip the credential scan.
// 290 widens OAuth client secrets for authenticated encryption at rest.
// 289 retires historical unbounded custom-build download capabilities.
// 288 adds explicit product setting overrides; no environment values are imported.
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
	DatabaseVersion                         = 314
	organizationDataBackfillVersion         = 314
	organizationDataBackfillMarker          = "organization_data_backfill_v314"
	organizationMigrationVersion            = 313
	organizationBackfillMarker              = "organization_backfill_v313"
	uniquenessConstraintsMigrationVersion   = 312
	hotPathIndexesMigrationVersion          = 311
	roleMigrationVersion                    = 309
	addressBookPeerIdentityVersion          = 308
	customPresetUniqueIndexMigrationVersion = 283
	customBrandingFieldsMigrationVersion    = 285
	peerProjectionMigrationVersion          = 295
	buildCapabilityMigrationVersion         = 289
	builderWorkflowFilenameRemovalVersion   = 292
)

var errDuplicateCustomPresetNames = errors.New("duplicate custom preset owner/name rows")

var errInvalidCustomBrandingFields = errors.New("non-string custom branding field values")

var (
	errDuplicateAddressBookCollectionRules = errors.New("duplicate address book collection rules")
	errDuplicateUserTokens                 = errors.New("duplicate user tokens")
	errDuplicateShareTokens                = errors.New("duplicate share record tokens")
)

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
		// Only the serving command may open the rotating log file: maintenance
		// subcommands run as a second process and must not rotate the file the
		// running server is writing.
		return InitGlobal(cmd == cmd.Root())
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		// Deployment-only settings are validated before any server starts,
		// but only for the serving command: a maintenance command keeps
		// working with a broken deployment value (recovery path). An invalid
		// explicit pre-login budget or HBBR_PORT is a startup error, never a
		// silent default.
		if err := global.Config.App.ValidateReportRates(global.Viper); err != nil {
			return err
		}
		// HBBR_PORT owns the local relay port. An invalid explicit value is
		// reported and the configured/default port is kept, never a silent
		// fallback; HBBS fails closed on the same value.
		relayPort, relayErr := config.LocalRelayPort(global.Config.Admin.RelayServerPort)
		global.Config.Admin.RelayServerPort = relayPort
		if relayErr != nil {
			global.Logger.Warn(relayErr.Error())
		}
		// Migrate legacy credentials once before loading settings or starting
		// any request-serving goroutine; completion is recorded atomically with
		// the data. Keep local recovery commands available: they run through
		// PersistentPreRunE, not this server-only RunE.
		if err := migrateStartupCredentials(global.DB); err != nil {
			return err
		}
		// The one-shot peer GUID projection needs a running HBBS, which s6
		// starts before the API. Wait for it (bounded), project once and record
		// completion before starting any request-serving goroutine; a failed
		// projection stops startup and the durable pending marker retries it on
		// the next start.
		if err := migrateStartupPeerProjection(global.DB); err != nil {
			return err
		}
		// Load product overrides before starting any request-serving goroutines.
		settings := service.NewProductSettings(global.DB, global.Config, os.Getenv)
		if err := settings.Apply(&global.Config); err != nil {
			return err
		}
		service.RuntimeProductSettings = settings
		global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{
			CaptchaThreshold: global.Config.App.CaptchaThreshold,
			BanThreshold:     global.Config.App.BanThreshold,
			AttemptsWindow:   10 * time.Minute,
			BanDuration:      30 * time.Minute,
		})
		global.LoginLimiter.RegisterProvider(utils.B64StringCaptchaProvider{})
		// Endpoint-class request limits (keyed by IP, separately by
		// authenticated account and capped process-wide; separate from the
		// login captcha/ban limiter above). Zero config values select
		// protective defaults; see docs/DEPLOYMENT.md. Initialized here, after
		// product settings are applied, so saved overrides take effect.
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
		// Возобновить поллинг in-flight GitHub-сборок после рестарта.
		// Запускается ПОСЛЕ AutoMigrate — иначе колонки github_run_id может ещё не быть.
		admin.ResumePendingPolls()
		// Переприменяем сохранённые server-команды (relay/aur/ml/blocklist),
		// иначе они откатываются к env/файлам при рестарте.
		// The bundled services restore their policies before opening listeners.
		// Keep the legacy startup behavior for manually launched API servers.
		var replayDone <-chan struct{}
		if replayServerCmdsEnabled() {
			replayDone = admin.ReplayServerCmds()
		} else {
			done := make(chan struct{})
			close(done)
			replayDone = done
		}
		startPeerProjectionSync(replayDone)
		if err := startInternalCmdListener(); err != nil {
			return err
		}
		// Rebuild the license state from stored fields (never from memory):
		// raise the clock watermark, recompute the state snapshot and prime
		// the entitlement cache. A failure must not stop the server; the
		// evaluator then fails closed on its own.
		if err := service.AllService.LicenseService.Recover(); err != nil {
			global.Logger.Error("license recovery failed", "error", err)
		}
		service.WarnFreeQuotaConfig()
		logMFAPolicy()
		// Bounded audit retention and dead-row purge. Audit retention defaults
		// to 90 days; explicit 0 disables only that loop. Expired tokens, MFA
		// challenges and device deployments are always purged. Keep the handle
		// so shutdown drains an in-flight purge instead of abandoning it.
		maintenance := service.StartMaintenance(service.MaintenanceOptions{
			AuditRetentionDays: global.Config.Audit.RetentionDays,
		})
		defer maintenance.Stop()
		global.Logger.Info("API SERVER START")
		http.ApiInit()
		return nil
	},
}

// Legacy startup replay applies unless the bundled managed startup is active.
func replayServerCmdsEnabled() bool {
	return os.Getenv("DESKFORGE_NATIVE_STARTUP") != "1"
}

// Report security posture once per server start, not on local maintenance commands.
// Policy and individual enrollment are distinct: a disabled policy does not
// imply that no account has enrolled voluntarily.
func logMFAPolicy() {
	if global.Config.App.RequireAdminMFA {
		global.Logger.Info("Administrator 2FA enforcement enabled")
	} else {
		global.Logger.Warn("SECURITY WARNING: ADMINISTRATOR 2FA ENFORCEMENT IS DISABLED")
		global.Logger.Warn("Administrator accounts without an enrolled factor may sign in without 2FA.")
		global.Logger.Warn("ACTION REQUIRED: configure SECRET_ENCRYPTION_KEY and HTTPS, then enable administrator 2FA in the effective product configuration.")
	}
	if global.Config.App.OrganizationsEnabled {
		if global.Config.App.RequireOrgAdminMFA {
			global.Logger.Info("Organization administrator 2FA enforcement enabled")
		} else {
			global.Logger.Warn("SECURITY WARNING: ORGANIZATION ADMINISTRATOR 2FA ENFORCEMENT IS DISABLED")
			global.Logger.Warn("Organization administrator accounts without an enrolled factor may sign in without 2FA.")
			global.Logger.Warn("ACTION REQUIRED: configure SECRET_ENCRYPTION_KEY and HTTPS, then enable organization administrator 2FA in the effective product configuration.")
		}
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
			global.Logger.Error("reset password fail! ", "error", err)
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
		global.Logger.Info("Account 2FA reset; sessions revoked", "username", args[0])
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
		global.Logger.Info("Account 2FA lockout cleared", "username", args[0])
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
			global.Logger.Warn("reset password fail! ", "error", err)
			return
		}
		global.Logger.Info("reset password success!")
	},
}

// Local operator recovery intentionally does not apply the saved overrides.
// It works even when an invalid or inaccessible product policy prevents API startup.
var resetProductSettingCmd = &cobra.Command{
	Use:   "reset-product-setting [name|all]",
	Short: "Remove saved product overrides; restart API to apply fallback values",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		settings := service.NewProductSettings(global.DB, global.Config, os.Getenv)
		if err := settings.Reset(args[0]); err != nil {
			return err
		}
		fmt.Println("Product override removed. Restart the API to apply the deployment fallback.")
		return nil
	},
}

// The s6 preparation step completes schema migrations before either native
// service reads server_cmd_states. It also requires the configured public-key
// file so bundled startup fails closed when the key is missing or invalid. The
// same initialization is used by the API.
var prepareNativeCmd = &cobra.Command{
	Use:   "prepare-native",
	Short: "Validate the configured public key and prepare the API database",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return global.Config.Rustdesk.RequirePublicKey()
	},
}

// Check only deployment configuration before generating a first native keypair.
// No database or application initialization belongs in this preflight.
var checkKeyGenerationCmd = &cobra.Command{
	Use:               "check-key-generation",
	Hidden:            true,
	Args:              cobra.NoArgs,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error { return nil },
	RunE: func(cmd *cobra.Command, args []string) error {
		return config.CheckKeyGeneration(global.ConfigPath)
	},
}

var exportNativeStateCmd = &cobra.Command{
	Use:   "export-native-state [target] [path]",
	Short: "Export saved native startup policies to a private local file",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		return service.AllService.ServerCmdService.ExportNativeStartupState(args[0], args[1])
	},
}

func init() {
	// The migration owner is the single source of the schema version. The
	// upgrade doctor reads it through the service accessor, so the number is
	// never duplicated.
	service.SetCompiledSchemaVersion(DatabaseVersion)
	rootCmd.PersistentFlags().StringVarP(&global.ConfigPath, "config", "c", "./conf/config.yaml", "choose config file")
	rootCmd.AddCommand(resetPwdCmd, resetUserPwdCmd, resetMFACmd, unlockMFACmd, resetProductSettingCmd, prepareNativeCmd, exportNativeStateCmd, checkKeyGenerationCmd, restorecmd.NewCommand(), backupcmd.NewCommand(), configdoctor.NewCommand())
}
func main() {
	if err := rootCmd.Execute(); err != nil {
		if global.Logger != nil {
			global.Logger.Error(err.Error())
		}
		os.Exit(1)
	}
}

func InitGlobal(serve bool) error {

	global.Viper = config.Init(&global.Config, global.ConfigPath)
	// The internal policy port has one env-only representation, so it is not
	// part of the viper config struct. Budgets declared only by environment
	// are resolved here too: Unmarshal would ignore an env-only key.
	global.Config.App.ResolveReportRates(global.Viper)

	// Maintenance subcommands log to stdout only; a second process sharing the
	// server's rotating file could lose lines on concurrent rotation.
	logPath := global.Config.Logger.Path
	if !serve {
		logPath = ""
	}
	global.Logger = logger.New(&logger.Config{
		Path:         logPath,
		Level:        global.Config.Logger.Level,
		ReportCaller: global.Config.Logger.ReportCaller,
	})

	if err := global.Config.Gorm.Validate(); err != nil {
		return fmt.Errorf("database configuration: %w", err)
	}

	global.InitI18n()

	//gorm
	gormConfig := global.Config.Gorm
	gormWriter := logger.GormWriter(global.Logger)
	switch gormConfig.Type {
	case config.TypeMysql:
		db, err := dbinit.OpenMySQLDatabase(global.Config.Mysql, gormConfig, gormWriter)
		if err != nil {
			return fmt.Errorf("initialize MySQL database: %w", err)
		}
		global.DB = db
	case config.TypePostgresql:
		dsn, err := dbinit.BuildPostgresDSN(global.Config.Postgresql, gormConfig.ConnectTimeout)
		if err != nil {
			return fmt.Errorf("build PostgreSQL DSN: %w", err)
		}
		db, err := orm.NewPostgresql(&orm.PostgresqlConfig{
			Dsn:             dsn,
			MaxIdleConns:    gormConfig.MaxIdleConns,
			MaxOpenConns:    gormConfig.MaxOpenConns,
			ConnMaxLifetime: gormConfig.ConnMaxLifetime,
			ConnMaxIdleTime: gormConfig.ConnMaxIdleTime,
		}, gormWriter)
		if err != nil {
			return fmt.Errorf("initialize PostgreSQL database: %w", err)
		}
		global.DB = db
	case config.TypeSqlite:
		db, err := orm.NewSqlite(&orm.SqliteConfig{
			MaxIdleConns:    gormConfig.MaxIdleConns,
			MaxOpenConns:    gormConfig.MaxOpenConns,
			ConnMaxLifetime: gormConfig.ConnMaxLifetime,
			ConnMaxIdleTime: gormConfig.ConnMaxIdleTime,
		}, gormWriter)
		if err != nil {
			return fmt.Errorf("initialize SQLite database: %w", err)
		}
		global.DB = db
	default:
		return fmt.Errorf("unsupported gorm.type %q", gormConfig.Type)
	}

	//validator
	global.ApiInitValidator()

	//jwt
	global.Jwt = jwt.NewJwt(global.Config.Jwt.Key, global.Config.Jwt.ExpireDuration)
	//locker
	global.Lock = lock.NewLocal()

	//service
	service.New(&global.Config, global.DB, global.Logger, global.Jwt, global.Lock)

	// The login limiter is created in RunE after product settings are applied.
	global.ReportLimiter = utils.NewReportLimiter(utils.ReportLimiterConfig{
		ReportRatePerMinute:      global.Config.App.ReportRatePerMinute,
		SwitchGrantRatePerMinute: global.Config.App.SwitchGrantRatePerMinute,
	})
	if err := DatabaseAutoUpdate(); err != nil {
		return err
	}

	return nil
}

// migrateStartupCredentials is the serving-only data migration gate.
func migrateStartupCredentials(db *gorm.DB) error {
	if err := service.MigrateLegacyCredentials(db); err != nil {
		return err
	}
	return service.MigrateProtocolCredentials(db)
}

func DatabaseAutoUpdate() error {
	version := DatabaseVersion

	db := global.DB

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
	// Canonical identity keys are repaired on every startup outside the
	// versions gate: flag-off failures are logged and legacy writes continue,
	// flag-on failures stop startup.
	if err := ensureIdentityKeysForStartup(db); err != nil {
		return err
	}
	if service.OrganizationsFeatureEnabled() {
		report, err := service.PrepareOrganizationStartup(db)
		if report != nil && report.ConflictingDeviceDeployments > 0 && global.Logger != nil {
			global.Logger.Warn("organization startup: conflicting legacy device deployments remain unassigned and denied",
				"count", report.ConflictingDeviceDeployments)
		}
		if err != nil {
			return fmt.Errorf("organization startup: %w", err)
		}
		if report != nil && report.NormalizedGlobalStaffUsers > 0 && global.Logger != nil {
			global.Logger.Info("organization startup: normalized legacy global staff accounts",
				"count", report.NormalizedGlobalStaffUsers)
		}
	}
	return nil
}

// ensureIdentityKeysForStartup applies the flag policy around the identity-key
// repair: flag-off is best effort (logged, startup continues), flag-on stops
// startup on failure.
func ensureIdentityKeysForStartup(db *gorm.DB) error {
	if err := service.EnsureIdentityKeys(db); err != nil {
		if service.OrganizationsFeatureEnabled() {
			return fmt.Errorf("ensure identity keys: %w", err)
		}
		if global.Logger != nil {
			global.Logger.Error("identity key repair failed; continuing with legacy behavior", "error", err)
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
	if err := preflightUniquenessConstraintDuplicates(db, version); err != nil {
		return fmt.Errorf("uniqueness constraints preflight: %w", err)
	}
	if err := dedupeAddressBookPeers(db, version); err != nil {
		return fmt.Errorf("address book peer dedupe: %w", err)
	}
	if err := prepareServerCmdStateIdentityKeys(db, version); err != nil {
		return fmt.Errorf("server_cmd_states identity keys: %w", err)
	}
	if err := dropLegacyNonUniqueIndexes(db, version); err != nil {
		return fmt.Errorf("unique constraints index migration: %w", err)
	}
	if err := migrate(db); err != nil {
		return fmt.Errorf("auto migrate: %w", err)
	}
	if err := ensureMutationGuardSeed(db, version); err != nil {
		return err
	}
	if err := ensureOrganizationIndexes(db, version); err != nil {
		return err
	}
	if version >= builderWorkflowFilenameRemovalVersion &&
		db.Migrator().HasTable(&model.GithubBuildConfig{}) &&
		db.Migrator().HasColumn(&model.GithubBuildConfig{}, "workflow_filename") {
		// Use native DROP COLUMN on all supported engines; SQLite's table-copy
		// migrator is unnecessary for the bundled SQLite version.
		if err := db.Exec("ALTER TABLE github_build_configs DROP COLUMN workflow_filename").Error; err != nil {
			return fmt.Errorf("drop retired builder workflow filename: %w", err)
		}
	}
	if err := migrateUserRoles(db, version); err != nil {
		return err
	}
	// Keep data changes and the version marker atomic. Schema DDL remains
	// outside the transaction because MySQL may implicitly commit DDL.
	hasBuildTable := version >= buildCapabilityMigrationVersion && db.Migrator().HasTable(&model.CustomBuild{})
	return db.Transaction(func(tx *gorm.DB) error {
		if err := migrateOrganizationBackfill(tx, version); err != nil {
			return err
		}
		if err := migrateOrganizationDataBackfill(tx, version); err != nil {
			return err
		}
		if hasBuildTable {
			// A fixed past timestamp cannot extend a capability on retry or
			// revive it on downgrade. Do not touch build history or updated_at.
			if err := tx.Model(&model.CustomBuild{}).
				Where("download_key <> ? AND download_key_expires_at <= ?", "", 0).
				UpdateColumn("download_key_expires_at", int64(1)).Error; err != nil {
				return fmt.Errorf("retire legacy build capabilities: %w", err)
			}
		}
		if err := tx.Create(&model.Version{Version: version}).Error; err != nil {
			return fmt.Errorf("record database version %d: %w", version, err)
		}
		return nil
	})
}

// migrateUserRoles replaces the legacy users.is_admin flag with the explicit
// role column. AutoMigrate has already added role with its self-service
// default, so the copy only needs to promote the accounts the old flag marked
// as administrators; everyone else keeps the least privileged role. The
// legacy column is dropped afterwards: role is the only stored source of
// privilege from this version on, and the native client's is_admin field is
// derived from it at response time. The step is skipped when the column never
// existed (a fresh install) and is idempotent when a previous attempt copied
// the roles but failed to drop the column.
func migrateUserRoles(db *gorm.DB, version uint) error {
	if version < roleMigrationVersion || !db.Migrator().HasTable(&model.User{}) ||
		!db.Migrator().HasColumn(&model.User{}, "is_admin") {
		return nil
	}
	if err := db.Exec(
		"UPDATE users SET role = CASE WHEN is_admin THEN ? ELSE ? END",
		model.RoleAdmin, model.RoleSelfService,
	).Error; err != nil {
		return fmt.Errorf("migrate account roles: %w", err)
	}
	// Native DROP COLUMN on all supported engines, like the retired builder
	// workflow filename column above.
	if err := db.Exec("ALTER TABLE users DROP COLUMN is_admin").Error; err != nil {
		return fmt.Errorf("drop legacy user admin flag: %w", err)
	}
	return nil
}

// ensureMutationGuardSeed creates the global mutation-guard row idempotently
// during the schema-314 DDL phase. The seed runs outside the data transaction
// so a failed backfill retry sees the same guard row without duplicate errors.
func ensureMutationGuardSeed(db *gorm.DB, version uint) error {
	if version < organizationDataBackfillVersion ||
		!db.Migrator().HasTable(&model.MutationGuard{}) {
		return nil
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).
		Create(&model.MutationGuard{Name: model.MutationGuardGlobal}).Error; err != nil {
		return fmt.Errorf("seed mutation guard %q: %w", model.MutationGuardGlobal, err)
	}
	return nil
}

// organizationBackfillFault is a test seam called inside the marker-gated
// 313 backfill transaction after all data updates (groups, users, login_logs,
// audit_conns, audit_files) and before the marker row is written. Production
// runs leave it nil.
var organizationBackfillFault func(*gorm.DB) error

// organizationDataBackfillFault is the schema-314 test seam called inside the
// marker-gated transaction after all 314 data updates and before the marker
// row is written. Production runs leave it nil.
var organizationDataBackfillFault func(*gorm.DB) error

// organizationIndexes are the composite organization indexes whose created_at
// column lives on embedded TimeModel and cannot be declared in a model tag.
var organizationIndexes = []migrationIndex{
	{"idx_login_logs_org_created", &model.LoginLog{}, "CREATE INDEX idx_login_logs_org_created ON login_logs (organization_id, created_at)"},
	{"idx_login_logs_org_user_created", &model.LoginLog{}, "CREATE INDEX idx_login_logs_org_user_created ON login_logs (organization_id, user_id, created_at)"},
	{"idx_audit_conns_org_created", &model.AuditConn{}, "CREATE INDEX idx_audit_conns_org_created ON audit_conns (organization_id, created_at)"},
	{"idx_audit_files_org_created", &model.AuditFile{}, "CREATE INDEX idx_audit_files_org_created ON audit_files (organization_id, created_at)"},
}

// ensureOrganizationIndexes adds the schema-313 composite indexes after
// AutoMigrate. Each index is guarded by HasIndex so retries and fresh installs
// stay idempotent.
func ensureOrganizationIndexes(db *gorm.DB, version uint) error {
	if version < organizationMigrationVersion {
		return nil
	}
	for _, index := range organizationIndexes {
		if !db.Migrator().HasTable(index.model) ||
			!db.Migrator().HasColumn(index.model, "organization_id") ||
			db.Migrator().HasIndex(index.model, index.name) {
			continue
		}
		if err := db.Exec(index.statement).Error; err != nil {
			return fmt.Errorf("create index %s: %w", index.name, err)
		}
	}
	return nil
}

// migrateOrganizationBackfill attributes existing rows to the default
// organization once, gated by the organization_backfill_v313 marker in
// data_migrations. It must run inside a transaction together with the marker
// and version writes so any failure rolls back both the data and the marker.
// All UPDATE statements below are inside this marker gate: on a downgrade or a
// retry this 313 backfill never re-attributes rows left at organization_id =
// 0. Schema 314's marker-gated backfill and the idempotent flag-on startup
// attribution are separate, explicitly documented exceptions.
func migrateOrganizationBackfill(tx *gorm.DB, version uint) error {
	if version < organizationMigrationVersion {
		return nil
	}
	// Partial-schema migrations (for example legacy-role tests that only
	// AutoMigrate users) do not carry the organization tables; skip the backfill
	// rather than failing on tables whose data cannot exist here.
	if !tx.Migrator().HasTable(&model.Organization{}) ||
		!tx.Migrator().HasTable(&model.DataMigration{}) {
		return nil
	}
	var marker model.DataMigration
	err := tx.Where("name = ?", organizationBackfillMarker).First(&marker).Error
	if err == nil {
		return nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("check organization backfill marker: %w", err)
	}
	defaultOrgID, err := service.EnsureDefaultOrganization(tx)
	if err != nil {
		return err
	}
	canBackfill := func(value any) bool {
		return tx.Migrator().HasTable(value) && tx.Migrator().HasColumn(value, "organization_id")
	}
	update := func(value any, table, where string, args ...any) error {
		if !canBackfill(value) {
			return nil
		}
		// Table names are dialect-quoted by GORM: groups is reserved in MySQL.
		if err := tx.Table(table).Where(where, args...).
			Update("organization_id", defaultOrgID).Error; err != nil {
			return fmt.Errorf("backfill %s organization: %w", table, err)
		}
		return nil
	}
	// Groups first, so users and device-to-group derivation see their org.
	for _, tc := range []struct {
		value any
		table string
	}{
		{&model.Group{}, "groups"},
		{&model.DeviceGroup{}, "device_groups"},
	} {
		if err := update(tc.value, tc.table, "organization_id = 0"); err != nil {
			return err
		}
	}
	// Global staff (admin/operator/auditor) keep organization_id = 0 and
	// org_role = '' so they never appear as organization members.
	if canBackfill(&model.User{}) && tx.Migrator().HasColumn(&model.User{}, "org_role") {
		if err := tx.Model(&model.User{}).
			Where("organization_id = 0 AND role = ?", model.RoleSelfService).
			Updates(map[string]any{"organization_id": defaultOrgID, "org_role": model.OrgRoleMember}).Error; err != nil {
			return fmt.Errorf("backfill users organization: %w", err)
		}
	}
	// Schema 313 derives peer organization from the verified owner or device
	// group for audit attribution below; schema 314 adds peers.organization_id
	// and performs its own marker-gated attribution. Address books,
	// collections, rules, tags, share records, user tokens and user thirds
	// have no org column either: their organization is derived from their
	// user, already attributed above.
	if err := update(&model.LoginLog{}, "login_logs",
		"organization_id = 0 AND user_id IN (SELECT id FROM users WHERE organization_id = ?)",
		defaultOrgID,
	); err != nil {
		return err
	}
	// Client audit rows carry no user_id: attribute them only when their
	// registration GUID unambiguously names one matched peer whose verified
	// owner or device group maps to exactly the default organization.
	peerOrgSubquery := `SELECT p.guid FROM peers p
LEFT JOIN users u ON u.id = p.user_id
LEFT JOIN device_groups dg ON dg.id = p.group_id
WHERE p.guid IS NOT NULL AND p.match_state = ?
GROUP BY p.guid
HAVING COUNT(*) = 1 AND MAX(CASE
    WHEN p.assignment_state = ? AND p.user_id > 0 THEN
        CASE WHEN u.organization_id = ? AND (p.group_id = 0 OR dg.organization_id = ?) THEN ? ELSE 0 END
    WHEN p.group_id > 0 AND dg.organization_id = ? THEN ?
    ELSE 0
END) = ?`
	peerOrgArgs := []any{
		model.PeerMatchStateMatched,
		model.PeerAssignmentStateVerified,
		defaultOrgID, defaultOrgID, defaultOrgID,
		defaultOrgID, defaultOrgID,
		defaultOrgID,
	}
	if tx.Migrator().HasTable(&model.Peer{}) &&
		tx.Migrator().HasColumn(&model.AuditConn{}, "registration_guid") {
		if err := update(&model.AuditConn{}, "audit_conns",
			"organization_id = 0 AND registration_guid IN ("+peerOrgSubquery+")",
			peerOrgArgs...,
		); err != nil {
			return err
		}
	}
	if tx.Migrator().HasTable(&model.Peer{}) &&
		tx.Migrator().HasColumn(&model.AuditFile{}, "registration_guid") {
		if err := update(&model.AuditFile{}, "audit_files",
			"organization_id = 0 AND registration_guid IN ("+peerOrgSubquery+")",
			peerOrgArgs...,
		); err != nil {
			return err
		}
	}
	// server_audits stays at 0 for global actions and cross-org connections.
	if organizationBackfillFault != nil {
		if err := organizationBackfillFault(tx); err != nil {
			return err
		}
	}
	if err := tx.Create(&model.DataMigration{Name: organizationBackfillMarker}).Error; err != nil {
		return fmt.Errorf("record organization backfill marker: %w", err)
	}
	return nil
}

// migrateOrganizationDataBackfill runs the schema-314 one-time data
// attribution inside the same transaction as the markers and version row,
// gated by organization_data_backfill_v314. A failure rolls back all data,
// both markers and the version; retries are idempotent and skip once the
// marker exists.
func migrateOrganizationDataBackfill(tx *gorm.DB, version uint) error {
	if version < organizationDataBackfillVersion {
		return nil
	}
	if !tx.Migrator().HasTable(&model.Organization{}) ||
		!tx.Migrator().HasTable(&model.DataMigration{}) {
		return nil
	}
	var marker model.DataMigration
	err := tx.Where("name = ?", organizationDataBackfillMarker).First(&marker).Error
	if err == nil {
		return nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("check organization data backfill marker: %w", err)
	}
	if err := service.BackfillOrganizationDataV314(tx); err != nil {
		return err
	}
	if organizationDataBackfillFault != nil {
		if err := organizationDataBackfillFault(tx); err != nil {
			return err
		}
	}
	if err := tx.Create(&model.DataMigration{Name: organizationDataBackfillMarker}).Error; err != nil {
		return fmt.Errorf("record organization data backfill marker: %w", err)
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

// preparePeerProjectionMigration records the durable state of the one-shot
// peer GUID projection while the schema is migrated, before the version row is
// written. It never contacts HBBS: HBBS cannot run before config-init, and the
// projection is deferred to the serving startup gate. It compares the last
// recorded Version row with the 295 gate so a later schema bump (for example
// 295 -> 296) never clears and rewrites GUIDs, recomputes assignment state, or
// re-acquires the HBBS dependency.
func preparePeerProjectionMigration(db *gorm.DB, version uint) error {
	if version < peerProjectionMigrationVersion {
		return nil
	}
	recorded := uint(0)
	if db.Migrator().HasTable(&model.Version{}) {
		var latest model.Version
		err := db.Last(&latest).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("peer GUID projection: read recorded version: %w", err)
		}
		if err == nil {
			recorded = latest.Version
		}
	}
	return service.PreparePeerProjectionMigration(db, recorded >= peerProjectionMigrationVersion)
}

// peerProjectionStartupTimeout bounds how long API startup waits for HBBS
// before failing closed. HBBS is started before the API by s6, so the wait is
// normally zero; it exists for the race between s6 service start and the HBBS
// command port becoming ready.
const (
	peerProjectionStartupTimeout       = time.Minute
	peerProjectionStartupRetryInterval = 2 * time.Second
)

// migrateStartupPeerProjection is the serving-only data migration gate for the
// one-shot peer GUID projection, the startup counterpart of
// migrateStartupCredentials. It runs before any request-serving goroutine.
func migrateStartupPeerProjection(db *gorm.DB) error {
	return runPeerProjectionStartupMigration(db, peerProjectionStartupTimeout, peerProjectionStartupRetryInterval)
}

// runPeerProjectionStartupMigration takes the timeout and retry interval as
// parameters so the upgrade tests exercise the real gate with a short bound.
func runPeerProjectionStartupMigration(db *gorm.DB, timeout, retryInterval time.Duration) error {
	report, err := service.CompletePeerProjectionMigration(db, peerProjectionSource(), timeout, retryInterval)
	if err != nil {
		return err
	}
	if report.Log != "" {
		global.Logger.Info(fmt.Sprintf("peer GUID projection: %s", report.Log))
	}
	return nil
}

// peerProjectionSyncInterval is how often the HBBS registration projection is
// reconciled after startup. The catalog projection may lag HBBS by up to one
// interval.
const peerProjectionSyncInterval = 10 * time.Second

// peerProjectionSyncLock keeps a slow HBBS read from overlapping the next
// tick; a run that cannot take it is skipped, not queued.
var peerProjectionSyncLock sync.Mutex

// accessPolicyMustLoginSource returns the HBBS MUST_LOGIN reader used for
// policy initialization. Tests replace it with a fake.
var accessPolicyMustLoginSource = func() service.MustLoginReader {
	return &service.ServerCmdService{}
}

// accessPolicyReplayTimeout bounds how long the first policy initialization
// waits for the startup replay of persisted server commands. The replay
// re-applies MUST_LOGIN (and the other saved switches) after giving the
// daemons time to bind, so reading HBBS earlier could mirror a stale value;
// the bound keeps a stuck replay from blocking initialization forever.
const accessPolicyReplayTimeout = 30 * time.Second

// awaitServerCmdReplay waits up to timeout for the startup replay signal. A
// nil channel means no replay is pending. It reports whether the replay
// finished within the bound.
func awaitServerCmdReplay(done <-chan struct{}, timeout time.Duration) bool {
	if done == nil {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// initializeAccessPolicy mirrors the actual HBBS MUST_LOGIN switch into the
// singleton policy while it is uninitialized: Y stores logged_in and N stores
// any, so anonymous access stays allowed exactly when HBBS allows it. A stored
// valid mode is never overwritten, which makes the startup call and the
// sync-tick retries idempotent. An unreadable HBBS leaves the policy
// uninitialized (fail-closed) and logs a fixed message; the next tick retries.
func initializeAccessPolicy() {
	changed, err := service.EnsureAccessPolicyInitialized(global.DB, accessPolicyMustLoginSource())
	if err != nil {
		if errors.Is(err, service.ErrMustLoginUnavailable) {
			global.Logger.Error(service.AccessPolicyInitUnavailableMessage)
		} else {
			global.Logger.Error(fmt.Sprintf("access policy initialization: %v", err))
		}
		return
	}
	if changed {
		global.Logger.Info("access policy initialized from HBBS MUST_LOGIN")
	}
}

// initializeAccessPolicyAfterReplay is the startup entry point: it waits
// (bounded) for the server-command replay before the first MUST_LOGIN read, so
// a persisted MUST_LOGIN that the replay re-applies is the value mirrored.
// Later retry ticks call initializeAccessPolicy directly: the replay runs once.
func initializeAccessPolicyAfterReplay(replayDone <-chan struct{}) {
	if !awaitServerCmdReplay(replayDone, accessPolicyReplayTimeout) {
		global.Logger.Warn("access policy initialization: server command replay still running; reading HBBS MUST_LOGIN now")
	}
	initializeAccessPolicy()
}

// startPeerProjectionSync reconciles the peer projection once and then on
// every tick. It is started only by rootCmd.Run, never by a CLI maintenance
// command. A failure (for example HBBS not reachable yet) is logged and
// retried on the next tick; it never stops the API process. The same loop is
// the retry point for access-policy initialization while MUST_LOGIN is
// unreadable. replayDone is the startup server-command replay signal the first
// initialization waits for.
func startPeerProjectionSync(replayDone <-chan struct{}) {
	go func() {
		initializeAccessPolicyAfterReplay(replayDone)
		syncPeerProjectionOnce()
		ticker := time.NewTicker(peerProjectionSyncInterval)
		defer ticker.Stop()
		for range ticker.C {
			initializeAccessPolicy()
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
		global.Logger.Error(fmt.Sprintf("peer projection sync: %v", err))
		return
	}
	// A steady state tick performs one presence-snapshot update and no
	// peer-row writes; keep it out of the info log.
	if report.Created+report.Updated+report.Gone > 0 {
		global.Logger.Info(fmt.Sprintf("peer projection sync: %s", report.Log))
		return
	}
	global.Logger.Debug(fmt.Sprintf("peer projection sync: %s", report.Log))
}

// startInternalCmdListener serves the loopback-only policy channel HBBS uses
// for registration-continuity decisions. It is started only by rootCmd.Run,
// never by a CLI maintenance command. An invalid RUSTDESK_API_ADMIN_INTERNAL_PORT
// is a startup error. A bind failure is logged and the API keeps running: the
// management plane stays usable and HBBS fails closed when the policy answer
// is unavailable.
func startInternalCmdListener() error {
	port, err := config.InternalPort()
	if err != nil {
		return fmt.Errorf("internal policy listener: %w", err)
	}
	listener, err := internalCmdListen(port)
	if err != nil {
		global.Logger.Error(fmt.Sprintf(
			"INTERNAL POLICY LISTENER UNAVAILABLE on %s:%d: %v; HBBS registration-continuity queries will fail closed",
			internalcmd.LoopbackHost, port, err,
		))
		return nil
	}
	server := internalcmd.NewServer(&service.PolicyHandler{}, global.Logger)
	go func() {
		if err := server.Serve(listener); err != nil {
			global.Logger.Error(fmt.Sprintf("internal policy listener stopped: %v", err))
		}
	}()
	return nil
}

// internalCmdListen is internalcmd.Listen; tests replace it to observe the
// resolved port without binding it.
var internalCmdListen = internalcmd.Listen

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

// dedupeAddressBookPeers collapses address-book duplicates that predate the
// 308 unique index so AutoMigrate can create it. A group is
// (user_id, collection_id, id); the survivor is the highest row_id, the newest
// write and the row both the stock client's last-wins map and the add upsert
// resolve to. It is idempotent: a later run finds no non-maximum row.
func dedupeAddressBookPeers(db *gorm.DB, version uint) error {
	if version < addressBookPeerIdentityVersion ||
		!db.Migrator().HasTable(&model.AddressBook{}) ||
		db.Migrator().HasIndex(&model.AddressBook{}, model.AddressBookPeerUniqueIndex) {
		return nil
	}
	newest := db.Model(&model.AddressBook{}).
		Select("MAX(row_id)").
		Group("user_id, collection_id, id")
	var stale []uint
	if err := db.Model(&model.AddressBook{}).
		Where("row_id NOT IN (?)", newest).
		Pluck("row_id", &stale).Error; err != nil {
		return fmt.Errorf("query duplicate rows: %w", err)
	}
	const batchSize = 500
	for start := 0; start < len(stale); start += batchSize {
		end := min(start+batchSize, len(stale))
		if err := db.Where("row_id IN ?", stale[start:end]).
			Delete(&model.AddressBook{}).Error; err != nil {
			return fmt.Errorf("delete duplicate rows: %w", err)
		}
	}
	if len(stale) > 0 && global.Logger != nil {
		global.Logger.Info(fmt.Sprintf("address book peer dedupe: removed %d duplicate rows", len(stale)))
	}
	return nil
}

func preflightUniquenessConstraintDuplicates(db *gorm.DB, version uint) error {
	if version < uniquenessConstraintsMigrationVersion {
		return nil
	}
	checks := []struct {
		err     error
		model   any
		columns string
		label   string
	}{
		{errDuplicateAddressBookCollectionRules, &model.AddressBookCollectionRule{}, "type, collection_id, to_id", "address book collection rules"},
		{errDuplicateUserTokens, &model.UserToken{}, "token", "user tokens"},
		{errDuplicateShareTokens, &model.ShareRecord{}, "share_token", "share records"},
	}
	for _, check := range checks {
		if !db.Migrator().HasTable(check.model) {
			continue
		}
		type duplicateGroup struct {
			Count int64 `gorm:"column:count"`
		}
		var groups []duplicateGroup
		if err := db.Model(check.model).
			Select("COUNT(*) AS count").
			Group(check.columns).
			Having("COUNT(*) > ?", 1).
			Find(&groups).Error; err != nil {
			return fmt.Errorf("query duplicate %s: %w", check.label, err)
		}
		if len(groups) == 0 {
			continue
		}
		total, extra := int64(0), int64(0)
		for _, group := range groups {
			total += group.Count
			extra += group.Count - 1
		}
		return fmt.Errorf("%w: found %d duplicate rows (%d extra) in %d group(s)",
			check.err, total, extra, len(groups))
	}
	return nil
}

// prepareServerCmdStateIdentityKeys adds the nullable identity column on an
// upgrade, computes keys in Go with exact case (MySQL collations can fold
// case), keeps the highest id of each identity for replay last-wins semantics
// and deduplicates exact additive/remove copies, all in one DML transaction so
// a retry sees either the old rows or the complete backfilled state.
func prepareServerCmdStateIdentityKeys(db *gorm.DB, version uint) error {
	if version < uniquenessConstraintsMigrationVersion ||
		!db.Migrator().HasTable(&model.ServerCmdState{}) {
		return nil
	}
	if !db.Migrator().HasColumn(&model.ServerCmdState{}, "IdentityKey") {
		if err := db.Migrator().AddColumn(&model.ServerCmdState{}, "IdentityKey"); err != nil {
			return fmt.Errorf("add identity_key column: %w", err)
		}
	}
	var rows []model.ServerCmdState
	if err := db.Select("id", "target", "cmd", "option", "identity_key").
		Order("id asc").Find(&rows).Error; err != nil {
		return fmt.Errorf("load rows: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	keys := make([]string, len(rows))
	survivors := make(map[string]uint, len(rows))
	for i := range rows {
		keys[i] = model.ServerCmdStateIdentityKey(rows[i].Target, rows[i].Cmd, rows[i].Option)
		survivors[keys[i]] = rows[i].Id
	}
	type identityUpdate struct {
		id  uint
		key string
	}
	var stale []uint
	var updates []identityUpdate
	for i := range rows {
		if survivors[keys[i]] != rows[i].Id {
			stale = append(stale, rows[i].Id)
			continue
		}
		if rows[i].IdentityKey == nil || *rows[i].IdentityKey != keys[i] {
			updates = append(updates, identityUpdate{id: rows[i].Id, key: keys[i]})
		}
	}
	if len(stale) == 0 && len(updates) == 0 {
		return nil
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		for start := 0; start < len(stale); start += 500 {
			end := min(start+500, len(stale))
			if err := tx.Where("id IN ?", stale[start:end]).
				Delete(&model.ServerCmdState{}).Error; err != nil {
				return fmt.Errorf("delete duplicate rows: %w", err)
			}
		}
		for _, update := range updates {
			if err := tx.Model(&model.ServerCmdState{}).
				Where("id = ?", update.id).
				UpdateColumn("identity_key", update.key).Error; err != nil {
				return fmt.Errorf("update row %d: %w", update.id, err)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if len(stale) > 0 && global.Logger != nil {
		global.Logger.Info(fmt.Sprintf("server_cmd_states dedupe: removed %d duplicate rows", len(stale)))
	}
	return nil
}

// dropLegacyNonUniqueIndexes removes pre-312 non-unique indexes whose model
// tags are now unique; AutoMigrate then recreates each with the same name.
// An already-unique index (a successful prior attempt whose version write
// failed) is left intact, so retries are idempotent without dropping it.
func dropLegacyNonUniqueIndexes(db *gorm.DB, version uint) error {
	if version < uniquenessConstraintsMigrationVersion {
		return nil
	}
	targets := []struct {
		model any
		name  string
	}{
		{&model.AddressBookCollectionRule{}, model.AddressBookCollectionRuleUniqueIndex},
		{&model.UserToken{}, model.UserTokenTokenUniqueIndex},
		{&model.ShareRecord{}, model.ShareRecordTokenUniqueIndex},
	}
	for _, target := range targets {
		if !db.Migrator().HasTable(target.model) {
			continue
		}
		indexes, err := db.Migrator().GetIndexes(target.model)
		if err != nil {
			return fmt.Errorf("list %T indexes: %w", target.model, err)
		}
		for _, index := range indexes {
			if index.Name() != target.name {
				continue
			}
			if unique, ok := index.Unique(); ok && unique {
				break
			}
			if err := db.Migrator().DropIndex(target.model, target.name); err != nil {
				return fmt.Errorf("drop legacy non-unique index %s: %w", target.name, err)
			}
			break
		}
	}
	return nil
}

type migrationIndex struct {
	name      string
	model     any
	statement string
}

var hotPathIndexes = []migrationIndex{
	{"idx_login_logs_created_at", &model.LoginLog{}, "CREATE INDEX idx_login_logs_created_at ON login_logs (created_at)"},
	{"idx_login_logs_deleted_created_at", &model.LoginLog{}, "CREATE INDEX idx_login_logs_deleted_created_at ON login_logs (is_deleted, created_at)"},
	{"idx_login_logs_user_deleted_created_at", &model.LoginLog{}, "CREATE INDEX idx_login_logs_user_deleted_created_at ON login_logs (user_id, is_deleted, created_at)"},
	{"idx_audit_conns_created_at", &model.AuditConn{}, "CREATE INDEX idx_audit_conns_created_at ON audit_conns (created_at)"},
	{"idx_audit_files_created_at", &model.AuditFile{}, "CREATE INDEX idx_audit_files_created_at ON audit_files (created_at)"},
	{"idx_server_cmd_audits_created_at", &model.ServerCmdAudit{}, "CREATE INDEX idx_server_cmd_audits_created_at ON server_cmd_audits (created_at)"},
}

// ensureHotPathIndexes adds the schema-311 indexes that reference the embedded
// TimeModel.CreatedAt column, which model tags cannot target per table. Each
// index is guarded by HasIndex, so retries and fresh/upgraded installs stay
// idempotent; the target-version gate keeps older migrations unchanged.
func ensureHotPathIndexes(db *gorm.DB, version uint) error {
	if version < hotPathIndexesMigrationVersion {
		return nil
	}
	for _, index := range hotPathIndexes {
		if db.Migrator().HasIndex(index.model, index.name) {
			continue
		}
		if err := db.Exec(index.statement).Error; err != nil {
			return fmt.Errorf("create index %s: %w", index.name, err)
		}
	}
	return nil
}

// autoMigrateModels applies the canonical schema through GORM so the serving
// migration and upgrade tests share one model list.
func autoMigrateModels(db *gorm.DB) error {
	return db.AutoMigrate(
		&model.Organization{},
		&model.Version{},
		&model.DataMigration{},
		&model.MutationGuard{},
		&model.User{},
		&model.UserToken{},
		&model.DeviceApiToken{},
		&model.DeviceDeployment{},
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
		&model.SoftwareRelease{},
		&model.GithubBuildConfig{},
		&model.ServerCmdAudit{},
		&model.ServerCmdState{},
		&model.PresenceSnapshot{},
		&model.ProductSetting{},
		&model.License{},
		&model.LicenseActivation{},
	)
}

func Migrate(version uint) error {
	global.Logger.Info(fmt.Sprint("Migrating....", version))
	err := migrateSchemaAndRecordVersion(global.DB, version, func(db *gorm.DB) error {
		if err := autoMigrateModels(db); err != nil {
			return err
		}
		if err := ensureHotPathIndexes(db, version); err != nil {
			return err
		}
		return preparePeerProjectionMigration(db, version)
	})
	if err != nil {
		global.Logger.Error("migrate err :=>", "error", err)
		return err
	}

	var vc int64
	global.DB.Model(&model.Version{}).Count(&vc)
	if vc == 1 {
		// Fresh install: the default organization was created inside the
		// marker-gated backfill transaction. Its groups and the global admin
		// get explicit org attribution; global staff never belong to an org.
		defaultOrgID, err := service.EnsureDefaultOrganization(global.DB)
		if err != nil {
			return err
		}
		if err := service.EnsureOrganizationGroups(global.DB, defaultOrgID); err != nil {
			return err
		}
		defaultGroupID, err := service.DefaultGroupIdFor(global.DB, defaultOrgID)
		if err != nil {
			return err
		}
		admin := &model.User{
			Username:       "admin",
			Nickname:       "Admin",
			Status:         model.COMMON_STATUS_ENABLE,
			Role:           model.RoleAdmin,
			GroupId:        defaultGroupID,
			OrganizationId: 0,
			OrgRole:        "",
		}

		pwd := utils.RandomString(8)
		global.Logger.Info(fmt.Sprint("Admin Password Is: ", pwd))
		admin.Password, err = utils.EncryptPassword(pwd)
		if err != nil {
			global.Logger.Error(fmt.Sprintf("failed to generate admin password: %v", err))
			return fmt.Errorf("generate admin password: %w", err)
		}
		if err := global.DB.Create(admin).Error; err != nil {
			return fmt.Errorf("create bootstrap admin: %w", err)
		}
	}
	// Fresh installs compute the bootstrap admin's username_key here; upgrades
	// also repair keys before returning (the startup gate repeats this call
	// outside the versions gate on every start).
	return ensureIdentityKeysForStartup(global.DB)
}
