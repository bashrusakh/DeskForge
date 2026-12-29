package service

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// ServerAuditService owns server-observed audit records: what a trusted
// server process actually did, as opposed to the client-reported claims owned
// by AuditService.
type ServerAuditService struct{}

// Server audit reason classes stored in Context. They are fixed tokens, not
// free text, so a context never carries a payload.
const (
	ServerAuditReasonNotFound       = "not_found"
	ServerAuditReasonMutationFailed = "mutation_failed"
	ServerAuditReasonAuditFailed    = "audit_failed"
	// ServerAuditReasonCommitUnconfirmed marks an entry whose transaction
	// completed but returned a commit error: the in-transaction row may have
	// committed with the mutation.
	ServerAuditReasonCommitUnconfirmed = "commit_unconfirmed"
	// ServerAuditReasonRollbackUnconfirmed marks an entry whose transaction
	// failed but whose rollback could not be verified: the mutation and its
	// in-transaction row may have committed anyway.
	ServerAuditReasonRollbackUnconfirmed = "rollback_unconfirmed"
	// ServerAuditReasonCommandUnconfirmed marks a lifecycle command whose
	// outcome the daemon did not confirm (transport failure, timeout or a
	// non-applied answer).
	ServerAuditReasonCommandUnconfirmed = "command_unconfirmed"
	// ServerAuditReasonReadBackMismatch marks a lifecycle command the daemon
	// applied whose read-back did not show the requested state.
	ServerAuditReasonReadBackMismatch = "read_back_mismatch"
	// ServerAuditReasonAlreadyAbsent marks an idempotent delete retry whose
	// read-back confirmed the registration was already absent; the row was
	// reconciled and the retry succeeded.
	ServerAuditReasonAlreadyAbsent = "already_absent"
	// ServerAuditReasonAlreadyGone marks an idempotent delete retry on a row
	// that was already fully reconciled. A normal retry writes no new audit
	// entry; a tombstone missing its success audit recovers that entry once.
	ServerAuditReasonAlreadyGone = "already_gone"
)

// Column bounds, in bytes, matching the ServerAudit model tags.
const (
	ServerAuditContextMaxBytes  = 512
	serverAuditOperatorMaxBytes = 128
	serverAuditObjectIdMaxBytes = 128
)

// errServerAuditWrite marks a failed audit write so a caller can report the
// mutation as not applied instead of mistaking it for a mutation error.
var errServerAuditWrite = errors.New("server audit: write failed")

// ServerAuditEntry is the typed input of one server-observed event. Context is
// assembled from typed values only (counts, state names, reason classes);
// there is deliberately no raw-payload field.
type ServerAuditEntry struct {
	// OrganizationId is the organization context of the audited object, 0 for
	// server-level actions.
	OrganizationId uint
	// Operator is the acting account; nil records a system action.
	Operator   *model.User
	Action     string
	ObjectGuid *string
	ObjectId   string
	Result     string
	Context    ServerAuditContext
}

// ServerAuditFilter selects and orders server audit rows. A nil
// OperatorUserId does not filter; a pointer to 0 selects system actions.
// CreatedFrom is inclusive and CreatedTo exclusive, matching HistoryRange.
type ServerAuditFilter struct {
	OperatorUserId *uint
	Action         string
	ObjectGuid     string
	ObjectId       string
	Result         string
	CreatedFrom    time.Time
	CreatedTo      time.Time
	// SortOrder is created_at "asc" or "desc"; empty means desc.
	SortOrder string
}

// ServerAuditContext accumulates the bounded key=value context of one event.
// Only typed server values are accepted: counts and fixed reason classes.
type ServerAuditContext struct {
	fields []string
}

// Count appends one integer field.
func (c *ServerAuditContext) Count(key string, value int64) {
	if c == nil {
		return
	}
	c.fields = append(c.fields, key+"="+strconv.FormatInt(value, 10))
}

// Reason appends the fixed reason class field.
func (c *ServerAuditContext) Reason(reason string) {
	if c == nil {
		return
	}
	c.fields = append(c.fields, "reason="+reason)
}

// Ids appends one identifier transition as key=before->after. Both values are
// typed server identifiers (row or account ids), never free text.
func (c *ServerAuditContext) Ids(key string, before, after uint) {
	if c == nil {
		return
	}
	c.fields = append(c.fields,
		key+"="+strconv.FormatUint(uint64(before), 10)+"->"+strconv.FormatUint(uint64(after), 10))
}

// State appends one fixed state name as key=value, for server-owned enum
// tokens such as a grantee type or an access mode. value must be a constant
// token, never request text.
func (c *ServerAuditContext) State(key, value string) {
	if c == nil || value == "" {
		return
	}
	c.fields = append(c.fields, key+"="+value)
}

// Transition appends one state transition as key=before->after. Both values
// are server-owned enum tokens, never request text; before is empty when no
// state existed yet.
func (c *ServerAuditContext) Transition(key, before, after string) {
	if c == nil || after == "" {
		return
	}
	c.fields = append(c.fields, key+"="+before+"->"+after)
}

