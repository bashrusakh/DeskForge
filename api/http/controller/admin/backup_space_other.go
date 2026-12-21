//go:build !unix

package admin

// availableBackupSpace is unknown on this platform; the spool still reports a
// write failure (for example a full disk) as a clear error.
func availableBackupSpace(string) (int64, error) { return -1, nil }
