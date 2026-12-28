// SPDX-License-Identifier: MIT

package adscodec

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

// Attribute is a pragma of a declaration in the PLC program, such as
// {attribute 'TcEncoding' := 'UTF-8'}.
type Attribute struct{ Name, Value string }

// attributes reads a count and the attributes. It returns nil when they are not
// as expected, and never for none of them.
func (c *cursor) attributes() []Attribute {
	out := []Attribute{}
	for n := c.uint(2); n > 0 && !c.bad; n-- {
		name, value := c.uint(1), c.uint(1)
		out = append(out, Attribute{c.text(name), c.text(value)})
	}
	if c.bad {
		return nil
	}
	return out
}

func appendAttributes(b []byte, list []Attribute, page CodePage) ([]byte, error) {
	if len(list) > math.MaxUint16 {
		return nil, malformed("%d attributes, want 65535 or less", len(list))
	}
	b = le.AppendUint16(b, uint16(len(list)))
	for _, a := range list {
		name, err := page.encode(a.Name)
		if err != nil {
			return nil, err
		}
		value, err := page.encode(a.Value)
		if err != nil {
			return nil, err
		}
		if len(name) > math.MaxUint8 || len(value) > math.MaxUint8 {
			return nil, malformed("attribute of %d and %d bytes, want 255 or less each", len(name), len(value))
		}
		b = append(b, byte(len(name)), byte(len(value)))
		b = append(append(append(append(b, name...), 0), value...), 0)
	}
	return b, nil
}

// encoding says what the bytes of a STRING mean.
type encoding uint8

const (
	encodingDefault encoding = iota // no attribute: that of the program, see [Types.WithUTF8Strings]
	encodingLatin1
	encodingUTF8
	encodingUnknown // an attribute says something that is not understood
)

// encodingOf returns what the attributes of one declaration say. flagged tells
// that the device announced attributes: without any, they could not be read.
func encodingOf(list []Attribute, flagged bool) encoding {
	if flagged && list == nil {
		return encodingUnknown
	}
	e := encodingDefault
	for _, a := range list {
		if strings.EqualFold(a.Name, "TcEncoding") {
			if !strings.EqualFold(a.Value, "UTF-8") {
				return encodingUnknown
			}
			e = encodingUTF8
		}
	}
	return e
}

// declared returns the encoding of a value whose declaration says e, and the entry of
// its type typ. Only the declaration of a variable is known to count: the clients
// of Beckhoff and of others read over an attribute of the type (observed). So when
// only the type has one, nothing is clear.
func (t *Types) declared(e, typ encoding) encoding {
	if typ == encodingDefault || typ == t.textOf(e) {
		return e
	}
	return encodingUnknown
}

// Declaration adds to a symbol what the declarations around it say, when its name
// is that of a part: "Main.motor.speed" or "Main.names[2]". A device may tell only
// with the structure that a member is an address, or how a STRING is encoded. The
// result is for [Types.DecodeSymbol] and [Types.EncodeSymbol].
//
// name is the name that the symbol was asked by. find returns the symbol with
// another name, and false when there is none; Declaration calls it up to twice.
// When there is a structure around the symbol that the table does not describe, a
// STRING with characters that are not ASCII is not converted: its encoding is not
// known.
//
// When find returns a symbol that has bytes and no type, the device told only where it is.
// Then nobody knows whether s is an address, and the error is [ErrUnsupportedType].
func (t *Types) Declaration(s Symbol, name string, find func(name string) (Symbol, bool, error)) (Symbol, error) {
	if len(t.List()) == 0 && t.resolve(s.Type).value.kind != kindString {
		return s, nil // nothing that find returns could tell more
	}
	unclear := false
	dot := strings.LastIndexByte(name, '.')
	member, _, element := strings.Cut(name[dot+1:], "[")
	if dot > 0 {
		outer, ok, err := around(find, name[:dot])
		if err != nil {
			return s, err
		}
		if e, known := t.Composed(DataType{Type: outer.Type}); ok && known {
			for _, m := range e.Members {
				if strings.EqualFold(m.Name, member) {
					s.within(t, m, element)
					return s, nil
				}
			}
		}
		unclear = ok && outer.Type != "" // a server lists the name of a program without a type
	}
	if element {
		array, ok, err := around(find, name[:dot+1+len(member)])
		if err != nil {
			return s, err
		}
		if ok {
			s.Flags |= array.Flags & symbolFlagsAddress
			s.ExtendedFlags |= array.ExtendedFlags
			s.attribute(array.Attributes, array.Flags&SymbolFlagAttributes != 0)
			s.within(t, DataType{Type: array.Type}, true)
		}
	}
	// When every STRING is UTF-8, the structure can only say the same.
	if unclear && t.textOf(s.encoding()) == encodingLatin1 {
		s.unread()
	}
	return s, nil
}

