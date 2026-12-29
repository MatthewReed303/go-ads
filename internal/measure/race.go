// SPDX-License-Identifier: MIT

//go:build race

package measure

// Race tells whether the tests run with the race detector, where reading a file takes
// many times as long: a test of the largest files that a limit allows takes smaller
// ones then, with the same bounds, and the largest run without it.
const Race = true
