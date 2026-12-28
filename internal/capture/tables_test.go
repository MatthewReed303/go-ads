// SPDX-License-Identifier: MIT

package capture_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/capture"
)

// tables counts what the symbol and type tables of the PLCs have.
type tables struct {
	symbols, types, members, attributes int
	// Symbols whose declared size is that of their type. This compares the
	// descriptions, and converts no value. The others are pointers to types that
	// the PLC does not list.
	sized int
	// What go-ads makes of an entry when it encodes it again: the same bytes, the
	// same but for the zeros up to a multiple of 8 at the end, or something else,
	// which is in differences.tsv, entry by entry. An entry with a copy mask is not
	// encoded: go-ads does not keep the mask.
	same, padded, other, masked int
}

// TestTables decodes the tables of symbols and types that PLCs sent.
func TestTables(t *testing.T) {
	m, err := capture.Load(corpus)
	if err != nil {
		t.Fatal(err)
	}
	checkTables(t, corpus, m, tables{symbols: 28, types: 65, members: 90, attributes: 46, sized: 28, same: 19, padded: 72, other: 2})
}

// copyMask is what the mask of a type has to be: 0xFF for each byte of a member.
func copyMask(t adscodec.DataType) []byte {
	mask := make([]byte, t.Size)
	for _, m := range t.Members {
		copy(mask[m.Offset:], bytes.Repeat([]byte{0xFF}, int(m.Size)))
	}
	return mask
}

// place is a field of an entry of a type table.
type place struct {
	reason     string // why go-ads can write something else there; "" for never
	name       string
	start, end int
}

// layout names every byte of an entry up to the end of what it counts. It reads
// the bytes itself, and does not use the codec.
type layout struct {
	t      *testing.T
	b      []byte
	at     int
	places []place
	mask   []byte // nil without one
}

func (l *layout) take(n int, reason, name string) []byte {
	l.t.Helper()
	if n < 0 || l.at+n > len(l.b) {
		l.t.Fatalf("%s: %d bytes at %d of %d", name, n, l.at, len(l.b))
	}
	l.places = append(l.places, place{reason, name, l.at, l.at + n})
	l.at += n
	return l.b[l.at-n : l.at]
}

func (l *layout) u16(name string) int { return int(binary.LittleEndian.Uint16(l.take(2, "", name))) }
func (l *layout) u32(name string) uint32 {
	return binary.LittleEndian.Uint32(l.take(4, "", name))
}

func (l *layout) attributes(name string) {
	for range l.u16(name + "count of attributes") {
		l.attribute(name)
	}
}

func (l *layout) attribute(name string) {
	n := l.take(2, "", name+"attribute")
	l.take(int(n[0])+int(n[1])+2, "", name+"attribute")
}

// The reasons in differences.tsv.
const (
	memberNumber = "member-number" // 0 for each member, where go-ads writes the number of it
	propertyData = "property"      // values of a property that go-ads does not keep
	methodData   = "method"        // the reserved bytes and the GUID of a method or a parameter
	uncounted    = "uncounted"     // attributes behind the last one that the entry counts
	maskReason   = "copy-mask"     // not encoded
)

