// SPDX-License-Identifier: MIT

package server

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/otfabric/go-ads/adscodec"
)

// maxMemberName bounds the work for a name with many dots.
const maxMemberName = 4096

// member finds a part of a symbol by its name: "Main.motors[1].speed", or
// "Main.grid[0,2]" with two dimensions. Clients ask for parts by name; those of
// Beckhoff's .NET packages read a structure that way.
//
// A member without bytes in its structure is not found, and neither is one of several bits.
func (t *table) member(name string) (entry, bool) {
	if len(name) > maxMemberName {
		return entry{}, false
	}
	if i, end, ok := t.symbolIn(name, ".[", false); ok {
		e, r := t.walk(t.entries[i], name[end:])
		return e, r == inside
	}
	return entry{}, false
}

// symbolIn finds the symbol that a name begins with, and returns where the rest of the name
// starts: at one of the characters in seps, or at its end when the name itself may be the
// symbol. The name of a symbol has dots too: the longest one that exists wins.
func (t *table) symbolIn(name, seps string, itself bool) (i, end int, found bool) {
	i, end, found, _ = t.names.longest(name, seps, itself)
	return i, end, found
}

// MaxNameLength is the most bytes that the name of a symbol, of a type or of a member can
// have: what the 16 bits for the length of a name in an entry can say. TwinCAT has no limit
// of its own: "There is no limit to the length of an identifier."
// https://infosys.beckhoff.com/content/1033/tc3_plc_intro/2529913227.html
const MaxNameLength = math.MaxUint16

// names has the names of the symbols, in lower case and cut into pieces before each ".",
// "[" and "^": the places where a symbol can end in the name of one of its parts. So the
// symbol that a name begins with is found in one pass over the name, with one step for
// each piece of it, whatever the names of the symbols are and however long.
type names struct {
	next   map[string]*names
	symbol int
	ends   bool // a symbol has the name up to here
}

// piece returns where the piece of a name ends that begins at from.
func piece(name string, from int) int {
	for end := from + 1; end < len(name); end++ {
		if c := name[end]; c == '.' || c == '[' || c == '^' {
			return end
		}
	}
	return len(name)
}

// add notes the symbol i with a name in lower case.
func (n *names) add(key string, i int) {
	for from := 0; from < len(key); {
		end := piece(key, from)
		next := n.next[key[from:end]]
		if next == nil {
			if next = new(names); n.next == nil {
				n.next = map[string]*names{}
			}
			n.next[key[from:end]] = next
		}
		n, from = next, end
	}
	n.symbol, n.ends = i, true
}

// remove forgets a name, and reports whether nothing is left behind n.
func (n *names) remove(key string) bool {
	if key == "" {
		n.ends = false
	} else if end := piece(key, 0); n.next[key[:end]] != nil && n.next[key[:end]].remove(key[end:]) {
		delete(n.next, key[:end])
	}
	return !n.ends && len(n.next) == 0
}

// longest is symbolIn. It also returns how many pieces of the name it looked up: at most
// one for each separator in the name and one more.
func (n *names) longest(name, seps string, itself bool) (i, end int, found bool, probes int) {
	for from := 0; from < len(name); {
		to := piece(name, from)
		probes++
		if n = n.next[strings.ToLower(name[from:to])]; n == nil {
			break
		}
		from = to
		if n.ends && (to == len(name) && itself || to < len(name) && strings.IndexByte(seps, name[to]) >= 0) {
			i, end, found = n.symbol, to, true
		}
	}
	return i, end, found, probes
}

