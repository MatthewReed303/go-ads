// SPDX-License-Identifier: MIT

package adscodec

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"
)

// ErrMapping reports a Go type that cannot stand for a type of the PLC: it does not
// hold every value of it, or a structure has other members.
var ErrMapping = errors.New("adscodec: the Go type does not fit")

// Binding converts between the bytes of one symbol and the Go type T. [Bind] compares
// both types once, and the conversions rely on that. Any number of goroutines may use
// it.
type Binding[T any] struct {
	types   *Types
	symbol  Symbol
	root    *node // nil: T is any
	noWrite error
}

// Bind compares the type of a symbol with T, down to the elementary types, and fails
// with [ErrMapping] when T does not fit. No value is needed for that, so a mistake
// shows before the first request.
//
// T fits when it can hold every value of the type:
//
//	BOOL, a single bit           bool
//	integers, BYTE to LWORD      an integer type with the whole range; int and uint
//	                             count as 32 bits, which is what they have at least
//	REAL                         float32, float64
//	LREAL                        float64
//	STRING, WSTRING              string
//	TIME, LTIME, TOD, LTOD       time.Duration, or an integer for the number
//	DATE, DT, LDATE, LDT         time.Time, or an integer for the number
//	an enumeration, a subrange   as the type below it
//	an array                     an array of that length, or a slice
//	a structure                  a struct
//	an address                   an integer type; it cannot be written
//	everything                   any, with the value of [Types.Decode]
//
// A named type is what the type below it is, so type State int16 fits an enumeration.
// Only time.Duration itself has units: a type made of it is a number.
//
// A field of a struct stands for the member with its name, or with the name in its
// tag, `ads:"nSpeed"`. Upper and lower case do not matter. A tag of "-" and an
// unexported field are left out. The fields of an embedded struct without a tag count as
// those of the struct around it, as the members of a base do for a structure that
// extends it.
//
// Every field needs a member, and every member a field. A struct with a field
// _ struct{} `ads:",partial"` may leave members out, and cannot be written: the bytes of
// the others are not known.
//
// A Go type does not say everything: a string has no length, and a number no names. A tag
// can add it, `ads:"sName,type=STRING(80)"`, with the text of [Types.TypeText], and so can
// a type that is a [TypeTexter]. A type that means something else does not fit then.
func Bind[T any](t *Types, s Symbol) (*Binding[T], error) {
	b := &Binding[T]{types: t, symbol: s}
	g := reflect.TypeFor[T]()
	if isAny(g) {
		return b, nil
	}
	size, err := t.SizeOfSymbol(s)
	if err != nil {
		return nil, err
	}
	if int64(size) != int64(s.Size) {
		return nil, unsupported("%s has %d bytes, its type %s has %d", s.Name, s.Size, s.Type, size)
	}
	if t == nil {
		t, _ = NewTypes(nil, TypeLimits{})
		b.types = t
	}
	c := binder{conversion: t.conversion()}
	if size > c.bytes {
		c.refuse(fmt.Errorf("%w: %s has %d bytes, the limit is %d", ErrTypeLimit, s.Type, size, c.bytes))
	}
	if b.root, err = c.value(s.Type, 0, s.encoding(), size, g); err != nil {
		return nil, fmt.Errorf("%s: %w", s.Name, err)
	}
	if err := s.address(); err != nil {
		c.refuse(err)
	} else if _, err := t.signature(false).value(s.Type, 0, int64(size), 0); err != nil {
		c.refuse(err)
	}
	b.noWrite = c.noWrite
	return b, nil
}

// Writable returns the error that every [Binding.Encode] fails with, whatever the value,
// or nil. For T any it is nil: Encode finds out.
func (b *Binding[T]) Writable() error { return b.noWrite }

// Decode converts the bytes of the symbol.
func (b *Binding[T]) Decode(data []byte) (T, error) {
	var v T
	err := b.DecodeInto(data, &v)
	return v, err
}

