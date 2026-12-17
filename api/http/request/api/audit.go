package api

import (
	"encoding/json"
	"strconv"
	"unicode/utf8"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

// Stored audit fields are bounded independently of the request-body limit so
// one accepted audit write cannot insert a multi-megabyte row. Values are cut
// on a UTF-8 boundary; the Info JSON keeps its document shape (see
// boundedAuditInfo).
const (
	AuditActionMaxLen    = 16
	AuditPeerIDMaxLen    = 128
	AuditNameMaxLen      = 255
	AuditIPMaxLen        = 64
	AuditSessionIDMaxLen = 64
	AuditUUIDMaxLen      = 128
	AuditPathMaxLen      = 1024
	AuditInfoMaxLen      = 4096
)

func truncateAuditField(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// boundedAuditInfo keeps the file-history JSON valid and within max bytes.
// The admin UI parses this field, so a byte-truncated document would always
// render as invalid; instead an oversized document keeps the longest prefix
// of its file entries that fits. Documents without a file list are stored as
// empty (the UI renders them as missing) rather than as broken JSON.
func boundedAuditInfo(info string, max int) string {
	if len(info) <= max {
		return info
	}
	var parsed struct {
		Files []json.RawMessage `json:"files"`
	}
	if err := json.Unmarshal([]byte(info), &parsed); err != nil {
		return ""
	}
	if parsed.Files == nil {
		return ""
	}
	const envelope = len(`{"files":[]}`)
	kept := make([]json.RawMessage, 0, len(parsed.Files))
	size := envelope
	for _, entry := range parsed.Files {
		add := len(entry)
		if len(kept) > 0 {
			add++ // separating comma
		}
		if size+add > max {
			break
		}
		kept = append(kept, entry)
		size += add
	}
	out, err := json.Marshal(map[string][]json.RawMessage{"files": kept})
	if err != nil || len(out) > max {
		return ""
	}
	return string(out)
}

type AuditConnForm struct {
	Action       string   `json:"action"`
	ConnId       int64    `json:"conn_id"`
	Id           string   `json:"id"`
	Peer         []string `json:"peer"`
	Ip           string   `json:"ip"`
	SessionId    float64  `json:"session_id"`
	Type         int      `json:"type"`
	Uuid         string   `json:"uuid"`
	Nonce        string   `json:"nonce"`
	ConnAuditRef string   `json:"conn_audit_ref"`
}

func (a *AuditConnForm) ToAuditConn() *model.AuditConn {
	fp := ""
	fn := ""
	if len(a.Peer) >= 1 {
		fp = a.Peer[0]
		if len(a.Peer) == 2 {
			fn = a.Peer[1]
		}
	}
	// A zero session id means the client sent none. Encoding it as "0" would
	// make an update overwrite a stored session id with a meaningless value.
	ssid := ""
	if a.SessionId != 0 {
		ssid = strconv.FormatFloat(a.SessionId, 'f', -1, 64)
	}
	return &model.AuditConn{
		Action:       truncateAuditField(a.Action, AuditActionMaxLen),
		ConnId:       a.ConnId,
		PeerId:       truncateAuditField(a.Id, AuditPeerIDMaxLen),
		FromPeer:     truncateAuditField(fp, AuditPeerIDMaxLen),
		FromName:     truncateAuditField(fn, AuditNameMaxLen),
		Ip:           truncateAuditField(a.Ip, AuditIPMaxLen),
		SessionId:    truncateAuditField(ssid, AuditSessionIDMaxLen),
		Type:         a.Type,
		Uuid:         truncateAuditField(a.Uuid, AuditUUIDMaxLen),
		Nonce:        a.Nonce,
		ConnAuditRef: a.ConnAuditRef,
	}
}

type AuditFileForm struct {
	Id           string `json:"id"`
	Info         string `json:"info"`
	IsFile       bool   `json:"is_file"`
	Path         string `json:"path"`
	PeerId       string `json:"peer_id"`
	Type         int    `json:"type"`
	Uuid         string `json:"uuid"`
	ConnId       int64  `json:"conn_id"`
	Nonce        string `json:"nonce"`
	ConnAuditRef string `json:"conn_audit_ref"`
}
type AuditFileInfo struct {
	Ip   string `json:"ip"`
	Name string `json:"name"`
	Num  int    `json:"num"`
}

func (a *AuditFileForm) ToAuditFile() *model.AuditFile {
	fi := &AuditFileInfo{}
	err := json.Unmarshal([]byte(a.Info), fi)
	if err != nil {
		global.Logger.Warn("ToAuditFile", "error", err)
	}

	return &model.AuditFile{
		PeerId:       truncateAuditField(a.Id, AuditPeerIDMaxLen),
		Info:         boundedAuditInfo(a.Info, AuditInfoMaxLen),
		IsFile:       a.IsFile,
		FromPeer:     truncateAuditField(a.PeerId, AuditPeerIDMaxLen),
		Path:         truncateAuditField(a.Path, AuditPathMaxLen),
		Type:         a.Type,
		Uuid:         truncateAuditField(a.Uuid, AuditUUIDMaxLen),
		ConnId:       a.ConnId,
		FromName:     truncateAuditField(fi.Name, AuditNameMaxLen),
		Ip:           truncateAuditField(fi.Ip, AuditIPMaxLen),
		Num:          fi.Num,
		Nonce:        a.Nonce,
		ConnAuditRef: a.ConnAuditRef,
	}
}
