package model

import "time"

const (
	AuditActionNew   = "new"
	AuditActionClose = "close"

	// AuditSourceClient marks a row created from a client audit report. It is a
	// claim marker, not proof that the reported session happened.
	AuditSourceClient = "client"
)

type AuditConn struct {
	IdModel
	OrganizationId uint   `json:"organization_id" gorm:"column:organization_id;default:0;not null;index:idx_audit_conns_org"`
	Action         string `json:"action" gorm:"default:'';not null;"`
	ConnId         int64  `json:"conn_id" gorm:"default:0;not null;index;index:idx_audit_conns_guid_conn_close,priority:2"`
	PeerId         string `json:"peer_id" gorm:"default:'';not null;index"`
	FromPeer       string `json:"from_peer" gorm:"default:'';not null;"`
	FromName       string `json:"from_name" gorm:"default:'';not null;"`
	Ip             string `json:"ip" gorm:"default:'';not null;"`
	SessionId      string `json:"session_id" gorm:"default:'';not null;"`
	Type           int    `json:"type" gorm:"default:0;not null;"`
	Uuid           string `json:"uuid" gorm:"default:'';not null;"`
	CloseTime      int64  `json:"close_time" gorm:"default:0;not null;index:idx_audit_conns_guid_conn_close,priority:3"`
	// RegistrationGuid is the HBBS registration GUID this client report was
	// correlated with at write time, canonical 32-character lower-case hex.
	// It is NULL for rows created before schema 290 and is never backfilled;
	// close/update matching ignores NULL rows so no GUID is attributed
	// retroactively. size:32 keeps the index bound explicit for MySQL.
	RegistrationGuid *string `json:"guid,omitempty" gorm:"default:null;size:32;index;index:idx_audit_conns_guid_conn_close,priority:1"`
	// Source records who reported the row. AuditSourceClient is a client
	// claim, not a server observation.
	Source string `json:"source" gorm:"size:16;default:'client';not null"`
	// Nonce is the client idempotency value, empty when the client sent none.
	Nonce string `json:"nonce" gorm:"size:128;default:'';not null"`
	// ConnAuditRef is the client reference tying a file event to a connection
	// event, empty when absent.
	ConnAuditRef string `json:"conn_audit_ref" gorm:"size:128;default:'';not null"`
	// DedupKey is the stable identity of one client event, or NULL when the
	// event has no stable key (for example no nonce). A pointer keeps NULL
	// distinct from an empty string: every supported database allows multiple
	// NULLs under a unique index but not multiple empty strings. It is
	// internal bookkeeping and is not part of the API representation. size:192
	// bounds the longest key (32-char GUID, 19-digit conn id, 128-byte nonce)
	// and keeps the unique index within MySQL's limit.
	DedupKey *string `json:"-" gorm:"default:null;size:192;uniqueIndex"`
	TimeModel
}

type AuditConnList struct {
	AuditConns []*AuditConn `json:"list"`
	Pagination
}

// AuditConnHistoryRow adds an unambiguous instant without changing the
// existing created_at string or the shared AutoTime serialization contract.
type AuditConnHistoryRow struct {
	*AuditConn
	CreatedAtUnix *int64 `json:"created_at_unix,omitempty"`
}

type AuditConnHistoryList struct {
	AuditConns []*AuditConnHistoryRow `json:"list"`
	Pagination
}

func (l *AuditConnList) History() *AuditConnHistoryList {
	result := &AuditConnHistoryList{
		AuditConns: make([]*AuditConnHistoryRow, 0, len(l.AuditConns)),
		Pagination: l.Pagination,
	}
	for _, conn := range l.AuditConns {
		row := &AuditConnHistoryRow{AuditConn: conn}
		if created := time.Time(conn.CreatedAt); !created.IsZero() {
			unix := created.Unix()
			row.CreatedAtUnix = &unix
		}
		result.AuditConns = append(result.AuditConns, row)
	}
	return result
}

type AuditFile struct {
	IdModel
	OrganizationId uint   `json:"organization_id" gorm:"column:organization_id;default:0;not null;index:idx_audit_files_org"`
	FromPeer       string `json:"from_peer" gorm:"default:'';not null;index"`
	// Stored values are bounded by the request layer (request/api
	// AuditInfoMaxLen = 4096 bytes of file-list JSON, AuditPathMaxLen = 1024
	// bytes). MySQL maps untagged strings to varchar(256) via
	// DefaultStringSize, which strict mode rejects for legitimate rows, so
	// these two columns are text: 64 KiB on MySQL, plain text on PostgreSQL
	// and unconstrained on SQLite. No default is declared because MySQL does
	// not accept a literal default on TEXT; every insert supplies the field.
	Info     string `json:"info" gorm:"type:text;not null;"`
	IsFile   bool   `json:"is_file" gorm:"default:0;not null;"`
	Path     string `json:"path" gorm:"type:text;not null;"`
	PeerId   string `json:"peer_id" gorm:"default:'';not null;index"`
	Type     int    `json:"type" gorm:"default:0;not null;"`
	Uuid     string `json:"uuid" gorm:"default:'';not null;"`
	Ip       string `json:"ip" gorm:"default:'';not null;"`
	Num      int    `json:"num" gorm:"default:0;not null;"`
	FromName string `json:"from_name" gorm:"default:'';not null;"`
	// ConnId is the client connection id the stock client also sends with a
	// file event, 0 when the client sent none. It only disambiguates the
	// dedup key; it is not a foreign key to an audit_conns row.
	ConnId int64 `json:"conn_id" gorm:"default:0;not null"`
	// RegistrationGuid is the HBBS registration GUID this client report was
	// correlated with at write time, canonical 32-character lower-case hex.
	// It is NULL for rows created before schema 290 and is never backfilled.
	RegistrationGuid *string `json:"guid,omitempty" gorm:"default:null;size:32;index"`
	// Source records who reported the row. AuditSourceClient is a client
	// claim, not a server observation.
	Source string `json:"source" gorm:"size:16;default:'client';not null"`
	// Nonce is the client idempotency value, empty when the client sent none.
	Nonce string `json:"nonce" gorm:"size:128;default:'';not null"`
	// ConnAuditRef is the client reference tying this file event to a
	// connection event, empty when absent.
	ConnAuditRef string `json:"conn_audit_ref" gorm:"size:128;default:'';not null"`
	// DedupKey is the stable identity of one client event, or NULL when the
	// event has no stable key (for example no nonce). See AuditConn.DedupKey.
	DedupKey *string `json:"-" gorm:"default:null;size:192;uniqueIndex"`
	TimeModel
}

type AuditFileList struct {
	AuditFiles []*AuditFile `json:"list"`
	Pagination
}
