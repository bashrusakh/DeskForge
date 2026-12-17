package model

import "time"

const (
	AuditActionNew   = "new"
	AuditActionClose = "close"
)

type AuditConn struct {
	IdModel
	Action    string `json:"action" gorm:"default:'';not null;"`
	ConnId    int64  `json:"conn_id" gorm:"default:0;not null;index"`
	PeerId    string `json:"peer_id" gorm:"default:'';not null;index"`
	FromPeer  string `json:"from_peer" gorm:"default:'';not null;"`
	FromName  string `json:"from_name" gorm:"default:'';not null;"`
	Ip        string `json:"ip" gorm:"default:'';not null;"`
	SessionId string `json:"session_id" gorm:"default:'';not null;"`
	Type      int    `json:"type" gorm:"default:0;not null;"`
	Uuid      string `json:"uuid" gorm:"default:'';not null;"`
	CloseTime int64  `json:"close_time" gorm:"default:0;not null;"`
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
	FromPeer string `json:"from_peer" gorm:"default:'';not null;index"`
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
	TimeModel
}

type AuditFileList struct {
	AuditFiles []*AuditFile `json:"list"`
	Pagination
}
