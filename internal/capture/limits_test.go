// SPDX-License-Identifier: MIT

package capture_test

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/internal/capture"
	"github.com/otfabric/go-ads/internal/measure"
)

// errMore is what an input has that is over a limit which refuses nothing: the rest of
// it is counted, and not kept.
var errMore = errors.New("more than is kept")

// Every limit of the package, by its name in the source, with the inputs that have
// exactly as many as it allows and one more. A limit that is added to the package and
// not here fails the test.
func TestEveryLimitAtItAndOneOver(t *testing.T) {
	t.Parallel()
	type boundary struct {
		of      string
		limit   int
		with    func(t *testing.T, n int) error
		refused error
	}
	limits := map[string][]boundary{
		"MaxFile": {
			{of: "bytes of a file", limit: capture.MaxFile, refused: capture.ErrFormat, with: func(t *testing.T, n int) error {
				// One packet with all that follows the two headers, which is no IP.
				head := file()
				data := n - len(head) - 16
				head = le.AppendUint32(le.AppendUint32(le.AppendUint32(le.AppendUint32(head, 1000), 1), uint32(data)), uint32(data))
				f, err := capture.Read(io.MultiReader(bytes.NewReader(head), io.LimitReader(zeros{}, int64(data))))
				if err == nil && f.Packets != 1 {
					t.Errorf("%d packets", f.Packets)
				}
				return err
			}},
		},
		// No file of MaxFile bytes has so many messages with an AMS header: the limit is
		// what such a file has room for. So it is set to 100 here, as the tests of what
		// is done at it do.
		"maxMessages": {
			{of: "messages of the TCP connections of a file, of 100 that are kept", limit: 100, refused: errMore, with: func(t *testing.T, n int) error {
				defer capture.SetMaxMessages(100)()
				f := read(t, file(up(6, 0, strings.Repeat(with(""), n))))
				if len(f.Messages) != min(n, 100) {
					t.Errorf("%d messages of %d", len(f.Messages), n)
				}
				if f.Incomplete != 0 || f.Rest != 0 {
					return errMore
				}
				return nil
			}},
		},
		"maxReference": {
			{of: "bytes of the results of a decoder", limit: capture.MaxReference, refused: capture.ErrFormat, with: func(t *testing.T, n int) error {
				// One result, and white space behind it.
				const one = `{"frame":1}` + "\n"
				dir := t.TempDir()
				out, err := os.Create(filepath.Join(dir, capture.ReferenceName("x.pcap", capture.Tshark)))
				if err != nil {
					t.Fatal(err)
				}
				z := gzip.NewWriter(out)
				_, err = io.Copy(z, io.MultiReader(strings.NewReader(one), io.LimitReader(spaces{}, int64(n-len(one)))))
				if err := errors.Join(err, z.Close(), out.Close()); err != nil {
					t.Fatal(err)
				}
				all, err := capture.References(dir, "x.pcap", capture.Tshark)
				if err == nil && len(all) != 1 {
					t.Errorf("%d results", len(all))
				}
				return err
			}},
		},
	}
	names, err := measure.Limits(".")
	if err != nil {
		t.Fatal(err)
	}
	if known := slices.Sorted(maps.Keys(limits)); !slices.Equal(names, known) {
		t.Fatalf("the package has the limits %v, and the test has %v", names, known)
	}
	for _, name := range names {
		for _, b := range limits[name] {
			if err := b.with(t, b.limit); err != nil {
				t.Errorf("%s: %d %s: %v", name, b.limit, b.of, err)
			}
			if err := b.with(t, b.limit+1); !errors.Is(err, b.refused) {
				t.Errorf("%s: %d %s, one more than the limit: %v", name, b.limit+1, b.of, err)
			}
		}
	}
}

// spaces is a text of blanks, of any size.
type spaces struct{}

func (spaces) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}
