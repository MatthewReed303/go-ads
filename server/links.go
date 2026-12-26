// SPDX-License-Identifier: MIT

//go:build !windows

package server

import (
	"os"
	"syscall"
)

// links returns how many names a file has.
func links(_ *os.Root, _ string, info os.FileInfo) (uint64, error) {
	return uint64(info.Sys().(*syscall.Stat_t).Nlink), nil
}