func (l *layout) entry(prefix string, member bool) {
	const property, guid, mask, methods, attributes, enum, parameterAttributes = 1 << 6, 1 << 7, 1 << 9, 1 << 11, 1 << 12, 1 << 13, 1 << 6
	start := l.at
	l.take(8, "", prefix+"length and version")
	flags := binary.LittleEndian.Uint32(l.b[start+28:])
	reason := ""
	switch {
	case member && flags&property != 0:
		reason = propertyData
	case member:
		reason = memberNumber
	}
	l.take(4, reason, prefix+"bytes 8-11")
	if reason != propertyData {
		reason = ""
	}
	l.take(4, reason, prefix+"bytes 12-15")
	size := l.u32(prefix + "size")
	l.take(12, "", prefix+"offset, data type and flags")
	texts := l.u16(prefix+"name") + l.u16(prefix+"type") + l.u16(prefix+"comment") + 3
	dimensions, members := l.u16(prefix+"dimensions"), l.u16(prefix+"members")
	l.take(texts, "", prefix+"texts")
	l.take(8*dimensions, "", prefix+"dimensions")
	for i := range members {
		l.entry(fmt.Sprintf("%smember %d ", prefix, i), true)
	}
	if flags&guid != 0 {
		l.take(16, "", prefix+"GUID")
	}
	if flags&mask != 0 {
		l.mask = l.take(int(size), maskReason, prefix+"copy mask")
	}
	if flags&methods != 0 {
		for i := range l.u16(prefix + "count of methods") {
			name := fmt.Sprintf("%smethod %d ", prefix, i)
			l.take(20, "", name+"head")
			l.take(20, methodData, name+"bytes 20-39")
			l.take(8, "", name+"data type and flags")
			texts := l.u16(name+"name") + l.u16(name+"type") + l.u16(name+"comment") + 3
			parameters := l.u16(name + "parameters")
			l.take(texts, "", name+"texts")
			for i := range parameters {
				name := fmt.Sprintf("%sparameter %d ", name, i)
				l.take(16, "", name+"head")
				flags := l.u32(name + "flags")
				l.take(20, methodData, name+"bytes 20-39")
				l.take(2, "", name+"length")
				l.take(l.u16(name+"name")+l.u16(name+"type")+l.u16(name+"comment")+3, "", name+"texts")
				if flags&parameterAttributes != 0 {
					l.attributes(name)
				}
			}
		}
	}
	if flags&attributes != 0 {
		l.attributes(prefix)
	}
	if flags&enum != 0 {
		for range l.u16(prefix + "count of names") {
			l.take(int(l.take(1, "", prefix+"name of a value")[0])+1+int(size), "", prefix+"name of a value")
		}
	}
	if member {
		if n := int(binary.LittleEndian.Uint32(l.b[start:])); l.at != start+n {
			l.t.Fatalf("%sends at %d, want %d", prefix, l.at-start, n)
		}
	}
}

// layoutOf returns the layout of an entry, and what is behind the last thing that
// it counts.
func layoutOf(t *testing.T, entry []byte) (*layout, []byte) {
	t.Helper()
	l := &layout{t: t, b: entry}
	l.entry("", false)
	return l, entry[l.at:]
}

// differences lists the fields in which b, from go-ads, is not the recorded
// entry, as "reason: fields" in the order of the entry. Anything without a known
// reason is an error.
func differences(t *testing.T, b, entry []byte) string {
	t.Helper()
	l, tail := layoutOf(t, entry)
	if len(b) < l.at {
		t.Fatalf("encoded again it has %d bytes, want %d or more", len(b), l.at)
	}
	var reasons []string
	fields := map[string][]string{}
	add := func(reason, name string) {
		all := fields[reason]
		if all == nil {
			reasons = append(reasons, reason)
		}
		// Members that follow each other are "members 1 to 5".
		var from, to, n int
		if _, err := fmt.Sscanf(name, "member %d bytes 8-11", &n); err == nil && reason == memberNumber {
			if len(all) > 0 {
				if _, err := fmt.Sscanf(all[len(all)-1], "members %d to %d", &from, &to); err == nil && n == to+1 {
					all[len(all)-1] = fmt.Sprintf("members %d to %d", from, n)
					return
				}
			}
			name = fmt.Sprintf("members %d to %d", n, n)
		}
		fields[reason] = append(all, name)
	}
	for i, p := range l.places {
		got, want := b[p.start:p.end], entry[p.start:p.end]
		if i == 0 { // the length, which is checked with the end
			got, want = got[4:], want[4:]
		}
		if bytes.Equal(got, want) {
			continue
		}
		if p.reason == "" || p.reason == memberNumber && binary.LittleEndian.Uint32(want) != 0 {
			t.Errorf("%s is %x, want %x", p.name, got, want)
		}
		add(p.reason, p.name)
	}
	if len(b) != l.at {
		t.Errorf("%d bytes that are not in the entry: %x", len(b)-l.at, b[l.at:])
	}
	if len(bytes.Trim(tail, "\x00")) > 0 {
		rest := &layout{t: t, b: tail}
		for len(bytes.Trim(tail[rest.at:], "\x00")) > 0 {
			rest.attribute("")
			add(uncounted, "attribute")
		}
		tail = tail[rest.at:]
	}
	if len(tail) >= 8 || len(tail) > 0 && len(entry)%8 != 0 {
		t.Errorf("%d zeros at the end of %d bytes", len(tail), len(entry))
	}
	var out []string
	for _, r := range reasons {
		out = append(out, r+": "+strings.Join(fields[r], ", "))
	}
	return strings.Join(out, "; ")
}