// String joins the fields and stops at the Context column bound. Every field is
// short and server-built, so the bound only guards future callers and never
// splits a field.
func (c ServerAuditContext) String() string {
	var b strings.Builder
	for _, field := range c.fields {
		needed := len(field)
		if b.Len() > 0 {
			needed++
		}
		if b.Len()+needed > ServerAuditContextMaxBytes {
			break
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(field)
	}
	return b.String()
}

// Record appends one server-observed event. It accepts a typed entry, never a
// raw request body, and validates the result/action vocabulary before writing.
func (s *ServerAuditService) Record(entry ServerAuditEntry) error {
	return recordServerAudit(DB, entry)
}

// recordServerAudit writes one entry on the given connection or transaction.
// Callers auditing a local mutation pass the mutation's transaction so a
// failed audit write rolls the mutation back.
func recordServerAudit(tx *gorm.DB, entry ServerAuditEntry) error {
	row, err := entry.row()
	if err != nil {
		return err
	}
	if err := tx.Create(row).Error; err != nil {
		return fmt.Errorf("%w: %v", errServerAuditWrite, err)
	}
	return nil
}

// recordServerAuditBestEffort records the outcome of a failed audited
// transaction outside it. It never changes the operation's returned error.
func recordServerAuditBestEffort(entry ServerAuditEntry) {
	if DB == nil {
		return
	}
	if err := recordServerAudit(DB, entry); err != nil && Logger != nil {
		Logger.Warn(fmt.Sprintf("server audit: failed to record event: %v", err))
	}
}

// serverAuditTxResult is one audited transaction's outcome with the closure's
// own error kept separate from the transaction wrapper's error. GORM's
// DB.Transaction returns the commit error after a successful closure and
// ignores rollback errors, so the wrapper error alone never proves that nothing
// committed.
type serverAuditTxResult struct {
	closureErr error
	txErr      error
	// closureRan distinguishes a begin error, where nothing was attempted,
	// from a closure or commit error.
	closureRan bool
}

// commitUnconfirmed reports the ambiguous case: the closure completed but the
// transaction still returned an error, so the commit may have been applied
// even though its acknowledgement was lost.
func (r serverAuditTxResult) commitUnconfirmed() bool {
	return r.closureRan && r.closureErr == nil && r.txErr != nil
}

// serverAuditTransaction runs fn in one transaction and reports its outcome.
// It is a variable so tests can inject a lost commit acknowledgement
// deterministically; production uses the GORM transaction.
var serverAuditTransaction = func(fn func(tx *gorm.DB) error) serverAuditTxResult {
	var closureErr error
	ran := false
	txErr := DB.Transaction(func(tx *gorm.DB) error {
		ran = true
		closureErr = fn(tx)
		return closureErr
	})
	return serverAuditTxResult{closureErr: closureErr, txErr: txErr, closureRan: ran}
}

// serverAuditFailedEntry classifies a failed audited transaction for its
// best-effort entry. A second row must never contradict a row the transaction
// may have committed: the result is unknown unless the rollback is verified,
// because a commit can be applied despite its error and a failed rollback
// leaves the same ambiguity.
func serverAuditFailedEntry(entry ServerAuditEntry, outcome serverAuditTxResult, reason string, rollbackVerified bool) ServerAuditEntry {
	entry.Context = ServerAuditContext{}
	switch {
	case outcome.commitUnconfirmed():
		entry.Result = model.ServerAuditResultUnknown
		entry.Context.Reason(ServerAuditReasonCommitUnconfirmed)
	case rollbackVerified:
		entry.Result = model.ServerAuditResultFailure
		entry.Context.Reason(reason)
	default:
		entry.Result = model.ServerAuditResultUnknown
		entry.Context.Reason(ServerAuditReasonRollbackUnconfirmed)
	}
	return entry
}

// serverAuditFailureReason classifies a rolled-back operation for its failure
// entry. It is a coarse class, never the underlying error text.
func serverAuditFailureReason(err error) string {
	switch {
	case errors.Is(err, errServerAuditWrite):
		return ServerAuditReasonAuditFailed
	case errors.Is(err, gorm.ErrRecordNotFound):
		return ServerAuditReasonNotFound
	default:
		return ServerAuditReasonMutationFailed
	}
}

// row validates the entry vocabulary and builds the stored row. Identifiers are
// bounded to their column sizes and control bytes are replaced, so the stored
// value stays a single printable field.
func (e ServerAuditEntry) row() (*model.ServerAudit, error) {
	if !serverAuditResultValid(e.Result) {
		return nil, fmt.Errorf("server audit: unsupported result %q", e.Result)
	}
	if !serverAuditActionValid(e.Action) {
		return nil, fmt.Errorf("server audit: unsupported action %q", e.Action)
	}
	row := &model.ServerAudit{
		OrganizationId: e.OrganizationId,
		Action:         e.Action,
		ObjectGuid:     canonicalServerAuditGuid(e.ObjectGuid),
		ObjectId:       serverAuditText(e.ObjectId, serverAuditObjectIdMaxBytes),
		Result:         e.Result,
		Context:        e.Context.String(),
	}
	if e.Operator != nil {
		row.OperatorUserId = e.Operator.Id
		row.OperatorName = serverAuditText(e.Operator.Username, serverAuditOperatorMaxBytes)
	}
	return row, nil
}

func serverAuditResultValid(result string) bool {
	switch result {
	case model.ServerAuditResultSuccess, model.ServerAuditResultFailure,
		model.ServerAuditResultUnknown, model.ServerAuditResultPartial:
		return true
	default:
		return false
	}
}

// serverAuditActionValid accepts only the lowercase token shape the recorded
// action constants use.
func serverAuditActionValid(action string) bool {
	if action == "" || len(action) > 64 {
		return false
	}
	for i := 0; i < len(action); i++ {
		b := action[i]
		if b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_' {
			continue
		}
		return false
	}
	return true
}

