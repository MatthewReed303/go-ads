// SPDX-License-Identifier: MIT

package server

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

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
//
// A piece with one piece behind it has that one in itself: most pieces of long names have
// one. Up to fewNames are in a list, and a map has them from there on: a map of two takes
// more than twice what the two pieces take themselves. See TestNameIndexMemory for what
// each takes.
type names struct {
	key    string // of only
	only   *names // the piece behind this one, while there is one
	more   *several
	symbol int
	ends   bool // a symbol has the name up to here
}

// several is the pieces behind one that has more than one behind it: few of them in a
// list, which is gone over for a key, or many in a map.
type several struct {
	few  []keyed
	many map[string]*names
}

type keyed struct {
	key   string
	piece *names
}

// fewNames is how many pieces behind one are in a list.
const fewNames = 8

// behind returns the piece with a key behind this one, or nil.
func (n *names) behind(key string) *names {
	switch {
	case n.only != nil:
		if n.key == key {
			return n.only
		}
	case n.more == nil:
	case n.more.many != nil:
		return n.more.many[key]
	default:
		for _, k := range n.more.few {
			if k.key == key {
				return k.piece
			}
		}
	}
	return nil
}

// put returns the piece with a key behind this one, which it adds when there is none.
func (n *names) put(key string) *names {
	next := n.behind(key)
	if next != nil {
		return next
	}
	next = new(names)
	switch {
	case n.only != nil:
		n.more = &several{few: []keyed{{n.key, n.only}, {key, next}}}
		n.key, n.only = "", nil
	case n.more == nil:
		n.key, n.only = key, next
	case n.more.many != nil:
		n.more.many[key] = next
	case len(n.more.few) < fewNames:
		few := make([]keyed, len(n.more.few)+1) // no room for more than it has
		few[copy(few, n.more.few)] = keyed{key, next}
		n.more.few = few
	default:
		many := make(map[string]*names, len(n.more.few)+1)
		for _, k := range n.more.few {
			many[k.key] = k.piece
		}
		many[key] = next
		n.more.few, n.more.many = nil, many
	}
	return next
}

// drop takes the piece with a key out.
func (n *names) drop(key string) {
	switch {
	case n.only != nil:
		n.key, n.only = "", nil
		return
	case n.more == nil:
		return
	case n.more.many != nil:
		delete(n.more.many, key)
	default:
		n.more.few = slices.DeleteFunc(n.more.few, func(k keyed) bool { return k.key == key })
	}
	if len(n.more.many)+len(n.more.few) == 0 {
		n.more = nil
	}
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
		n, from = n.put(key[from:end]), end
	}
	n.symbol, n.ends = i, true
}

// remove forgets a name, and reports whether nothing is left behind n.
func (n *names) remove(key string) bool {
	if key == "" {
		n.ends = false
	} else if end := piece(key, 0); n.behind(key[:end]) != nil && n.behind(key[:end]).remove(key[end:]) {
		n.drop(key[:end])
	}
	return !n.ends && n.only == nil && n.more == nil
}

// longest is symbolIn. It also returns how many pieces of the name it looked up: at most
// one for each separator in the name and one more.
func (n *names) longest(name, seps string, itself bool) (i, end int, found bool, probes int) {
	for from := 0; from < len(name); {
		to := piece(name, from)
		probes++
		if n = n.behind(strings.ToLower(name[from:to])); n == nil {
			break
		}
		from = to
		if n.ends && (to == len(name) && itself || to < len(name) && strings.IndexByte(seps, name[to]) >= 0) {
			i, end, found = n.symbol, to, true
		}
	}
	return i, end, found, probes
}

// maxSteps is how many parts one name can lead over: each member, each element and each
// pointer is one. maxPointers is how many of them can be pointers or references that the
// server follows. Structures in structures end, and a name is no deeper than its types are;
// a pointer can lead back to where the name was, so without a limit the length of a name
// alone would say how far it goes. Beckhoff documents no limit for either: these are ours.
const (
	maxSteps    = 64
	maxPointers = 16
)

// shape is what the table knows of the type of a symbol, of a member or of an element. It is
// made once for each, from the type table, so that a step along a name does not read the
// name of a type or look through the members of one again: see [table.shapeOf].
type shape struct {
	address uint32 // the flags of an address that the type gives a symbol

	// What it is made of: a structure or an array, or why it has no parts.
	made  adscodec.DataType
	parts bool
	none  relation
	inner *members // of a structure
	elem  *shape   // of an array: made when it is asked for

	// A pointer or a reference: what it points to, and the shape of that when it was asked for.
	points, reference bool
	target            string
	to                *shape

	// As what a pointer points to.
	size int
	id   uint32
	err  error
}