// DecodeInto is [Binding.Decode] into a value that is there. It takes the memory of its
// slices again when they are long enough, and that of a text that did not change, so
// that reading the same symbol often allocates little or nothing. With an error, dst can
// have a part of the new value.
func (b *Binding[T]) DecodeInto(data []byte, dst *T) error {
	v := reflect.ValueOf(dst).Elem()
	if b.root == nil {
		got, err := b.types.DecodeSymbol(b.symbol, data)
		if err != nil {
			return err
		}
		setAny(v, got)
		return nil
	}
	if len(data) != b.root.size {
		return malformed("%s of %d bytes, want %d", b.symbol.Type, len(data), b.root.size)
	}
	return b.root.decode(b.conversion(), data, v)
}

// Encode converts a value to the bytes of the symbol. It refuses what [Types.Encode]
// refuses: [ErrUnsupportedType], and [ErrValue] for a value that the type cannot hold.
func (b *Binding[T]) Encode(v T) ([]byte, error) {
	if b.root == nil {
		return b.types.EncodeSymbol(b.symbol, v)
	}
	if b.noWrite != nil {
		return nil, b.noWrite
	}
	out := make([]byte, b.root.size)
	if err := b.root.encode(b.conversion(), reflect.ValueOf(&v).Elem(), out); err != nil {
		return nil, err
	}
	return out, nil
}

// conversion is for the parts of a value whose Go type is any. They have what the others
// leave of the limits: Bind has counted those.
func (b *Binding[T]) conversion() *conversion {
	if !b.root.dynamic {
		return nil
	}
	c := b.types.conversion()
	c.left -= b.root.parts
	c.bytes -= b.root.bytes
	return c
}

func isAny(g reflect.Type) bool { return g.Kind() == reflect.Interface && g.NumMethod() == 0 }

// setAny sets an any to what the table gave, which is never nil.
func setAny(v reflect.Value, got any) { v.Set(reflect.ValueOf(got)) }

type nodeKind uint8

const (
	nodeAny nodeKind = iota // converted by the table alone
	nodeBool
	nodeBit
	nodeInt
	nodeUint
	nodeFloat
	nodeText
	nodeDuration
	nodeTime
	nodeBytes // an array of bytes
	nodeArray
	nodeStruct
)

// node is a type of the PLC with the Go type that stands for it.
type node struct {
	kind    nodeKind
	dynamic bool // there is an any in it
	typ     string
	id      uint32
	enc     encoding
	size    int

	// What a value takes of the limits, as conversion counts it. Bytes that several
	// members share count for each. For an any it is one part: conversion counts the rest.
	parts, bytes int

	value  valueType
	bounds []bounds

	dimensions []Dimension // of an array for an any

	element *node // of an array
	length  int
	lower   int32

	fields []field
	union  string // its name, when it is one
}

type bounds struct {
	subrange
	typ string
}

type field struct {
	index  []int // in the Go struct
	name   string
	offset int
	mask   byte // of a bit
	node   *node
}

// binder is one call of Bind.
type binder struct {
	*conversion
	noWrite error          // why a value cannot be encoded
	texts   map[int]string // of the entries that a TypeTexter was compared with
}

func (b *binder) refuse(err error) {
	if b.noWrite == nil {
		b.noWrite = err
	}
}

// add counts a part of n that is there so many times. The limits hold for a Go type as
// they do for Decode. It divides, because a product may not fit an int.
func (b *binder) add(n *node, times, parts, bytes int) error {
	if parts > (b.limits.Values-n.parts)/times {
		return fmt.Errorf("%w: a value of more than %d parts", ErrTypeLimit, b.limits.Values)
	}
	if bytes > (b.limits.Bytes-n.bytes)/times {
		return fmt.Errorf("%w: a value of more than %d bytes", ErrTypeLimit, b.limits.Bytes)
	}
	n.parts, n.bytes = n.parts+times*parts, n.bytes+times*bytes
	return nil
}

func mapping(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrMapping, fmt.Sprintf(format, args...))
}

func (b *binder) value(typ string, id uint32, enc encoding, size int, g reflect.Type) (*node, error) {
	if err := b.texter(typ, id, enc, size, g); err != nil {
		return nil, err
	}
	return b.convert(typ, id, enc, size, g)
}

