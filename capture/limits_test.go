// SPDX-License-Identifier: MIT

package capture

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/capture"
	"github.com/otfabric/go-ads/internal/measure"
)

// errMore is what an input has that is over a limit which refuses nothing: what is over
// it is dropped, left out or put elsewhere, and counted.
var errMore = errors.New("more than is kept")

// nothing is a file of zeros, of any size.
type nothing struct{}

func (nothing) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// Every limit of the package, by its name in the source, with the inputs that have
// exactly as many as it allows and one more. The numbers have 64 bits, also where an
// int has 32: a file has room for more interfaces than that. A limit that is added to
// the package and not here fails the test.
func TestEveryLimitAtItAndOneOver(t *testing.T) {
	t.Parallel()
	type boundary struct {
		of      string
		limit   int64
		with    func(t *testing.T, n int64) error
		refused error
	}
	header := ams.Header{Target: ams.Addr{Port: 851}, Source: ams.Addr{Port: 30000}, Command: adscodec.CmdWrite, StateFlags: adscodec.FlagCommand}
	// A frame of n bytes, from its AMS header on.
	frameOf := func(n int, invoke uint32) []byte {
		h := header
		h.InvokeID, h.Length = invoke, uint32(n-ams.HeaderLen)
		return append(h.Append(nil), make([]byte, n-ams.HeaderLen)...)
	}
	// What a recorder of a size drops of frames that count for n bytes together, each
	// with what a frame costs besides its bytes: small ones, and one that has the rest.
	recorded := func(size int) func(*testing.T, int64) error {
		return func(t *testing.T, n int64) error {
			r := NewRecorder(size)
			tap := r.Connection("TCP")
			const small = ams.HeaderLen + frameCost
			left, invoke := int(n), uint32(0)
			for ; left >= 2*small+1; left -= small {
				invoke++
				tap.Record(true, frameOf(ams.HeaderLen, invoke))
			}
			tap.Record(true, frameOf(left-frameCost, invoke+1))
			if r.recent.size+r.opening.size+r.dropped*small != int(n) {
				t.Errorf("%d bytes are counted, and %d frames dropped, of %d bytes", r.recent.size+r.opening.size, r.dropped, n)
			}
			if r.dropped != 0 {
				return errMore
			}
			return nil
		}
	}
	limits := map[string][]boundary{
		"DefaultRecorder": {
			{of: "bytes that the frames of a recorder count for, by default", limit: DefaultRecorder, refused: errMore, with: recorded(0)},
		},
		"MaxRecorder": {
			{of: "bytes that the frames of the largest recorder count for", limit: MaxRecorder, refused: errMore, with: recorded(MaxRecorder)},
			{of: "bytes of a recorder that was asked to be larger", limit: MaxRecorder, refused: errMore, with: recorded(math.MaxInt)},
		},
		"MaxFile": {
			{of: "bytes of a file", limit: MaxFile, refused: capture.ErrFormat, with: func(t *testing.T, n int64) error {
				// A file as a recorder writes it, and a block that it ignores behind it.
				r := NewRecorder(0)
				r.Connection("TCP").Record(true, frameOf(ams.HeaderLen, 1))
				var b bytes.Buffer
				if _, err := r.WriteTo(&b); err != nil {
					t.Fatal(err)
				}
				rest := n - int64(b.Len())
				size := le.AppendUint32(nil, uint32(rest-rest%4))
				b.Write(append(le.AppendUint32(nil, 0x40000BAD), size...))
				got, err := Read(io.MultiReader(&b, io.LimitReader(nothing{}, rest-rest%4-12), bytes.NewReader(size), io.LimitReader(nothing{}, rest%4)))
				if err == nil && len(got.Exchanges) != 1 {
					t.Errorf("%d exchanges", len(got.Exchanges))
				}
				if err != nil && n > MaxFile && !strings.Contains(err.Error(), "more than") { // and not for what is in it
					t.Error(err)
				}
				return err
			}},
		},
		"MaxItems": {
			{of: "parts of sum commands of a recording", limit: MaxItems, refused: errMore, with: func(t *testing.T, n int64) error {
				const each = 500
				var p tape
				var whole []byte
				for range each {
					whole = adscodec.ReadRequest{Group: 0x4020, Length: 1}.Append(whole)
				}
				for left := int(n); left > 0; left -= min(left, each) {
					parts := min(left, each)
					q, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupSumRead, Offset: uint32(parts), ReadLength: uint32(5 * parts), Data: whole[:12*parts]}.Append(nil)
					p.request(adscodec.CmdReadWrite, q)
				}
				r, kept := p.read(MaxItems), 0
				for _, e := range r.Exchanges {
					kept += len(e.Items)
				}
				if kept+r.Quality.LeftOut != int(n) {
					t.Errorf("%d parts kept and %d left out, of %d", kept, r.Quality.LeftOut, n)
				}
				if r.Quality.LeftOut != 0 {
					return errMore
				}
				return nil
			}},
		},
		"maxInterfaces": {
			// No test has 2^32 transports: what gives the number of the next one is
			// asked for the last of so many.
			{of: "interfaces of a file", limit: maxInterfaces, refused: errMore, with: func(t *testing.T, n int64) error {
				if got, err := number(uint64(n-1), maxInterfaces); err != nil {
					return errMore
				} else if uint64(got) != uint64(n-1) {
					t.Errorf("the interface %d has the number %d", n-1, got)
				}
				return nil
			}},
		},
		"maxSegment": {
			{of: "bytes of a frame in one packet of a file", limit: maxSegment, refused: errMore, with: func(t *testing.T, n int64) error {
				r := NewRecorder(0)
				r.Connection("TCP").Record(true, frameOf(int(n)-6, 1)) // with the six bytes in front of a frame
				var b bytes.Buffer
				if _, err := r.WriteTo(&b); err != nil {
					t.Fatal(err)
				}
				f, err := capture.Read(&b)
				if err != nil || len(f.Messages) != 1 || len(f.Messages[0].Data) != int(n) {
					t.Fatal(err, len(f.Messages))
				}
				if f.Packets != 1 {
					return errMore
				}
				return nil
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
