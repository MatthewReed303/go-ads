// SPDX-License-Identifier: MIT

package server

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/otfabric/go-ads/adscodec"
)

// pointerBase is the address of the first byte of the symbols. It is not 0, which points to
// nothing, and all of maxMemory behind it fits a pointer of 32 bits.
const pointerBase = 0x10000

// SetPointer makes a pointer or a reference point to a symbol, or to a part of one. An empty
// target makes it point to nothing. The type of name has to say what it points to, such as
// "POINTER TO INT", and target needs at least the bytes of that.
//
// A client then reaches the target by the name of the pointer with a "^", such as
// "Main.p^.speed", and that of a reference by the name of the reference. Both have the type,
// the size and the address of the target. The client may write there what it may write at the
// target itself.
//
// What the pointer holds is an address that has a meaning for this server only. The server
// follows what is in the pointer when a client asks for the name: a client that may write the
// pointer can make it point to other symbols. A handle stays with the target that it was
// opened for. Before the first call of SetPointer, no pointer is followed.
func (s *Server) SetPointer(name, target string) error {
	t := &s.table
	t.mu.Lock()
	defer t.mu.Unlock()
	fail := func(err error) error { return fmt.Errorf("%w %q: %w", ErrSymbol, name, err) }
	at, ok := t.pointer(name)
	if !ok {
		return fail(errors.New("not found"))
	}
	typ, _, ok := t.pointsTo(at.Type)
	size, err := t.types.SizeOf(typ)
	if !ok || err != nil || at.Size != 4 && at.Size != 8 {
		return fail(fmt.Errorf("%s is no pointer to a type with a known size", at.Type))
	}
	address := uint64(0)
	if target != "" {
		to, ok := t.findLocked(target)
		switch r := to.region(); {
		case !ok:
			return fail(fmt.Errorf("the target %q: not found", target))
		case r.mask != 0:
			return fail(fmt.Errorf("the target %q is a bit, which has no address", target))
		case int64(size) > int64(r.size):
			return fail(fmt.Errorf("the target %q has %d bytes, and %s has %d", target, r.size, typ, size))
		default:
			address = pointerBase + uint64(r.offset)
		}
	}
	t.setLocked(at.region(), binary.LittleEndian.AppendUint64(nil, address)[:at.Size])
	t.points = true
	return nil
}

// pointer finds the bytes of a pointer or a reference itself, and not of its target.
func (t *table) pointer(name string) (entry, bool) {
	e, _, found := t.steps(name)
	return e, found
}

// pointsTo returns the type behind a pointer or a reference, also when the type has another
// name. A PVOID and an interface do not say what they point to.
func (t *table) pointsTo(typ string) (target string, reference, ok bool) {
	for range 16 { // aliases
		typ = strings.TrimSpace(typ)
		upper := strings.ToUpper(typ)
		if strings.HasPrefix(upper, "POINTER TO ") {
			return strings.TrimSpace(typ[len("POINTER TO "):]), false, true
		}
		if strings.HasPrefix(upper, "REFERENCE TO ") {
			return strings.TrimSpace(typ[len("REFERENCE TO "):]), true, true
		}
		e, found := t.types.Lookup(typ)
		if !found || len(e.Dimensions) != 0 {
			break
		}
		typ = e.Type
	}
	return "", false, false
}

func (t *table) isReference(typ string) bool {
	_, reference, _ := t.pointsTo(typ)
	return reference
}

// behind returns what a pointer or a reference points to, with the name that it has there. ok
// is false when the bytes in it are no address of a symbol, or too close to the end.
func (t *table) behind(e entry, name string) (entry, bool) {
	typ, _, ok := t.pointsTo(e.Type)
	size, id, flags, err := describe(t.types, typ)
	r := e.region()
	if !ok || err != nil || r.size != 4 && r.size != 8 {
		return entry{}, false
	}
	var b [8]byte
	copy(b[:], t.mem[r.offset:][:r.size])
	address := binary.LittleEndian.Uint64(b[:])
	if address < pointerBase || address-pointerBase >= uint64(len(t.mem)) || uint64(size) > uint64(len(t.mem))-(address-pointerBase) {
		return entry{}, false
	}
	to := entry{Symbol: adscodec.Symbol{Name: name, Type: typ, Group: SymbolGroup, Offset: uint32(address - pointerBase), Size: uint32(size), DataType: id, Flags: flags}, whole: -1}
	if t.mayWrite(to.region()) != adscodec.CodeOK {
		to.Flags |= adscodec.SymbolFlagReadOnly
	}
	return to, true
}

// follow finds a name that leads over pointers or references. followed is false when it does
// not, or only to a reference that points to nothing: then the name is that of its bytes.
func (t *table) follow(name string) (e entry, followed, found bool) {
	e, followed, found = t.steps(name)
	if found && t.isReference(e.Type) {
		if to, ok := t.behind(e, e.Name); ok {
			return to, true, true
		}
	}
	return e, followed, found
}

// steps goes from the longest symbol that a name begins with to the part that it names, one
// step for each member, element or "^".
func (t *table) steps(name string) (e entry, followed, found bool) {
	if len(name) > maxMemberName {
		return entry{}, false, false
	}
	rest := ""
	if i, end, ok := t.symbolIn(name, ".[^", true); ok {
		e, rest, found = t.entries[i], name[end:], true
	}
	if !found || rest == "" {
		return e, followed, found
	}
	// The name grows with each step. It is put together once, at the end: a step that
	// copied what the ones before made would cost the more the longer the name is.
	var full strings.Builder
	full.Grow(len(e.Name) + len(rest))
	full.WriteString(e.Name)
	e.Name = ""
	for found && rest != "" && full.Len() <= math.MaxUint16 {
		if rest[0] == '^' {
			followed, rest = true, rest[1:]
			if t.isReference(e.Type) {
				return entry{}, true, false // it has no "^"
			}
			full.WriteByte('^')
			e, found = t.behind(e, "")
			continue
		}
		if t.isReference(e.Type) {
			followed = true
			if e, found = t.behind(e, ""); !found {
				break
			}
		}
		n := strings.IndexByte(rest, ']') + 1
		if rest[0] == '.' || n == 0 {
			if n = strings.IndexAny(rest[1:], ".[^") + 1; n == 0 {
				n = len(rest)
			}
		}
		var r relation
		e, r = t.walk(e, rest[:n])
		found, rest = r == inside, rest[n:]
		full.WriteString(e.Name)
		e.Name = ""
	}
	if found = found && full.Len() <= math.MaxUint16; found {
		e.Name = full.String()
	}
	return e, followed, found
}