// convert follows the types as conversion.decode does. NewTypes has checked that they end.
func (b *binder) convert(typ string, id uint32, enc encoding, size int, g reflect.Type) (*node, error) {
	if err := b.count(); err != nil {
		return nil, err
	}
	n := &node{typ: typ, id: id, enc: enc, size: size, parts: 1}
	if isAny(g) {
		n.kind, n.dynamic = nodeAny, true
		return n, nil
	}
	r := b.resolve(typ)
	if r.entry >= 0 {
		enc = b.declared(enc, b.encodings[r.entry])
	}
	name := ""
	switch {
	case r.pointer:
		b.refuse(unsupported("%s is an address", typ))
		name, _ = native(platformNone, map[int]uint32{4: 19, 8: 21}[size], size)
		return n, b.leaf(n, name, enc, g)
	case r.elementary:
		return n, b.leaf(n, typ, enc, g)
	case r.entry < 0:
		name, _ = native(r.platform, id, size)
		return n, b.leaf(n, name, enc, g)
	}
	e := &b.list[r.entry]
	if err := variantEntry(e); err != nil {
		return nil, err
	}
	if int64(e.Size) != int64(size) {
		return nil, malformed("%s of %d bytes, want %d", typ, size, e.Size)
	}
	under, ok := b.under(r.entry)
	var err error
	switch {
	case len(e.Dimensions) > 0:
		return b.array(e.Type, e.DataType, enc, e.Dimensions, size, g)
	case len(e.Members) > 0:
		return n, b.structure(n, r.entry, g)
	case ok:
		if n, err = b.convert(under, e.DataType, enc, size, g); err != nil {
			return nil, err
		}
		if err = b.add(n, 1, 1, 0); err != nil { // the alias
			return nil, err
		}
	default:
		id := e.DataType
		if b.flags(r.entry)&typeFlagsAddress != 0 {
			id = map[int]uint32{4: 19, 8: 21}[size]
		}
		name, _ = native(b.resolve(e.Name).platform, id, size)
		if err := b.leaf(n, name, enc, g); err != nil {
			return nil, err
		}
	}
	if r.ranged {
		if !r.bounds.known {
			b.refuse(unsupported("the bounds of %q are not known", typ))
		}
		n.bounds = append(n.bounds, bounds{r.bounds, typ})
	}
	return n, nil
}

// texter compares the text of a [TypeTexter]. That of an entry is made once: many
// members can have the same long enumeration.
func (b *binder) texter(typ string, id uint32, enc encoding, size int, g reflect.Type) error {
	if g.Kind() == reflect.Interface || !g.Implements(reflect.TypeFor[TypeTexter]()) {
		return nil
	}
	entry := b.resolve(typ).entry
	got, ok := b.texts[entry]
	if !ok || entry < 0 {
		var err error
		if got, err = b.typeText(typ, id, enc, int64(size), false); err != nil {
			return err
		}
		if b.texts == nil {
			b.texts = map[int]string{}
		}
		b.texts[entry] = got
	}
	return sameText(got, reflect.Zero(g).Interface().(TypeTexter).ADSType())
}

// leaf is an elementary type. name is what the codec calls it, or empty when nothing
// describes the bytes.
func (b *binder) leaf(n *node, name string, enc encoding, g reflect.Type) error {
	if name == "" {
		return unsupported("nothing describes the %d bytes of %q", n.size, n.typ)
	}
	v, _ := lookup(name) // it knows what resolve and native name
	if v.size != n.size {
		return malformed("%s of %d bytes, want %d", n.typ, n.size, v.size)
	}
	n.value, n.enc = v, b.textOf(enc)
	if err := b.add(n, 1, 0, n.size); err != nil {
		return err
	}
	k := g.Kind()
	switch {
	case v.kind == kindBool && k == reflect.Bool:
		n.kind = nodeBool
	case v.kind == kindFloat && (k == reflect.Float64 || k == reflect.Float32 && v.size == 4):
		n.kind = nodeFloat
	case (v.kind == kindString || v.kind == kindWString) && k == reflect.String:
		n.kind = nodeText
	case v.kind == kindDuration && g == reflect.TypeFor[time.Duration]():
		n.kind = nodeDuration
	case v.kind == kindTime && g == reflect.TypeFor[time.Time]():
		n.kind = nodeTime
	case v.kind == kindInt && holds(g, v), v.kind == kindUint && holds(g, v), v.unit != 0 && holds(g, v):
		if n.kind = nodeUint; v.kind == kindInt {
			n.kind = nodeInt
		}
	default:
		return mapping("%s for %s of %d bytes%s", g, n.typ, n.size, hint(k, v))
	}
	return nil
}

