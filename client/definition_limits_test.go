// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

// Every limit that the definition of a symbol is read under, by its name in Limits, with
// the types that have exactly as much as it allows and one more: how many there are, the
// bytes of their answers, and the memory that they are counted to take. A limit that
// reading a definition comes to use and that is not here fails the test.
func TestEveryLimitOfADefinitionAtItAndOneOver(t *testing.T) {
	t.Parallel()
	// Types that each name the next one, and the last one an INT.
	chain := func(names []string, comment func(i int) string) []adscodec.DataType {
		list := make([]adscodec.DataType, len(names))
		for i, name := range names {
			list[i] = adscodec.DataType{Name: name, Type: "INT", Size: 2}
			if i+1 < len(names) {
				list[i].Type = names[i+1]
			}
			if comment != nil {
				list[i].Comment = comment(i)
			}
		}
		return list
	}
	numbered := func(n int) []string {
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprintf("T_%d", i)
		}
		return names
	}
	// What a definition counts for an entry: see define.
	cost := func(list ...adscodec.DataType) (n int) {
		for _, e := range list {
			n += definitionEntry + len(e.Name) + meaning(e).Memory()
		}
		return n
	}
	// A chain that is counted to take exactly n bytes of memory: as many types as have
	// room, and longer names for three of the last ones, which fill the rest. What a
	// longer name adds is not its letters alone, since the room of a text is rounded
	// up, and it differs with the size of an address: it is worked out for each of
	// the three, which are not next to each other and so add independently.
	ofMemory := func(t *testing.T, n int) []adscodec.DataType {
		names := numbered(n / cost(chain([]string{"T_10000", "T_10001"}, nil)[0]))
		for all := cost(chain(names, nil)...); ; {
			// One more: the one that was last names it now, and it is the last.
			more := numbered(len(names) + 1)
			end := len(names) - 1
			all += cost(chain(more[end:], nil)...) - cost(chain(names[end:], nil)...)
			if all > n {
				break
			}
			names = more
		}
		const longest = 200
		// With one type fewer when the rest is too little for a longer name.
		for _, names := range [][]string{names, numbered(len(names) - 1)} {
			last := len(names) - 1
			rest := n - cost(chain(names, nil)...)
			added := func(at, letters int) int { // to that one, and to the one before that names it
				near := slices.Clone(names[at-1 : min(at+2, len(names))])
				before := cost(chain(near, nil)[:2]...)
				near[1] += strings.Repeat("A", letters)
				return cost(chain(near, nil)[:2]...) - before
			}
			var adds [3][longest]int
			third := map[int]int{}
			for letters := range longest {
				for i := range adds {
					adds[i][letters] = added(last-2*i, letters)
				}
				if _, known := third[adds[2][letters]]; !known {
					third[adds[2][letters]] = letters
				}
			}
			for a, first := range adds[0] {
				for b, second := range adds[1] {
					if c, ok := third[rest-first-second]; ok {
						for i, letters := range []int{a, b, c} {
							names[last-2*i] += strings.Repeat("A", letters)
						}
						if got := cost(chain(names, nil)...); got != n {
							t.Fatalf("types that are counted as %d bytes, and %d were meant", got, n)
						}
						return chain(names, nil)
					}
				}
			}
		}
		t.Fatalf("no types that take %d bytes", n)
		return nil
	}
	// A chain whose answers have exactly n bytes together, most of them a comment, of
	// which a definition keeps nothing.
	ofBytes := func(t *testing.T, n int) []adscodec.DataType {
		const each = 30_000
		list := chain(numbered(n/each), func(int) string { return strings.Repeat("c", each-100) })
		size := 0
		for _, e := range list {
			b, err := e.Append(nil)
			if err != nil {
				t.Fatal(err)
			}
			size += len(b)
		}
		last := &list[len(list)-1]
		last.Comment += strings.Repeat("c", n-size)
		return list
	}

	limits := map[string][]boundary{
		// A definition comes to this limit only when it is below what TypeMemory has
		// room for: 15,143 types by default, and 1,000,000 are allowed.
		"Types": {
			{of: "types of a symbol, of 1,000 that are allowed", limit: 1000, with: func(t *testing.T, n int) error {
				return definedUnder(t, Limits{Types: 1000}, chain(numbered(n), nil), 0)
			}},
		},
		"FrameData": {
			{of: "bytes of the answers with the types of a symbol", limit: 16 << 20, with: func(t *testing.T, n int) error {
				return definedUnder(t, Limits{}, ofBytes(t, n), n)
			}},
			{of: "bytes of the answers, of 1 MiB that are allowed", limit: 1 << 20, with: func(t *testing.T, n int) error {
				return definedUnder(t, Limits{FrameData: 1 << 20}, ofBytes(t, n), n)
			}},
		},
		"TypeMemory": {
			{of: "bytes of memory that the types of a symbol are counted to take", limit: definitionMemory, with: func(t *testing.T, n int) error {
				return definedUnder(t, Limits{}, ofMemory(t, n), 0)
			}},
			{of: "bytes of memory, of 1 MiB that are allowed", limit: 1 << 20, with: func(t *testing.T, n int) error {
				return definedUnder(t, Limits{TypeMemory: 1 << 20}, ofMemory(t, n), 0)
			}},
		},
	}

	source, err := os.ReadFile("definition.go")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range regexp.MustCompile(`\.limits\.([A-Za-z]+)`).FindAllSubmatch(source, -1) {
		names = append(names, string(m[1]))
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if known := slices.Sorted(maps.Keys(limits)); !slices.Equal(names, known) {
		t.Fatalf("a definition is read under the limits %v, and the test has %v", names, known)
	}
	for _, name := range names {
		for _, b := range limits[name] {
			if err := b.with(t, b.limit); err != nil {
				t.Errorf("%s: %d %s: %v", name, b.limit, b.of, err)
			}
			if err := b.with(t, b.limit+1); !errors.Is(err, ErrLimit) {
				t.Errorf("%s: %d %s, one more than the limit: %v", name, b.limit+1, b.of, err)
			}
		}
	}
}

