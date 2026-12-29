// SPDX-License-Identifier: MIT

package measure

import (
	"bytes"
	"os"
	"strconv"
	"testing"
)

// Figures fails the test for each figure that the document does not have as it is
// written here: the tests work the figures out from the bounds that they assert, so
// that a document cannot say another one.
func Figures(t testing.TB, document string, figures map[string]string) {
	t.Helper()
	doc, err := os.ReadFile(document)
	if err != nil {
		t.Fatal(err)
	}
	for what, figure := range figures {
		if !bytes.Contains(doc, []byte(figure)) {
			t.Errorf("%s: %s does not have %q", what, document, figure)
		}
	}
}

// GiB writes bytes as the documents do, as 1.42 GiB.
func GiB(n int64) string { return strconv.FormatFloat(float64(n)/(1<<30), 'f', 2, 64) + " GiB" }

// MiB writes bytes as the documents do, as 286 MiB, to the nearest.
func MiB(n int64) string { return strconv.FormatInt((n+1<<19)>>20, 10) + " MiB" }

// Count writes a number as the documents do, as 15,143.
func Count(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
