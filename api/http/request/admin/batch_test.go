package admin

import (
	"strings"
	"testing"
)

func TestCheckBatchIDs(t *testing.T) {
	if err := CheckBatchIDs(0); err != nil {
		t.Fatalf("empty batch rejected: %v", err)
	}
	if err := CheckBatchIDs(MaxBatchIDs); err != nil {
		t.Fatalf("boundary batch rejected: %v", err)
	}
	err := CheckBatchIDs(MaxBatchIDs + 1)
	if err == nil {
		t.Fatal("over-limit batch accepted")
	}
	if !strings.Contains(err.Error(), "maximum 1000") {
		t.Fatalf("error %q does not state the maximum", err)
	}
}
