// SPDX-License-Identifier: MIT

package adscodec

import (
	"fmt"
	"iter"
	"slices"
	"strconv"
	"strings"
)

// Find returns the symbols whose name matches a pattern, and the members and the
// elements in them, which a symbol table does not list:
//
//	Main.motor.*          every member of Main.motor
//	Main.*.speed          the speed of every structure in Main
//	Main.motors[*].speed  that of every element of an array
//	**.speed              everything with that name, at any depth
//
// Between two dots, * is any text and ? any single character. ** alone stands for any
// number of names, also none. Elements are only looked at where the pattern has a bracket.
// Upper and lower case do not matter.
//
// A part has the name, type, size and offset that the table says. A bit, and what is
// behind a pointer or a reference, is not found: neither has bytes in its structure. The
// results come one by one, so that a caller can stop: an array of structures can have very
// many. In one symbol it looks at no more than [TypeLimits].Values parts. When there are
// more, the last result is an [ErrTypeLimit].
func (t *Types) Find(symbols []Symbol, pattern string) iter.Seq2[Symbol, error] {
	if t == nil {
		t, _ = NewTypes(nil, TypeLimits{})
	}
	p := strings.Split(fold(pattern), ".")
	return func(yield func(Symbol, error) bool) {
		for _, s := range symbols {
			names := strings.Split(s.Name, ".")
			last := len(names) - 1
			at := start(p)
			for _, name := range names[:last] {
				at = next(p, at, fold(name))
			}
			f := finder{t, p, yield, t.limits.Values}
			if len(at) > 0 && !f.part(s, DataType{Type: s.Type}, names[last], at) {
				return
			}
		}
	}
}

type finder struct {
	*Types
	pattern []string
	yield   func(Symbol, error) bool
	left    int // parts it may still look at
}

// part looks at a symbol whose last name is name, and which item describes. at are the
// places in the pattern that can match it. It returns false when the caller wants no more.
func (f *finder) part(s Symbol, item DataType, name string, at []int) bool {
	if f.left--; f.left < 0 {
		f.yield(Symbol{}, fmt.Errorf("%w: more than %d parts to look at, up to %s", ErrTypeLimit, f.limits.Values, s.Name))
		return false
	}
	after := next(f.pattern, at, fold(name))
	if slices.Contains(after, len(f.pattern)) && !f.yield(s, nil) {
		return false
	}
	typ, ok := f.Composed(item)
	if !ok {
		return true
	}
	if len(typ.Dimensions) > 0 {
		if slices.ContainsFunc(at, func(i int) bool { return i < len(f.pattern) && strings.Contains(f.pattern[i], "[") }) {
			return f.elements(s, typ, name, at)
		}
		return true
	}
	if after = slices.DeleteFunc(after, func(i int) bool { return i == len(f.pattern) }); len(after) == 0 {
		return true
	}
	for _, m := range typ.Members {
		if !m.inline() || m.Flags&TypeFlagBitValues != 0 || inside(&typ, &m, int(typ.Size)) != nil {
			continue
		}
		in := s
		in.Attributes = nil
		if !f.part(f.in(in, m, "."+m.Name), m, m.Name, after) {
			return false
		}
	}
	return true
}

// Children returns the direct parts of a symbol: the members of a structure or the elements
// of an array, with the name, type, size and address that the table says. There are none
// for a type that is not described, and for an address. A member without bytes in the
// structure, such as a property, is not there.
//
// A bit has an address of its own, see [Address.Bit], and the flag SymbolFlagBitValue. The
// size is zero for a part that cannot be accessed on its own: a bit in an index group without
// such addresses, several bits, or a member that the table has behind the end.
func (t *Types) Children(s Symbol) iter.Seq[Symbol] {
	return func(yield func(Symbol) bool) {
		typ, ok := t.Composed(DataType{Type: s.Type})
		if !ok {
			return
		}
		f := finder{Types: t}
		if len(typ.Dimensions) > 0 {
			f.each(s, typ, func(e Symbol, _ DataType, _ string) bool { return yield(e) })
			return
		}
		s.Attributes = nil
		for _, m := range typ.Members {
			if m.inline() && !yield(f.child(s, &typ, m)) {
				return
			}
		}
	}
}

