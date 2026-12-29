// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
)

// ErrNoMethod reports a type without the method that was asked for.
var ErrNoMethod = errors.New("adscodec: no such method")

// Flags of a [Method]; a device may set others.
const (
	MethodFlagPLCCall      uint32 = 1 << 0 // called as the PLC does
	MethodFlagCallUnlocked uint32 = 1 << 1
	MethodFlagNotCallable  uint32 = 1 << 2 // not through ADS
	MethodFlagAttributes   uint32 = 1 << 3 // the entry has attributes
)

// Flags of a [Parameter]; a device may set others.
const (
	ParameterFlagIn        uint32 = 1 << 0
	ParameterFlagOut       uint32 = 1 << 1
	ParameterFlagReference uint32 = 1 << 2 // passed as an address
	// ParameterFlagOutPointer is what Beckhoff calls RpcOutPtr: a pointer to an output.
	ParameterFlagOutPointer uint32 = 1 << 3
	ParameterFlagAttributes uint32 = 1 << 6 // the entry has attributes
)

// Method is a method of a function block that a device lists in its type table.
// It has what the device says. [Types.MethodCodec] tells whether this package
// can convert its inputs and its result.
type Method struct {
	Name, Comment  string
	ReturnType     string // empty for a method without a return value
	ReturnSize     uint32 // in bytes
	ReturnAlign    uint32
	ReturnDataType uint32 // ADS data type ID
	VTableIndex    uint32
	Flags          uint32 // MethodFlag bits
	Parameters     []Parameter
}

// Parameter is an input or an output of a [Method].
type Parameter struct {
	Name, Type, Comment string
	Size                uint32 // in bytes
	Align               uint32
	DataType            uint32 // ADS data type ID
	Flags               uint32 // ParameterFlag bits
	LengthIs            uint16 // the parameter with the length of this one, counted from 1; 0 for none
	// Attributes of the declaration. It is nil when a device sends them in a form
	// that this package cannot read, although ParameterFlagAttributes is set.
	Attributes []Attribute
}

// encoding is that of the return value. The attributes of a method are not read.
func (m *Method) encoding() encoding { return encodingOf(nil, m.Flags&MethodFlagAttributes != 0) }

func (p *Parameter) encoding() encoding {
	return encodingOf(p.Attributes, p.Flags&ParameterFlagAttributes != 0)
}

const (
	methodFixed    = 56 // up to the texts, with the length
	parameterFixed = 48
)

func appendTexts(b []byte, page CodePage, texts ...string) (lengths, out []byte, err error) {
	for _, s := range texts {
		enc, err := page.encode(s)
		if err != nil {
			return nil, nil, err
		}
		n := len(enc)
		if n > math.MaxUint16 {
			return nil, nil, malformed("text of %d bytes, want 65535 or less", n)
		}
		lengths, b = le.AppendUint16(lengths, uint16(n)), append(append(b, enc...), 0)
	}
	return lengths, b, nil
}

