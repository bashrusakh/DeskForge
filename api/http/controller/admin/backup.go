package admin

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// backupRequestBodyLimit bounds the optional password JSON body.
const backupRequestBodyLimit = 8192

// Fixed audit reason tokens for a failed export. They are classes, not error
// text, so an audit row never carries a path, DSN or secret.
const (
	backupAuditReasonUnavailable = "setup_failed"
	backupAuditReasonExport      = "export_failed"
	backupAuditReasonDisconnect  = "client_disconnect"
	backupAuditReasonBusy        = "busy"
)

// Backup serves the administrator backup export.
type Backup struct{}

// BackupPasswordForm is the optional POST body. The empty password selects a
// plain ZIP, exactly like the GET route.
type BackupPasswordForm struct {
	Password string `json:"password"`
}

// Download streams a plain backup archive.
// @Tags ADMIN
// @Summary Download a server backup archive
// @Description Admin-only and requires backup.enabled plus a recent full login. The stream is a ZIP containing the environment, configuration, consistent database snapshots, server keys, data volumes and deployment files, with manifest.json written last. Treat the response as a secret.
// @ID AdminBackupDownload
// @Produce application/zip
// @Success 200 {file} file "Backup ZIP archive"
// @Header 200 {string} Content-Disposition "Attachment filename"
// @Header 200 {string} X-DeskForge-Backup-Encrypted "false"
// @Failure 403 {object} response.Response "Administrator privilege or a recent full login is required"
// @Failure 404 {object} response.Response "Backup export is disabled"
// @Failure 409 {object} response.Response "Another export is in progress"
// @Failure 503 {object} response.Response "Backup export is unavailable or failed"
// @Router /admin/backup [get]
// @Security token
func (b *Backup) Download(c *gin.Context) {
	b.run(c, "")
}

// DownloadEncrypted streams a backup archive, encrypting it with age when a
// non-empty password is supplied.
// @Tags ADMIN
// @Summary Download a server backup archive, optionally encrypted
// @Description Admin-only and requires backup.enabled plus a recent full login. A non-empty password (at least 12 characters and at most 1024 bytes of UTF-8) encrypts the whole ZIP stream with age scrypt; an empty password returns the plain ZIP. The password is never logged, stored or echoed. Treat the response as a secret.
// @ID AdminBackupDownloadEncrypted
// @Accept json
// @Produce application/octet-stream
// @Param body body admin.BackupPasswordForm true "Optional encryption password"
// @Success 200 {file} file "Backup ZIP or age-encrypted archive"
// @Header 200 {string} Content-Disposition "Attachment filename"
// @Header 200 {string} X-DeskForge-Backup-Encrypted "true when the stream is age-encrypted"
// @Failure 400 {object} response.Response "Invalid request body or password bounds"
// @Failure 403 {object} response.Response "Administrator privilege or a recent full login is required"
// @Failure 404 {object} response.Response "Backup export is disabled"
// @Failure 409 {object} response.Response "Another export is in progress"
// @Failure 503 {object} response.Response "Backup export is unavailable or failed"
// @Router /admin/backup [post]
// @Security token
func (b *Backup) DownloadEncrypted(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, backupRequestBodyLimit)
	var form BackupPasswordForm
	if err := c.ShouldBindJSON(&form); err != nil {
		response.FailStatus(c, http.StatusBadRequest, http.StatusBadRequest, "InvalidBackupRequest")
		return
	}
	b.run(c, form.Password)
}