// members is the members of a structure by name. All members and elements of that type
// share it.
type members struct {
	byName map[string]int // by the name as fold makes it; the first of two with one name
	shapes []*shape       // of each member: made when it is asked for
}

// shapes is the shapes that a table has made. They are for the types that the table has now.
type shapes struct {
	mu     sync.Mutex
	byType map[string]*shape               // of a type by its name, as a symbol or a pointer has it
	inner  map[*adscodec.DataType]*members // by the first member of the structure in the type table
	made   int                             // how many: the only work that grows with a type
}

// fold returns a name so that two names are equal as strings.EqualFold has them when what
// fold returns is the same.
func fold(name string) string {
	for i := 0; i < len(name); i++ {
		if c := name[i]; c >= utf8.RuneSelf || 'A' <= c && c <= 'Z' {
			return strings.Map(func(r rune) rune {
				least := r
				for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
					least = min(least, f)
				}
				if 'A' <= least && least <= 'Z' {
					least += 'a' - 'A'
				}
				return least
			}, name)
		}
	}
	return name
}

// setTypes gives the table other types. The shapes of the old ones are worth nothing then.
// t.mu is held for writing.
func (t *table) setTypes(types *adscodec.Types) {
	t.shapes.mu.Lock()
	defer t.shapes.mu.Unlock()
	t.types, t.shapes.byType, t.shapes.inner = types, nil, nil
	for _, e := range types.List() {
		longer(&t.longest.typ, e.Name)
		for _, m := range e.Methods {
			longer(&t.longest.method, m.Name)
		}
	}
}

// shapeOf returns the shape of a type by its name. t.mu is held.
func (t *table) shapeOf(typ string) *shape {
	t.shapes.mu.Lock()
	defer t.shapes.mu.Unlock()
	return t.shapeLocked(typ)
}

func (t *table) shapeLocked(typ string) *shape {
	sh := t.shapes.byType[typ]
	if sh == nil {
		if t.shapes.byType == nil {
			t.shapes.byType = map[string]*shape{}
		}
		sh = t.newShape(adscodec.DataType{Type: typ})
		t.shapes.byType[typ] = sh
	}
	return sh
}

// newShape reads the type table for one item. Its cost grows with the name of the type and
// with its members, which is why it is done once. t.shapes.mu is held.
func (t *table) newShape(item adscodec.DataType) *shape {
	t.shapes.made++
	sh := &shape{address: t.types.AddressFlags(item)}
	if sh.made, sh.parts = t.types.Composed(item); !sh.parts {
		sh.none = t.noParts(item)
	} else if len(sh.made.Dimensions) == 0 && len(sh.made.Members) > 0 {
		first := &sh.made.Members[0]
		if sh.inner = t.shapes.inner[first]; sh.inner == nil {
			if t.shapes.inner == nil {
				t.shapes.inner = map[*adscodec.DataType]*members{}
			}
			sh.inner = &members{byName: make(map[string]int, len(sh.made.Members)), shapes: make([]*shape, len(sh.made.Members))}
			for i, m := range sh.made.Members {
				if _, twice := sh.inner.byName[fold(m.Name)]; !twice {
					sh.inner.byName[fold(m.Name)] = i
				}
			}
			t.shapes.inner[first] = sh.inner
		}
	}
	sh.target, sh.reference, sh.points = t.pointsTo(item.Type)
	sh.size, sh.id, _, sh.err = describe(t.types, item.Type)
	return sh
}

// member returns the member of a structure with a name, and its shape.
func (t *table) memberOf(sh *shape, name string) (adscodec.DataType, *shape, relation) {
	if sh.inner == nil {
		return adscodec.DataType{}, nil, contradicts
	}
	i, ok := sh.inner.byName[fold(name)]
	if !ok {
		return adscodec.DataType{}, nil, contradicts
	}
	m := sh.made.Members[i]
	switch {
	case m.Offset == adscodec.OffsetNone, m.Flags&(adscodec.TypeFlagStatic|adscodec.TypeFlagProperty) != 0:
		return m, nil, elsewhere
	case m.Flags&adscodec.TypeFlagBitValues != 0 && m.Size != 1:
		return m, nil, undescribed // see LIMITATIONS.md
	case m.Size == 0:
		return m, nil, contradicts
	}
	t.shapes.mu.Lock()
	defer t.shapes.mu.Unlock()
	if sh.inner.shapes[i] == nil {
		sh.inner.shapes[i] = t.newShape(m)
	}
	return m, sh.inner.shapes[i], inside
}

// elementOf returns the shape of the elements of an array.
func (t *table) elementOf(sh *shape) *shape {
	t.shapes.mu.Lock()
	defer t.shapes.mu.Unlock()
	if sh.elem == nil {
		sh.elem = t.shapeLocked(sh.made.Type)
	}
	return sh.elem
}

