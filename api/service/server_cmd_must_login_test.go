package service

import (
	"errors"
	"testing"

	"rustdesk-server/api/model"
)

// TestMustLoginCommand pins the typed read command: no argument means read,
// and the line is exactly the daemon's must-login command.
func TestMustLoginCommand(t *testing.T) {
	command, err := MustLoginCommand()
	if err != nil {
		t.Fatalf("MustLoginCommand() error = %v", err)
	}
	if command.Target() != model.ServerCmdTargetIdServer || command.Wire() != "must-login" {
		t.Fatalf("command = %q on %q, want must-login on hbbs", command.Wire(), command.Target())
	}
	if err := command.validate(); err != nil {
		t.Fatalf("command validate() error = %v", err)
	}
}

// TestParseMustLoginResponse pins the answer parsing: the daemon's boolean
// debug form (and the equivalent Y/N spelling) is accepted, anything else is
// malformed and never a default.
func TestParseMustLoginResponse(t *testing.T) {
	valid := []struct {
		raw  string
		want bool
	}{
		{"MUST_LOGIN: true", true},
		{"MUST_LOGIN: false", false},
		{"MUST_LOGIN: TRUE\n", true},
		{"  MUST_LOGIN: false  ", false},
		{"MUST_LOGIN: y", true},
		{"MUST_LOGIN: N", false},
	}
	for _, tc := range valid {
		got, err := ParseMustLoginResponse(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("ParseMustLoginResponse(%q) = %v, %v; want %v", tc.raw, got, err, tc.want)
		}
	}

	for _, raw := range []string{
		"", "MUST_LOGIN:", "MUST_LOGIN: maybe", "true", "MUST_LOGIN: true extra", "MUST_LOGIN: 1",
	} {
		if got, err := ParseMustLoginResponse(raw); !errors.Is(err, ErrMustLoginResponseMalformed) {
			t.Fatalf("ParseMustLoginResponse(%q) = %v, %v; want ErrMustLoginResponseMalformed", raw, got, err)
		}
	}
}
