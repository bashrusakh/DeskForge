package main

import (
	"errors"
	"net"
	"testing"


	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	apilogger "rustdesk-server/api/lib/logger"
)

// TestInternalCmdListenerUsesEnvPort pins the env-only representation of the
// internal policy port: the deployment value reaches the listener resolution
// instead of being ignored by viper's Unmarshal.
func TestInternalCmdListenerUsesEnvPort(t *testing.T) {
	t.Setenv(config.InternalPortEnv, "23457")
	previousLogger := global.Logger
	global.Logger = apilogger.Discard()
	t.Cleanup(func() { global.Logger = previousLogger })
	previousListen := internalCmdListen
	t.Cleanup(func() { internalCmdListen = previousListen })

	var got int
	internalCmdListen = func(port int) (net.Listener, error) {
		got = port
		return nil, errors.New("test stop")
	}
	// A bind failure is deliberately non-fatal; only the resolved port matters.
	if err := startInternalCmdListener(); err != nil {
		t.Fatalf("startInternalCmdListener: %v", err)
	}
	if got != 23457 {
		t.Fatalf("listener port = %d, want the env value 23457", got)
	}
}

func TestInternalCmdListenerRejectsInvalidEnvPort(t *testing.T) {
	t.Setenv(config.InternalPortEnv, "not-a-port")
	if err := startInternalCmdListener(); err == nil {
		t.Fatal("invalid internal port accepted")
	}
}
