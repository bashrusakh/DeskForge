//go:build unix

package service

import "syscall"

// availableBackupSpace reports the bytes available to this process in dir.
func availableBackupSpace(dir string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil
}