// around is find for a symbol with another one in it. A name such as that of a program has
// no type either, and no bytes.
func around(find func(name string) (Symbol, bool, error), name string) (Symbol, bool, error) {
	s, ok, err := find(name)
	if err == nil && ok && s.Type == "" && s.Size > 0 {
		err = unsupported("the device does not tell what %q is, and so not whether something in it is an address", name)
	}
	return s, ok, err
}

// within adds what a declaration says, which is that of the symbol or of the array
// that it is an element of.
func (s *Symbol) within(t *Types, item DataType, element bool) {
	s.Flags |= t.AddressFlags(item)
	s.attribute(item.Attributes, item.Flags&TypeFlagAttributes != 0)
	if !element {
		return // the type of the symbol tells the rest
	}
	name := item.Type
	for range t.depthLimit() {
		i, ok := t.composed(name)
		if !ok {
			return
		}
		if t.declared(s.encoding(), t.encodings[i]) == encodingUnknown {
			s.unread()
		}
		if name, ok = t.under(i); !ok || len(t.list[i].Members) > 0 {
			return
		}
	}
}

// unread makes the attributes those that say nothing clear.
func (s *Symbol) unread() { s.Flags, s.Attributes = s.Flags|SymbolFlagAttributes, nil }

// attribute adds the attributes of another declaration. When those of one could
// not be read, there are none.
func (s *Symbol) attribute(list []Attribute, flagged bool) {
	unread := flagged && list == nil || s.Flags&SymbolFlagAttributes != 0 && s.Attributes == nil
	if len(list) > 0 || unread {
		s.Flags |= SymbolFlagAttributes
		s.Attributes = slices.Concat(s.Attributes, list)
	}
	if unread {
		s.unread()
	}
}

// WithUTF8Strings returns the table for a PLC program whose STRING values are all
// UTF-8, by a setting of its project: a device says so with [UploadFlagUTF8Strings].
// Without it, a STRING is Latin-1 unless its declaration says something else. A nil
// *Types gives one with the elementary types and strings.
func (t *Types) WithUTF8Strings() *Types {
	if t == nil {
		t, _ = NewTypes(nil, TypeLimits{})
	}
	out := *t
	out.text = encodingUTF8
	return &out
}

// WithUnknownStrings returns the table for a PLC program that does not tell how it
// stores a STRING. Text that is not ASCII is then an error, unless its declaration says
// how it is encoded: [ErrUnsupportedType]. A nil *Types gives one with the elementary
// types and strings.
func (t *Types) WithUnknownStrings() *Types {
	out := *t.WithUTF8Strings()
	out.text = encodingUnknown
	return &out
}

// StringEncoding returns "UTF-8" or "Latin-1", as the program stores a STRING whose
// declaration does not say it, and "" when that is not known.
func (t *Types) StringEncoding() string {
	switch t.textOf(encodingDefault) {
	case encodingUTF8:
		return "UTF-8"
	case encodingLatin1:
		return "Latin-1"
	}
	return ""
}

// textOf returns the encoding of a STRING whose declaration says e.
func (t *Types) textOf(e encoding) encoding {
	switch {
	case e != encodingDefault:
		return e
	case t != nil && t.text != encodingDefault:
		return t.text
	}
	return encodingLatin1
}

// decodeAs is decode for a STRING with an encoding. For other types it does not
// matter.
func (t valueType) decodeAs(e encoding, typ string, b []byte) (any, error) {
	v, err := t.decode(typ, b)
	if err != nil || t.kind != kindString || e == encodingLatin1 {
		return v, err
	}
	text, _, _ := strings.Cut(string(b), "\x00")
	switch {
	case ascii(text):
	case e == encodingUnknown:
		return nil, unknownEncoding(typ)
	case !utf8.ValidString(text):
		return nil, malformed("%s is no valid UTF-8", typ)
	}
	return text, nil
}

func (t valueType) encodeAs(e encoding, typ string, v any) ([]byte, error) {
	text, ok := v.(string)
	if t.kind != kindString || e == encodingLatin1 || !ok || ascii(text) {
		return t.encode(typ, v)
	}
	if e == encodingUnknown {
		return nil, unknownEncoding(typ)
	}
	if !utf8.ValidString(text) {
		return nil, fmt.Errorf("%w: text for %s that is no valid UTF-8", ErrValue, typ)
	}
	// Each byte as the character of Latin-1 with its number.
	return t.encode(typ, fromLatin1([]byte(text)))
}

func ascii(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func unknownEncoding(typ string) error {
	return unsupported("%s with characters that are not ASCII, and neither its declaration nor the device says clearly how it is encoded", typ)
}
