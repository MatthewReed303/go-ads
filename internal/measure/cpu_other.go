// SPDX-License-Identifier: MIT

//go:build !unix

package measure

import "time"

// CPU returns the time that passed while f ran: package syscall has nothing better here.
func CPU(f func()) time.Duration {
	start := time.Now()
	f()
	return time.Since(start)
}
