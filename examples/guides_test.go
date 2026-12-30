// SPDX-License-Identifier: MIT

package examples

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/twin"
)

var quote = regexp.MustCompile("(?s)(?:<!-- ([^\n]*) -->\n)?```(go|json)\n(.*?)```\n")

// The code in the guides is that of a file that is compiled and tested, which the comment
// in front of it names.
func TestGuides(t *testing.T) {
	guides, err := filepath.Glob("../docs/guides/*.md")
	if err != nil || len(guides) != 3 {
		t.Fatal(guides, err)
	}
	for _, g := range guides {
		b, err := os.ReadFile(g) //nolint:gosec // a file of this repository
		if err != nil {
			t.Fatal(err)
		}
		quotes := quote.FindAllStringSubmatch(string(b), -1)
		if len(quotes) == 0 {
			t.Errorf("%s has no code", g)
		}
		for _, q := range quotes {
			source, err := os.ReadFile(filepath.Join("..", filepath.FromSlash(q[1]))) //nolint:gosec // as above
			if q[1] == "" || err != nil {
				t.Errorf("%s: code of no file, %v:\n%s", g, err, q[3])
			} else if !strings.Contains(string(source), q[3]) {
				t.Errorf("%s: this is not in %s:\n%s", g, q[1], q[3])
			}
		}
	}
}

// The shortest scenario that a guide names.
func TestEmptyScenario(t *testing.T) {
	if _, err := twin.ParseScenario([]byte(`{"version": 1}`), twin.ScenarioLimits{}); err != nil {
		t.Error(err)
	}
}