// holds reports whether a Go type has every number of an integer type of the PLC.
func holds(g reflect.Type, v valueType) bool {
	have, need := 0, 8*v.size
	signed := false
	switch k := g.Kind(); k {
	case reflect.Int, reflect.Uint:
		have, signed = 32, k == reflect.Int
	case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		have, signed = g.Bits(), true
	case reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		have = g.Bits()
	default:
		return false
	}
	if g == reflect.TypeFor[time.Duration]() {
		return false // it has a unit, and the number does not
	}
	if v.kind == kindInt {
		return signed && have >= need
	}
	return !signed && have >= need || signed && have > need
}

func hint(k reflect.Kind, v valueType) string {
	if (k == reflect.Int || k == reflect.Uint) && (v.kind == kindInt || v.kind == kindUint || v.unit != 0) {
		return ": int and uint have 32 bits on some platforms"
	}
	return ""
}

func (b *binder) array(typ string, id uint32, enc encoding, dimensions []Dimension, size int, g reflect.Type) (*node, error) {
	count, each, err := elements(dimensions, size)
	if err != nil {
		return nil, err
	}
	n := &node{typ: typ, id: id, enc: enc, size: size, parts: 1, length: int(dimensions[0].Length), lower: dimensions[0].Lower}
	switch {
	case isAny(g):
		n.kind, n.dynamic, n.dimensions = nodeAny, true, dimensions
		return n, nil
	case g.Kind() == reflect.Slice:
	case g.Kind() != reflect.Array:
		return nil, mapping("%s for an array of %d %s", g, n.length, typ)
	case g.Len() != n.length:
		return nil, mapping("%s for an array of %d %s", g, n.length, typ)
	}
	n.kind = nodeArray
	if count == 0 { // nothing in it is ever converted
		return n, nil
	}
	if len(dimensions) > 1 {
		if err := b.count(); err != nil {
			return nil, err
		}
		n.element, err = b.array(typ, id, enc, dimensions[1:], size/n.length, g.Elem())
	} else {
		n.element, err = b.value(typ, id, enc, each, g.Elem())
	}
	if err != nil {
		return nil, fmt.Errorf("[]: %w", err)
	}
	n.dynamic = n.element.dynamic
	if err := b.add(n, n.length, n.element.parts, n.element.bytes); err != nil {
		return nil, err
	}
	if e := n.element; e.kind == nodeUint && e.size == 1 && len(e.bounds) == 0 && g.Elem().Kind() == reflect.Uint8 {
		n.kind = nodeBytes
	}
	return n, nil
}

// maxMismatches is how many mistakes of a struct one error names.
const maxMismatches = 10