// Child returns the one direct part of a symbol that [Types.Children] gives with the name of
// the symbol and rest behind it: ".speed" for a member, where upper and lower case do not
// matter, or "[2]" and "[1,0]" for an element. It does not look at the other elements of an
// array, which can have very many.
func (t *Types) Child(s Symbol, rest string) (Symbol, bool) {
	typ, ok := t.Composed(DataType{Type: s.Type})
	if !ok || len(rest) < 2 {
		return Symbol{}, false
	}
	f := finder{Types: t}
	if len(typ.Dimensions) == 0 {
		s.Attributes = nil
		for _, m := range typ.Members {
			if m.inline() && rest[0] == '.' && strings.EqualFold(m.Name, rest[1:]) {
				return f.child(s, &typ, m), true
			}
		}
		return Symbol{}, false
	}
	_, each, err := elements(typ.Dimensions, int(typ.Size))
	if err != nil || rest[0] != '[' || rest[len(rest)-1] != ']' || strings.Count(rest, ",")+1 != len(typ.Dimensions) {
		return Symbol{}, false
	}
	at := 0
	for d, text := range strings.Split(rest[1:len(rest)-1], ",") {
		n, _ := strconv.ParseInt(text, 10, 64)
		n -= int64(typ.Dimensions[d].Lower)
		if strconv.FormatInt(n+int64(typ.Dimensions[d].Lower), 10) != text || n < 0 || n >= int64(typ.Dimensions[d].Length) {
			return Symbol{}, false // also what is no number as Children writes it, such as 07
		}
		at = at*int(typ.Dimensions[d].Length) + int(n)
	}
	return f.in(s, DataType{Type: typ.Type, DataType: typ.DataType, Size: uint32(each), Offset: uint32(at * each)}, rest), true
}

func (f *finder) child(s Symbol, typ *DataType, m DataType) Symbol {
	if m.Flags&TypeFlagBitValues == 0 {
		if inside(typ, &m, int(typ.Size)) != nil {
			m.Offset, m.Size = 0, 0
		}
		return f.in(s, m, "."+m.Name)
	}
	at, _, err := bit(typ, &m, int(typ.Size))
	n := int(m.Offset % 8)
	m.Offset, m.Size = at, 0
	out := f.in(s, m, "."+m.Name)
	out.Flags |= SymbolFlagBitValue
	if a, ok := (Address{Group: out.Group, Offset: out.Offset}).Bit(n); ok && err == nil {
		out.Group, out.Offset, out.Size = a.Group, a.Offset, 1
	}
	return out
}

// elements looks at every element. name has no index yet.
func (f *finder) elements(s Symbol, typ DataType, name string, at []int) bool {
	return f.each(s, typ, func(e Symbol, item DataType, of string) bool { return f.part(e, item, name+of, at) })
}

// each visits the elements of an array until visit returns false. of is the index.
func (f *finder) each(s Symbol, typ DataType, visit func(e Symbol, item DataType, of string) bool) bool {
	count, each, err := elements(typ.Dimensions, int(typ.Size))
	if err != nil {
		return true
	}
	item := DataType{Type: typ.Type, DataType: typ.DataType, Size: uint32(each)}
	for i := range count {
		index := make([]string, len(typ.Dimensions))
		for d, rest := len(index)-1, i; d >= 0; d-- {
			n := int(typ.Dimensions[d].Length)
			index[d] = strconv.FormatInt(int64(typ.Dimensions[d].Lower)+int64(rest%n), 10)
			rest /= n
		}
		of := "[" + strings.Join(index, ",") + "]"
		item.Offset = uint32(i * each)
		if !visit(f.in(s, item, of), item, of) {
			return false
		}
	}
	return true
}

// in returns the symbol of a part, as the server of this module has it.
func (f *finder) in(s Symbol, part DataType, name string) Symbol {
	s.Name += name
	s.Flags |= f.AddressFlags(part)
	s.Attributes = slices.Concat(s.Attributes, part.Attributes)
	s.Type, s.Comment, s.DataType = part.Type, part.Comment, part.DataType
	s.Offset, s.Size = s.Offset+part.Offset, part.Size
	return s
}

// start returns the places in the pattern where a name can begin.
func start(pattern []string) []int { return skip(pattern, []int{0}) }

// next returns the places after a name that was matched at one of the places at.
func next(pattern []string, at []int, name string) []int {
	var out []int
	for _, i := range at {
		switch {
		case i == len(pattern):
		case pattern[i] == "**":
			out = append(out, i)
		case glob(pattern[i], name):
			out = append(out, i+1)
		}
	}
	return skip(pattern, out)
}

// skip adds the places behind a **, which can stand for no name.
func skip(pattern []string, at []int) []int {
	for i := 0; i < len(at); i++ {
		if n := at[i]; n < len(pattern) && pattern[n] == "**" {
			at = append(at, n+1)
		}
	}
	slices.Sort(at)
	return slices.Compact(at)
}

// glob matches one name. It takes no more steps than both lengths multiplied.
func glob(pattern, name string) bool {
	p, n := []rune(pattern), []rune(name)
	star, mark := -1, 0
	i, j := 0, 0
	for j < len(n) {
		switch {
		case i < len(p) && p[i] == '*':
			star, mark = i, j
			i++
		case i < len(p) && (p[i] == '?' || p[i] == n[j]):
			i, j = i+1, j+1
		case star >= 0:
			mark++
			i, j = star+1, mark
		default:
			return false
		}
	}
	for i < len(p) && p[i] == '*' {
		i++
	}
	return i == len(p)
}
