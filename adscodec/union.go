// SPDX-License-Identifier: MIT

package adscodec

import (
	"fmt"
	"strconv"
	"strings"
)

// union reports whether a structure is a UNION: all its members are at its start, and two
// at least have bytes. Other members that share bytes are no union, and nothing says what
// they are.
func (t *Types) union(index int) bool {
	e := &t.list[index]
	if _, extends := t.bases[index]; extends {
		return false
	}
	n := 0
	for i := range e.Members {
		m := &e.Members[i]
		if !m.inline() || m.Offset != 0 || m.Flags&TypeFlagBitValues != 0 {
			return false
		}
		if m.Size > 0 {
			n++
		}
	}
	return n > 1
}

// unionValue collects the bytes of a union from the values of its members.
type unionValue struct {
	typ   string
	out   []byte
	given int // the first bytes of out that a member gave
}

// add takes the bytes of one member. Where another one gave some, both have to agree.
func (u *unionValue) add(name string, b []byte) error {
	for i := range min(u.given, len(b)) {
		if b[i] != u.out[i] {
			return fmt.Errorf("%w: %s of the union %s has other bytes than the members before it: give only the one that you mean", ErrValue, name, u.typ)
		}
	}
	if len(b) > u.given {
		copy(u.out[u.given:], b[u.given:])
		u.given = len(b)
	}
	return nil
}

// done checks that the members gave all the bytes that any member has.
func (u *unionValue) done(e *DataType) error {
	size := 0
	for i := range e.Members {
		size = max(size, int(e.Members[i].Size))
	}
	if u.given < size {
		return fmt.Errorf("%w: the value has %d of the %d bytes of the union %s: write a short member by its own name", ErrValue, u.given, size, u.typ)
	}
	return nil
}

// encodeUnion takes one member, or several that agree, such as all of them as Decode
// gives them.
func (c *conversion) encodeUnion(index int, fields map[string]any, out []byte) error {
	e := &c.list[index]
	u := unionValue{typ: e.Name, out: out}
	used := 0
	for i := range e.Members {
		m := &e.Members[i]
		f, ok := fields[m.Name]
		if !ok {
			continue
		}
		used++
		if err := c.countBytes(int(m.Size)); err != nil {
			return err
		}
		b := make([]byte, m.Size)
		if err := c.encodeMember(index, i, f, b); err != nil {
			return err
		}
		if err := u.add(m.Name, b); err != nil {
			return err
		}
	}
	if used != len(fields) {
		return fmt.Errorf("%w: %d values are for no member of the union %s", ErrValue, len(fields)-used, e.Name)
	}
	return u.done(e)
}

// encodeMember writes a member that is no bit to its own bytes.
func (c *conversion) encodeMember(index, i int, v any, out []byte) error {
	m := &c.list[index].Members[i]
	enc := c.memberEncodings[index][i]
	var err error
	if c.arrayMember(m) {
		if err = c.count(); err == nil {
			err = c.encodeArray(m.Type, m.DataType, enc, m.Dimensions, v, out)
		}
	} else {
		err = c.encode(m.Type, m.DataType, enc, v, out)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", m.Name, err)
	}
	return nil
}

// EncodePointer returns the bytes of a symbol that is a pointer, a PVOID or an interface.
// [Types.EncodeSymbol] never writes one: a wrong address stops the PLC, or changes memory
// of anything else. Only the PLC program knows which addresses are right, and an online
// change can move what they point to.
//
// It refuses a reference with [ErrUnsupportedType]: what is written to the name of a
// reference goes to the variable that it refers to.
func (t *Types) EncodePointer(s Symbol, address uint64) ([]byte, error) {
	if !t.pointer(s.Type) {
		return nil, unsupported("%s of the type %s is no pointer", s.Name, s.Type)
	}
	switch {
	case s.Size == 8:
		return le.AppendUint64(nil, address), nil
	case s.Size != 4:
		return nil, unsupported("%s is a pointer of %d bytes", s.Name, s.Size)
	case address>>32 != 0:
		return nil, fmt.Errorf("%w: %#x for a pointer of 4 bytes", ErrValue, address)
	}
	return le.AppendUint32(nil, uint32(address)), nil
}

