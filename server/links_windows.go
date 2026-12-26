// SPDX-License-Identifier: MIT

package server

import (
	"os"
	"syscall"
)

// links returns how many names a file has.
func links(root *os.Root, name string, _ os.FileInfo) (uint64, error) {
	f, err := root.Open(name)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	var info syscall.ByHandleFileInformation
	err = syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info)
	return uint64(info.NumberOfLinks), err
}
