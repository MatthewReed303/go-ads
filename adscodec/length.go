// SPDX-License-Identifier: MIT

package adscodec

import (
	"math"
	"slices"
	"unicode/utf8"
)

// SymbolLen returns the length of what [CodePage.AppendSymbol] appends, and its error,
// without making the entry: for who has to know whether there is room for it.
func (p CodePage) SymbolLen(s Symbol) (uint64, error) {
	if err := s.known(); err != nil {
		return 0, err
	}
	n, err := p.textsLen(s.Name, s.Type, s.Comment)
	if err != nil {
		return 0, err
	}
	n += symbolFixed
	if s.TypeGUID != (GUID{}) {
		n += uint64(len(s.TypeGUID))
	}
	if s.Flags&SymbolFlagExtended != 0 || s.ExtendedFlags != 0 {
		n += 4
	}
	if len(s.Attributes) > 0 {
		attributes, err := p.attributesLen(s.Attributes)
		if err != nil {
			return 0, err
		}
		n += attributes
	}
	return n, nil
}

// DataTypeLen returns the length of what [CodePage.AppendDataType] appends, and its error,
// without making the entry.
func (p CodePage) DataTypeLen(t DataType) (uint64, error) {
	n, err := t.length(0, p)
	if err == nil && n > math.MaxUint32 {
		return 0, malformed("an entry of %d bytes", n)
	}
	return n, err
}

// length is the length of what append appends for the entry.
func (t DataType) length(nesting int, page CodePage) (uint64, error) {
	if err := t.known(nesting); err != nil {
		return 0, err
	}
	if max(len(t.Dimensions), len(t.Members), len(t.Methods), len(t.Enum), len(t.Targets)) > math.MaxUint16 {
		return 0, malformed("type %q has more than 65535 dimensions, members, methods, names or targets", t.Name)
	}
	n, err := page.textsLen(t.Name, t.Type, t.Comment)
	if err != nil {
		return 0, err
	}
	n += typeFixed + 8*uint64(len(t.Dimensions))
	for _, m := range t.Members {
		member, err := m.length(nesting+1, page)
		if err != nil {
			return 0, err
		}
		n += member
	}
	if t.GUID != (GUID{}) {
		n += uint64(len(t.GUID))
	}
	if t.Flags&TypeFlagMethods != 0 || len(t.Methods) > 0 {
		n += 2
	}
	for _, m := range t.Methods {
		method, err := m.length(page)
		if err != nil {
			return 0, err
		}
		n += method
	}
	if len(t.Attributes) > 0 {
		attributes, err := page.attributesLen(t.Attributes)
		if err != nil {
			return 0, err
		}
		n += attributes
	}
	if len(t.Enum) > 0 {
		names, err := t.enumLen(page)
		if err != nil {
			return 0, err
		}
		n += names
	}
	if t.Flags&TypeFlagExtended != 0 || t.ExtendedFlags != 0 {
		n += 4
	}
	if t.Targets != nil {
		n += 2 + uint64(len(GUID{}))*uint64(len(t.Targets))
	}
	return n, nil
}

// enumLen is the length of the names of an enumeration, with what is known about them.
func (t DataType) enumLen(page CodePage) (uint64, error) {
	typ, ok := t.enumType()
	if !ok {
		return 0, malformed("enumeration %q with data type %d and %d bytes", t.Name, t.DataType, t.Size)
	}
	n := uint64(2)
	about := slices.ContainsFunc(t.Enum, EnumValue.described)
	for _, e := range t.Enum {
		name, err := page.textLen(e.Name, math.MaxUint8)
		if err != nil {
			return 0, err
		}
		if _, err := EncodeValue(typ, e.Value); err != nil {
			return 0, err
		}
		n += 1 + name + uint64(t.Size)
		if about {
			info, err := e.infoLen(page)
			if err != nil {
				return 0, err
			}
			n += info
		}
	}
	return n, nil
}

func (e EnumValue) infoLen(page CodePage) (uint64, error) {
	comment, err := page.textLen(e.Comment, math.MaxUint8)
	if err != nil {
		return 0, err
	}
	if len(e.Attributes) > math.MaxUint8 {
		return 0, malformed("enumeration name %q with %d attributes, want 255 or less", e.Name, len(e.Attributes))
	}
	attributes, err := page.attributesLen(e.Attributes)
	if err != nil {
		return 0, err
	}
	n := 4 + comment + attributes - 2 // their number has one byte here, of the 4
	if n > math.MaxUint16 {
		return 0, malformed("enumeration name %q with a comment and attributes of %d bytes, want 65535 or less", e.Name, n)
	}
	return n, nil
}

func (m Method) length(page CodePage) (uint64, error) {
	if len(m.Parameters) > math.MaxUint16 {
		return 0, malformed("method %q has more than 65535 parameters", m.Name)
	}
	n, err := page.textsLen(m.Name, m.ReturnType, m.Comment)
	if err != nil {
		return 0, err
	}
	n += methodFixed
	for _, p := range m.Parameters {
		if err := p.known(m.Name); err != nil {
			return 0, err
		}
		texts, err := page.textsLen(p.Name, p.Type, p.Comment)
		if err != nil {
			return 0, err
		}
		n += parameterFixed + texts
		if len(p.Attributes) > 0 {
			attributes, err := page.attributesLen(p.Attributes)
			if err != nil {
				return 0, err
			}
			n += attributes
		}
	}
	return n, nil
}

// attributesLen is the length of what appendAttributes appends.
func (p CodePage) attributesLen(list []Attribute) (uint64, error) {
	if len(list) > math.MaxUint16 {
		return 0, malformed("%d attributes, want 65535 or less", len(list))
	}
	n := uint64(2)
	for _, a := range list {
		for _, s := range [...]string{a.Name, a.Value} {
			text, err := p.textLen(s, math.MaxUint8)
			if err != nil {
				return 0, err
			}
			n += 1 + text
		}
	}
	return n, nil
}

// textsLen is the length of texts of 65535 bytes at most, each with its zero byte.
func (p CodePage) textsLen(texts ...string) (n uint64, err error) {
	for _, s := range texts {
		text, err := p.textLen(s, math.MaxUint16)
		if err != nil {
			return 0, err
		}
		n += text
	}
	return n, nil
}

// textLen is the length of a text with its zero byte. Without it, a text has most bytes at
// most.
func (p CodePage) textLen(s string, most int) (uint64, error) {
	n := len(s)
	if !ascii(s) && (p != CodePageUTF8 || !utf8.ValidString(s)) {
		b, err := p.encode(s)
		if err != nil {
			return 0, err
		}
		n = len(b)
	}
	if n > most {
		return 0, malformed("text of %d bytes, want %d or less", n, most)
	}
	return uint64(n) + 1, nil
}
