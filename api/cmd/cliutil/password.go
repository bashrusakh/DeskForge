// Package cliutil holds shared input handling for offline CLI commands.
package cliutil

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"rustdesk-server/api/service"
)

// ReadBackupPassword reads an optional backup archive password from exactly
// one source. One trailing newline (with optional CR) is ignored; the value is
// bounded and never echoed. command is the error prefix ("restore" or
// "backup").
func ReadBackupPassword(command, passwordFile string, passwordStdin bool, stdin io.Reader) (string, error) {
	if passwordFile != "" && passwordStdin {
		return "", fmt.Errorf("%s: use only one of --password-file and --password-stdin", command)
	}
	var source io.Reader
	switch {
	case passwordFile != "":
		file, err := os.Open(passwordFile)
		if err != nil {
			return "", fmt.Errorf("%s: open password file: %w", command, err)
		}
		defer func() { _ = file.Close() }()
		source = file
	case passwordStdin:
		if stdin == nil {
			return "", fmt.Errorf("%s: --password-stdin requires standard input", command)
		}
		source = stdin
	default:
		return "", nil
	}
	// One password plus CRLF plus one probe byte: anything longer is invalid
	// and must not be buffered.
	limit := int64(service.BackupPasswordMaxBytes) + 3
	data, err := io.ReadAll(io.LimitReader(source, limit))
	if err != nil {
		return "", fmt.Errorf("%s: read password: %w", command, err)
	}
	if int64(len(data)) >= limit {
		return "", errors.New(command + ": password input is too long")
	}
	password := string(data)
	if strings.HasSuffix(password, "\n") {
		password = strings.TrimSuffix(password, "\n")
		password = strings.TrimSuffix(password, "\r")
	}
	if password == "" {
		return "", errors.New(command + ": the password source is empty")
	}
	if err := service.ValidateBackupPassword(password); err != nil {
		return "", err
	}
	return password, nil
}