// targetOf returns the shape of what a pointer or a reference points to.
func (t *table) targetOf(sh *shape) *shape {
	t.shapes.mu.Lock()
	defer t.shapes.mu.Unlock()
	if sh.to == nil {
		sh.to = t.shapeLocked(sh.target)
	}
	return sh.to
}

// walk follows the rest of a name from a symbol to a part of it. When there is none with a
// place in the symbol, the relation says why.
func (t *table) walk(e entry, path string) (entry, relation) {
	if path == "" {
		e.Flags |= t.shapeOf(e.Type).address
		return e, inside
	}
	steps := maxSteps
	var name strings.Builder
	name.Grow(len(e.Name) + len(path))
	name.WriteString(e.Name)
	to, _, r := t.walkShape(e, t.shapeOf(e.Type), path, &steps, &name)
	if r == inside {
		to.Name = name.String()
	}
	return to, r
}

// walkShape is walk for an entry with its shape. It takes one of steps for each part, and
// finds nothing behind the last. The attributes of what it returns are those of the type
// table, which nobody changes: a copy would cost a name what its type has of them.
//
// The name of what it finds is not in the entry: each step writes its part behind what
// name has, and the caller makes the name of it once. A step that put its part behind
// the name so far would copy that name, and so cost the more the longer the name is.
func (t *table) walkShape(e entry, sh *shape, path string, steps *int, name *strings.Builder) (entry, *shape, relation) {
	e.Flags |= sh.address
	for path != "" {
		if *steps--; *steps < 0 {
			return entry{}, nil, contradicts
		}
		if !sh.parts {
			return entry{}, nil, sh.none
		}
		typ, ok := sh.made, true
		var part adscodec.DataType
		var next *shape
		var indices string
		member := false
		switch path[0] {
		case '[':
			if indices, path, ok = strings.Cut(path[1:], "]"); !ok {
				return entry{}, nil, contradicts
			}
			if part, ok = element(typ, indices); ok {
				next = t.elementOf(sh)
			}
		case '.':
			path = path[1:]
			n := strings.IndexAny(path, ".[")
			if n < 0 {
				n = len(path)
			}
			if strings.HasSuffix(path[:n], "^") {
				return entry{}, nil, elsewhere
			}
			var r relation
			if part, next, r = t.memberOf(sh, path[:n]); r != inside {
				return entry{}, nil, r
			}
			member, path = true, path[n:]
		default:
			return entry{}, nil, contradicts
		}
		added := len("[]") + len(indices)
		if member {
			added = len(".") + len(part.Name)
		}
		if !ok || name.Len()+added > math.MaxUint16 {
			return entry{}, nil, contradicts
		}
		bit, isBit := int(part.Offset%8), part.Flags&adscodec.TypeFlagBitValues != 0
		if isBit {
			part.Offset, part.Size = part.Offset/8, 1
		}
		if uint64(part.Offset)+uint64(part.Size) > uint64(e.Size) {
			return entry{}, nil, contradicts
		}
		sh = next
		e.Flags |= sh.address // also for what is inside
		if member {           // an element has the attributes of its array
			e.Attributes = part.Attributes[:len(part.Attributes):len(part.Attributes)]
			name.WriteByte('.')
			name.WriteString(part.Name)
		} else {
			name.WriteByte('[')
			name.WriteString(indices)
			name.WriteByte(']')
		}
		e.Type, e.Comment, e.DataType = part.Type, part.Comment, part.DataType
		e.Offset, e.Size = e.Offset+part.Offset, part.Size
		if isBit {
			at, _ := adscodec.Address{Group: e.Group, Offset: e.Offset}.Bit(bit) // maxMemory leaves room for it
			e.Group, e.Offset = at.Group, at.Offset
			e.Flags |= adscodec.SymbolFlagBitValue
		}
	}
	return e, sh, inside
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

func element(typ adscodec.DataType, indices string) (adscodec.DataType, bool) {
	if strings.Count(indices, ",")+1 != len(typ.Dimensions) { // before it is split
		return typ, false
	}
	list := strings.Split(indices, ",")
	at, count := uint64(0), uint64(1)
	for i, d := range typ.Dimensions {
		n, err := strconv.ParseInt(list[i], 10, 32)
		if strconv.FormatInt(n, 10) != list[i] {
			return typ, false // such as 007 or +7
		}
		if n -= int64(d.Lower); err != nil || n < 0 || n >= int64(d.Length) {
			return typ, false
		}
		at, count = at*uint64(d.Length)+uint64(n), count*uint64(d.Length)
		if count > uint64(typ.Size) {
			return typ, false
		}
	}
	size := uint64(typ.Size) / count
	return adscodec.DataType{Type: typ.Type, DataType: typ.DataType, Offset: uint32(at * size), Size: uint32(size)}, true
}