// pointer reports whether a type is an address that its own name gives access to.
func (t *Types) pointer(name string) bool {
	for range t.depthLimit() {
		if isPointer(name) {
			return !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(name)), "REFERENCE TO ")
		}
		i, ok := t.find(name)
		if !ok || len(t.list[i].Dimensions)+len(t.list[i].Members) > 0 {
			return false
		}
		switch f := t.flags(i) & typeFlagsAddress; {
		case f&^(typeFlagInterface|typeFlagPointer) != 0:
			return false
		case f != 0:
			return true
		}
		if name, ok = t.under(i); !ok {
			return false
		}
	}
	return false
}

// Part is a member or an element with the value for it.
type Part struct {
	Name  string // with that of the symbol in front, such as "Main.motor.speed"
	Value any
}

// Parts takes a value apart: a map into the members that it has, a slice with a map in it
// into its elements, and so on, in the order of the declaration. Anything else stays one
// Part. Each can be written by its own name, so it needs no value for the other members,
// and works for a function block, whose bytes cannot be written as a whole.
//
// A name that is no member is an [ErrValue]. So is a map with more than one member of a
// union: they are the same bytes.
func (t *Types) Parts(s Symbol, v any) ([]Part, error) {
	p := parts{Types: t, left: t.conversion().left}
	if t == nil {
		p.Types = new(Types)
	}
	if err := p.add(s.Name, DataType{Type: s.Type}, v); err != nil {
		return nil, err
	}
	return p.list, nil
}

type parts struct {
	*Types
	list []Part
	left int
}

func (p *parts) add(name string, item DataType, v any) error {
	if p.left--; p.left < 0 {
		return fmt.Errorf("%w: a value of more than %d parts", ErrTypeLimit, p.limits.Values)
	}
	switch v := v.(type) {
	case map[string]any:
		return p.members(name, item, v)
	case []map[string]any:
		list := make([]any, len(v))
		for i := range v {
			list[i] = v[i]
		}
		if len(list) > 0 {
			return p.elements(name, item, list)
		}
	case []any:
		for _, e := range v {
			switch e.(type) {
			case map[string]any, []any:
				return p.elements(name, item, v)
			}
		}
	}
	p.list = append(p.list, Part{name, v})
	return nil
}

func (p *parts) members(name string, item DataType, fields map[string]any) error {
	typ, ok := p.Composed(item)
	if !ok || len(typ.Dimensions) > 0 {
		return fmt.Errorf("%w: members for %s, which is no structure", ErrValue, name)
	}
	i, _ := p.find(typ.Name) // Composed found it there
	if err := p.complete(i); err != nil {
		return err
	}
	if len(fields) > 1 && p.union(i) {
		return fmt.Errorf("%w: %d members of the union %s: they are the same bytes", ErrValue, len(fields), name)
	}
	used := 0
	for _, m := range typ.Members {
		f, ok := fields[m.Name]
		if !ok {
			continue
		}
		used++
		if err := p.add(name+"."+m.Name, m, f); err != nil {
			return err
		}
	}
	if used != len(fields) {
		for field := range fields {
			if !hasMember(&typ, field) {
				return fmt.Errorf("%w: %s has no member %q", ErrValue, name, field)
			}
		}
		return malformed("%s has two members with one name", typ.Name)
	}
	return nil
}

func hasMember(e *DataType, name string) bool {
	for i := range e.Members {
		if e.Members[i].Name == name {
			return true
		}
	}
	return false
}

func (p *parts) elements(name string, item DataType, list []any) error {
	typ, ok := p.Composed(item)
	if !ok || len(typ.Dimensions) == 0 {
		return fmt.Errorf("%w: elements for %s, which is no array", ErrValue, name)
	}
	element := DataType{Type: typ.Type, DataType: typ.DataType}
	var level func(index string, dimensions []Dimension, list []any) error
	level = func(index string, dimensions []Dimension, list []any) error {
		if uint64(len(list)) != uint64(dimensions[0].Length) {
			return fmt.Errorf("%w: %d elements for %s, want %d", ErrValue, len(list), name, dimensions[0].Length)
		}
		for i, v := range list {
			at := index + strconv.FormatInt(int64(dimensions[0].Lower)+int64(i), 10)
			if len(dimensions) == 1 {
				if err := p.add(name+"["+at+"]", element, v); err != nil {
					return err
				}
				continue
			}
			inner, ok := v.([]any)
			if !ok {
				return fmt.Errorf("%w: %T for a row of %s, want []any", ErrValue, v, name)
			}
			if err := level(at+",", dimensions[1:], inner); err != nil {
				return err
			}
		}
		return nil
	}
	return level("", typ.Dimensions, list)
}