// canonicalServerAuditGuid returns the canonical 32-character lower-case hex
// GUID. A non-canonical stored value is not attributed: it becomes NULL rather
// than a misleading identifier.
func canonicalServerAuditGuid(guid *string) *string {
	if guid == nil {
		return nil
	}
	value := strings.ToLower(*guid)
	if len(value) != 32 {
		return nil
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		if b >= '0' && b <= '9' || b >= 'a' && b <= 'f' {
			continue
		}
		return nil
	}
	return &value
}

// serverAuditText bounds a snapshot value to max bytes on a UTF-8 boundary and
// replaces control bytes so one row stays one printable field.
func serverAuditText(value string, max int) string {
	var b strings.Builder
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			r = '_'
		}
		width := utf8.RuneLen(r)
		if width < 0 {
			width = len(string(r))
		}
		if b.Len()+width > max {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ListChecked returns one page of server audit rows with the requested filters
// and a deterministic order (created_at then id in the same direction).
func (s *ServerAuditService) ListChecked(page, pageSize uint, f ServerAuditFilter) (*model.ServerAuditList, error) {
	return s.ListCheckedInScope(GlobalScope(), page, pageSize, f)
}

// ListCheckedInScope returns one page of server audit rows inside scope.
// Organization scope filters organization_id to its own organization (org-zero
// server rows stay global-only); global scope preserves the legacy list.
func (s *ServerAuditService) ListCheckedInScope(scope Scope, page, pageSize uint, f ServerAuditFilter) (*model.ServerAuditList, error) {
	res := &model.ServerAuditList{ServerAudits: []*model.ServerAudit{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return res, err
	}
	tx, err := ScopeQuery(DB.Model(&model.ServerAudit{}), scope)
	if err != nil {
		return res, err
	}
	if f.OperatorUserId != nil {
		tx.Where("operator_user_id = ?", *f.OperatorUserId)
	}
	if f.Action != "" {
		tx.Where("action = ?", f.Action)
	}
	if f.ObjectGuid != "" {
		// Stored GUIDs are canonical lower-case hex; match that form for an
		// exact filter.
		tx.Where("object_guid = ?", strings.ToLower(f.ObjectGuid))
	}
	if f.ObjectId != "" {
		tx.Where("object_id like ?", "%"+f.ObjectId+"%")
	}
	if f.Result != "" {
		tx.Where("result = ?", f.Result)
	}
	if !f.CreatedFrom.IsZero() {
		tx.Where("created_at >= ?", f.CreatedFrom)
	}
	if !f.CreatedTo.IsZero() {
		tx.Where("created_at < ?", f.CreatedTo)
	}
	switch f.SortOrder {
	case "", "desc":
		tx.Order("created_at DESC, id DESC")
	case "asc":
		tx.Order("created_at ASC, id ASC")
	default:
		return res, errors.New("unsupported sort_order")
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.ServerAudits).Error; err != nil {
		return res, err
	}
	return res, nil
}

// Delete removes one audit row. Audit rows are history, not mutable state:
// the bounded retention purge covers server-observed rows like the other
// audit tables, and an administrator can still delete rows explicitly.
func (s *ServerAuditService) Delete(id uint) error {
	if id == 0 {
		return errors.New("invalid id")
	}
	res := DB.Delete(&model.ServerAudit{}, id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// BatchDelete removes the given audit rows; unknown ids are ignored.
func (s *ServerAuditService) BatchDelete(ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	return DB.Where("id in (?)", ids).Delete(&model.ServerAudit{}).Error
}

// DeleteInScope removes one audit row inside scope. Global scope keeps the
// legacy Delete behavior; a foreign or absent id in organization scope returns
// gorm.ErrRecordNotFound.
func (s *ServerAuditService) DeleteInScope(scope Scope, id uint) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if scope.Global {
		return s.Delete(id)
	}
	return deleteModelInScope(DB, scope, &model.ServerAudit{}, id)
}

// BatchDeleteInScope removes the batch inside scope and rejects the whole
// batch before mutating anything when any id is foreign or absent.
func (s *ServerAuditService) BatchDeleteInScope(scope Scope, ids []uint) error {
	return batchDeleteModelsInScope[model.ServerAudit](DB, scope, ids)
}
