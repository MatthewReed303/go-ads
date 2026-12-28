// SPDX-License-Identifier: MIT

package adscodec

import (
	"encoding/binary"
	"fmt"
	"math"
	"reflect"
	"strings"
)

// VariantType is the name of the type VARIANT in the tables of a device. The bytes of such
// a variable hold an address, and not the value: that has a name of its own, [VariantName].
const VariantType = "VARIANTTYPE"

// VariantName returns the name under which a device gives the value of a VARIANT, in the
// form that [Types.DecodeVariant] reads.
func VariantName(symbol string) string { return symbol + "$" }

const (
	variantHeader = 24
	variantData   = 8 // at least, behind the header
	variantBool   = 11
)

// Variant is the value of a VARIANT, with its type. The zero value is an empty one.
type Variant struct {
	// Type is the name of the type of the value, such as "INT", "STRING(5)" or
	// "ST_Motor", and for an array that of its elements. It is empty for an empty one.
	Type string
	// Value is as [Types.Decode] returns it. For an Array it is a slice, []any when it was
	// decoded.
	Value any
	// Array says that the VARIANT has an array of its own, with a number of elements that
	// is no part of the type.
	Array bool
}

// IsVariant reports whether a type is a VARIANT, or another name of it. An array of them is
// not one: each element is.
func (t *Types) IsVariant(typ string) bool {
	for range t.depthLimit() { // elementary types can stand for each other in a circle
		if strings.EqualFold(typ, VariantType) {
			return true
		}
		i, ok := t.find(typ)
		if ok = ok && len(t.list[i].Dimensions) == 0; ok {
			typ, ok = t.under(i)
		}
		if !ok {
			return false
		}
	}
	return false
}

// variantEntry reports a VARIANT as a value of its own kind: its bytes are an address.
func variantEntry(e *DataType) error {
	if strings.EqualFold(e.Name, VariantType) {
		return unsupported("a VARIANT is read by the name of its symbol, and not as a part")
	}
	return nil
}

// holdsVariant reports whether a value of a type has a VARIANT in it. Then it has another
// form inside a VARIANT, which is not supported.
func (t *Types) holdsVariant(typ string) bool {
	seen := map[int]bool{} // also ends a structure with a pointer to its own type
	for todo := []string{typ}; len(todo) > 0; {
		name := todo[0]
		todo = todo[1:]
		if strings.EqualFold(name, VariantType) {
			return true
		}
		i, ok := t.find(name)
		if !ok || seen[i] || isPointer(name) {
			continue
		}
		seen[i] = true
		todo = append(todo, t.list[i].Type)
		for _, m := range t.list[i].Members {
			todo = append(todo, m.Type)
		}
	}
	return false
}

// DecodeVariant converts the bytes that a device gives for the value of a VARIANT. The type
// is the one with the GUID in it. When t has none with that GUID, an elementary type or a
// STRING is still known by the number of its type.
//
// A structure with a VARIANT in it gives [ErrUnsupportedType], and so does a type that t
// does not have.
func (t *Types) DecodeVariant(b []byte) (Variant, error) {
	return t.conversion().decodeVariant(b)
}

// decodeMember converts a VARIANT that is part of a value. It counts for that value.
func (c *conversion) decodeMember() (Variant, error) {
	name, ask := c.path, c.variant
	b, err := ask(name)
	if err != nil {
		return Variant{}, err
	}
	c.variant = nil // one in it has no name
	defer func() { c.variant = ask }()
	v, err := c.decodeVariant(b)
	if err != nil {
		return Variant{}, fmt.Errorf("%s: %w", name, err)
	}
	return v, nil
}

func (c *conversion) decodeVariant(b []byte) (Variant, error) {
	v, count, data, err := c.Types.variant(b)
	if err != nil || v.Type == "" {
		return Variant{}, err
	}
	list := make([]any, max(count, 1))
	if c.Types == nil {
		c.left = len(list) // elementary values only
	}
	each := len(data) / len(list)
	for i := range list {
		if list[i], err = c.decode(v.Type, 0, encodingDefault, data[i*each:][:each]); err != nil {
			return Variant{}, err
		}
	}
	if v.Value = list[0]; v.Array {
		v.Value = list
	}
	return v, nil
}

// CheckVariant reports whether [Types.DecodeVariant] would know the type in b, and b has the
// size for it. It does not look at the value, and allocates little.
func (t *Types) CheckVariant(b []byte) error {
	_, _, _, err := t.variant(b)
	return err
}

// variant returns what is in the header of a VARIANT, and its data. Without a type it is empty.
func (t *Types) variant(b []byte) (v Variant, count int, data []byte, err error) {
	fail := func(err error) (Variant, int, []byte, error) { return Variant{}, 0, nil, err }
	if len(b) < variantHeader+variantData {
		return fail(malformed("a VARIANT of %d bytes, want at least %d", len(b), variantHeader+variantData))
	}
	id := GUID(b)
	size, number := binary.LittleEndian.Uint32(b[16:]), b[22]
	count = int(binary.LittleEndian.Uint16(b[20:]))
	// The last byte of the header has flags. Nothing says what they mean, and the packages
	// of Beckhoff do not look at them.
	if id == (GUID{}) && size == 0 && count == 0 && number == 0 {
		return fail(nil)
	}
	if uint64(size) > uint64(len(b)-variantHeader) {
		return fail(malformed("a VARIANT with %d bytes in it has only %d", size, len(b)-variantHeader))
	}
	data = b[variantHeader:][:size]
	v = Variant{Type: t.byGUID(id), Array: count > 0}
	if v.Type == "" {
		v.Type = variantName(number, len(data)/max(count, 1))
	}
	if v.Type == "" {
		return fail(unsupported("a VARIANT with a value of the type %s, which is not in the table", id))
	}
	if t.holdsVariant(v.Type) {
		return fail(unsupported("a VARIANT inside %s in a VARIANT", v.Type))
	}
	each, err := t.SizeOf(v.Type)
	if err != nil {
		return fail(err)
	}
	if uint64(size) != uint64(each)*uint64(max(count, 1)) {
		return fail(malformed("a VARIANT with %d bytes for %d of %s, which has %d", size, max(count, 1), v.Type, each))
	}
	return v, count, data, nil
}

