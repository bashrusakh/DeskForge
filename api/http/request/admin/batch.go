package admin

import "fmt"

// MaxBatchIDs bounds one batch mutation (delete, update or create-from-ids)
// request. The list is accepted from the client, so without a cap a request
// could build an unbounded IN list and hold a transaction over arbitrarily
// many rows; 1000 keeps both bounded while still covering a full working set
// collected from several pages.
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
