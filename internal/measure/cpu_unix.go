// SPDX-License-Identifier: MIT

//go:build unix

package measure

import (
	"runtime"
	"syscall"
	"time"
)

// CPU returns the time that a processor worked for f: that of its thread on Linux, and
// that of the whole process elsewhere. A test that compares how the work of two inputs
// grows uses it, and not the time that passed, which has what else the machine did.
//
// A system can count this time in steps of some milliseconds, so f runs again until there
// are many of them, and the time is that of one run.
func CPU(f func()) time.Duration {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	start := used()
	for n := time.Duration(1); ; n++ {
		f()
		if took := used() - start; took >= enough {
			return took / n
		}
	}
}

const enough = 100 * time.Millisecond

func used() time.Duration {
	who := syscall.RUSAGE_SELF
	if runtime.GOOS == "linux" {
		who = 1 // RUSAGE_THREAD, which package syscall does not have
	}
	var u syscall.Rusage
	if err := syscall.Getrusage(who, &u); err != nil {
		panic(err) // the arguments are constant
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}
