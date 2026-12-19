package admin

import "fmt"

// MaxBatchIDs bounds one batch mutation (delete, update or create-from-ids)
// request. It matches the maximum page size: a client can never submit more
// identifiers in one batch than it could have read on one page, so a request
// cannot build an unbounded IN list or hold a transaction over arbitrarily
// many rows.
const MaxBatchIDs = 1000

// CheckBatchIDs rejects an identifier list longer than MaxBatchIDs. Callers
// must map the error to the standard response envelope instead of truncating
// the list.
func CheckBatchIDs(n int) error {
	if n > MaxBatchIDs {
		return fmt.Errorf("too many ids: got %d, maximum %d per batch request", n, MaxBatchIDs)
	}
	return nil
}
