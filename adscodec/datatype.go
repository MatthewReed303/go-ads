// SPDX-License-Identifier: MIT

package adscodec

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// Flags of a [DataType]; a device may set others.
const (
	TypeFlagDataType uint32 = 1 << 0 // an entry of the table
	TypeFlagDataItem uint32 = 1 << 1 // a member
	// TypeFlagOversampling is that of an array with the samples of one cycle. It has one
	// more element without a place in it, whose name has a T and the number of samples as
	// the index: "Main.a[T4]" for four.
	TypeFlagOversampling uint32 = 1 << 4
	TypeFlagBitValues    uint32 = 1 << 5  // offset and size of a member count bits
	TypeFlagProperty     uint32 = 1 << 6  // a property: it has no bytes in the structure
	TypeFlagGUID         uint32 = 1 << 7  // the entry has a GUID
	TypeFlagCopyMask     uint32 = 1 << 9  // the entry has a copy mask
	TypeFlagMethods      uint32 = 1 << 11 // the entry has methods
	TypeFlagAttributes   uint32 = 1 << 12 // the entry has attributes
	TypeFlagEnum         uint32 = 1 << 13 // the entry has the names of an enumeration
	TypeFlagStatic       uint32 = 1 << 17 // a static member: it has no bytes in the structure
	TypeFlagAnySize      uint32 = 1 << 20 // an array whose length another variable has; see [AttributeArrayLength]
	TypeFlagRefactor     uint32 = 1 << 24 // the entry has earlier names, which this package does not read
	TypeFlagTargets      uint32 = 1 << 28 // the entry has the Targets of a pointer or reference
	TypeFlagEnumInfo     uint32 = 1 << 29 // the names of the enumeration have comments and attributes
	TypeFlagExtended     uint32 = 1 << 31 // the entry has ExtendedFlags
)

// AttributeArrayLength is the attribute of a pointer to an array in a structure: its value
// is the name of the member that has the number of elements.
const AttributeArrayLength = "TcArrayLengthIs"

// typeFlagsData are the flags that announce data behind the members. [DataType]
// does not keep the copy mask, the levels of software protection (1<<18) and the earlier
// names. How long the last are is not known, so nothing behind them can be read.
const typeFlagsData = TypeFlagGUID | TypeFlagCopyMask | TypeFlagMethods | TypeFlagAttributes | TypeFlagEnum |
	1<<18 | TypeFlagRefactor | TypeFlagTargets | TypeFlagEnumInfo | TypeFlagExtended

// OffsetNone is the offset of a member that has no bytes in the structure.
const OffsetNone uint32 = math.MaxUint32

// DataType is an entry of the type table of a device, or a member of one.
type DataType struct {
	Name string // of the type, or of the member
	// Type is the type under it: that of a member, the elements of an array,
	// or what an alias, a subrange or an enumeration stands for. It is empty
	// for a structure, and on most devices for an elementary type.
	Type       string
	Comment    string
	Size       uint32 // in bytes; in bits for a member with TypeFlagBitValues
	Offset     uint32 // of a member, in the unit of Size
	DataType   uint32 // ADS data type ID; see [DataTypeID]
	Flags      uint32 // TypeFlag bits
	Dimensions []Dimension
	Members    []DataType
	GUID       GUID // zero when the device does not send one
	// Methods of a function block that can be called through ADS. It is nil when
	// a device sends them in a form that this package cannot read, although
	// TypeFlagMethods is set.
	Methods []Method
	// Attributes of the declaration. It is nil when a device sends them in a form
	// that this package cannot read, although TypeFlagAttributes is set.
	Attributes []Attribute
	// Enum has the names of an enumeration. It is nil when a device sends them
	// in a form that this package cannot read, although TypeFlagEnum is set.
	Enum []EnumValue
	// ExtendedFlags are there with TypeFlagExtended. No source says what the bits mean.
	ExtendedFlags uint32
	// Targets are the GUIDs of the types behind a pointer or a reference. It is nil when
	// they could not be read, although TypeFlagTargets is set.
	Targets []GUID
}