// EncodeVariant converts a value to the bytes that a device takes for a VARIANT. The type
// has to be in t with a GUID, or be a STRING with a length: a device tells the type by its
// GUID. What [Types.Encode] refuses is refused here too, and the [TypeLimits] are for all
// elements together, as in DecodeVariant.
func (t *Types) EncodeVariant(v Variant) ([]byte, error) {
	if v.Type == "" {
		if v.Value != nil || v.Array {
			return nil, fmt.Errorf("%w: a VARIANT with a value of %T and without a type", ErrValue, v.Value)
		}
		return make([]byte, variantHeader+variantData), nil
	}
	if t.holdsVariant(v.Type) {
		return nil, unsupported("a VARIANT inside %s in a VARIANT", v.Type)
	}
	count, list := 0, reflect.Value{}
	if v.Array {
		list = reflect.ValueOf(v.Value)
		if list.Kind() != reflect.Slice && list.Kind() != reflect.Array {
			return nil, fmt.Errorf("%w: %T for an array of %s", ErrValue, v.Value, v.Type)
		}
		if count = list.Len(); count == 0 || count > math.MaxUint16 {
			return nil, fmt.Errorf("%w: an array of %d elements in a VARIANT", ErrValue, count)
		}
	}
	id, number, each, err := t.variantType(v.Type)
	if err != nil {
		return nil, err
	}
	n, c := max(count, 1), t.conversion() // one for all elements, as in DecodeVariant
	if t == nil {
		c.left = n
	}
	if most := min(c.bytes, maxSize-variantHeader); uint64(each)*uint64(n) > uint64(most) {
		return nil, fmt.Errorf("%w: %d of %s in a VARIANT, which can have %d bytes", ErrTypeLimit, n, v.Type, most)
	}
	if n > c.left {
		return nil, fmt.Errorf("%w: a VARIANT with %d values, the limit is %d", ErrTypeLimit, n, c.left)
	}
	if _, err := t.signature(false).value(v.Type, 0, uint64(each), 0); err != nil {
		return nil, err
	}
	b := make([]byte, variantHeader+max(each*n, variantData))
	copy(b, id[:])
	binary.LittleEndian.PutUint32(b[16:], uint32(each*n))
	binary.LittleEndian.PutUint16(b[20:], uint16(count))
	b[22] = number
	for i := range n {
		e := v.Value
		if v.Array {
			e = list.Index(i).Interface()
		}
		if err := c.encode(v.Type, 0, encodingDefault, e, b[variantHeader+i*each:][:each]); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// byGUID returns the name of the type with a GUID, or none.
func (t *Types) byGUID(id GUID) string {
	if n, ok := stringOfGUID(id); ok {
		return fmt.Sprintf("STRING(%d)", n)
	}
	if t == nil || id == (GUID{}) {
		return ""
	}
	for i := range t.list {
		if t.list[i].GUID == id {
			return t.list[i].Name
		}
	}
	return ""
}

// guidOfString is the GUID of a STRING, up to its length in the last four bytes.
var guidOfString = GUID{0x95, 0x19, 0x07, 0x18, 11: 1}

func stringOfGUID(id GUID) (length uint32, ok bool) {
	length = binary.BigEndian.Uint32(id[12:])
	copy(id[12:], []byte{0, 0, 0, 0})
	return length, id == guidOfString && length > 0 && length <= maxStringLen
}

// The numbers of the elementary types in a VARIANT are the ADS data type IDs, except for
// that of BOOL.
var variantNames = map[byte]string{2: "INT", 3: "DINT", 4: "REAL", 5: "LREAL", variantBool: "BOOL", 16: "SINT", 17: "USINT", 18: "UINT", 19: "UDINT", 20: "LINT", 21: "ULINT"}

func variantName(number byte, size int) string {
	if number == 30 && size > 1 {
		return fmt.Sprintf("STRING(%d)", size-1)
	}
	return variantNames[number]
}

// variantType returns the GUID, the number and the size of a type.
func (t *Types) variantType(typ string) (id GUID, number byte, size int, err error) {
	size, err = t.SizeOf(typ)
	if err != nil {
		return id, 0, 0, err
	}
	e, _ := t.Lookup(typ)
	id = e.GUID
	r := t.resolve(typ)
	kind := e.DataType
	if r.elementary {
		kind = r.value.id
	}
	if kind == elementary["BOOL"].id {
		kind = variantBool
	}
	if id == (GUID{}) && r.elementary && r.value.kind == kindString {
		id = guidOfString
		binary.BigEndian.PutUint32(id[12:], uint32(size-1))
	}
	if len(e.Dimensions) > 0 {
		return id, 0, 0, unsupported("%s in a VARIANT: give the type of the elements, and set Array", typ)
	}
	if id == (GUID{}) {
		return id, 0, 0, unsupported("%s in a VARIANT: the device does not give the GUID of the type", typ)
	}
	if kind > math.MaxUint8 {
		return id, 0, 0, unsupported("%s in a VARIANT: its data type ID is %d", typ, kind)
	}
	return id, byte(kind), size, nil
}
