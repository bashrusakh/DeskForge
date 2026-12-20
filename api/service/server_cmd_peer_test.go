package service

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/global"
)

func peerJSON(guid, id, uuid string, status int, online bool, createdAt int64) string {
	return peerJSONLastSeen(guid, id, uuid, status, online, createdAt, 0)
}

func peerJSONLastSeen(guid, id, uuid string, status int, online bool, createdAt, lastSeen int64) string {
	return fmt.Sprintf(
		`{"guid":%q,"id":%q,"uuid":%q,"status":%d,"online":%t,"created_at":%d,"last_seen":%d}`,
		guid, id, uuid, status, online, createdAt, lastSeen,
	)
}

// peerLeanJSON is one peer-list-lean item: no created_at.
func peerLeanJSON(guid, id, uuid string, status int, online bool, lastSeen int64) string {
	return fmt.Sprintf(
		`{"guid":%q,"id":%q,"uuid":%q,"status":%d,"online":%t,"last_seen":%d}`,
		guid, id, uuid, status, online, lastSeen,
	)
}

// leanPageJSON renders one peer-list-lean answer for the given window.
func leanPageJSON(registrations []PeerRegistration, offset, limit int) string {
	items := make([]string, 0, len(registrations))
	for _, registration := range registrations {
		items = append(items, peerLeanJSON(
			registration.Guid,
			registration.Id,
			registration.Uuid,
			registration.Status,
			registration.Online,
			registration.LastSeen,
		))
	}
	return fmt.Sprintf(`{"offset":%d,"limit":%d,"items":[%s]}`, offset, limit, strings.Join(items, ","))
}

// commandListener serves one loopback connection with response and reports the
// exact command it received.
func commandListener(t *testing.T, response string) (int, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	commands := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, maxServerCommandLineBytes)
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		commands <- string(buf[:n])
		_, _ = io.WriteString(conn, response)
	}()
	return listener.Addr().(*net.TCPAddr).Port, commands
}

