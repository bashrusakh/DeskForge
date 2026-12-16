package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"rustdesk-server/api/model"
)

// NativeStartupMutation recognizes only durable native settings. Match the
// native wire parser (trim, then split on literal ASCII spaces) including
// aliases and commands submitted with an inline argument.
func NativeStartupMutation(target, cmd, option string) (string, string, bool) {
	parts := strings.SplitN(strings.TrimSpace(cmd+" "+option), " ", 2)
	if len(parts) != 2 || !nativeStartupCommand(target, parts[0]) {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func nativeStartupCommand(target, name string) bool {
	switch target {
	case model.ServerCmdTargetIdServer:
		switch name {
		case "relay-servers", "rs", "always-use-relay", "aur", "must-login", "ml":
			return true
		}
	case model.ServerCmdTargetRelayServer:
		switch name {
		case "blacklist-add", "ba", "blacklist-remove", "br",
			"blocklist-add", "Ba", "blocklist-remove", "Br",
			"downgrade-threshold", "dt", "downgrade-start-check", "t",
			"limit-speed", "ls", "total-bandwidth", "tb", "single-bandwidth", "sb":
			return true
		}
	}
	return false
}

func nativeStartupCommandName(target, cmd, option string) (string, bool) {
	name, _, _ := strings.Cut(strings.TrimSpace(cmd+" "+option), " ")
	if !nativeStartupCommand(target, name) {
		return "", false
	}
	return name, true
}

// Rust's f64 parser only accepts decimal/scientific literals. Reject Go-only
// forms such as underscores and hexadecimal floats before ParseFloat so the
// API and native startup validators agree on accepted syntax.
func isDecimalFloatLiteral(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= '0' && c <= '9') || c == '.' || c == '+' || c == '-' || c == 'e' || c == 'E' {
			continue
		}
		return false
	}
	return true
}

// ValidateNativeStartupMutation prevents a malformed no-op from replacing a
// previously saved setting, or a mistyped boolean from disabling a policy.
func ValidateNativeStartupMutation(cmd, option string) error {
	arg, _, _ := strings.Cut(option, " ")
	if arg == "" {
		return errors.New("native setting requires a nonempty argument")
	}
	switch cmd {
	case "always-use-relay", "aur", "must-login", "ml":
		if !strings.EqualFold(arg, "Y") && !strings.EqualFold(arg, "N") {
			return errors.New("native policy must be Y or N")
		}
	case "downgrade-start-check", "t":
		v, err := strconv.ParseUint(arg, 10, 64)
		if err != nil || v == 0 || v > math.MaxUint64/1000 {
			return errors.New("invalid native delay")
		}
	case "downgrade-threshold", "dt", "limit-speed", "ls", "total-bandwidth", "tb", "single-bandwidth", "sb":
		if !isDecimalFloatLiteral(arg) {
			return errors.New("invalid native limit")
		}
		v, err := strconv.ParseFloat(arg, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return errors.New("invalid native limit")
		}
	}
	return nil
}

// NativeStartupCommands reads the authoritative persisted rows in their
// existing replay order. A database error must never become an empty policy.
func (is *ServerCmdService) NativeStartupCommands(target string) ([]string, error) {
	if target != model.ServerCmdTargetIdServer && target != model.ServerCmdTargetRelayServer {
		return nil, errors.New("invalid native startup target")
	}
	var rows []model.ServerCmdState
	if err := DB.Where("target = ?", target).Order("id asc").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("load native startup policies: %w", err)
	}
	commands := make([]string, 0, len(rows))
	for _, row := range rows {
		cmd, option, ok := NativeStartupMutation(row.Target, row.Cmd, row.Option)
		if ok && os.Getenv("DESKFORGE_DOMAIN") != "" && (cmd == "rs" || cmd == "relay-servers") {
			continue
		}
		if !ok {
			if name, recognized := nativeStartupCommandName(row.Target, row.Cmd, row.Option); recognized {
				if err := ValidateNativeStartupMutation(name, ""); err != nil {
					return nil, fmt.Errorf("invalid saved native startup policy (id %d, %s): %w", row.Id, name, err)
				}
			}
			continue
		}
		if err := ValidateNativeStartupMutation(cmd, option); err != nil {
			return nil, fmt.Errorf("invalid saved native startup policy (id %d, %s %s): %w", row.Id, cmd, option, err)
		}
		commands = append(commands, cmd+" "+option)
	}
	return commands, nil
}

// ExportNativeStartupState writes an ephemeral, private snapshot for the
// native process. The database, not this file, remains the source of truth.
func (is *ServerCmdService) ExportNativeStartupState(target, path string) error {
	commands, err := is.NativeStartupCommands(target)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".native-state-*")
	if err != nil {
		return fmt.Errorf("create native startup state: %w", err)
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	if err := json.NewEncoder(file).Encode(commands); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
