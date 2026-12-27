// SPDX-License-Identifier: MIT

package capture_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/capture"
)

// tables counts what the symbol and type tables of the PLCs have.
type tables struct {
	symbols, types, members, attributes int
	// The size of a symbol is that of its type.
	sized int
	// Entries that go-ads writes in the same bytes, with the same bytes but for
	// zeros up to a multiple of 8, and in another way: go-ads numbers the members
	// of a type, as newer versions of TwinCAT do, and it does not keep the
	// attribute TcImplements, which some types have behind the last one that they
	// count.
	same, padded, other int
	masked              int // types with a copy mask
}

// TestTables decodes the tables of symbols and types that PLCs sent.
func TestTables(t *testing.T) {
	m, err := capture.Load(corpus)
	if err != nil {
		t.Fatal(err)
	}
	checkTables(t, corpus, m, tables{symbols: 28, types: 65, members: 90, attributes: 46, sized: 28, same: 19, padded: 72, other: 2})
}

func copyMask(t adscodec.DataType) []byte {
	mask := make([]byte, t.Size)
	for _, m := range t.Members {
		copy(mask[m.Offset:], bytes.Repeat([]byte{0xFF}, int(m.Size)))
	}
	return mask
}

func checkTables(t *testing.T, dir string, m capture.Manifest, want tables) {
	t.Helper()
	var n tables
	for _, c := range m.Captures {
		f, err := capture.Open(filepath.Join(dir, c.File))
		if err != nil {
			t.Fatal(err)
		}
		all, _ := f.Exchanges()
		var info adscodec.UploadInfo
		var types map[string]adscodec.DataType
		for _, x := range all {
			const uploadInfo = 24 // newer devices have more
			if x.Request == nil || x.Response == nil || x.Request.Data[22] != byte(adscodec.CmdRead) || len(x.Response.Data) < capture.HeaderLen+8+uploadInfo {
				continue
			}
			data := x.Response.Data[capture.HeaderLen+8:]
			fail := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatalf("%s: frame %d: %v", c.File, x.Response.Frame, err)
				}
			}
			switch binary.LittleEndian.Uint32(x.Request.Data[capture.HeaderLen:]) {
			case adscodec.GroupUploadInfo2:
				info, err = adscodec.ParseUploadInfo(data)
				fail(err)
			case adscodec.GroupTypeUpload:
				list, err := adscodec.ParseDataTypes(data, info.Types)
				fail(err)
				if len(data) != int(info.TypeBytes) {
					t.Errorf("%s: %d bytes of types, want %d", c.File, len(data), info.TypeBytes)
				}
				_, err = adscodec.NewTypes(list, adscodec.TypeLimits{})
				fail(err)
				types = map[string]adscodec.DataType{}
				n.types += len(list)
				for _, one := range list {
					types[one.Name] = one
					n.members += len(one.Members)
					n.attributes += len(one.Attributes)
					if one.Flags&adscodec.TypeFlagCopyMask != 0 {
						// A DataType does not keep the mask, so it is not encoded. The mask has
						// a byte for each of the type, 0 where no member is.
						if _, err := one.Append(nil); !errors.Is(err, adscodec.ErrUnsupportedType) {
							t.Errorf("%s: type %s: %v", c.File, one.Name, err)
						}
						entry := data[:binary.LittleEndian.Uint32(data)]
						data = data[len(entry):]
						if mask := copyMask(one); !bytes.Contains(entry, mask) {
							t.Errorf("%s: type %s: no mask %x", c.File, one.Name, mask)
						}
						n.masked++
						continue
					}
					b, err := one.Append(nil)
					fail(err)
					again, _, err := adscodec.ParseDataType(b)
					fail(err)
					if !reflect.DeepEqual(again, one) {
						t.Errorf("%s: type %s: %+v, want %+v", c.File, one.Name, again, one)
					}
					others := n.other
					entry := data
					data = n.compare(b, data)
					if entry = entry[:len(entry)-len(data)]; n.other > others && len(one.Members) == 0 && !bytes.Contains(entry, []byte("TcImplements\x00")) {
						t.Errorf("%s: type %s: encoded again it is\n%x, want\n%x", c.File, one.Name, b, entry)
					}
				}
			case adscodec.GroupSymbolUpload:
				list, err := adscodec.ParseSymbols(data, info.Symbols)
				fail(err)
				if len(data) != int(info.SymbolBytes) {
					t.Errorf("%s: %d bytes of symbols, want %d", c.File, len(data), info.SymbolBytes)
				}
				n.symbols += len(list)
				for _, one := range list {
					n.attributes += len(one.Attributes)
					size, err := adscodec.SizeOf(one.Type)
					if typ, ok := types[one.Type]; ok {
						size, err = int(typ.Size), nil
					}
					if strings.HasPrefix(one.Type, "POINTER TO ") && err != nil {
						// A PLC lists no entry for some of them. They are not in sized.
					} else if err != nil || int(one.Size) != size && one.Flags&adscodec.SymbolFlagBitValue == 0 {
						t.Errorf("%s: symbol of type %s has %d bytes, the type %d, %v", c.File, one.Type, one.Size, size, err)
					} else {
						n.sized++
					}
					b, err := one.Append(nil)
					fail(err)
					again, _, err := adscodec.ParseSymbol(b)
					fail(err)
					if !reflect.DeepEqual(again, one) {
						t.Errorf("%s: symbol: %+v, want %+v", c.File, again, one)
					}
					data = n.compare(b, data)
				}
			}
		}
	}
	if n != want {
		t.Errorf("%+v, want %+v", n, want)
	}
}

// compare compares an entry with the first one of the recorded table, and
// returns the rest of the table.
func (n *tables) compare(b, table []byte) []byte {
	size := binary.LittleEndian.Uint32(table)
	entry := table[:size]
	switch {
	case bytes.Equal(b, entry):
		n.same++
	case len(b) < len(entry) && len(entry)%8 == 0 && len(entry)-len(b) < 8 && bytes.Equal(append(b[4:len(b):len(b)], make([]byte, len(entry)-len(b))...), entry[4:]):
		n.padded++
	default:
		n.other++
	}
	return table[size:]
}