// commandScriptListener serves one loopback connection per response, in order,
// and reports each exact command it received.
func commandScriptListener(t *testing.T, responses []string) (int, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	commands := make(chan string, len(responses))
	go func() {
		for _, response := range responses {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, maxServerCommandLineBytes)
			n, err := conn.Read(buf)
			if err != nil {
				_ = conn.Close()
				return
			}
			commands <- string(buf[:n])
			_, _ = io.WriteString(conn, response)
			_ = conn.Close()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, commands
}

func useIDServerPort(t *testing.T, port int) {
	t.Helper()
	previous := global.Config.Admin.IdServerPort
	global.Config.Admin.IdServerPort = port + 1
	t.Cleanup(func() { global.Config.Admin.IdServerPort = previous })
}

func assertWireCommand(t *testing.T, commands <-chan string, want string) {
	t.Helper()
	select {
	case got := <-commands:
		if got != want {
			t.Fatalf("wire command = %q, want %q", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("command was not sent")
	}
}

func assertPeerError(t *testing.T, err, want error) {
	t.Helper()
	if want == nil {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
}

func TestPeerGetResponses(t *testing.T) {
	guid := "0123456789abcdef0123456789abcdef"
	valid := peerJSON(guid, "123456789", "0011", 0, true, 1700000000)
	want := &PeerRegistration{
		Guid: guid, Id: "123456789", Uuid: "0011",
		Status: 0, Online: true, CreatedAt: 1700000000,
	}
	tests := []struct {
		name     string
		response string
		byGuid   bool
		want     *PeerRegistration
		wantErr  error
	}{
		{name: "by id", response: valid, want: want},
		{name: "by guid", response: valid, byGuid: true, want: want},
		{
			name:     "last seen",
			response: peerJSONLastSeen(guid, "123456789", "", 0, true, 0, 1700000001),
			want: &PeerRegistration{
				Guid: guid, Id: "123456789", Online: true, LastSeen: 1700000001,
			},
		},
		{
			name:     "disabled offline",
			response: peerJSON(strings.Repeat("f", 32), "abc-def_1", "", 1, false, 0),
			want: &PeerRegistration{
				Guid: strings.Repeat("f", 32), Id: "abc-def_1",
				Status: 1, Online: false, CreatedAt: 0,
			},
		},
		{name: "not found", response: "NOT_FOUND", wantErr: ErrPeerNotFound},
		{name: "not found with newline", response: "NOT_FOUND\n", wantErr: ErrPeerNotFound},
		{name: "not found with suffix", response: "NOT_FOUND {}", wantErr: ErrPeerResponseMalformed},
		{name: "server error", response: "SERVER_ERROR", wantErr: ErrPeerCommandFailed},
		{name: "server error with newline", response: "SERVER_ERROR\n", wantErr: ErrPeerCommandFailed},
		{name: "empty response", response: "", wantErr: ErrPeerResponseMalformed},
		{name: "truncated json", response: `{"guid":`, wantErr: ErrPeerResponseMalformed},
		{name: "short guid", response: peerJSON("0123", "123456789", "", 0, true, 0), wantErr: ErrPeerResponseMalformed},
		{name: "upper guid", response: peerJSON(strings.Repeat("A", 32), "123456789", "", 0, true, 0), wantErr: ErrPeerResponseMalformed},
		{name: "non hex guid", response: peerJSON(strings.Repeat("g", 32), "123456789", "", 0, true, 0), wantErr: ErrPeerResponseMalformed},
		{name: "empty id", response: peerJSON(guid, "", "", 0, true, 0), wantErr: ErrPeerResponseMalformed},
		{name: "bad id", response: peerJSON(guid, "a/b", "", 0, true, 0), wantErr: ErrPeerResponseMalformed},
		{name: "odd uuid", response: peerJSON(guid, "123456789", "abc", 0, true, 0), wantErr: ErrPeerResponseMalformed},
		{name: "upper uuid", response: peerJSON(guid, "123456789", "AB", 0, true, 0), wantErr: ErrPeerResponseMalformed},
		{
			name:     "uuid too long",
			response: peerJSON(guid, "123456789", strings.Repeat("a", maxPeerUuidHexBytes+2), 0, true, 0),
			wantErr:  ErrPeerResponseMalformed,
		},
		{name: "bad status", response: peerJSON(guid, "123456789", "", 2, true, 0), wantErr: ErrPeerResponseMalformed},
		{name: "negative created at", response: peerJSON(guid, "123456789", "", 0, true, -1), wantErr: ErrPeerResponseMalformed},
		{name: "negative last seen", response: peerJSONLastSeen(guid, "123456789", "", 0, true, 0, -1), wantErr: ErrPeerResponseMalformed},
		{name: "missing last seen", response: strings.Replace(valid, `,"last_seen":0`, "", 1), wantErr: ErrPeerResponseMalformed},
		{name: "missing field", response: `{"guid":"` + guid + `"}`, wantErr: ErrPeerResponseMalformed},
		{
			name:     "unknown field",
			response: strings.TrimSuffix(valid, "}") + `,"pk":"00"}`,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "wrong type",
			response: strings.Replace(valid, `"status":0`, `"status":"0"`, 1),
			wantErr:  ErrPeerResponseMalformed,
		},
		{name: "trailing data", response: valid + " x", wantErr: ErrPeerResponseMalformed},
		{
			name:     "oversized response",
			response: strings.Repeat("x", maxCommandResponseSize+1),
			wantErr:  ErrPeerResponseMalformed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			port, commands := commandListener(t, tt.response)
			useIDServerPort(t, port)
			svc := &ServerCmdService{}
			var got *PeerRegistration
			var err error
			wire := "peer-get id 123456789"
			if tt.byGuid {
				got, err = svc.PeerGetByGuid(guid)
				wire = "peer-get guid " + guid
			} else {
				got, err = svc.PeerGetById("123456789")
			}
			assertPeerError(t, err, tt.wantErr)
			if tt.wantErr == nil {
				if got == nil || *got != *tt.want {
					t.Fatalf("registration = %+v, want %+v", got, tt.want)
				}
			} else if got != nil {
				t.Fatalf("error case returned data: %+v", got)
			}
			assertWireCommand(t, commands, wire)
		})
	}
}

func TestPeerListResponses(t *testing.T) {
	item := func(guid string) string {
		return peerJSON(guid, "123456789", "", 0, true, 1)
	}
	page := func(offset, limit, total, online int, items ...string) string {
		return fmt.Sprintf(
			`{"total":%d,"online":%d,"offset":%d,"limit":%d,"items":[%s]}`,
			total, online, offset, limit, strings.Join(items, ","),
		)
	}
	tests := []struct {
		name      string
		response  string
		offset    int
		limit     int
		wantTotal int
		wantOn    int
		wantItems int
		wantErr   error
	}{
		{
			name:      "success",
			response:  page(5, 2, 10, 3, item(strings.Repeat("a", 32)), item(strings.Repeat("b", 32))),
			offset:    5,
			limit:     2,
			wantTotal: 10,
			wantOn:    3,
			wantItems: 2,
		},
		{
			name:     "empty page",
			response: page(0, 100, 0, 0),
			offset:   0,
			limit:    100,
		},
		{
			name:     "wrong item count",
			response: page(0, 2, 10, 3, item("a"), item("b"), item("c")),
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "limit mismatch",
			response: page(0, 3, 10, 3, item("a")),
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "offset mismatch",
			response: page(1, 2, 10, 3),
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "negative total",
			response: `{"total":-1,"online":0,"offset":0,"limit":2,"items":[]}`,
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "missing items",
			response: `{"total":0,"online":0,"offset":0,"limit":2}`,
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "null items",
			response: `{"total":0,"online":0,"offset":0,"limit":2,"items":null}`,
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "bad item",
			response: page(0, 2, 10, 0, `{"guid":"short"}`),
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{name: "server error", response: "SERVER_ERROR", offset: 0, limit: 2, wantErr: ErrPeerCommandFailed},
		{name: "empty response", response: "", offset: 0, limit: 2, wantErr: ErrPeerResponseMalformed},
		{name: "not found", response: "NOT_FOUND", offset: 0, limit: 2, wantErr: ErrPeerResponseMalformed},
		{name: "malformed json", response: `{"total":`, offset: 0, limit: 2, wantErr: ErrPeerResponseMalformed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			port, commands := commandListener(t, tt.response)
			useIDServerPort(t, port)
			svc := &ServerCmdService{}
			got, err := svc.PeerListPage(tt.offset, tt.limit)
			assertPeerError(t, err, tt.wantErr)
			if tt.wantErr == nil {
				if got == nil {
					t.Fatal("no page returned")
				}
				if got.Total != tt.wantTotal || got.Online != tt.wantOn || len(got.Items) != tt.wantItems {
					t.Fatalf("page = %+v, want total=%d online=%d items=%d", got, tt.wantTotal, tt.wantOn, tt.wantItems)
				}
				if got.Offset != tt.offset || got.Limit != tt.limit {
					t.Fatalf("paging window = %d/%d, want %d/%d", got.Offset, got.Limit, tt.offset, tt.limit)
				}
			} else if got != nil {
				t.Fatalf("error case returned data: %+v", got)
			}
			assertWireCommand(t, commands, fmt.Sprintf("peer-list %d %d", tt.offset, tt.limit))
		})
	}
}

func TestPeerListLeanResponses(t *testing.T) {
	item := func(guid string) string {
		return peerLeanJSON(guid, "123456789", "", 0, true, 7)
	}
	page := func(offset, limit int, items ...string) string {
		return fmt.Sprintf(
			`{"offset":%d,"limit":%d,"items":[%s]}`,
			offset, limit, strings.Join(items, ","),
		)
	}
	tests := []struct {
		name      string
		response  string
		offset    int
		limit     int
		wantItems int
		wantErr   error
	}{
		{
			name:      "success",
			response:  page(5, 2, item(strings.Repeat("a", 32)), item(strings.Repeat("b", 32))),
			offset:    5,
			limit:     2,
			wantItems: 2,
		},
		{name: "empty page", response: page(0, 100), offset: 0, limit: 100},
		{
			name:     "wrong item count",
			response: page(0, 2, item("a"), item("b"), item("c")),
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "limit mismatch",
			response: page(0, 3, item("a")),
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "offset mismatch",
			response: page(1, 2),
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "missing items",
			response: `{"offset":0,"limit":2}`,
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "null items",
			response: `{"offset":0,"limit":2,"items":null}`,
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			// The lean page has no whole-table facts; a producer that adds
			// them is not the lean contract.
			name:     "page carries total",
			response: `{"total":0,"offset":0,"limit":2,"items":[]}`,
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "page carries online",
			response: `{"online":0,"offset":0,"limit":2,"items":[]}`,
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "bad item",
			response: page(0, 2, `{"guid":"short"}`),
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{
			name:     "item carries created_at",
			response: page(0, 2, strings.TrimSuffix(item(strings.Repeat("a", 32)), "}")+`,"created_at":0}`),
			offset:   0,
			limit:    2,
			wantErr:  ErrPeerResponseMalformed,
		},
		{name: "server error", response: "SERVER_ERROR", offset: 0, limit: 2, wantErr: ErrPeerCommandFailed},
		{name: "empty response", response: "", offset: 0, limit: 2, wantErr: ErrPeerResponseMalformed},
		{name: "not found", response: "NOT_FOUND", offset: 0, limit: 2, wantErr: ErrPeerResponseMalformed},
		{name: "malformed json", response: `{"offset":`, offset: 0, limit: 2, wantErr: ErrPeerResponseMalformed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			port, commands := commandListener(t, tt.response)
			useIDServerPort(t, port)
			svc := &ServerCmdService{}
			got, err := svc.PeerListLeanPage(tt.offset, tt.limit)
			assertPeerError(t, err, tt.wantErr)
			if tt.wantErr == nil {
				if got == nil {
					t.Fatal("no page returned")
				}
				if len(got.Items) != tt.wantItems {
					t.Fatalf("page = %+v, want %d items", got, tt.wantItems)
				}
				if got.Offset != tt.offset || got.Limit != tt.limit {
					t.Fatalf("paging window = %d/%d, want %d/%d", got.Offset, got.Limit, tt.offset, tt.limit)
				}
			} else if got != nil {
				t.Fatalf("error case returned data: %+v", got)
			}
			assertWireCommand(t, commands, fmt.Sprintf("peer-list-lean %d %d", tt.offset, tt.limit))
		})
	}
}

func TestPeerMutationResponses(t *testing.T) {
	guid := strings.Repeat("a", 32)
	tests := []struct {
		name     string
		response string
		want     PeerMutationResult
		wantErr  error
	}{
		{name: "applied", response: "OK", want: PeerMutationApplied},
		{name: "applied with newline", response: "OK\n", want: PeerMutationApplied},
		{name: "not found", response: "NOT_FOUND", want: PeerMutationNotFound},
		{name: "server error", response: "SERVER_ERROR", want: PeerMutationServerError},
		// The ID server answers database failures with SERVER_ERROR, like
		// every other command (peer-get, peer-list); a bare ERROR is not a
		// recognized answer and must not be classified as a server error.
		{name: "bare error token", response: "ERROR", wantErr: ErrPeerResponseMalformed},
		{name: "empty response", response: "", wantErr: ErrPeerResponseMalformed},
		{name: "lowercase", response: "ok", wantErr: ErrPeerResponseMalformed},
		{name: "suffix", response: "OK extra", wantErr: ErrPeerResponseMalformed},
		{name: "json", response: `{"ok":true}`, wantErr: ErrPeerResponseMalformed},
		{name: "two answers", response: "OK\nNOT_FOUND", wantErr: ErrPeerResponseMalformed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			port, commands := commandListener(t, tt.response)
			useIDServerPort(t, port)
			got, err := (&ServerCmdService{}).PeerStatus(guid, true)
			assertPeerError(t, err, tt.wantErr)
			if tt.wantErr == nil {
				if got != tt.want {
					t.Fatalf("result = %q, want %q", got, tt.want)
				}
			} else if got != "" {
				t.Fatalf("error case returned result %q", got)
			}
			assertWireCommand(t, commands, "peer-status "+guid+" 1")
		})
	}

	port, commands := commandListener(t, "OK")
	useIDServerPort(t, port)
	got, err := (&ServerCmdService{}).PeerDelete(guid)
	if err != nil || got != PeerMutationApplied {
		t.Fatalf("delete = %q, %v; want applied, nil", got, err)
	}
	assertWireCommand(t, commands, "peer-delete "+guid)
}

func TestPeerMutationCommandsValidateBeforeDial(t *testing.T) {
	invalid := []func() (ServerCommand, error){
		func() (ServerCommand, error) { return PeerStatusCommand("", true) },
		func() (ServerCommand, error) { return PeerStatusCommand("0123", true) },
		func() (ServerCommand, error) { return PeerStatusCommand(strings.Repeat("g", 32), false) },
		func() (ServerCommand, error) { return PeerDeleteCommand("") },
		func() (ServerCommand, error) { return PeerDeleteCommand("0123") },
		func() (ServerCommand, error) { return PeerDeleteCommand(strings.Repeat("g", 32)) },
	}
	for i, call := range invalid {
		if command, err := call(); err == nil {
			t.Fatalf("case %d accepted: %+v", i, command)
		}
	}

	guid := strings.Repeat("a", 32)
	valid := []struct {
		call func() (ServerCommand, error)
		wire string
	}{
		{
			func() (ServerCommand, error) { return PeerStatusCommand(guid, true) },
			"peer-status " + guid + " 1",
		},
		{
			func() (ServerCommand, error) { return PeerStatusCommand(guid, false) },
			"peer-status " + guid + " 0",
		},
		{
			func() (ServerCommand, error) { return PeerDeleteCommand(guid) },
			"peer-delete " + guid,
		},
	}
	for _, tt := range valid {
		command, err := tt.call()
		if err != nil {
			t.Fatal(err)
		}
		if command.Target() != idTarget || command.Wire() != tt.wire {
			t.Fatalf("command = %+v, want target %q wire %q", command, idTarget, tt.wire)
		}
	}
}

func TestPeerCommandTransportFailure(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	useIDServerPort(t, port)
	svc := &ServerCmdService{}
	calls := []struct {
		name string
		call func() error
	}{
		{"get by id", func() error { _, err := svc.PeerGetById("123456789"); return err }},
		{"get by guid", func() error { _, err := svc.PeerGetByGuid(strings.Repeat("a", 32)); return err }},
		{"list", func() error { _, err := svc.PeerListPage(0, 10); return err }},
		{"list lean", func() error { _, err := svc.PeerListLeanPage(0, 10); return err }},
		{"status", func() error { _, err := svc.PeerStatus(strings.Repeat("a", 32), true); return err }},
		{"delete", func() error { _, err := svc.PeerDelete(strings.Repeat("a", 32)); return err }},
	}
	for _, call := range calls {
		t.Run(call.name, func(t *testing.T) {
			err := call.call()
			if err == nil {
				t.Fatal("transport failure returned success")
			}
			for _, sentinel := range []error{ErrPeerNotFound, ErrPeerCommandFailed, ErrPeerResponseMalformed} {
				if errors.Is(err, sentinel) {
					t.Fatalf("transport failure classified as %v: %v", sentinel, err)
				}
			}
		})
	}
}

func TestPeerCommandsValidateBeforeDial(t *testing.T) {
	invalid := []func() (ServerCommand, error){
		func() (ServerCommand, error) { return PeerGetByIdCommand("") },
		func() (ServerCommand, error) { return PeerGetByIdCommand("a b") },
		func() (ServerCommand, error) { return PeerGetByIdCommand("a/b") },
		func() (ServerCommand, error) { return PeerGetByGuidCommand("") },
		func() (ServerCommand, error) { return PeerGetByGuidCommand("0123") },
		func() (ServerCommand, error) { return PeerGetByGuidCommand(strings.Repeat("g", 32)) },
		func() (ServerCommand, error) { return PeerListCommand(-1, 10) },
		func() (ServerCommand, error) { return PeerListCommand(0, 0) },
		func() (ServerCommand, error) { return PeerListCommand(0, 101) },
		func() (ServerCommand, error) { return PeerListCommand(1_000_000_001, 10) },
		func() (ServerCommand, error) { return PeerListLeanCommand(-1, 10) },
		func() (ServerCommand, error) { return PeerListLeanCommand(0, 0) },
		func() (ServerCommand, error) { return PeerListLeanCommand(0, 101) },
		func() (ServerCommand, error) { return PeerListLeanCommand(1_000_000_001, 10) },
	}
	for i, call := range invalid {
		if command, err := call(); err == nil {
			t.Fatalf("case %d accepted: %+v", i, command)
		}
	}

	valid := []struct {
		call func() (ServerCommand, error)
		wire string
	}{
		{
			func() (ServerCommand, error) { return PeerGetByIdCommand("123456789") },
			"peer-get id 123456789",
		},
		{
			func() (ServerCommand, error) { return PeerGetByGuidCommand(strings.Repeat("a", 32)) },
			"peer-get guid " + strings.Repeat("a", 32),
		},
		{
			func() (ServerCommand, error) { return PeerListCommand(0, 100) },
			"peer-list 0 100",
		},
		{
			func() (ServerCommand, error) { return PeerListLeanCommand(0, 100) },
			"peer-list-lean 0 100",
		},
	}
	for _, tt := range valid {
		command, err := tt.call()
		if err != nil {
			t.Fatal(err)
		}
		if command.Target() != idTarget || command.Wire() != tt.wire {
			t.Fatalf("command = %+v, want target %q wire %q", command, idTarget, tt.wire)
		}
	}

	dialed := 0
	dial := func(network, address string, timeout time.Duration) (net.Conn, error) {
		dialed++
		return nil, errors.New("unexpected dial")
	}
	for _, command := range []ServerCommand{
		{target: idTarget, name: "peer-get", arg: "id a/b"},
		{target: idTarget, name: "peer-get", arg: "guid zz"},
		{target: idTarget, name: "peer-get", arg: "name 123456789"},
		{target: idTarget, name: "peer-list", arg: "0 101"},
		{target: idTarget, name: "peer-list-lean", arg: "0 101"},
		{target: idTarget, name: "peer-status", arg: strings.Repeat("a", 32)},
		{target: idTarget, name: "peer-status", arg: strings.Repeat("a", 32) + " 2"},
		{target: idTarget, name: "peer-status", arg: "zz 1"},
		{target: idTarget, name: "peer-status", arg: strings.Repeat("a", 32) + " 1 extra"},
		{target: idTarget, name: "peer-delete", arg: ""},
		{target: idTarget, name: "peer-delete", arg: "zz"},
		{target: idTarget, name: "peer-delete", arg: strings.Repeat("a", 32) + " extra"},
	} {
		if _, err := sendValidatedServerCommand(21115, command, dial); err == nil {
			t.Fatalf("%+v: invalid command was sent", command)
		}
	}
	if dialed != 0 {
		t.Fatalf("invalid commands dialed %d times", dialed)
	}
}
