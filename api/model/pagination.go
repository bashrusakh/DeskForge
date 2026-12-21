package model

// Pagination bounds. A list endpoint accepts at most MaxPageSize rows per
// page so one request cannot materialize an unbounded result set. The admin
// UI's option loaders request 9999 rows, so MaxPageSize covers them; table
// pages request far less, while export helpers ask for much more and are
// served a bounded page (the UI warns when the exported CSV is truncated).
const (
	DefaultPageSize uint = 10
	MaxPageSize     uint = 10000
)

// NormalizePagination clamps a requested page and page size to servable
// values. It never returns zero, caps the page size at MaxPageSize, and caps
// the page so the derived OFFSET fits in a platform int: a huge page value
// would otherwise overflow the unsigned offset arithmetic.
func NormalizePagination(page, pageSize uint) (uint, uint) {
	if page == 0 {
		page = 1
	}
	if pageSize == 0 {
		pageSize = DefaultPageSize
	}
	if pageSize > MaxPageSize {
		pageSize = MaxPageSize
	}
	maxInt := uint64(^uint(0) >> 1)
	maxPage := uint(maxInt / uint64(pageSize))
	if maxPage == 0 {
		maxPage = 1
	}
	if page > maxPage {
		page = maxPage
	}
	return page, pageSize
}

// SetRequest records the normalized request values on a list response, so the
// echoed pagination matches the rows actually served.
func (p *Pagination) SetRequest(page, pageSize uint) {
	page, pageSize = NormalizePagination(page, pageSize)
	p.Page = int64(page)
	p.PageSize = int64(pageSize)
}