// boundary is one thing that a limit counts: with gives what the client says to a device
// that has n of it. As many as the limit are taken, and one more is refused with ErrLimit.
type boundary struct {
	of    string
	limit int
	with  func(t *testing.T, n int) error
}

// definedUnder reads the definition of a symbol of the first of these types from a device
// that has them, under limits. It fails the test when the answers do not have so many
// bytes together, if that is not 0, or when not every type was asked for once.
func definedUnder(t *testing.T, limits Limits, types []adscodec.DataType, size int) (err error) {
	t.Helper()
	answers := make(map[string][]byte, len(types))
	for _, e := range types {
		b, err := e.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		answers[e.Name] = counted(b...)
	}
	asked, sent := 0, 0
	run(t, []Option{WithLimits(limits)}, func(t *testing.T, c *Client, d *device) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				h, err := d.Next()
				if err != nil {
					return
				}
				b, _ := d.Body()
				reply := codeOnly(adscodec.CodeSymbolNotFound)
				if r, err := adscodec.ParseReadRequest(b); h.Command == adscodec.CmdRead && err == nil && r.Group == adscodec.GroupSymbolVersion {
					reply = counted(1)
				}
				if r, err := adscodec.ParseReadWriteRequest(b); h.Command == adscodec.CmdReadWrite && err == nil && r.Group == adscodec.GroupTypeByName {
					name, _, _ := bytes.Cut(r.Data, []byte{0})
					if answer := answers[string(name)]; answer != nil {
						reply, asked, sent = answer, asked+1, sent+len(answer)-8 // without the result and the length
					}
				}
				d.send(answerTo(h), reply)
			}
		}()
		_, err = c.Device(plcAddr).define(t.Context(), adscodec.Symbol{Name: "Main.x", Type: types[0].Name, DataType: bigType, Size: 2})
		_ = c.Close()
		<-done
	})
	if size != 0 && sent != size && err == nil || err == nil && asked != len(types) {
		t.Fatalf("%d answers with %d bytes for %d types, want %d bytes", asked, sent, len(types), size)
	}
	return err
}
