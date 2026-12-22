//go:build !unix

package service

// availableBackupSpace is unknown on this platform; the export still reports a
// write failure (for example a full disk) as a clear error.
func availableBackupSpace(string) (int64, error) { return -1, nil }
