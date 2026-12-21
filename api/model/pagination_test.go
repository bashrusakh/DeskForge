package model

import (
	"math"
	"testing"
)

func TestNormalizePagination(t *testing.T) {
	maxInt := uint(^uint(0) >> 1)
	tests := []struct {
		name                 string
		page, pageSize       uint
		wantPage, wantPageSz uint
	}{
		{"defaults", 0, 0, 1, DefaultPageSize},
		{"boundary", 2, MaxPageSize, 2, MaxPageSize},
		{"admin option list is served in full", 1, 9999, 1, 9999},
		{"over page size cap", 2, MaxPageSize + 1, 2, MaxPageSize},
		{"huge page size", 1, math.MaxUint, 1, MaxPageSize},
		{"max page does not overflow", math.MaxUint, MaxPageSize, maxInt / MaxPageSize, MaxPageSize},
		{"max page with default size", math.MaxUint, 0, maxInt / DefaultPageSize, DefaultPageSize},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			page, pageSize := NormalizePagination(test.page, test.pageSize)
			if page != test.wantPage || pageSize != test.wantPageSz {
				t.Fatalf("NormalizePagination(%d, %d) = (%d, %d), want (%d, %d)",
					test.page, test.pageSize, page, pageSize, test.wantPage, test.wantPageSz)
			}
			if page > 0 {
				offset := (page - 1) * pageSize
				if offset/pageSize != page-1 {
					t.Fatalf("offset overflow: page=%d size=%d offset=%d", page, pageSize, offset)
				}
				if offset > maxInt {
					t.Fatalf("offset %d does not fit in int", offset)
				}
			}
		})
	}
}

func TestPaginationSetRequestClamps(t *testing.T) {
	p := &Pagination{}
	p.SetRequest(math.MaxUint, MaxPageSize+1)
	maxInt := uint(^uint(0) >> 1)
	if p.Page != int64(maxInt/MaxPageSize) || p.PageSize != int64(MaxPageSize) {
		t.Fatalf("SetRequest = (%d, %d), want (%d, %d)", p.Page, p.PageSize, maxInt/MaxPageSize, MaxPageSize)
	}
	p.SetRequest(0, 0)
	if p.Page != 1 || p.PageSize != int64(DefaultPageSize) {
		t.Fatalf("defaults = (%d, %d), want (1, %d)", p.Page, p.PageSize, DefaultPageSize)
	}
}