// known reads differences.tsv: the file, the number of the table in it, the
// number of the entry, and the differences.
func known(t *testing.T, m capture.Manifest) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(corpus, "differences.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]string{}
	for line := range strings.Lines(string(b)) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(f) != 4 {
			t.Fatalf("differences.tsv: %q", line)
		}
		if slices.ContainsFunc(m.Captures, func(c capture.Capture) bool { return c.File == f[0] }) {
			all[strings.Join(f[:3], "\t")] = f[3]
		}
	}
	return all
}

func checkTables(t *testing.T, dir string, m capture.Manifest, want tables) {
	t.Helper()
	var n tables
	listed, found := known(t, m), map[string]string{}
	for _, c := range m.Captures {
		f, err := capture.Open(filepath.Join(dir, c.File))
		if err != nil {
			t.Fatal(err)
		}
		all, _ := f.Exchanges()
		var info adscodec.UploadInfo
		var types map[string]adscodec.DataType
		uploads := 0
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
				// What a PLC sent takes a fraction of the memory that the defaults allow
				// for a table of its size: about six times its bytes, where a megabyte
				// and eight times its bytes are allowed for the entries alone.
				_, err = adscodec.NewTypes(list, adscodec.TypeLimits{Memory: 7 * len(data)})
				fail(err)
				if _, err = adscodec.NewTypes(list, adscodec.TypeLimits{Memory: 3 * len(data)}); !errors.Is(err, adscodec.ErrTypeLimit) {
					t.Errorf("%s: the table takes less memory than its entries: %v", c.File, err)
				}
				types = map[string]adscodec.DataType{}
				uploads++
				n.types += len(list)
				for i, one := range list {
					types[one.Name] = one
					n.members += len(one.Members)
					n.attributes += len(one.Attributes)
					entry := data[:binary.LittleEndian.Uint32(data)]
					data = data[len(entry):]
					key := fmt.Sprintf("%s\t%d\t%d", c.File, uploads, i)
					if one.Flags&adscodec.TypeFlagCopyMask != 0 {
						if _, err := one.Append(nil); !errors.Is(err, adscodec.ErrUnsupportedType) {
							t.Errorf("%s: %v", key, err)
						}
						if l, _ := layoutOf(t, entry); !bytes.Equal(l.mask, copyMask(one)) {
							t.Errorf("%s: the mask is %x, want %x", key, l.mask, copyMask(one))
						}
						found[key] = maskReason + ": not encoded"
						n.masked++
						continue
					}
					b, err := one.Append(nil)
					fail(err)
					again, _, err := adscodec.ParseDataType(b)
					fail(err)
					if !reflect.DeepEqual(again, one) {
						t.Errorf("%s: %+v, want %+v", key, again, one)
					}
					if !n.compare(b, entry) {
						found[key] = differences(t, b, entry)
						n.other++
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
					entry := data[:binary.LittleEndian.Uint32(data)]
					data = data[len(entry):]
					if !n.compare(b, entry) {
						t.Errorf("%s: symbol: encoded again it is\n%x, want\n%x", c.File, b, entry)
					}
				}
			}
		}
	}
	if n != want {
		t.Errorf("%+v, want %+v", n, want)
	}
	for _, k := range slices.Sorted(maps.Keys(found)) {
		if listed[k] != found[k] {
			t.Errorf("differences.tsv has %q for\n%s\t%s", listed[k], k, found[k])
		}
	}
	for k := range listed {
		if found[k] == "" {
			t.Errorf("differences.tsv has %q, which is the same now", k)
		}
	}
}

// compare counts an entry that is the same as the recorded one, or shorter by the
// zeros at the end, and reports whether it is one of these.
func (n *tables) compare(b, entry []byte) bool {
	switch {
	case bytes.Equal(b, entry):
		n.same++
	case len(b) < len(entry) && len(entry)%8 == 0 && len(entry)-len(b) < 8 && bytes.Equal(append(b[4:len(b):len(b)], make([]byte, len(entry)-len(b))...), entry[4:]):
		n.padded++
	default:
		return false
	}
	return true
}