// GUID identifies a type, in the byte order of the protocol: the first three fields
// have their lowest byte first.
type GUID [16]byte

// String returns the usual form, such as 18071995-0000-0000-0000-000000000019.
func (g GUID) String() string {
	return fmt.Sprintf("%08X-%04X-%04X-%X-%X", le.Uint32(g[:]), le.Uint16(g[4:]), le.Uint16(g[6:]), g[8:10], g[10:])
}

// Dimension is one dimension of an array.
type Dimension struct {
	Lower  int32 // index of the first element
	Length uint32
}

// EnumValue is a name of an enumeration.
type EnumValue struct {
	Name  string
	Value any // int64 or uint64, as [DecodeValue] gives it

	// The comment and the attributes of the name, which TwinCAT sends from version
	// 3.1.4026. Attributes is nil when there are none, or when they could not be read.

	Comment    string
	Attributes []Attribute
}

const (
	typeFixed = 42
	// maxTypeNesting bounds members in members of one entry. TwinCAT has one
	// level: a structure in a structure is an entry of its own.
	maxTypeNesting = 16
)

// numbers are the elementary types of the ADS data type IDs.
var numbers = map[uint32]string{
	2: "INT", 3: "DINT", 4: "REAL", 5: "LREAL", 16: "SINT", 17: "USINT", 18: "UINT", 19: "UDINT", 20: "LINT", 21: "ULINT", 33: "BOOL",
}

// enumType returns the elementary type of an enumeration.
func (t DataType) enumType() (string, bool) {
	name, ok := numbers[t.DataType]
	if !ok {
		return "", false
	}
	v := elementary[name]
	return name, (v.kind == kindInt || v.kind == kindUint) && int64(v.size) == int64(t.Size)
}

// Append appends the encoded entry to b. Of the data that flags can announce
// behind the members, it writes what a DataType has, and clears the flags of the rest,
// which do not matter for a value: earlier names and levels of software protection.
// It fails with [ErrUnsupportedType] for a copy mask, which does matter and which
// a DataType does not keep, and for methods, attributes, targets or extended flags
// that could not be read: without the flag, the entry would look safe. It sets TypeFlagDataType,
// and TypeFlagDataItem in the members.
func (t DataType) Append(b []byte) ([]byte, error) { return t.append(b, 0, 0, 0) }

// known reports why the entry cannot be written, whatever its texts are.
func (t DataType) known(nesting int) error {
	if nesting > maxTypeNesting {
		return malformed("members of %q nest more than %d levels", t.Name, maxTypeNesting)
	}
	if t.Flags&TypeFlagCopyMask != 0 {
		return fmt.Errorf("%s: %w", t.Name, unsupported("its copy mask is not known"))
	}
	if t.ExtendedFlags == ExtendedFlagsUnknown || t.Flags&TypeFlagTargets != 0 && t.Targets == nil {
		return fmt.Errorf("%s: %w", t.Name, unsupported("its extended flags or its targets could not be read"))
	}
	if t.Flags&TypeFlagMethods != 0 && t.Methods == nil {
		return fmt.Errorf("%s: %w", t.Name, unsupported("its methods could not be read"))
	}
	if t.Flags&TypeFlagAttributes != 0 && t.Attributes == nil {
		return fmt.Errorf("%s: %w", t.Name, unsupported("its attributes could not be read"))
	}
	return nil
}

