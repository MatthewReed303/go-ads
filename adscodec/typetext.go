// SPDX-License-Identifier: MIT

package adscodec

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// TypeTexter is a Go type that says which type of the PLC it was made for, with the
// text of [Types.TypeText]. [Bind] refuses it for another one. An enumeration in Go is a
// number, and with this it has its names and their values too. Code that package tmcgen
// writes has it.
type TypeTexter interface{ ADSType() string }

// unclearText ends the text of a STRING whose encoding is not known.
const unclearText = " ?"

// TypeText returns what a value of a type means, whatever the type is called and
// wherever its parts are: "LREAL", "STRING(80) UTF-8", "INT (0..100)",
// "ARRAY [1..4] OF INT", "ENUM INT (Off=0, Run=1)". Types that mean the same have the
// same text: BYTE is USINT. In an array an enumeration is only "ENUM". A structure is
// "STRUCT", or "UNION", and its members are for the caller to look at. An address is
// "POINTER".
//
// item is a member, or something else with a type, such as a symbol.
func (t *Types) TypeText(item DataType) (string, error) {
	if t == nil {
		t, _ = NewTypes(nil, TypeLimits{})
	}
	return t.itemText(&item, encodingOf(item.Attributes, item.Flags&TypeFlagAttributes != 0))
}

// CheckType compares the type of a symbol with a text of [Types.TypeText], and fails with
// [ErrMapping] when it is another one. A STRING whose encoding is not known fits both:
// what is not clear in it is an error when it is read or written.
func (t *Types) CheckType(s Symbol, want string) error {
	if t == nil {
		t, _ = NewTypes(nil, TypeLimits{})
	}
	got, err := t.typeText(s.Type, s.DataType, s.encoding(), int64(s.Size), false)
	if err != nil {
		return err
	}
	return sameText(got, want)
}

func (t *Types) itemText(item *DataType, enc encoding) (string, error) {
	if item.Flags&TypeFlagBitValues != 0 {
		return "BOOL", nil
	}
	if t.arrayMember(item) {
		return t.arrayText(item, enc, int64(item.Size))
	}
	return t.typeText(item.Type, item.DataType, enc, int64(item.Size), false)
}

func (t *Types) arrayText(a *DataType, enc encoding, size int64) (string, error) {
	if size > maxSize {
		return "", fmt.Errorf("%w: %d bytes", ErrTypeLimit, size)
	}
	_, each, err := elements(a.Dimensions, int(size))
	if err != nil {
		return "", err
	}
	of, err := t.typeText(a.Type, a.DataType, enc, int64(each), true)
	if err != nil {
		return "", err
	}
	bounds := make([]string, len(a.Dimensions))
	for i, d := range a.Dimensions {
		bounds[i] = fmt.Sprintf("%d..%d", d.Lower, int64(d.Lower)+int64(d.Length)-1)
	}
	return "ARRAY [" + strings.Join(bounds, ", ") + "] OF " + of, nil
}

// typeText follows the types as binder.convert does. NewTypes has checked that they end.
func (t *Types) typeText(typ string, id uint32, enc encoding, size int64, inArray bool) (string, error) {
	r := t.resolve(typ)
	if r.pointer {
		return "POINTER", nil
	}
	if r.entry >= 0 {
		enc = t.declared(enc, t.encodings[r.entry])
	}
	if r.elementary {
		return r.value.text(enc), nil
	}
	if r.entry < 0 {
		return nativeText(typ, r.platform, id, size, enc)
	}
	e := &t.list[r.entry]
	if err := variantEntry(e); err != nil {
		return "", err
	}
	switch {
	case len(e.Dimensions) > 0:
		return t.arrayText(e, enc, int64(e.Size))
	case len(e.Members) > 0 && t.union(r.entry):
		return "UNION", nil
	case len(e.Members) > 0:
		return "STRUCT", nil
	case t.flags(r.entry)&typeFlagsAddress != 0:
		return "POINTER", nil
	case len(e.Enum) > 0 && inArray:
		return "ENUM", nil
	}
	var text string
	var err error
	if under, alias := t.under(r.entry); alias {
		text, err = t.typeText(under, e.DataType, enc, int64(e.Size), inArray)
	} else {
		text, err = nativeText(typ, t.resolve(e.Name).platform, e.DataType, int64(e.Size), enc)
	}
	switch {
	case err != nil:
		return "", err
	case r.ranged && r.bounds.known:
		return text + " (" + r.bounds.low.String() + ".." + r.bounds.high.String() + ")", nil
	case r.ranged:
		_, bounds, _ := strings.Cut(e.Name, "(")
		return text + " (" + strings.ToUpper(bounds), nil
	case len(e.Enum) > 0:
		return enumText(text, e.Enum), nil
	}
	return text, nil
}

