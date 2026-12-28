// SPDX-License-Identifier: MIT

package adscodec

import "testing"

func TestCommandName(t *testing.T) {
	for cmd, want := range map[uint16]string{0: "Command(0)", CmdReadDeviceInfo: "ReadDeviceInfo", CmdRead: "Read", CmdWrite: "Write", CmdReadState: "ReadState", CmdWriteControl: "WriteControl",
		CmdAddNotification: "AddNotification", CmdDeleteNotification: "DeleteNotification", CmdNotification: "Notification", CmdReadWrite: "ReadWrite", 10: "Command(10)", 0xFFFF: "Command(65535)"} {
		if got := CommandName(cmd); got != want {
			t.Errorf("%d: %q, want %q", cmd, got, want)
		}
	}
}