// walk follows the rest of a name from a symbol to a part of it. When there is none with a
// place in the symbol, the relation says why.
func (t *table) walk(e entry, path string) (entry, relation) {
	item := adscodec.DataType{Type: e.Type}
	e.Flags |= t.types.AddressFlags(item)
	for path != "" {
		typ, ok := t.types.Composed(item)
		if !ok {
			return entry{}, t.noParts(item)
		}
		var part adscodec.DataType
		var name string
		switch path[0] {
		case '[':
			var indices string
			if indices, path, ok = strings.Cut(path[1:], "]"); !ok {
				return entry{}, contradicts
			}
			part, name, ok = element(typ, indices)
		case '.':
			path = path[1:]
			n := strings.IndexAny(path, ".[")
			if n < 0 {
				n = len(path)
			}
			if strings.HasSuffix(path[:n], "^") {
				return entry{}, elsewhere
			}
			var r relation
			if part, r = memberOf(typ, path[:n]); r != inside {
				return entry{}, r
			}
			name, path = "."+part.Name, path[n:]
		default:
			return entry{}, contradicts
		}
		if !ok || len(e.Name)+len(name) > math.MaxUint16 {
			return entry{}, contradicts
		}
		bit, isBit := int(part.Offset%8), part.Flags&adscodec.TypeFlagBitValues != 0
		if isBit {
			part.Offset, part.Size = part.Offset/8, 1
		}
		if uint64(part.Offset)+uint64(part.Size) > uint64(e.Size) {
			return entry{}, contradicts
		}
		item = part
		e.Flags |= t.types.AddressFlags(item) // also for what is inside
		if name[0] == '.' {                   // an element has the attributes of its array
			e.Attributes = nil
		}
		e.Attributes = slices.Concat(e.Attributes, part.Attributes)
		e.Name += name
		e.Type, e.Comment, e.DataType = part.Type, part.Comment, part.DataType
		e.Offset, e.Size = e.Offset+part.Offset, part.Size
		if isBit {
			at, _ := adscodec.Address{Group: e.Group, Offset: e.Offset}.Bit(bit) // maxMemory leaves room for it
			e.Group, e.Offset = at.Group, at.Offset
			e.Flags |= adscodec.SymbolFlagBitValue
		}
	}
	return e, inside
}

// noParts says why a type has no parts.
func (t *table) noParts(item adscodec.DataType) relation {
	if t.types.AddressFlags(item) != 0 {
		return elsewhere
	}
	name := item.Type
	for range 16 { // aliases
		upper := strings.ToUpper(strings.TrimSpace(name))
		if strings.HasPrefix(upper, "POINTER TO ") || strings.HasPrefix(upper, "REFERENCE TO ") {
			return elsewhere
		}
		e, ok := t.types.Lookup(name)
		if !ok {
			break
		}
		name = e.Type
	}
	if _, err := t.types.SizeOf(name); err != nil {
		return undescribed
	}
	return contradicts
}

func memberOf(typ adscodec.DataType, name string) (adscodec.DataType, relation) {
	if len(typ.Dimensions) > 0 {
		return typ, contradicts
	}
	for _, m := range typ.Members {
		if strings.EqualFold(m.Name, name) {
			switch {
			case m.Offset == adscodec.OffsetNone, m.Flags&(adscodec.TypeFlagStatic|adscodec.TypeFlagProperty) != 0:
				return m, elsewhere
			case m.Flags&adscodec.TypeFlagBitValues != 0 && m.Size != 1:
				return m, undescribed // see LIMITATIONS.md
			case m.Size == 0:
				return m, contradicts
			}
			return m, inside
		}
	}
	return typ, contradicts
}

func element(typ adscodec.DataType, indices string) (adscodec.DataType, string, bool) {
	if strings.Count(indices, ",")+1 != len(typ.Dimensions) { // before it is split
		return typ, "", false
	}
	list := strings.Split(indices, ",")
	at, count := uint64(0), uint64(1)
	for i, d := range typ.Dimensions {
		n, err := strconv.ParseInt(list[i], 10, 32)
		if strconv.FormatInt(n, 10) != list[i] {
			return typ, "", false // such as 007 or +7
		}
		if n -= int64(d.Lower); err != nil || n < 0 || n >= int64(d.Length) {
			return typ, "", false
		}
		at, count = at*uint64(d.Length)+uint64(n), count*uint64(d.Length)
		if count > uint64(typ.Size) {
			return typ, "", false
		}
	}
	size := uint64(typ.Size) / count
	return adscodec.DataType{Type: typ.Type, DataType: typ.DataType, Offset: uint32(at * size), Size: uint32(size)}, "[" + indices + "]", true
}
