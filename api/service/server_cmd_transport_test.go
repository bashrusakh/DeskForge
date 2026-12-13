package service

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestServerCommandResponseCompleteness(t *testing.T) {
	tests := []struct {
		name, response string
		holdOpen       bool
		wantError      bool
	}{
		{name: "empty"},
		{name: "multi-chunk", response: strings.Repeat("record\n", 2000)},
		{name: "exact limit", response: strings.Repeat("x", maxCommandResponseSize)},
		{name: "over limit", response: strings.Repeat("x", maxCommandResponseSize+1), wantError: true},
		{name: "partial timeout", response: "incomplete", holdOpen: true, wantError: true},
		{name: "empty timeout", holdOpen: true, wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			release := make(chan struct{})
			defer close(release)
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer server.Close()
				cmd := make([]byte, len("h "))
				if _, err := io.ReadFull(server, cmd); err != nil {
					return
				}
				for i := 0; i < len(tt.response); i += 4096 {
					end := i + 4096
					if end > len(tt.response) {
						end = len(tt.response)
					}
					if _, err := io.WriteString(server, tt.response[i:end]); err != nil {
						return
					}
				}
				if tt.holdOpen {
					<-release
				}
			}()
			timeout := 5 * time.Second
			if tt.holdOpen {
				timeout = 100 * time.Millisecond
			}
			got, err := exchangeServerCommand(client, "h ", timeout)
			if tt.wantError {
				if err == nil || got != "" {
					t.Fatalf("incomplete exchange returned success or partial data: len=%d err=%v", len(got), err)
				}
			} else if err != nil || got != tt.response {
				t.Fatalf("complete exchange: len=%d want=%d err=%v", len(got), len(tt.response), err)
			}
			if !tt.holdOpen {
				_ = client.Close()
				<-done
			}
		})
	}
}

func TestServerCommandFallbackDoesNotReplay(t *testing.T) {
	t.Run("fallback before send", func(t *testing.T) {
		client, server := net.Pipe()
		defer server.Close()
		go func() {
			defer server.Close()
			buf := make([]byte, len("h "))
			if _, err := io.ReadFull(server, buf); err == nil {
				_, _ = io.WriteString(server, "help")
			}
		}()
		var networks []string
		dial := func(network, address string, timeout time.Duration) (net.Conn, error) {
			networks = append(networks, network)
			if network == "tcp6" {
				return nil, errors.New("IPv6 unavailable")
			}
			return client, nil
		}
		got, err := sendServerCommand(21117, "h ", dial)
		if err != nil || got != "help" || strings.Join(networks, ",") != "tcp6,tcp4" {
			t.Fatalf("fallback: got=%q err=%v networks=%v", got, err, networks)
		}
	})
	t.Run("no fallback after sending command", func(t *testing.T) {
		client, server := net.Pipe()
		defer server.Close()
		sent := make(chan string, 1)
		go func() {
			defer server.Close()
			buf := make([]byte, len("ml Y"))
			if _, err := io.ReadFull(server, buf); err == nil {
				sent <- string(buf)
			}
		}()
		calls := 0
		dial := func(network, address string, timeout time.Duration) (net.Conn, error) {
			calls++
			return &commandReadFailure{Conn: client}, nil
		}
		got, err := sendServerCommand(21117, "ml Y", dial)
		if err == nil || got != "" || calls != 1 {
			t.Fatalf("read failure replayed or returned partial response: calls=%d err=%v", calls, err)
		}
		select {
		case cmd := <-sent:
			if cmd != "ml Y" {
				t.Fatalf("unexpected command: %q", cmd)
			}
		case <-time.After(time.Second):
			t.Fatal("command was not sent")
		}
	})
	t.Run("no fallback after connection", func(t *testing.T) {
		client, server := net.Pipe()
		_ = server.Close()
		calls := 0
		dial := func(network, address string, timeout time.Duration) (net.Conn, error) {
			calls++
			return client, nil
		}
		got, err := sendServerCommand(21117, "ml Y", dial)
		if err == nil || got != "" || calls != 1 {
			t.Fatalf("failed exchange replayed: calls=%d err=%v", calls, err)
		}
	})
}

type commandReadFailure struct {
	net.Conn
}

func (c *commandReadFailure) Read(p []byte) (int, error) {
	return copy(p, "partial"), io.ErrUnexpectedEOF
}