// append appends the entry. index is its place among the members of its type.
func (t DataType) append(b []byte, index uint32, nesting int, page CodePage) ([]byte, error) {
	if err := t.known(nesting); err != nil {
		return nil, err
	}
	dimensions, members, methodCount, names, targets := len(t.Dimensions), len(t.Members), len(t.Methods), len(t.Enum), len(t.Targets)
	if dimensions > math.MaxUint16 || members > math.MaxUint16 || methodCount > math.MaxUint16 || names > math.MaxUint16 || targets > math.MaxUint16 {
		return nil, malformed("type %q has more than 65535 dimensions, members, methods, names or targets", t.Name)
	}
	methods := t.Flags&TypeFlagMethods != 0 || len(t.Methods) > 0
	flags := t.Flags &^ typeFlagsData
	if t.GUID != (GUID{}) {
		flags |= TypeFlagGUID
	}
	if methods {
		flags |= TypeFlagMethods
	}
	if len(t.Attributes) > 0 {
		flags |= TypeFlagAttributes
	}
	if len(t.Enum) > 0 {
		flags |= TypeFlagEnum
	}
	if slices.ContainsFunc(t.Enum, EnumValue.described) {
		flags |= TypeFlagEnumInfo
	}
	if t.Flags&TypeFlagExtended != 0 || t.ExtendedFlags != 0 {
		flags |= TypeFlagExtended
	}
	if t.Targets != nil {
		flags |= TypeFlagTargets
	}
	if nesting == 0 {
		flags |= TypeFlagDataType
	} else {
		flags |= TypeFlagDataItem
	}
	start := len(b)
	for _, v := range []uint32{0, 1, index, 0, t.Size, t.Offset, t.DataType, flags} {
		b = le.AppendUint32(b, v)
	}
	var texts []byte
	for _, s := range []string{t.Name, t.Type, t.Comment} {
		enc, err := page.encode(s)
		if err != nil {
			return nil, err
		}
		n := len(enc)
		if n > math.MaxUint16 {
			return nil, malformed("type text of %d bytes, want 65535 or less", n)
		}
		b = le.AppendUint16(b, uint16(n))
		texts = append(append(texts, enc...), 0)
	}
	b = le.AppendUint16(b, uint16(dimensions))
	b = le.AppendUint16(b, uint16(members))
	b = append(b, texts...)
	for _, d := range t.Dimensions {
		b = le.AppendUint32(le.AppendUint32(b, uint32(d.Lower)), d.Length)
	}
	var err error
	for _, m := range t.Members {
		if b, err = m.append(b, index, nesting+1, page); err != nil {
			return nil, err
		}
		index++
	}
	if flags&TypeFlagGUID != 0 {
		b = append(b, t.GUID[:]...)
	}
	if methods {
		if b, err = appendMethods(le.AppendUint16(b, uint16(methodCount)), t.Methods, page); err != nil {
			return nil, err
		}
	}
	if len(t.Attributes) > 0 {
		if b, err = appendAttributes(b, t.Attributes, page); err != nil {
			return nil, err
		}
	}
	if len(t.Enum) > 0 {
		if b, err = t.appendEnum(b, uint16(names), page); err != nil {
			return nil, err
		}
	}
	if flags&TypeFlagExtended != 0 {
		b = le.AppendUint32(b, t.ExtendedFlags)
	}
	if t.Targets != nil {
		b = le.AppendUint16(b, uint16(targets))
		for _, g := range t.Targets {
			b = append(b, g[:]...)
		}
	}
	if flags&TypeFlagEnumInfo != 0 {
		for _, e := range t.Enum {
			if b, err = e.appendInfo(b, page); err != nil {
				return nil, err
			}
		}
	}
	return withSize(b, start, uint64(len(b[start:])))
}

// appendEnum appends the names of an enumeration, of which there are count.
func (t DataType) appendEnum(b []byte, count uint16, page CodePage) ([]byte, error) {
	typ, ok := t.enumType()
	if !ok {
		return nil, malformed("enumeration %q with data type %d and %d bytes", t.Name, t.DataType, t.Size)
	}
	b = le.AppendUint16(b, count)
	for _, e := range t.Enum {
		name, err := page.encode(e.Name)
		if err != nil {
			return nil, err
		}
		n := len(name)
		if n > math.MaxUint8 {
			return nil, malformed("enumeration name of %d bytes, want 255 or less", n)
		}
		v, err := EncodeValue(typ, e.Value)
		if err != nil {
			return nil, err
		}
		b = append(append(append(append(b, byte(n)), name...), 0), v...)
	}
	return b, nil
}

