// SPDX-License-Identifier: MIT

package interop

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Own is the adapter with OT Fabric's own stack, the image ads-interop-otfabric. It
// is no reference and has no pinned digest: its image comes from
// ADS_INTEROP_OTFABRIC_IMAGE only. A test with this module on one side and that image
// on the other compares the stack with itself, which is internal evidence.
const Own = "otfabric"

// AdaptersVariable names the adapters of a run, separated by commas, in place of the
// lists of a suite.
const AdaptersVariable = "ADS_INTEROP_ADAPTERS"

// Selection is what [AdaptersVariable] selects. The zero value selects what a suite
// lists itself.
type Selection struct{ names []string }

// ParseSelection reads the value of [AdaptersVariable]. Every name has to be one of
// known, or [Own]. An empty value selects nothing else than the suite does.
func ParseSelection(value string, known []string) (Selection, error) {
	var s Selection
	if strings.TrimSpace(value) == "" {
		return s, nil
	}
	for name := range strings.SplitSeq(value, ",") {
		name = strings.TrimSpace(name)
		switch {
		case name != Own && !slices.Contains(known, name):
			return Selection{}, fmt.Errorf("%s: no adapter %q, only %s and %s", AdaptersVariable, name, strings.Join(known, ", "), Own)
		case slices.Contains(s.names, name):
			return Selection{}, fmt.Errorf("%s: %q twice", AdaptersVariable, name)
		}
		s.names = append(s.names, name)
	}
	return s, nil
}

// Set reports whether the variable had a list.
func (s Selection) Set() bool { return len(s.names) > 0 }

// String is the list, for the reason of a skipped test.
func (s Selection) String() string { return strings.Join(s.names, ",") }

// Has reports whether an adapter takes part.
func (s Selection) Has(adapter string) bool { return !s.Set() || slices.Contains(s.names, adapter) }

// List returns the adapters of a list of a suite: the list itself, or the selection in
// its place.
func (s Selection) List(listed []string) []string {
	if !s.Set() {
		return slices.Clone(listed)
	}
	return slices.Clone(s.names)
}

// Of returns those of a list for one test that take part. With own, [Own] is one of
// them when it is selected.
func (s Selection) Of(listed []string, own bool) []string {
	out := slices.DeleteFunc(slices.Clone(listed), func(a string) bool { return !s.Has(a) })
	if own && s.Set() && s.Has(Own) && !slices.Contains(out, Own) {
		out = append(out, Own)
	}
	return out
}

// Server returns the adapter that serves where a test names one. When that is the
// stand, the server that most tests use, and it is not selected, [Own] takes its place
// if it is selected. Otherwise the reason says why the test cannot run.
func (s Selection) Server(adapter, stand string) (use, reason string) {
	switch {
	case s.Has(adapter):
		return adapter, ""
	case adapter == stand && s.Has(Own):
		return Own, ""
	}
	return "", s.without(adapter)
}

// Client is the same for the client of a test, which nothing stands in for.
func (s Selection) Client(adapter string) (reason string) {
	if s.Has(adapter) {
		return ""
	}
	return s.without(adapter)
}

func (s Selection) without(adapter string) string {
	return fmt.Sprintf("needs the adapter %s, and %s is %s", adapter, AdaptersVariable, s)
}

// Any returns an image for what every adapter has, such as print-fixture: that of
// the preferred adapter when it takes part, and else of the first that does.
func (s Selection) Any(preferred string) string {
	if s.Has(preferred) {
		return preferred
	}
	return s.names[0]
}

// ImageVariable names the variable with another image for an adapter.
func ImageVariable(adapter string) string {
	return "ADS_INTEROP_" + strings.ToUpper(strings.ReplaceAll(adapter, "-", "_")) + "_IMAGE"
}

// ErrNoImage says that an adapter has no image.
var ErrNoImage = errors.New("no image")

// Image returns the image of an adapter: what its variable names, and else the pinned
// one. [Own] has no pinned one.
func Image(adapter string, pinned map[string]string, getenv func(string) string) (string, error) {
	if v := getenv(ImageVariable(adapter)); v != "" {
		return v, nil
	}
	if v := pinned[adapter]; v != "" && adapter != Own {
		return v, nil
	}
	return "", fmt.Errorf("%w for the adapter %s: set %s", ErrNoImage, adapter, ImageVariable(adapter))
}
