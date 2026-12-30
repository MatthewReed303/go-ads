// SPDX-License-Identifier: MIT

package tmc

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/otfabric/go-ads/adscodec"
)

const (
	// DefaultStartMemory is what [File.StartValues] takes for bytes of values, unless
	// it is told otherwise.
	DefaultStartMemory = 256 << 20
	startSize          = int(unsafe.Sizeof(start{}))
)

// Why a start value is not used; see [Unused].
var (
	// ErrStartForm is for a start value in a form that this package does not know.
	ErrStartForm = errors.New("tmc: start value in an unknown form")
	// ErrStartPlace is for a start value of a member or an element that is not there,
	// or that has no place of its own.
	ErrStartPlace = errors.New("tmc: start value for no such part")
	// ErrStartValue is for a start value that the type cannot have.
	ErrStartValue = errors.New("tmc: start value does not fit the type")
)

// StartValue is what a symbol has when the PLC starts.
type StartValue struct {
	Name string // of the symbol
	Data []byte // all bytes of the symbol; zero where the file says nothing
}

// Unused is a start value of the file that [File.StartValues] did not use. The part
// that it is for is zero, or has the start value of its type.
type Unused struct {
	Name string // of the part, in a symbol or in a type, such as "Main.motor.speed" or "ST_Motor.speed"
	Text string // as the file has it; empty for a form that is not known
	Err  error  // wraps [ErrStartForm], [ErrStartPlace] or [ErrStartValue]
}

// xmlDefault has the forms of a start value that files of TwinCAT were seen with.
type xmlDefault struct {
	xmlScalar
	Items []struct {
		Name string `xml:"Name"`
		xmlScalar
	} `xml:"SubItem"`
}

type xmlScalar struct {
	Value *string `xml:"Value"`
	Bool  *string `xml:"Bool"`
	Text  *string `xml:"String"`
	Time  *string `xml:"DateTime"`
	Enum  *string `xml:"EnumText"`
}

type form uint8

const (
	formUnknown form = iota
	formNumber
	formBool
	formText
	formTime // a number, or a literal such as T#5S
	formEnum // Name, or Type.Name
	formItems
)

// start is a start value of a symbol, a member or a type.
type start struct {
	form  form
	path  string // of an item: ".speed" or "[0]", also several of them
	text  string
	items []start
}

func (r *reader) start(x *xmlDefault) (*start, error) {
	if x == nil {
		return nil, nil
	}
	s, err := r.scalar("", &x.xmlScalar)
	if err != nil {
		return nil, err
	}
	if len(x.Items) == 0 {
		return &s, nil
	}
	if x.xmlScalar != (xmlScalar{}) {
		return &start{}, nil // a value and parts: not known which counts
	}
	s = start{form: formItems, items: make([]start, 0, len(x.Items))}
	for i := range x.Items {
		it := &x.Items[i]
		path := strings.TrimSpace(it.Name)
		if path != "" && path[0] != '.' && path[0] != '[' {
			path = "." + path // as in old files
		}
		v, err := r.scalar(path, &it.xmlScalar)
		if err != nil {
			return nil, err
		}
		s.items = append(s.items, v)
	}
	return &s, nil
}

func (r *reader) scalar(path string, x *xmlScalar) (start, error) {
	s := start{path: path}
	n := 0
	for f, v := range map[form]*string{formNumber: x.Value, formBool: x.Bool, formText: x.Text, formTime: x.Time, formEnum: x.Enum} {
		if v != nil {
			s.form, s.text, n = f, *v, n+1
		}
	}
	if n > 1 {
		s.form, s.text = formUnknown, ""
	}
	if s.form != formText {
		s.text = strings.TrimSpace(s.text)
	}
	return s, r.charge(startSize + len(path) + len(s.text))
}

