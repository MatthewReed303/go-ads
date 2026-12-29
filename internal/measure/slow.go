// SPDX-License-Identifier: MIT

package measure

import "testing"

// Slow tells whether the tests run with the race detector or count their coverage. Both
// make the reading of a file take many times as long: a test of the largest files takes
// smaller ones then, with the same bounds, and make test-large runs the largest.
func Slow() bool { return Race || testing.CoverMode() != "" }