// described reports whether there is more to say about a name than its value.
func (e EnumValue) described() bool { return e.Comment != "" || len(e.Attributes) > 0 }

// appendInfo writes the comment and the attributes of a name: the length of all that,
// that of the comment, the number of attributes, and then the two.
func (e EnumValue) appendInfo(b []byte, page CodePage) ([]byte, error) {
	comment, err := page.encode(e.Comment)
	if err != nil {
		return nil, err
	}
	text, count := len(comment), len(e.Attributes)
	if text > math.MaxUint8 || count > math.MaxUint8 {
		return nil, malformed("enumeration name %q with a comment of %d bytes and %d attributes, want 255 or less each", e.Name, text, count)
	}
	attributes, err := appendAttributes(nil, e.Attributes, page)
	if err != nil {
		return nil, err
	}
	attributes = attributes[2:] // their number has one byte here
	n := 4 + text + 1 + len(attributes)
	if n > math.MaxUint16 {
		return nil, malformed("enumeration name %q with a comment and attributes of %d bytes, want 65535 or less", e.Name, n)
	}
	b = append(le.AppendUint16(b, uint16(n)), byte(text), byte(count))
	return append(append(append(b, comment...), 0), attributes...), nil
}

// ParseDataType decodes the entry at the start of b and returns the bytes
// after it. Fields a device adds at the end of an entry are skipped.
func ParseDataType(b []byte) (DataType, []byte, error) { return CodePage(0).ParseDataType(b) }

// ParseDataType is the function [ParseDataType] with this code page.
func (p CodePage) ParseDataType(b []byte) (DataType, []byte, error) {
	return parseDataType(b, 0, p, parseBudget(len(b)), false)
}

// ParseDataTypeLayout is [CodePage.ParseDataType] for a reader that only converts
// values: the entry comes without its comment and its methods, and without those of
// its members and of the names of its enumeration. They are passed over by their
// length and nothing is made of them, so that an entry costs what is kept of it.
func (p CodePage) ParseDataTypeLayout(b []byte) (DataType, []byte, error) {
	return parseDataType(b, 0, p, parseBudget(len(b)), true)
}

// parseBudget is the memory that the entries of a table of n bytes may take.
func parseBudget(n int) *budget {
	limit := parseMemoryBase + parseMemoryFactor*n
	return &budget{limit, limit}
}