func nativeText(typ string, p platform, id uint32, size int64, enc encoding) (string, error) {
	name, _ := native(p, id, int(min(size, maxSize)))
	v, err := lookup(name)
	if err != nil || name == "" {
		return "", unsupported("nothing describes the %d bytes of %q", size, typ)
	}
	return v.text(enc), nil
}

func enumText(of string, values []EnumValue) string {
	values = slices.Clone(values)
	slices.SortStableFunc(values, func(a, b EnumValue) int {
		if c := compareNumbers(a.Value, b.Value); c != 0 {
			return c
		}
		return cmp.Compare(strings.ToUpper(a.Name), strings.ToUpper(b.Name))
	})
	var b strings.Builder
	b.WriteString("ENUM " + of + " (")
	for i, v := range values {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s=%v", v.Name, v.Value)
	}
	return b.String() + ")"
}

func compareNumbers(a, b any) int {
	var n [2]integer
	for i, v := range []any{a, b} {
		n[i].neg, n[i].abs, _ = toInteger(v)
	}
	switch {
	case n[0].less(n[1]):
		return -1
	case n[1].less(n[0]):
		return 1
	}
	return 0
}

func (i integer) String() string {
	if i.neg {
		return "-" + strconv.FormatUint(i.abs, 10)
	}
	return strconv.FormatUint(i.abs, 10)
}

// text is the name of an elementary type, one for each meaning.
func (v valueType) text(enc encoding) string {
	long := v.size == 8
	switch v.kind {
	case kindString:
		text := fmt.Sprintf("STRING(%d)", v.size-1)
		switch enc {
		case encodingUTF8:
			return text + " UTF-8"
		case encodingUnknown:
			return text + unclearText
		}
		return text
	case kindWString:
		return fmt.Sprintf("WSTRING(%d)", v.size/2-1)
	case kindBool:
		return "BOOL"
	case kindFloat:
		return map[bool]string{false: "REAL", true: "LREAL"}[long]
	case kindInt:
		return map[int]string{1: "SINT", 2: "INT", 4: "DINT", 8: "LINT"}[v.size]
	case kindDuration:
		return prefixed(long, map[bool]string{false: "TIME", true: "TIME_OF_DAY"}[v.day])
	case kindTime:
		return prefixed(long, map[bool]string{false: "DATE_AND_TIME", true: "DATE"}[v.day])
	}
	return map[int]string{1: "USINT", 2: "UINT", 4: "UDINT", 8: "ULINT"}[v.size]
}

func prefixed(long bool, name string) string {
	if long {
		return "L" + name
	}
	return name
}

// sameText compares two texts of [Types.TypeText]. The names of an enumeration are the
// same in upper and lower case.
func sameText(got, want string) error {
	a, b := got, want
	if strings.HasSuffix(a, unclearText) || strings.HasSuffix(b, unclearText) {
		for _, s := range []*string{&a, &b} {
			*s = strings.TrimSuffix(strings.TrimSuffix(*s, unclearText), " UTF-8")
		}
	}
	if strings.EqualFold(a, b) {
		return nil
	}
	// Two long texts, such as those of enumerations, are shown where they begin to differ.
	at := 0
	for at < len(got) && at < len(want) && got[at] == want[at] {
		at++
	}
	return mapping("it is %s, and the Go type was made for %s", excerpt(got, at), excerpt(want, at))
}

func excerpt(s string, at int) string {
	const most = 60
	from, to := max(0, at-most), min(len(s), at+most)
	out := strings.ToValidUTF8(s[from:to], "")
	if from > 0 {
		out = "…" + out
	}
	if to < len(s) {
		out += "…"
	}
	return out
}
