package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAuditConnFieldsAreBounded(t *testing.T) {
	long := strings.Repeat("я", 400) // multibyte: truncation must stay valid UTF-8
	conn := (&AuditConnForm{
		Action: long, Id: long, Peer: []string{long, long}, Ip: long, Uuid: long,
	}).ToAuditConn()
	fields := map[string]struct {
		value string
		max   int
	}{
		"action":    {conn.Action, AuditActionMaxLen},
		"peer_id":   {conn.PeerId, AuditPeerIDMaxLen},
		"from_peer": {conn.FromPeer, AuditPeerIDMaxLen},
		"from_name": {conn.FromName, AuditNameMaxLen},
		"ip":        {conn.Ip, AuditIPMaxLen},
		"uuid":      {conn.Uuid, AuditUUIDMaxLen},
	}
	for name, field := range fields {
		if len(field.value) > field.max {
			t.Errorf("%s length = %d, want <= %d", name, len(field.value), field.max)
		}
		if !utf8.ValidString(field.value) {
			t.Errorf("%s is not valid UTF-8 after truncation", name)
		}
	}
}

func TestAuditFileFieldsAreBoundedAndInfoStaysValidJSON(t *testing.T) {
	long := strings.Repeat("ж", 400)
	files := make([][]any, 0, 200)
	for i := 0; i < 200; i++ {
		files = append(files, []any{fmt.Sprintf("%03d-%s", i, strings.Repeat("x", 60)), i})
	}
	info, err := json.Marshal(map[string]any{"files": files, "name": long, "ip": long, "other": long})
	if err != nil {
		t.Fatal(err)
	}
	file := (&AuditFileForm{Id: long, PeerId: long, Info: string(info), Path: long, Uuid: long}).ToAuditFile()

	if len(file.Info) > AuditInfoMaxLen {
		t.Fatalf("info length = %d, want <= %d", len(file.Info), AuditInfoMaxLen)
	}
	if !json.Valid([]byte(file.Info)) {
		t.Fatalf("stored info is not valid JSON: %q", file.Info)
	}
	var parsed struct {
		Files [][]any `json:"files"`
	}
	if err := json.Unmarshal([]byte(file.Info), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Files) == 0 || len(parsed.Files) >= len(files) {
		t.Fatalf("kept %d file entries, want a non-empty strict prefix of %d", len(parsed.Files), len(files))
	}
	if parsed.Files[0][0] != files[0][0] {
		t.Fatalf("first file entry changed: %v", parsed.Files[0])
	}

	for name, field := range map[string]struct {
		value string
		max   int
	}{
		"peer_id":   {file.PeerId, AuditPeerIDMaxLen},
		"from_peer": {file.FromPeer, AuditPeerIDMaxLen},
		"from_name": {file.FromName, AuditNameMaxLen},
		"ip":        {file.Ip, AuditIPMaxLen},
		"path":      {file.Path, AuditPathMaxLen},
		"uuid":      {file.Uuid, AuditUUIDMaxLen},
	} {
		if len(field.value) > field.max {
			t.Errorf("%s length = %d, want <= %d", name, len(field.value), field.max)
		}
		if !utf8.ValidString(field.value) {
			t.Errorf("%s is not valid UTF-8 after truncation", name)
		}
	}
}

func TestAuditFileInfoWithoutFilesFallsBackToEmpty(t *testing.T) {
	long := strings.Repeat("z", AuditInfoMaxLen+10)
	file := (&AuditFileForm{Info: `{"other":"` + long + `"}`}).ToAuditFile()
	if file.Info != "" {
		t.Fatalf("oversized non-file info = %q, want empty", file.Info)
	}
	small := `{"files":[["a.txt",12]]}`
	if got := (&AuditFileForm{Info: small}).ToAuditFile().Info; got != small {
		t.Fatalf("small info changed: %q", got)
	}
}
