package orm

import (
	"io"
	"log"
	"strings"
	"testing"
)

func TestNewPostgresqlRedactsParseErrorConnectionSettings(t *testing.T) {
	const secret = "distinct-secret-password-7d1f"
	dsn := "password = '" + secret + "' host='unterminated"
	db, err := NewPostgresql(&PostgresqlConfig{Dsn: dsn}, log.New(io.Discard, "", 0))
	if db != nil || err == nil || !strings.Contains(err.Error(), "invalid connection settings") || strings.Contains(err.Error(), secret) {
		t.Fatalf("NewPostgresql() = (%v, %v), want nil database and safe error", db, err)
	}
}