// StartValues returns the start values of the symbols that have one, in the order of
// the modules, for Server.SetValue of package server. Where several say something about
// the same part, that of the symbol counts, then that of the member in the structure
// that has it, then that of its type. Each part is decided on its own.
//
// What the file says in a way that is not understood, or that does not fit, is in the
// second result and nowhere else: look at it before you rely on a value. A number may
// have a point or a comma before its decimals, as TwinCAT writes both. That of a time
// or a date is in the unit of its type: milliseconds, seconds, or nanoseconds.
//
// memory bounds the bytes of the values, and of those that are made on the way; 0 is
// [DefaultStartMemory]. More is [adscodec.ErrTypeLimit]. A short file can declare very
// large arrays.
func (f *File) StartValues(memory int) ([]StartValue, []Unused, error) {
	if memory <= 0 {
		memory = DefaultStartMemory
	}
	types, err := adscodec.NewTypes(f.Types, adscodec.TypeLimits{})
	if err != nil {
		return nil, nil, err
	}
	v := values{file: f, types: types, left: memory, made: map[string][]byte{}, index: map[string]map[string]int{}}
	var out []StartValue
	for i, m := range f.Modules {
		for j, s := range m.Symbols {
			var own *start
			if i < len(f.starts) && j < len(f.starts[i]) {
				own = f.starts[i][j]
			}
			if s.Size == 0 {
				if own != nil {
					v.refuse(s.Name, own.text, ErrStartPlace, "the symbol has no size")
				}
				continue
			}
			item := adscodec.DataType{Type: s.Type, DataType: s.DataType, Size: s.Size, Attributes: s.Attributes}
			data, err := v.part(s.Name, item, own)
			if err != nil {
				return nil, nil, fmt.Errorf("symbol %.100q: %w", s.Name, err)
			}
			if data != nil {
				out = append(out, StartValue{s.Name, data})
			}
		}
	}
	return out, v.unused, nil
}

// values puts start values together.
type values struct {
	file   *File
	types  *adscodec.Types
	left   int
	made   map[string][]byte         // by key of a type: its start value, nil for none
	index  map[string]map[string]int // by key of a structure: its members by key
	unused []Unused
}

func (v *values) refuse(name, text string, why error, format string, args ...any) {
	v.unused = append(v.unused, Unused{name, text, fmt.Errorf("%w: %s", why, fmt.Sprintf(format, args...))})
}

func (v *values) take(n uint32) ([]byte, error) {
	if uint64(n) > uint64(v.left) {
		return nil, limit("start values take too much memory")
	}
	v.left -= int(n)
	return make([]byte, n), nil
}

// part returns the start value of something with a type, or nil when nothing says one.
func (v *values) part(name string, item adscodec.DataType, own *start) ([]byte, error) {
	of, err := v.typ(item.Type)
	if err != nil || of == nil && own == nil {
		return nil, err
	}
	data, err := v.take(item.Size)
	if err != nil {
		return nil, err
	}
	if len(of) == len(data) {
		copy(data, of)
	}
	if own != nil {
		v.apply(data, name, item, own)
	}
	return data, nil
}

// typ returns the start value of a type, which is shared: nil when neither it nor
// anything in it has one.
func (v *values) typ(name string) ([]byte, error) {
	k := key(name)
	if b, ok := v.made[k]; ok {
		return b, nil
	}
	v.made[k] = nil // NewTypes refused a type that contains itself, and more than 64 in each other
	t, own := v.file.entry(k)
	if t == nil || t.Size == 0 {
		return nil, nil
	}
	var data []byte
	var err error
	switch {
	case len(t.Dimensions) > 0:
		data, err = v.array(t)
	case len(t.Members) > 0:
		data, err = v.structure(t, own.members)
	case t.Type != "":
		var of []byte
		if _, address := pointee(t.Name); address {
			break // what it points to is somewhere else
		}
		if of, err = v.typ(t.Type); len(of) == int(t.Size) {
			data = of
		}
	}
	if err != nil {
		return nil, err
	}
	if own.whole != nil {
		under := data
		if data, err = v.take(t.Size); err != nil {
			return nil, err
		}
		copy(data, under)
		v.apply(data, t.Name, adscodec.DataType{Type: t.Name, DataType: t.DataType, Size: t.Size, Attributes: t.Attributes}, own.whole)
	}
	v.made[k] = data
	return data, nil
}