// run performs one authorized export attempt: every guard responds with the
// JSON envelope before streaming starts, and one audit row is written after
// the stream ends, including on failure or client disconnect.
func (b *Backup) run(c *gin.Context, password string) {
	if !global.Config.Backup.Enabled {
		response.FailStatus(c, http.StatusNotFound, http.StatusNotFound, "BackupDisabled")
		return
	}
	operator := service.AllService.UserService.CurUser(c)
	if operator == nil || operator.Id == 0 {
		response.FailStatus(c, http.StatusForbidden, http.StatusForbidden, "NeedLogin")
		return
	}
	if err := service.AllService.UserService.RequireRecentSession(operator.Id, c.GetString("token")); err != nil {
		response.FailStatus(c, http.StatusForbidden, http.StatusForbidden, "RecentLoginRequired")
		return
	}
	encrypted := password != ""
	if encrypted {
		if err := service.ValidateBackupPassword(password); err != nil {
			response.FailStatus(c, http.StatusBadRequest, http.StatusBadRequest, "InvalidBackupPassword")
			return
		}
	}

	engine := global.Config.Gorm.Type
	if engine == "" {
		engine = config.TypeSqlite
	}
	var result service.BackupResult
	// A failure is assumed until the export actually completes, so an
	// interrupted attempt is never audited as a success.
	reason := backupAuditReasonExport
	defer func() {
		recordBackupAudit(operator, engine, encrypted, result, reason)
	}()

	paths, err := service.ResolveBackupPaths(&global.Config, global.ConfigPath, os.Getenv)
	if err != nil {
		reason = backupAuditReasonUnavailable
		response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "BackupUnavailable")
		return
	}

	// Every fallible step runs before a single header or body byte is
	// committed: the complete archive is generated into a private temporary
	// file, so a failure returns the JSON envelope and no partial archive can
	// ever be delivered.
	prepared, err := service.AllService.BackupService.Prepare(service.BackupRequest{
		Context:     c.Request.Context(),
		Paths:       paths,
		DB:          global.DB,
		Config:      &global.Config,
		Environment: os.Environ(),
		Password:    password,
		AppVersion:  service.AllService.AppService.GetAppVersion(),
		AppCommit:   service.AllService.AppService.GetAppCommit(),
	})
	if err != nil {
		switch {
		case errors.Is(err, service.ErrBackupBusy):
			reason = backupAuditReasonBusy
			response.FailStatus(c, http.StatusConflict, http.StatusConflict, "BackupBusy")
		case errors.Is(err, service.ErrBackupPasswordInvalid):
			response.FailStatus(c, http.StatusBadRequest, http.StatusBadRequest, "InvalidBackupPassword")
		default:
			reason = backupAuditReasonUnavailable
			if global.Logger != nil {
				global.Logger.Warn(fmt.Sprintf("backup export: %s", err))
			}
			response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "BackupUnavailable")
		}
		return
	}
	// Close is idempotent: the deferred call guarantees the process-wide export
	// lock is released even if Stream panics and gin.Recovery() swallows it.
	defer prepared.Close()

	spool, err := newBackupSpool(paths.APIDataDir)
	if err != nil {
		reason = backupAuditReasonUnavailable
		if global.Logger != nil {
			global.Logger.Warn(fmt.Sprintf("backup export: %s", err))
		}
		response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "BackupUnavailable")
		return
	}
	defer spool.Close()

	result, err = prepared.Stream(spool)
	// Release the export lock before serving: the download may take minutes.
	prepared.Close()
	if err != nil {
		reason = backupAuditReasonExport
		if global.Logger != nil {
			global.Logger.Warn(fmt.Sprintf("backup export: %s", err))
		}
		response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "BackupUnavailable")
		return
	}
	if err := spool.Seal(); err != nil {
		reason = backupAuditReasonExport
		if global.Logger != nil {
			global.Logger.Warn(fmt.Sprintf("backup export: %s", err))
		}
		response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "BackupUnavailable")
		return
	}

	size, err := spool.Size()
	if err != nil {
		reason = backupAuditReasonExport
		if global.Logger != nil {
			global.Logger.Warn(fmt.Sprintf("backup export: %s", err))
		}
		response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "BackupUnavailable")
		return
	}
	filename := service.BackupFilename(time.Now(), encrypted)
	contentType := "application/zip"
	if encrypted {
		contentType = "application/octet-stream"
	}
	c.Header("Content-Type", contentType)
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	c.Header("X-DeskForge-Backup-Encrypted", strconv.FormatBool(encrypted))
	c.Header("Content-Length", strconv.FormatInt(size, 10))
	// The archive holds every server secret and is regenerated per request
	// (ZIP timestamps, database snapshots), so it is not byte-stable: a plain
	// copy with an explicit length, never ServeContent. Range or conditional
	// resume could otherwise stitch bytes of two different archives, or answer
	// 304 after a full export.
	c.Header("Cache-Control", "no-store")
	c.Status(http.StatusOK)
	if _, err := io.Copy(c.Writer, spool.file); err != nil {
		if global.Logger != nil {
			global.Logger.Warn(fmt.Sprintf("backup export: send archive: %s", err))
		}
		if c.Request.Context().Err() != nil {
			reason = backupAuditReasonDisconnect
		} else {
			reason = backupAuditReasonExport
		}
		return
	}
	if c.Request.Context().Err() != nil {
		reason = backupAuditReasonDisconnect
	} else {
		reason = ""
	}
}

// recordBackupAudit writes the outcome of one attempt, best effort. The
// context is built from bounded typed values only. The service pointers are
// nil-receiver-safe, so no nil check beyond AllService itself is needed.
func recordBackupAudit(operator *model.User, engine string, encrypted bool, result service.BackupResult, reason string) {
	if service.AllService == nil {
		return
	}
	entry := service.ServerAuditEntry{
		Operator: operator,
		Action:   model.ServerAuditActionBackupExport,
		Result:   model.ServerAuditResultSuccess,
	}
	if reason != "" {
		entry.Result = model.ServerAuditResultFailure
	}
	entry.Context.State("engine", engine)
	entry.Context.State("encrypted", strconv.FormatBool(encrypted))
	entry.Context.Count("bytes", result.Bytes)
	entry.Context.Count("entries", int64(result.Entries))
	if reason != "" {
		entry.Context.Reason(reason)
	}
	if err := service.AllService.ServerAuditService.Record(entry); err != nil && global.Logger != nil {
		global.Logger.Warn(fmt.Sprintf("backup audit: %s", err))
	}
}