func (b *binder) structure(n *node, index int, g reflect.Type) error {
	e := &b.list[index]
	if g.Kind() != reflect.Struct || g == reflect.TypeFor[time.Time]() {
		return mapping("%s for the structure %s", g, e.Name)
	}
	if err := b.complete(index); err != nil {
		return err
	}
	if err := b.covered(index, n.size); err != nil {
		b.refuse(err)
	}
	var all goFields
	if err := all.add(g, nil); err != nil {
		return err
	}
	n.kind = nodeStruct
	if b.union(index) {
		n.union = e.Name
	}
	for i := range e.Members {
		if !all.partial && !e.Members[i].inline() {
			if err := b.add(n, 1, 1, 0); err != nil { // Decode counts them too
				return err
			}
		}
	}
	var wrong error
	mistakes := 0
	add := func(name string, err error) {
		if mistakes++; mistakes > maxMismatches {
			return
		}
		if err = fmt.Errorf("%s.%s: %w", e.Name, name, err); wrong != nil {
			err = fmt.Errorf("%w; %w", wrong, err)
		}
		wrong = err
	}
	for i := range e.Members {
		m := &e.Members[i]
		f, ok := all.take(m.Name)
		switch {
		case !ok && m.inline() && !all.partial:
			add(m.Name, mapping("%s has no field for it", g))
			continue
		case !ok:
			continue
		case !m.inline():
			add(m.Name, unsupported("it is not in the bytes of %s", e.Name))
			continue
		}
		if f.text != "" {
			got, err := b.itemText(m, b.memberEncodings[index][i])
			if err == nil {
				err = sameText(got, f.text)
			}
			if err != nil {
				add(m.Name, err)
				continue
			}
		}
		bound := field{index: f.index, name: m.Name, offset: int(m.Offset)}
		var err error
		if m.Flags&TypeFlagBitValues != 0 {
			var at uint32
			if at, bound.mask, err = bit(e, m, n.size); err == nil && f.typ.Kind() != reflect.Bool && !isAny(f.typ) {
				err = mapping("%s for a bit", f.typ)
			}
			bound.offset, bound.node = int(at), &node{kind: nodeBit, size: 1, parts: 1}
		} else if err = inside(e, m, n.size); err != nil {
			add(m.Name, err)
			continue
		} else if enc := b.memberEncodings[index][i]; b.arrayMember(m) {
			bound.node, err = b.array(m.Type, m.DataType, enc, m.Dimensions, int(m.Size), f.typ)
		} else {
			bound.node, err = b.value(m.Type, m.DataType, enc, int(m.Size), f.typ)
		}
		if err != nil {
			add(m.Name, err)
			continue
		}
		n.fields = append(n.fields, bound)
		n.dynamic = n.dynamic || bound.node.dynamic
		if err := b.add(n, 1, bound.node.parts, bound.node.bytes); err != nil {
			return err // of the value, and not of this member
		}
	}
	for _, f := range all.list {
		if f.taken == "" {
			add(f.name, mapping("the structure has no such member, for a field of %s", g))
		}
	}
	if wrong == nil && all.twice != "" {
		add(all.twice, mapping("its name fits another member too"))
	}
	if mistakes > maxMismatches {
		return fmt.Errorf("%w; and %d more", wrong, mistakes-maxMismatches)
	}
	if all.partial {
		b.refuse(mapping("%s is a part of %s, and the rest would be overwritten", g, e.Name))
	}
	return wrong
}

// goFields are the fields of a struct that stand for a member.
type goFields struct {
	list    []goField
	byName  map[string]int
	partial bool
	twice   string // a member whose field another one has
}

type goField struct {
	name  string
	index []int
	typ   reflect.Type
	text  string // of the tag: which type the field is for
	taken string // the member
}

func (l *goFields) add(g reflect.Type, prefix []int) error {
	if l.byName == nil {
		l.byName = map[string]int{}
	}
	for i := range g.NumField() {
		f := g.Field(i)
		tag, tagged := f.Tag.Lookup("ads")
		if tag == "-" {
			continue
		}
		name, option, _ := strings.Cut(tag, ",")
		if f.Name == "_" && name == "" && option == "partial" {
			l.partial = true
			continue
		}
		text, typed := strings.CutPrefix(option, "type=")
		index := append(append(make([]int, 0, len(prefix)+1), prefix...), i)
		switch {
		case option != "" && !typed, typed && text == "":
			return mapping("field %s of %s: unknown option %q", f.Name, g, option)
		case f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeFor[time.Time]():
			if err := l.add(f.Type, index); err != nil {
				return err
			}
			continue
		case !f.IsExported() && tagged:
			return mapping("field %s of %s has a tag and is not exported", f.Name, g)
		case !f.IsExported():
			continue
		case name == "":
			name = f.Name
		}
		key := fold(name)
		if _, ok := l.byName[key]; ok {
			return mapping("%s has two fields for %s", g, name)
		}
		l.byName[key] = len(l.list)
		l.list = append(l.list, goField{name: name, index: index, typ: f.Type, text: text})
	}
	return nil
}

func (l *goFields) take(member string) (*goField, bool) {
	i, ok := l.byName[fold(member)]
	if !ok || undecoded(member) {
		return nil, false
	}
	f := &l.list[i]
	if f.taken != "" {
		l.twice = member
	}
	f.taken = member
	return f, true
}