func (v *values) array(t *adscodec.DataType) ([]byte, error) {
	n, each := elements(t)
	of, err := v.typ(t.Type)
	if err != nil || of == nil || n == 0 || len(of) != int(each) {
		return nil, err
	}
	data, err := v.take(t.Size)
	if err != nil {
		return nil, err
	}
	for at := 0; at+len(of) <= int(n)*len(of); at += len(of) {
		copy(data[at:], of)
	}
	return data, nil
}

func (v *values) structure(t *adscodec.DataType, own []*start) ([]byte, error) {
	var data []byte
	for i := range t.Members {
		m := &t.Members[i]
		var s *start
		if i < len(own) {
			s = own[i]
		}
		of, err := v.typ(m.Type)
		if err != nil {
			return nil, err
		}
		if of == nil && s == nil {
			continue
		}
		if data == nil {
			if data, err = v.take(t.Size); err != nil {
				return nil, err
			}
		}
		name := t.Name + "." + m.Name
		p, ok := member(data, m)
		if !ok {
			if s != nil {
				v.refuse(name, s.text, ErrStartPlace, "it has no place of its own")
			}
			continue
		}
		if len(of) == len(p.data) && !p.bit {
			copy(p.data, of)
		}
		if s != nil {
			v.set(p, name, *m, s)
		}
	}
	return data, nil
}

// elements returns how many elements an array has, and the size of one.
func elements(t *adscodec.DataType) (n, each uint32) {
	count := uint64(1)
	for _, d := range t.Dimensions {
		if count *= uint64(d.Length); count == 0 || count > uint64(t.Size) {
			return 0, 0
		}
	}
	if t.Size%uint32(count) != 0 {
		return 0, 0
	}
	return uint32(count), t.Size / uint32(count)
}

// place is where a part has its bytes, or its bit.
type place struct {
	data []byte
	bit  bool
	at   uint32 // of the bit, in data
}

func member(data []byte, m *adscodec.DataType) (place, bool) {
	if m.Flags&adscodec.TypeFlagStatic != 0 || m.Size == 0 {
		return place{}, false
	}
	if m.Flags&adscodec.TypeFlagBitValues != 0 {
		i := uint64(m.Offset / 8)
		if m.Size != 1 || i >= uint64(len(data)) {
			return place{}, false
		}
		return place{data[i : i+1], true, m.Offset % 8}, true
	}
	end := uint64(m.Offset) + uint64(m.Size)
	if end > uint64(len(data)) {
		return place{}, false
	}
	return place{data: data[m.Offset:end]}, true
}

func (v *values) apply(data []byte, name string, item adscodec.DataType, s *start) {
	v.set(place{data: data}, name, item, s)
}

// set puts a start value where it belongs, or notes why not.
func (v *values) set(p place, name string, item adscodec.DataType, s *start) {
	if s.form != formItems {
		v.scalar(p, name, item, s)
		return
	}
	for i := range s.items {
		it := &s.items[i]
		at, of, ok := v.find(p, item, it.path)
		if !ok {
			v.refuse(name+it.path, it.text, ErrStartPlace, "%s has no such part", item.Type)
			continue
		}
		v.scalar(at, name+it.path, of, it)
	}
}

// find follows a path such as ".speed", "[0]" or ".list[2].on".
func (v *values) find(p place, item adscodec.DataType, path string) (place, adscodec.DataType, bool) {
	if path == "" {
		return p, item, false
	}
	for path != "" {
		t, ok := v.types.Composed(item)
		if g, known := guidParts[key(path)]; !ok && known && len(p.data) == 16 {
			return place{data: p.data[g.at : g.at+g.size]}, adscodec.DataType{Type: g.typ, Size: g.size}, true
		}
		if !ok || p.bit || int(t.Size) != len(p.data) {
			return p, item, false
		}
		if path[0] == '.' {
			end := len(path)
			if i := strings.IndexAny(path[1:], ".["); i >= 0 {
				end = i + 1
			}
			i, ok := v.members(&t)[key(path[1:end])]
			if !ok {
				return p, item, false
			}
			item, path = t.Members[i], path[end:]
			if p, ok = member(p.data, &item); !ok {
				return p, item, false
			}
			continue
		}
		end := strings.IndexByte(path, ']')
		n, each := elements(&t)
		if path[0] != '[' || end < 0 || n == 0 || len(t.Dimensions) == 0 {
			return p, item, false
		}
		at, ok := position(path[1:end], t.Dimensions)
		if !ok {
			return p, item, false
		}
		p.data = p.data[at*each : (at+1)*each]
		item = adscodec.DataType{Type: t.Type, DataType: t.DataType, Size: each, Attributes: append(item.Attributes[:len(item.Attributes):len(item.Attributes)], t.Attributes...)}
		path = path[end+1:]
	}
	return p, item, true
}

