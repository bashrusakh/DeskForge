package model

import (
	"encoding/json"
	"testing"
	"time"

	"rustdesk-server/api/model/custom_types"
)

func TestAuditConnHistoryAddsInstantWithoutChangingLegacyFields(t *testing.T) {
	created := time.Date(2026, 1, 10, 11, 0, 0, 0, time.FixedZone("test", 2*60*60))
	conn := &AuditConn{
		IdModel:   IdModel{Id: 7},
		TimeModel: TimeModel{CreatedAt: custom_types.AutoTime(created)},
		CloseTime: created.Add(30 * time.Minute).Unix(),
	}
	list := &AuditConnList{AuditConns: []*AuditConn{conn, {}}, Pagination: Pagination{Page: 1, Total: 2, PageSize: 10}}
	data, err := json.Marshal(list.History())
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		List []struct {
			Id            uint   `json:"id"`
			CreatedAt     string `json:"created_at"`
			CreatedAtUnix *int64 `json:"created_at_unix"`
			CloseTime     int64  `json:"close_time"`
		} `json:"list"`
		Total int64 `json:"total"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.List) != 2 || result.Total != 2 {
		t.Fatalf("unexpected pagination/rows: %s", data)
	}
	row := result.List[0]
	if row.Id != 7 || row.CreatedAt != "2026-01-10T09:00:00Z" || row.CreatedAtUnix == nil ||
		*row.CreatedAtUnix != created.Unix() || row.CloseTime != conn.CloseTime {
		t.Fatalf("incorrect audit timestamp contract: %s", data)
	}
	if result.List[1].CreatedAtUnix != nil {
		t.Fatal("missing timestamp should not become an instant")
	}
}
