package service

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// backupEnvVar is one environment entry. Names and values are kept as raw
// bytes: the process environment on Linux is not required to be UTF-8.
type backupEnvVar struct {
	Name  string
	Value string
}

// parseEnvironment splits KEY=value entries at the first '=' and sorts them so
// the archive is deterministic regardless of process order. Duplicates keep
// both records.
func parseEnvironment(environment []string) []backupEnvVar {
	vars := make([]backupEnvVar, 0, len(environment))
	for _, entry := range environment {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			// An entry without '=' is not a valid environment assignment.
			continue
		}
		vars = append(vars, backupEnvVar{Name: name, Value: value})
	}
	sort.SliceStable(vars, func(i, j int) bool {
		if vars[i].Name != vars[j].Name {
			return vars[i].Name < vars[j].Name
		}
		return vars[i].Value < vars[j].Value
	})
	return vars
}

// addEnvironment writes both representations: a shell-sourceable dotenv
// snapshot and a lossless JSON form. Both intentionally contain every value,
// including secrets: this archive is the full backup, not a redacted report.
func (a *backupArchive) addEnvironment(environment []string) error {
	vars := parseEnvironment(environment)
	snapshot := renderEnvSnapshot(vars)
	if err := a.addBytes(BackupEnvSnapshotName, BackupModePrivate, snapshot); err != nil {
		return err
	}
	encoded, err := encodeEnvJSON(vars)
	if err != nil {
		return err
	}
	return a.addBytes(BackupEnvJSONName, BackupModePrivate, encoded)
}

// renderEnvSnapshot writes one KEY=value line per entry whose name is a
// portable shell identifier. Names that are not identifiers are omitted from
// the sourceable form - they could break or inject shell syntax - and remain in
// the lossless JSON form. Unsafe values are single-quoted (with embedded quotes
// escaped for POSIX shells), which keeps spaces, '#' and newlines intact when
// the file is sourced.
func renderEnvSnapshot(vars []backupEnvVar) []byte {
	var b strings.Builder
	b.WriteString("# DeskForge environment snapshot. Contains secrets; keep it private.\n")
	skipped := 0
	for _, variable := range vars {
		if !validEnvName(variable.Name) {
			skipped++
			continue
		}
		b.WriteString(variable.Name)
		b.WriteByte('=')
		b.WriteString(dotenvValue(variable.Value))
		b.WriteByte('\n')
	}
	if skipped > 0 {
		fmt.Fprintf(&b, "# %d entries with non-identifier names are kept in config/env.json only.\n", skipped)
	}
	return []byte(b.String())
}

// dotenvValue quotes only when the raw value could be misread. The safe set is
// deliberately narrow: '$', backticks, quotes, whitespace and '#' all change
// meaning when sourced.
func dotenvValue(value string) string {
	if value == "" {
		return ""
	}
	safe := true
	for i := 0; i < len(value); i++ {
		if !dotenvSafeByte(value[i]) {
			safe = false
			break
		}
	}
	if safe {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func dotenvSafeByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	switch b {
	case '_', '.', '/', ':', '@', '%', '+', '-', '=', ',':
		return true
	default:
		return false
	}
}

// backupEnvJSONEntry is one lossless environment record. Valid UTF-8 stays in
// name/value; invalid bytes move to the base64 fields so JSON cannot replace
// them with U+FFFD.
type backupEnvJSONEntry struct {
	Name        string `json:"name"`
	Value       string `json:"value"`
	NameBase64  string `json:"name_base64,omitempty"`
	ValueBase64 string `json:"value_base64,omitempty"`
}

func encodeEnvJSON(vars []backupEnvVar) ([]byte, error) {
	entries := make([]backupEnvJSONEntry, 0, len(vars))
	for _, variable := range vars {
		entry := backupEnvJSONEntry{}
		if utf8.ValidString(variable.Name) {
			entry.Name = variable.Name
		} else {
			entry.NameBase64 = base64.StdEncoding.EncodeToString([]byte(variable.Name))
		}
		if utf8.ValidString(variable.Value) {
			entry.Value = variable.Value
		} else {
			entry.ValueBase64 = base64.StdEncoding.EncodeToString([]byte(variable.Value))
		}
		entries = append(entries, entry)
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// parseDotenv reads KEY=value lines from a deployment .env. It accepts the
// common form: comments and blank lines, an optional "export ", single or
// double quoted values, and inline comments after unquoted values. The result
// is untrusted input: every path derived from it must be constrained by its
// caller.
func parseDotenv(data []byte) map[string]string {
	values := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if !validEnvName(name) {
			continue
		}
		values[name] = dotenvValueOf(strings.TrimSpace(value))
	}
	return values
}

// validEnvName accepts the portable shell identifier form.
func validEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c == '_', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		case i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

// dotenvValueOf unwraps one value: a quoted value keeps its content verbatim,
// an unquoted value loses a trailing " # comment".
func dotenvValueOf(value string) string {
	if value == "" {
		return ""
	}
	switch value[0] {
	case '\'':
		if end := strings.LastIndexByte(value[1:], '\''); end >= 0 {
			return value[1 : 1+end]
		}
	case '"':
		if end := strings.LastIndexByte(value[1:], '"'); end >= 0 {
			return value[1 : 1+end]
		}
	}
	if index := strings.Index(value, " #"); index >= 0 {
		value = value[:index]
	}
	return strings.TrimSpace(value)
}