func parseDataType(b []byte, nesting int, page CodePage, room *budget, layout bool) (DataType, []byte, error) {
	fail := func(format string, args ...any) (DataType, []byte, error) {
		return DataType{}, nil, malformed(format, args...)
	}
	if nesting > maxTypeNesting {
		return fail("type members nest more than %d levels", maxTypeNesting)
	}
	if len(b) < typeFixed {
		return fail("type entry of %d bytes, want %d or more", len(b), typeFixed)
	}
	n := le.Uint32(b)
	if n < typeFixed || uint64(n) > uint64(len(b)) {
		return fail("type entry announces %d bytes, %d are left", n, len(b))
	}
	entry, rest := b[:n], b[n:]
	if v := le.Uint32(entry[4:]); v != 1 {
		return fail("type entry of version %d, want 1", v)
	}
	t := DataType{Size: le.Uint32(entry[16:]), Offset: le.Uint32(entry[20:]), DataType: le.Uint32(entry[24:]), Flags: le.Uint32(entry[28:])}
	dimensions, members := int(le.Uint16(entry[38:])), int(le.Uint16(entry[40:]))
	b = entry[typeFixed:]
	for i, dst := range []*string{&t.Name, &t.Type, &t.Comment} {
		l := int(le.Uint16(entry[32+2*i:]))
		if len(b) < l+1 || b[l] != 0 {
			return fail("type text %d of %d bytes does not end in the entry", i+1, l)
		}
		var err error
		if layout && dst == &t.Comment {
			b = b[l+1:]
			continue
		}
		if *dst, err = page.decode(b[:l]); err != nil {
			return DataType{}, nil, err
		}
		b = b[l+1:]
	}
	if 8*dimensions+typeFixed*members > len(b) {
		return fail("%d dimensions and %d members do not fit %d bytes", dimensions, members, len(b))
	}
	for ; dimensions > 0; dimensions-- {
		t.Dimensions = append(t.Dimensions, Dimension{int32(le.Uint32(b)), le.Uint32(b[4:])})
		b = b[8:]
	}
	for ; members > 0; members-- {
		m, after, err := parseDataType(b, nesting+1, page, room, layout)
		if err != nil {
			return DataType{}, nil, err
		}
		t.Members, b = append(t.Members, m), after
	}
	c := &cursor{b: b, page: page, layout: layout}
	if t.Flags&TypeFlagGUID != 0 {
		copy(t.GUID[:], c.take(16))
	}
	if t.Flags&TypeFlagCopyMask != 0 {
		c.take(uint64(t.Size))
	}
	switch {
	case t.Flags&TypeFlagMethods == 0:
	case layout:
		for n := c.uint(2); n > 0 && !c.bad; n-- {
			c.entry()
		}
	default:
		t.Methods = parseMethods(c)
	}
	if t.Flags&TypeFlagAttributes != 0 {
		t.Attributes = c.attributes()
	}
	if t.Flags&TypeFlagEnum != 0 {
		t.Enum = t.parseEnum(c)
	}
	if t.Flags&TypeFlagRefactor != 0 {
		c.bad = true
	}
	if t.Flags&TypeFlagExtended != 0 {
		t.ExtendedFlags = c.extended()
	}
	if t.Flags&TypeFlagTargets != 0 {
		t.Targets = c.guids()
	}
	if t.Flags&TypeFlagEnumInfo != 0 {
		parseEnumInfo(c, t.Enum)
	}
	if !room.take(t.own()) { // its members have counted themselves
		return DataType{}, nil, room.over("the type table")
	}
	return t, rest, nil
}

// cursor reads fields one after the other. Once one does not fit, bad stays set.
type cursor struct {
	b      []byte
	bad    bool
	page   CodePage
	layout bool // comments are passed over
}

// comment takes a comment of n bytes and a zero byte, or passes over it.
func (c *cursor) comment(n uint32) string {
	if !c.layout {
		return c.text(n)
	}
	if b := c.take(uint64(n) + 1); len(b) == 0 || b[n] != 0 {
		c.bad = true
	}
	return ""
}

func (c *cursor) take(n uint64) []byte {
	if c.bad || n > uint64(len(c.b)) {
		c.bad = true
		return nil
	}
	out := c.b[:n]
	c.b = c.b[n:]
	return out
}

// uint reads a number of size bytes, of which it keeps 31 bits.
func (c *cursor) uint(size uint64) uint32 {
	var raw [4]byte
	copy(raw[:], c.take(size))
	return le.Uint32(raw[:]) & math.MaxInt32
}

// extended takes the word with more flags.
func (c *cursor) extended() uint32 {
	b := c.take(4)
	if c.bad {
		return ExtendedFlagsUnknown
	}
	return le.Uint32(b)
}

// guids takes a number and as many GUIDs.
func (c *cursor) guids() []GUID {
	b := c.take(16 * uint64(c.uint(2)))
	if c.bad {
		return nil
	}
	out := make([]GUID, len(b)/16)
	for i := range out {
		copy(out[i][:], b[16*i:])
	}
	return out
}

// text takes n bytes and a zero byte.
func (c *cursor) text(n uint32) string {
	b := c.take(uint64(n) + 1)
	if len(b) == 0 || b[n] != 0 {
		c.bad = true
		return ""
	}
	s, err := c.page.decode(b[:n])
	c.bad = err != nil
	return s
}

