package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestCLIExit(t *testing.T) {
	// Run the real entry point in a fresh process, with an uninitialized logger.
	if os.Getenv("DESKFORGE_TEST_CLI_EXIT") == "1" {
		rootCmd.SetArgs(os.Args[3:])
		main()
		return
	}

	tests := []struct {
		name     string
		args     []string
		exitCode int
		stderr   string
	}{
		{"unknown command", []string{"bogus-command"}, 1, `unknown command "bogus-command"`},
		{"unknown flag", []string{"--bogus-flag"}, 1, "unknown flag: --bogus-flag"},
		{"missing argument", []string{"reset-admin-pwd"}, 1, "accepts 1 arg(s), received 0"},
		{"restore without an archive", []string{"restore"}, 1, "accepts 1 arg(s), received 0"},
		{"restore of a missing archive", []string{"restore", "/nonexistent/deskforge-backup.zip", "--dry-run"}, 1, "backup restore: open archive"},
		{"help", []string{"--help"}, 0, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestCLIExit$", "--"}, tt.args...)...)
			cmd.Env = append(os.Environ(), "DESKFORGE_TEST_CLI_EXIT=1")
			cmd.Dir = t.TempDir()
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr

			err := cmd.Run()
			if ctx.Err() != nil {
				t.Fatalf("CLI timed out: %v", ctx.Err())
			}
			code := 0
			if err != nil {
				exitErr, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatalf("run CLI: %v", err)
				}
				code = exitErr.ExitCode()
			}
			if code != tt.exitCode {
				t.Fatalf("exit code = %d, want %d; stdout: %s; stderr: %s", code, tt.exitCode, &stdout, &stderr)
			}
			if strings.Contains(stderr.String(), "panic:") {
				t.Fatalf("unexpected panic: %s", &stderr)
			}
			if tt.stderr != "" {
				if strings.Count(stderr.String(), tt.stderr) != 1 {
					t.Fatalf("expected one occurrence of %q on stderr, got %q", tt.stderr, stderr.String())
				}
			} else if stderr.Len() != 0 || !strings.Contains(stdout.String(), "Usage:") {
				t.Fatalf("expected help on stdout and empty stderr; stdout: %s; stderr: %s", &stdout, &stderr)
			}
		})
	}
}