type guidPart struct {
	at, size uint32
	typ      string
}

// guidParts has the parts of a GUID, which no file describes: TwinCAT knows it, and under
// more than one name, such as CLSID.
var guidParts = func() map[string]guidPart {
	m := map[string]guidPart{key(".Data1"): {0, 4, "UDINT"}, key(".Data2"): {4, 2, "UINT"}, key(".Data3"): {6, 2, "UINT"}}
	for i := range uint32(8) {
		m[key(fmt.Sprintf(".Data4[%d]", i))] = guidPart{8 + i, 1, "USINT"}
	}
	return m
}()

// members returns the places of the members of a structure by their names. It is made
// once: a start value can name each of a hundred thousand members.
func (v *values) members(t *adscodec.DataType) map[string]int {
	k := key(t.Name)
	list, ok := v.index[k]
	if !ok && len(t.Dimensions) == 0 {
		list = make(map[string]int, len(t.Members))
		for i, m := range t.Members {
			if _, twice := list[key(m.Name)]; !twice {
				list[key(m.Name)] = i
			}
		}
		v.index[k] = list
	}
	return list
}

// position returns which element an index such as "1,0" means.
func position(index string, dimensions []adscodec.Dimension) (uint32, bool) {
	at := uint32(0)
	for i, d := range dimensions {
		text, rest, more := strings.Cut(index, ",")
		if more != (i < len(dimensions)-1) {
			return 0, false
		}
		n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		if n -= int64(d.Lower); err != nil || n < 0 || n >= int64(d.Length) {
			return 0, false
		}
		at, index = at*d.Length+uint32(n), rest
	}
	return at, true
}

func (v *values) scalar(p place, name string, item adscodec.DataType, s *start) {
	if s.form == formUnknown {
		v.refuse(name, "", ErrStartForm, "for %s", item.Type)
		return
	}
	if _, address := pointee(item.Type); s.form == formNumber && s.text == "0" && (address || key(item.Type) == "PVOID") {
		clear(p.data)
		return
	}
	value, ok := v.value(item, s)
	if !ok {
		v.refuse(name, s.text, ErrStartValue, "%s", item.Type)
		return
	}
	if on, bit := value.(bool); bit && len(p.data) == 1 && (p.bit || key(item.Type) == "BIT") { // package adscodec has no BIT of its own
		p.data[0] &^= 1 << p.at
		if on {
			p.data[0] |= 1 << p.at
		}
		return
	}
	b, err := v.types.EncodeSymbol(adscodec.Symbol{Name: name, Type: item.Type, DataType: item.DataType, Size: uint32(len(p.data)), Flags: v.types.AddressFlags(item), Attributes: item.Attributes}, value)
	if err != nil || len(b) != len(p.data) {
		v.refuse(name, s.text, ErrStartValue, "%s in %d bytes: %v", item.Type, len(p.data), err)
		return
	}
	copy(p.data, b)
}

// base returns the ADS data type ID under a type.
func (v *values) base(name string) uint32 {
	if key(name) == "BIT" {
		return 33 // as a BOOL
	}
	if id, err := adscodec.DataTypeID(name); err == nil {
		return id
	}
	t, _ := v.types.Lookup(name)
	return t.DataType
}

// value reads the text of a start value for something with a type.
func (v *values) value(item adscodec.DataType, s *start) (any, bool) {
	if s.form == formEnum {
		return v.named(item, s.text)
	}
	if s.form == formTime && strings.Contains(s.text, "#") {
		return duration(s.text)
	}
	return s.value(v.base(item.Type))
}