func load(b []byte) uint64 {
	switch len(b) {
	case 1:
		return uint64(b[0])
	case 2:
		return uint64(le.Uint16(b))
	case 4:
		return uint64(le.Uint32(b))
	}
	return le.Uint64(b)
}

func store(b []byte, n uint64) {
	switch len(b) {
	case 1:
		b[0] = byte(n & math.MaxUint8)
	case 2:
		le.PutUint16(b, uint16(n&math.MaxUint16))
	case 4:
		le.PutUint32(b, uint32(n&math.MaxUint32))
	default:
		le.PutUint64(b, n)
	}
}

func (n *node) decode(c *conversion, b []byte, v reflect.Value) error {
	switch n.kind {
	case nodeAny:
		var got any
		var err error
		c.left++ // Bind has counted this one
		if len(n.dimensions) > 0 {
			if err = c.count(); err == nil {
				got, err = c.decodeArray(n.typ, n.id, n.enc, n.dimensions, b)
			}
		} else {
			got, err = c.decode(n.typ, n.id, n.enc, b)
		}
		if err != nil {
			return err
		}
		setAny(v, got)
	case nodeBool:
		v.SetBool(b[0] != 0)
	case nodeInt:
		shift := 64 - 8*n.size
		v.SetInt(int64(load(b)<<shift) >> shift)
	case nodeUint:
		if v.CanInt() {
			v.SetInt(int64(load(b)))
		} else {
			v.SetUint(load(b))
		}
	case nodeFloat:
		if n.size == 4 {
			v.SetFloat(float64(math.Float32frombits(le.Uint32(b))))
		} else {
			v.SetFloat(math.Float64frombits(le.Uint64(b)))
		}
	case nodeText:
		return n.decodeText(b, v)
	case nodeDuration:
		d, ok := n.value.duration(load(b))
		if !ok {
			return fmt.Errorf("%w: %d as %s does not fit a time.Duration", ErrValue, load(b), n.typ)
		}
		v.SetInt(int64(d))
	case nodeTime:
		at, ok := n.value.time(load(b))
		if !ok {
			return fmt.Errorf("%w: %d as %s does not fit a time.Time", ErrValue, load(b), n.typ)
		}
		*v.Addr().Interface().(*time.Time) = at
	case nodeBytes:
		n.resize(v)
		copy(v.Bytes(), b)
	case nodeArray:
		n.resize(v)
		if n.element == nil {
			return nil
		}
		for i := range n.length {
			if err := n.element.decode(c, b[i*n.element.size:][:n.element.size], v.Index(i)); err != nil {
				return fmt.Errorf("[%d]: %w", int64(n.lower)+int64(i), err)
			}
		}
	case nodeStruct:
		for i := range n.fields {
			f := &n.fields[i]
			to := v.FieldByIndex(f.index)
			if f.mask != 0 {
				if on := b[f.offset]&f.mask != 0; to.Kind() == reflect.Bool {
					to.SetBool(on)
				} else {
					setAny(to, on)
				}
				continue
			}
			if err := f.node.decode(c, b[f.offset:][:f.node.size], to); err != nil {
				return fmt.Errorf("%s: %w", f.name, err)
			}
		}
	}
	return nil
}

// resize gives a slice the length of the array.
func (n *node) resize(v reflect.Value) {
	if v.Kind() != reflect.Slice {
		return
	}
	if v.IsNil() || v.Cap() < n.length {
		v.Set(reflect.MakeSlice(v.Type(), n.length, n.length))
	} else {
		v.SetLen(n.length)
	}
}

func (n *node) decodeText(b []byte, v reflect.Value) error {
	if n.value.kind == kindString {
		end := 0
		for end < len(b) && b[end] != 0 && b[end] < 0x80 {
			end++
		}
		if end == len(b) || b[end] == 0 { // ASCII, whatever the encoding is
			if string(b[:end]) != v.String() {
				v.SetString(string(b[:end]))
			}
			return nil
		}
	}
	got, err := n.value.decodeAs(n.enc, n.typ, b)
	if err != nil {
		return err
	}
	v.SetString(got.(string))
	return nil
}

