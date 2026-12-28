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
	// The name of a symbol has dots too: the longest one that exists wins.
	for end := len(name) - 1; end > 0; end-- {
		if name[end] != '.' && name[end] != '[' {
			continue
		}
		if i, ok := t.byName[strings.ToLower(name[:end])]; ok {
			e, r := t.walk(t.entries[i], name[end:])
			return e, r == inside
		}
	}
	return entry{}, false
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
	list := strings.Split(indices, ",")
	if len(list) != len(typ.Dimensions) {
		return typ, "", false
	}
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