// appendMethods appends the methods of a type. GUIDs are zero, and only
// parameters have attributes.
func appendMethods(b []byte, methods []Method, page CodePage) ([]byte, error) {
	var err error
	for _, m := range methods {
		if b, err = m.append(b, page); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// known reports why the parameter of a method cannot be written, whatever its texts are.
func (p Parameter) known(method string) error {
	if p.Flags&ParameterFlagAttributes != 0 && p.Attributes == nil {
		return fmt.Errorf("%s.%s: %w", method, p.Name, unsupported("its attributes could not be read"))
	}
	return nil
}

func (m Method) append(b []byte, page CodePage) ([]byte, error) {
	parameters := len(m.Parameters)
	if parameters > math.MaxUint16 {
		return nil, malformed("method %q has more than 65535 parameters", m.Name)
	}
	lengths, texts, err := appendTexts(nil, page, m.Name, m.ReturnType, m.Comment)
	if err != nil {
		return nil, err
	}
	start := len(b)
	for _, v := range []uint32{0, 1, m.VTableIndex, m.ReturnSize, m.ReturnAlign, 0, 0, 0, 0, 0, m.ReturnDataType, m.Flags &^ MethodFlagAttributes} {
		b = le.AppendUint32(b, v)
	}
	b = le.AppendUint16(append(b, lengths...), uint16(parameters))
	b = append(b, texts...)
	for _, p := range m.Parameters {
		lengths, texts, err := appendTexts(nil, page, p.Name, p.Type, p.Comment)
		if err != nil {
			return nil, err
		}
		if err := p.known(m.Name); err != nil {
			return nil, err
		}
		flags := p.Flags &^ ParameterFlagAttributes
		if len(p.Attributes) > 0 {
			flags |= ParameterFlagAttributes
			if texts, err = appendAttributes(texts, p.Attributes, page); err != nil {
				return nil, err
			}
		}
		for _, v := range []uint32{uint32(parameterFixed + len(texts)), p.Size, p.Align, p.DataType, flags, 0, 0, 0, 0, 0} {
			b = le.AppendUint32(b, v)
		}
		b = append(append(le.AppendUint16(b, p.LengthIs), lengths...), texts...)
	}
	return withSize(b, start, uint64(len(b[start:])))
}

// uint32 reads all 32 bits, which uint does not.
func (c *cursor) uint32() uint32 {
	var raw [4]byte
	copy(raw[:], c.take(4))
	return le.Uint32(raw[:])
}

// entry takes an entry that starts with its length, without that.
func (c *cursor) entry() *cursor {
	size := c.uint(4)
	if size < 4 {
		c.bad = true
		return c
	}
	return &cursor{b: c.take(uint64(size) - 4), bad: c.bad, page: c.page}
}

// parseMethods reads the methods of a type. It returns nil when one is not as
// expected; c is behind all of them then, if their lengths allow it.
func parseMethods(c *cursor) []Method {
	out, good := []Method{}, true
	for n := c.uint(2); n > 0 && !c.bad; n-- {
		e := c.entry()
		if c.bad {
			return nil
		}
		m, ok := parseMethod(e)
		if good = good && ok; good {
			out = append(out, m)
		}
	}
	if c.bad || !good {
		return nil
	}
	return out
}

func parseMethod(c *cursor) (Method, bool) {
	if c.uint32() != 1 {
		return Method{}, false
	}
	m := Method{VTableIndex: c.uint32(), ReturnSize: c.uint32(), ReturnAlign: c.uint32()}
	c.take(4 + 16) // reserved, GUID
	m.ReturnDataType, m.Flags = c.uint32(), c.uint32()
	name, typ, comment, parameters := c.uint(2), c.uint(2), c.uint(2), c.uint(2)
	m.Name, m.ReturnType, m.Comment = c.text(name), c.text(typ), c.text(comment)
	for ; parameters > 0 && !c.bad; parameters-- {
		e := c.entry()
		p := Parameter{Size: e.uint32(), Align: e.uint32(), DataType: e.uint32(), Flags: e.uint32()}
		e.take(4 + 16)
		p.LengthIs = uint16(e.uint(2) & math.MaxUint16)
		name, typ, comment := e.uint(2), e.uint(2), e.uint(2)
		p.Name, p.Type, p.Comment = e.text(name), e.text(typ), e.text(comment)
		if e.bad {
			return Method{}, false
		}
		if p.Flags&ParameterFlagAttributes != 0 {
			p.Attributes = e.attributes()
		}
		m.Parameters = append(m.Parameters, p)
	}
	return m, !c.bad
}

// Method finds a method of a type, or of the type that an alias stands for. The
// name is not case-sensitive.
//
// It fails with [ErrNoMethod], or with [ErrMalformed] when the device describes
// the methods of the type in a way that this package cannot read, when two of
// them differ in upper and lower case only, or when the name cannot be that of a
// method; see [MethodAddress]. A device may not list the methods that a function
// block inherits.
func (t *Types) Method(typ, name string) (Method, error) {
	if _, err := MethodAddress("instance", name); err != nil {
		return Method{}, err
	}
	at := typ
	for range t.depthLimit() {
		i, ok := t.composed(at)
		if !ok {
			break
		}
		e := &t.list[i]
		if e.Flags&TypeFlagMethods != 0 {
			if e.Methods == nil {
				return Method{}, malformed("the methods of %s", e.Name)
			}
			found := -1
			for n, m := range e.Methods {
				if !strings.EqualFold(m.Name, name) {
					continue
				}
				if found >= 0 {
					return Method{}, malformed("%s has two methods %s", e.Name, name)
				}
				found = n
			}
			if found >= 0 {
				return e.Methods[found], nil
			}
			break
		}
		if len(e.Dimensions)+len(e.Members) > 0 {
			break
		}
		if at, ok = t.under(i); !ok {
			break
		}
	}
	return Method{}, fmt.Errorf("%w: %s of %s", ErrNoMethod, name, typ)
}

// MethodCodec converts the inputs and the result of one method. The inputs
// follow each other in the order of the declaration, and so do the return value
// and the outputs, both without padding. An array has its declared bytes. What is
// both an input and an output, such as a VAR_IN_OUT, is in both. Beckhoff does not
// document that: it is observed, see docs/STANDARDS.md. A MethodCodec does not change,
// and any number of goroutines may use it.
//
// A POINTER TO BYTE (or USINT, SINT) with the attribute TcRpcLengthIs stands for the bytes
// that it points to, as many as another input says: a []byte here. That input is a value
// like any other, and it has to fit the bytes.
type MethodCodec struct {
	types           *Types
	method          Method
	inputs, outputs []argument
	in, out         int // bytes, without those behind pointers
	counted         bool
	limit           int // for each direction
	memory          int64
}

// argument is a parameter in one direction.
type argument struct {
	Parameter
	length int // the index of the input that has its length; -1 without
}

// MethodCodec checks that a method can be called with values. It refuses with
// [ErrUnsupportedType] what could not be converted safely, so that nothing runs
// whose result cannot be read:
//
//   - a method that the device flags as not callable
//   - a parameter that is neither an input nor an output
//   - a pointer, except one to bytes whose length an integer in front of it has
//   - a type that [Types.Encode] refuses, for an output too
//   - a type that is not described down to its elementary types. For values
//     alone, an ADS data type ID is enough
//   - a flag that says that a type or a member is an address, or that is not
//     known to be harmless
//   - a size or a data type ID that contradicts the type
//
// So adding types to a table never changes how a method is converted.
func (t *Types) MethodCodec(m Method) (*MethodCodec, error) {
	if _, err := MethodAddress("instance", m.Name); err != nil {
		return nil, err
	}
	if m.Flags&MethodFlagNotCallable != 0 {
		return nil, unsupported("method %s is flagged as not callable", m.Name)
	}
	c := &MethodCodec{types: t, method: m, memory: 2 * structureMemory(2*len(m.Parameters))}
	signature := t.signature(true)
	// One budget for all parameters: a table can name the same large type in
	// each of them.
	decode, encode := t.conversion(), t.conversion()
	encode.anyNumber = true // 0 may be outside a subrange
	c.limit = decode.bytes
	check := func(what, typ string, id, size uint32, total *int) error {
		n, err := t.SizeOf(typ)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if int64(n) != int64(size) {
			return fmt.Errorf("%s: %w", what, unsupported("%d bytes, but %s has %d", size, typ, n))
		}
		if n > c.limit-*total {
			return fmt.Errorf("%s: %w: the values have more than %d bytes", what, ErrTypeLimit, c.limit)
		}
		*total += n
		d, err := signature.value(typ, id, int64(n), 0)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		c.memory = atMost(c.memory + d.memory)
		// The bytes between members, and the limits, show with a value of zeros.
		v, err := decode.decode(typ, id, encodingDefault, make([]byte, n))
		if err == nil {
			err = encode.encode(typ, id, encodingDefault, v, make([]byte, n))
		}
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	}
	if m.ReturnType != "" || m.ReturnSize != 0 {
		if err := check("return value of "+m.Name, m.ReturnType, m.ReturnDataType, m.ReturnSize, &c.out); err != nil {
			return nil, err
		}
	}
	names, places := map[string]bool{}, make([]int, len(m.Parameters)) // among the inputs; -1 for none
	for i, p := range m.Parameters {
		what := m.Name + "." + p.Name
		key := strings.ToUpper(p.Name)
		if p.Name == "" || names[key] {
			return nil, malformed("%s: two parameters with that name, or none", what)
		}
		names[key] = true
		const both = ParameterFlagIn | ParameterFlagOut
		known := both | ParameterFlagReference | ParameterFlagAttributes
		if p.LengthIs != 0 {
			known |= ParameterFlagOutPointer
		}
		if p.Flags&both == 0 || p.Flags&^known != 0 {
			return nil, unsupported("%s: a parameter with the flags %#x", what, p.Flags)
		}
		a := argument{p, -1}
		if p.LengthIs != 0 {
			if !toBytes(p.Type) {
				return nil, unsupported("%s: the length of a %s is in another parameter", what, p.Type)
			}
			of := int(p.LengthIs) - 1
			if of >= i || places[of] < 0 || !t.integer(m.Parameters[of]) {
				return nil, unsupported("%s: its length is not in an integer in front of it", what)
			}
			a.length, c.counted = places[of], true
		}
		add := func(list *[]argument, total *int) error {
			*list = append(*list, a)
			if a.length >= 0 {
				return nil
			}
			return check(what, p.Type, p.DataType, p.Size, total)
		}
		if places[i] = -1; p.Flags&ParameterFlagIn != 0 {
			places[i] = len(c.inputs)
			if err := add(&c.inputs, &c.in); err != nil {
				return nil, err
			}
		}
		if p.Flags&ParameterFlagOut != 0 {
			if err := add(&c.outputs, &c.out); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

// toBytes reports whether a type is a pointer to single bytes. For anything larger, no
// source says whether the length counts bytes or elements.
func toBytes(typ string) bool {
	f := strings.Fields(strings.ToUpper(typ))
	return len(f) == 3 && f[0] == "POINTER" && f[1] == "TO" && (f[2] == "BYTE" || f[2] == "USINT" || f[2] == "SINT")
}

func (t *Types) integer(p Parameter) bool {
	v := t.resolve(p.Type)
	return v.elementary && (v.value.kind == kindInt || v.value.kind == kindUint)
}

// Method returns the method. Do not change what it holds.
func (c *MethodCodec) Method() Method { return c.method }

// Counted reports whether inputs say how long another input or an output is. Without that,
// every call has the same sizes.
func (c *MethodCodec) Counted() bool { return c.counted }

// InputSize returns the length of the encoded inputs, without the bytes behind pointers.
func (c *MethodCodec) InputSize() int { return c.in }

// ResultSize returns the length of the encoded return value and outputs, without the
// bytes behind pointers.
func (c *MethodCodec) ResultSize() int { return c.out }

// Sizes returns the lengths of one call: of the inputs that b starts with, and of the
// result that belongs to them. Without [MethodCodec.Counted], they are always the same, and
// b is not looked at.
func (c *MethodCodec) Sizes(b []byte) (in, out int, err error) {
	if !c.counted {
		return c.in, c.out, nil
	}
	lengths, in, err := c.lengths(b)
	if err != nil {
		return 0, 0, err
	}
	out = c.out
	for _, a := range c.outputs {
		if a.length >= 0 {
			if lengths[a.length] > c.limit-out {
				return 0, 0, fmt.Errorf("%w: the result of %s has more than %d bytes", ErrTypeLimit, c.method.Name, c.limit)
			}
			out += lengths[a.length]
		}
	}
	return in, out, nil
}

// lengths returns the numbers in the integers among the inputs that are lengths, by their index, and
// where the inputs end.
func (c *MethodCodec) lengths(b []byte) (lengths []int, end int, err error) {
	lengths = make([]int, len(c.inputs))
	for i, a := range c.inputs {
		n := a.size(lengths)
		if n > c.limit-end {
			return nil, 0, c.tooLong(a)
		}
		if n > len(b)-end {
			return nil, 0, malformed("the inputs of %s end after %d bytes, inside %s", c.method.Name, len(b), a.Name)
		}
		if c.isLength(i) {
			if lengths[i], err = c.length(a, b[end:][:n]); err != nil {
				return nil, 0, err
			}
		}
		end += n
	}
	return lengths, end, nil
}

// tooLong is the error for an argument that ends behind the limit of all together.
func (c *MethodCodec) tooLong(a argument) error {
	return fmt.Errorf("%s: %w: the values have more than %d bytes", a.Name, ErrTypeLimit, c.limit)
}

func (c *MethodCodec) isLength(input int) bool {
	is := func(a argument) bool { return a.length == input }
	return slices.ContainsFunc(c.inputs, is) || slices.ContainsFunc(c.outputs, is)
}

// size returns the bytes of an argument in a call with those lengths.
func (a argument) size(lengths []int) int {
	if a.length >= 0 {
		return lengths[a.length]
	}
	return int(a.Size)
}

// length reads the number in an input.
func (c *MethodCodec) length(a argument, b []byte) (int, error) {
	v, err := c.types.Decode(a.Type, b)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", a.Name, err)
	}
	n, _ := v.(uint64)
	if s, ok := v.(int64); ok {
		if s < 0 {
			return 0, malformed("%s of %s is a length of %d", a.Name, c.method.Name, s)
		}
		n = uint64(s)
	}
	if n > uint64(c.limit) {
		return 0, fmt.Errorf("%w: %s of %s is a length of %d, the limit is %d", ErrTypeLimit, a.Name, c.method.Name, n, c.limit)
	}
	return int(n), nil
}

// Memory returns how many bytes DecodeInputs and EncodeResult allocate
// together, at most and about. For small values in large arrays, that is many
// times what is sent. What is behind pointers comes on top, once for each direction.
func (c *MethodCodec) Memory() int64 { return c.memory + c.memory/4 + int64(c.out) }

// EncodeInputs converts the inputs, by the names that the method has for them.
// Each is needed, and any other name is an error: [ErrValue].
func (c *MethodCodec) EncodeInputs(values map[string]any) ([]byte, error) {
	return c.encode(c.types.conversion(), make([]byte, 0, c.in), c.inputs, values, nil)
}

// DecodeInputs converts the inputs back.
func (c *MethodCodec) DecodeInputs(b []byte) (map[string]any, error) {
	in, _, err := c.Sizes(b)
	if err != nil {
		return nil, err
	}
	if len(b) != in {
		return nil, malformed("%d bytes for the inputs of %s, want %d", len(b), c.method.Name, in)
	}
	return c.decode(b, c.inputs, b)
}

// EncodeResult converts the return value and the outputs of a call with those
// encoded inputs; see [MethodCodec.Sizes]. For a method without a return value, returned must be nil. Each output is needed, and any other
// name is an error: [ErrValue].
func (c *MethodCodec) EncodeResult(inputs []byte, returned any, outputs map[string]any) ([]byte, error) {
	_, size, err := c.Sizes(inputs)
	if err != nil {
		return nil, err
	}
	b, conv := make([]byte, c.method.ReturnSize, size), c.types.conversion()
	if c.method.ReturnType != "" {
		if err := conv.encode(c.method.ReturnType, c.method.ReturnDataType, c.method.encoding(), returned, b); err != nil {
			return nil, fmt.Errorf("return value: %w", err)
		}
	} else if returned != nil {
		return nil, fmt.Errorf("%w: %s has no return value", ErrValue, c.method.Name)
	}
	return c.encode(conv, b, c.outputs, outputs, inputs)
}

// DecodeResult converts the return value, nil for a method without one, and the
// outputs back. inputs are the encoded inputs of the call; see
// [MethodCodec.Sizes].
func (c *MethodCodec) DecodeResult(inputs, b []byte) (returned any, outputs map[string]any, err error) {
	_, size, err := c.Sizes(inputs)
	if err != nil {
		return nil, nil, err
	}
	if len(b) != size {
		return nil, nil, malformed("%d bytes for the result of %s, want %d", len(b), c.method.Name, size)
	}
	if c.method.ReturnType != "" {
		if returned, err = c.types.conversion().decode(c.method.ReturnType, c.method.ReturnDataType, c.method.encoding(), b[:c.method.ReturnSize]); err != nil {
			return nil, nil, fmt.Errorf("return value: %w", err)
		}
	}
	if outputs, err = c.decode(b[c.method.ReturnSize:], c.outputs, inputs); err != nil {
		return nil, nil, err
	}
	return returned, outputs, nil
}

// encode appends the values. inputs are the encoded ones that have the lengths; nil when
// the inputs themselves are encoded.
func (c *MethodCodec) encode(conv *conversion, b []byte, list []argument, values map[string]any, inputs []byte) ([]byte, error) {
	lengths := make([]int, len(c.inputs))
	if c.counted && inputs != nil {
		lengths, _, _ = c.lengths(inputs) // which Sizes has checked
	}
	for i, a := range list {
		v, ok := values[a.Name]
		if !ok {
			return nil, fmt.Errorf("%w: %s needs a value for %q", ErrValue, c.method.Name, a.Name)
		}
		if a.length >= 0 {
			raw, ok := v.([]byte)
			if n := lengths[a.length]; !ok || len(raw) != n {
				return nil, fmt.Errorf("%w: %s takes a []byte with the %d bytes that %s says, not %T with %d", ErrValue, a.Name, n, c.inputs[a.length].Name, v, len(raw))
			}
			if len(raw) > c.limit-len(b) {
				return nil, c.tooLong(a)
			}
			b = append(b, raw...)
			continue
		}
		start := len(b)
		if int(a.Size) > c.limit-start {
			return nil, c.tooLong(a)
		}
		b = append(b, make([]byte, a.Size)...)
		err := conv.encode(a.Type, a.DataType, a.encoding(), v, b[start:])
		if err == nil && inputs == nil && c.counted && c.isLength(i) {
			lengths[i], err = c.length(a, b[start:])
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
	}
	if len(values) != len(list) { // each of the list was in it
		return nil, fmt.Errorf("%w: %s takes %d values, not %d", ErrValue, c.method.Name, len(list), len(values))
	}
	return b, nil
}

func (c *MethodCodec) decode(b []byte, list []argument, inputs []byte) (map[string]any, error) {
	var lengths []int
	if c.counted {
		lengths, _, _ = c.lengths(inputs) // which Sizes has checked
	}
	conv, out := c.types.conversion(), make(map[string]any, len(list))
	for _, a := range list {
		part := b[:a.size(lengths)]
		if b = b[len(part):]; a.length >= 0 {
			out[a.Name] = bytes.Clone(part)
			continue
		}
		v, err := conv.decode(a.Type, a.DataType, a.encoding(), part)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
		out[a.Name] = v
	}
	return out, nil
}