// parseEnum reads the names of an enumeration from what follows the attributes.
// It returns nil when something is not as expected: the type can be used
// without them. TwinCAT is reported to send attributes that are longer than
// the byte for their length can say; nothing behind those can be read.
func (t DataType) parseEnum(c *cursor) []EnumValue {
	typ, ok := t.enumType()
	if !ok {
		c.bad = true // nothing tells how long the values are
		return nil
	}
	var out []EnumValue
	for n := c.uint(2); n > 0 && !c.bad; n-- {
		name := c.text(c.uint(1))
		raw := c.take(uint64(t.Size))
		if c.bad {
			break
		}
		v, _ := DecodeValue(typ, raw) // an integer of this size
		out = append(out, EnumValue{Name: name, Value: v})
	}
	if c.bad {
		return nil
	}
	return out
}

// parseEnumInfo reads the comments and the attributes of the names of an enumeration, or
// none of them when something is not as expected. A device can add bytes to each.
func parseEnumInfo(c *cursor, names []EnumValue) {
	infos := make([]EnumValue, len(names))
	for i := range infos {
		n := c.uint(2)
		one := &cursor{b: c.take(uint64(max(n, 2) - 2)), bad: c.bad, page: c.page, layout: c.layout}
		comment, attributes := one.uint(1), one.uint(1)
		infos[i].Comment = one.comment(comment)
		for ; attributes > 0 && !one.bad; attributes-- {
			name, value := one.uint(1), one.uint(1)
			infos[i].Attributes = append(infos[i].Attributes, Attribute{one.text(name), one.text(value)})
		}
		if one.bad {
			return
		}
	}
	for i, e := range infos {
		names[i].Comment, names[i].Attributes = e.Comment, e.Attributes
	}
}

// ParseDataTypes decodes a whole type table, which must hold exactly count
// entries. [NewTypes] makes it usable for values.
func ParseDataTypes(b []byte, count uint32) ([]DataType, error) {
	return CodePage(0).ParseDataTypes(b, count)
}

// ParseDataTypes is the function [ParseDataTypes] with this code page.
func (p CodePage) ParseDataTypes(b []byte, count uint32) ([]DataType, error) {
	if uint64(count)*typeFixed > uint64(len(b)) {
		return nil, malformed("%d types do not fit %d bytes", count, len(b))
	}
	// The list has its size from the count, which the bytes bound: one that grows is
	// copied again and again, and has twice its size in use at the last time.
	out := make([]DataType, 0, count)
	room := parseBudget(len(b))
	for ; count > 0; count-- {
		t, rest, err := parseDataType(b, 0, p, room, false)
		if err != nil {
			return nil, err
		}
		out, b = append(out, t), rest
	}
	if len(b) > 0 {
		return nil, malformed("%d bytes after the last type", len(b))
	}
	return out, nil
}

// inline tells whether a member has bytes in its structure.
func (t DataType) inline() bool {
	return t.Offset != OffsetNone && t.Flags&(TypeFlagStatic|TypeFlagProperty) == 0
}

// isPointer tells whether a type is an address. The name says so; no flag does
// on every device. PVOID may have the name of its library in front.
func isPointer(name string) bool {
	name = strings.ToUpper(strings.TrimSpace(name)) // as lookup does
	return strings.HasPrefix(name, "POINTER TO ") || strings.HasPrefix(name, "REFERENCE TO ") ||
		name[strings.LastIndexByte(name, '.')+1:] == "PVOID"
}

// withSize sets the length of an entry of n bytes, which is in front of it.
func withSize(b []byte, start int, n uint64) ([]byte, error) {
	if n > math.MaxUint32 {
		return nil, malformed("an entry of %d bytes", n)
	}
	le.PutUint32(b[start:], uint32(n))
	return b, nil
}
