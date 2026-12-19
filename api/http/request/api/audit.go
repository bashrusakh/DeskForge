package api

import (
	"encoding/json"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"strconv"
)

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
		Action:       a.Action,
		ConnId:       a.ConnId,
		PeerId:       a.Id,
		FromPeer:     fp,
		FromName:     fn,
		Ip:           a.Ip,
		SessionId:    ssid,
		Type:         a.Type,
		Uuid:         a.Uuid,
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
		PeerId:       a.Id,
		Info:         a.Info,
		IsFile:       a.IsFile,
		FromPeer:     a.PeerId,
		Path:         a.Path,
		Type:         a.Type,
		Uuid:         a.Uuid,
		ConnId:       a.ConnId,
		FromName:     fi.Name,
		Ip:           fi.Ip,
		Num:          fi.Num,
		Nonce:        a.Nonce,
		ConnAuditRef: a.ConnAuditRef,
	}
}
