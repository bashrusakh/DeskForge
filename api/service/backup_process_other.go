//go:build !unix

package service

import "os/exec"

// configureBackupProcess keeps exec's default cancellation on platforms
// without process groups: the child itself is killed.
func configureBackupProcess(*exec.Cmd) {}