// named returns the number of a name such as Red, E_Color.Red or Lib.E_Color.Red. The
// enumeration need not be the type of the item, which can be a number.
func (v *values) named(item adscodec.DataType, text string) (any, bool) {
	name, of := text, item.Type
	if i := strings.LastIndexByte(text, '.'); i >= 0 {
		name = text[i+1:]
		// A file often leaves out the namespace of a type.
		if own := key(item.Type); own != key(text[:i]) && !strings.HasSuffix(own, "."+key(text[:i])) {
			of = text[:i]
		}
	}
	t, ok := v.types.Lookup(of)
	if !ok {
		return nil, false
	}
	for _, e := range t.Enum {
		if strings.EqualFold(e.Name, name) {
			return e.Value, true
		}
	}
	return nil, false
}

// duration reads the literal of a TIME or a TIME_OF_DAY: T#1M30S, T#0.5S, TOD#4:0:0.
func duration(text string) (any, bool) {
	prefix, rest, _ := strings.Cut(strings.ToUpper(text), "#")
	var units []string
	switch prefix {
	case "T", "TIME", "LTIME":
		units = []string{"D", "H", "M", "S", "MS", "US", "NS"}
	case "TOD", "TIME_OF_DAY", "LTOD", "LTIME_OF_DAY":
		parts := strings.Split(rest, ":")
		if len(parts) != 3 {
			return nil, false
		}
		rest, units = parts[0]+"H"+parts[1]+"M"+parts[2]+"S", []string{"H", "M", "S"}
	}
	sum, seen := time.Duration(0), 0
	for _, u := range units {
		digits := len(rest) - len(strings.TrimLeft(rest, "0123456789."))
		letters := rest[digits:]
		if i := strings.IndexAny(letters, "0123456789"); i >= 0 {
			letters = letters[:i]
		}
		if digits == 0 || letters != u {
			continue // the next number has a smaller unit, or there is none
		}
		each := map[string]time.Duration{"D": 24 * time.Hour, "H": time.Hour, "M": time.Minute, "S": time.Second, "MS": time.Millisecond, "US": time.Microsecond, "NS": 1}[u]
		whole, decimals, point := strings.Cut(rest[:digits], ".")
		n, err := strconv.ParseInt(whole, 10, 64)
		if err != nil || n > int64((math.MaxInt64-sum)/each) {
			return nil, false
		}
		sum += time.Duration(n) * each
		for i := range len(decimals) {
			if decimals[i] == '.' || each%10 != 0 {
				return nil, false // two points, or more than nanoseconds
			}
			each /= 10
			sum += time.Duration(decimals[i]-'0') * each
		}
		rest, seen = rest[digits+len(u):], seen+1
		if point { // only the last number has decimals
			break
		}
	}
	return sum, seen > 0 && rest == "" && sum >= 0
}

// value reads the text for a type with an ADS data type ID.
func (s *start) value(id uint32) (any, bool) {
	switch id {
	case 30, 31: // STRING, WSTRING
		return s.text, s.form == formText
	case 33: // BOOL, BIT
		switch {
		case s.form == formBool && s.text == "true", s.form == formNumber && s.text == "1":
			return true, true
		case s.form == formBool && s.text == "false", s.form == formNumber && s.text == "0":
			return false, true
		}
		return nil, false
	}
	if s.form != formNumber && s.form != formTime {
		return nil, false
	}
	switch id {
	case 4, 5: // REAL, LREAL
		bits := 64
		if id == 4 {
			bits = 32
		}
		text := s.text
		if strings.Trim(text, "0123456789+-.,eE") != "" || strings.Contains(text, ".") && strings.Contains(text, ",") || strings.Count(text, ",") > 1 {
			return nil, false
		}
		n, err := strconv.ParseFloat(strings.Replace(text, ",", ".", 1), bits)
		return n, err == nil && !math.IsInf(n, 0)
	case 17, 18, 19, 21: // USINT, UINT, UDINT, ULINT and what is made of them
		n, err := strconv.ParseUint(s.text, 10, 64)
		return n, err == nil
	case 2, 3, 16, 20: // INT, DINT, SINT, LINT
		n, err := strconv.ParseInt(s.text, 10, 64)
		return n, err == nil
	}
	return nil, false
}