// encode writes to bytes that are zero.
func (n *node) encode(c *conversion, v reflect.Value, out []byte) error {
	switch n.kind {
	case nodeAny:
		c.left++ // Bind has counted this one
		if len(n.dimensions) == 0 {
			return c.encode(n.typ, n.id, n.enc, v.Interface(), out)
		}
		if err := c.count(); err != nil {
			return err
		}
		return c.encodeArray(n.typ, n.id, n.enc, n.dimensions, v.Interface(), out)
	case nodeBool:
		if v.Bool() {
			out[0] = 1
		}
	case nodeInt, nodeUint:
		var i integer
		if v.CanUint() {
			i.abs = v.Uint()
		} else if n := v.Int(); n < 0 {
			i = integer{true, uint64(-n)} // the least number is its own negation, and gives 1<<63
		} else {
			i.abs = uint64(n)
		}
		return n.number(i, v, out)
	case nodeFloat:
		f := v.Float()
		if n.size == 8 {
			le.PutUint64(out, math.Float64bits(f))
			return nil
		}
		if !math.IsInf(f, 0) && math.IsInf(float64(float32(f)), 0) {
			return n.bad(v)
		}
		le.PutUint32(out, math.Float32bits(float32(f)))
	case nodeText:
		if s := v.String(); n.value.kind == kindString && len(s) < len(out) && ascii(s) && strings.IndexByte(s, 0) < 0 {
			copy(out, s)
			return nil
		}
		b, err := n.value.encodeAs(n.enc, n.typ, v.String())
		if err != nil {
			return err
		}
		copy(out, b)
	case nodeDuration:
		d, ok := n.value.durationNumber(time.Duration(v.Int()))
		if !ok {
			return n.bad(v)
		}
		return n.number(integer{abs: d}, v, out)
	case nodeTime:
		d, ok := n.value.dateNumber(*v.Addr().Interface().(*time.Time))
		if !ok {
			return n.bad(v)
		}
		return n.number(integer{abs: d}, v, out)
	case nodeBytes, nodeArray:
		if v.Len() != n.length {
			return fmt.Errorf("%w: %d elements, want %d", ErrValue, v.Len(), n.length)
		}
		if n.kind == nodeBytes {
			copy(out, v.Bytes())
			return nil
		}
		if n.element == nil {
			return nil
		}
		for i := range n.length {
			if err := n.element.encode(c, v.Index(i), out[i*n.element.size:][:n.element.size]); err != nil {
				return fmt.Errorf("[%d]: %w", int64(n.lower)+int64(i), err)
			}
		}
	case nodeStruct:
		u := unionValue{typ: n.union, out: out}
		for i := range n.fields {
			f := &n.fields[i]
			from := v.FieldByIndex(f.index)
			if n.union != "" {
				b := make([]byte, f.node.size)
				err := f.node.encode(c, from, b)
				if err != nil {
					return fmt.Errorf("%s: %w", f.name, err)
				}
				if err := u.add(f.name, b); err != nil {
					return err
				}
				continue
			}
			if f.mask != 0 {
				on, ok := from.Interface().(bool)
				if from.Kind() == reflect.Bool {
					on, ok = from.Bool(), true
				}
				if !ok {
					return fmt.Errorf("%s: %w: %v for a bit, want bool", f.name, ErrValue, from)
				}
				if on {
					out[f.offset] |= f.mask
				}
				continue
			}
			if err := f.node.encode(c, from, out[f.offset:][:f.node.size]); err != nil {
				return fmt.Errorf("%s: %w", f.name, err)
			}
		}
	}
	return nil
}

func (n *node) number(i integer, v reflect.Value, out []byte) error {
	if !n.value.fits(i.neg, i.abs) {
		return n.bad(v)
	}
	for _, r := range n.bounds {
		if !r.has(i) {
			return fmt.Errorf("%w: %v is outside %s", ErrValue, v, r.typ)
		}
	}
	if i.neg {
		i.abs = -i.abs
	}
	store(out, i.abs)
	return nil
}

func (n *node) bad(v reflect.Value) error {
	return fmt.Errorf("%w: %v (%s) as %s", ErrValue, v, v.Type(), n.typ)
}
