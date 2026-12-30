// SPDX-License-Identifier: MIT

package tmcgen

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/format"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/tmc"
)

// Errors of [Generate].
var (
	// ErrName is for a name that cannot be one of Go, or that two things have.
	ErrName = errors.New("tmcgen: name")
	// ErrLimit is for more code than [Options.Size].
	ErrLimit = errors.New("tmcgen: limit reached")
	// ErrPattern is for a pattern that no symbol fits.
	ErrPattern = errors.New("tmcgen: no symbol fits")
)

// DefaultSize is what [Options.Size] is when it is zero.
const DefaultSize = 8 << 20

// maxArray is the largest array, in bytes of the PLC, that is an array in Go: Go copies
// an array each time that it is given to a function. A larger one is a slice.
const maxArray = 64 << 10

// Options say what [Generate] writes.
type Options struct {
	// Package is the name of the package; "plc" when it is empty.
	Package string
	// Symbols are patterns of [adscodec.Types.Find], such as "Main.*" or
	// "Main.motor.speed", for symbols and for parts of them. The code then has these
	// symbols, and the types that they need. Without a pattern it has every symbol.
	Symbols []string
	// Rename gives Go names to names of the PLC, for two that would be the same:
	//
	//	"ST_Motor": "Motor"            a type
	//	"ST_Motor.bOn": "Running"      a member of a structure, or a name of an enumeration
	//	"Main.motor": "MainMotor"      a symbol
	//
	// An entry for which there is nothing is an error.
	Rename map[string]string
	// Size is the most bytes that the code may have; [DefaultSize] when it is zero.
	Size int
}

// Code is what [Generate] wrote.
type Code struct {
	// Source is a Go file.
	Source []byte
	// Symbols are the names in it, in the order of the file.
	Symbols []Symbol
	// Omitted is what has no code, with the reason. Look at it: a program cannot see
	// from the code that something is missing.
	Omitted []Omitted
}

// Symbol is a typed name in the code.
type Symbol struct {
	Name     string // of the PLC
	Go       string
	ReadOnly bool // it has no Write
}

// Omitted is something of the file that has no code.
type Omitted struct {
	Name string // a symbol, or a member such as "ST_Motor.speed"
	Err  error
}

// Generate writes the code for a file. An error means that there is none.
func Generate(f *tmc.File, o Options) (*Code, error) {
	if o.Package == "" {
		o.Package = "plc"
	}
	if !token.IsIdentifier(o.Package) || o.Package == "_" {
		return nil, fmt.Errorf("%w: %s is no name for a package", ErrName, quoted(o.Package))
	}
	if o.Size <= 0 {
		o.Size = DefaultSize
	}
	g := &generator{left: o.Size, done: map[string]*goType{}, imports: map[string]bool{}}
	if err := g.renames(o.Rename); err != nil {
		return nil, err
	}
	var err error
	if g.types, err = adscodec.NewTypes(f.Types, adscodec.TypeLimits{}); err != nil {
		return nil, err
	}
	g.scoped = scope{"the package", map[string]string{}}
	chosen, err := g.choose(f, o.Symbols)
	if err != nil {
		return nil, err
	}
	var symbols strings.Builder
	out := &Code{}
	for _, s := range chosen {
		if err := g.symbol(out, &symbols, s); err != nil {
			return nil, err
		}
	}
	for name := range g.rename {
		if !g.used[name] {
			return nil, fmt.Errorf("%w: nothing to rename is called %s", ErrName, quoted(name))
		}
	}
	if out.Source, err = g.source(o, symbols.String()); err != nil {
		return nil, err
	}
	slices.SortFunc(g.omitted, func(a, b Omitted) int { return cmp.Compare(a.Name, b.Name) })
	out.Omitted = g.omitted
	return out, nil
}

type generator struct {
	types   *adscodec.Types
	rename  map[string]string // by upper case
	used    map[string]bool
	scoped  scope // of the package
	left    int   // of Options.Size
	done    map[string]*goType
	imports map[string]bool
	omitted []Omitted
}

// goType is what a type of the PLC is in Go.
type goType struct {
	name     string
	text     string // of adscodec.Types.TypeText, empty when the Go type has it
	readOnly bool
	source   string // of its declaration
	err      error  // why there is none
}

// without is a type that has no code, for a reason.
func without(why error) *goType { return &goType{err: why} }

func (g *generator) take(n int) error {
	if g.left -= n; g.left < 0 {
		return fmt.Errorf("%w: more code than Options.Size: choose fewer symbols", ErrLimit)
	}
	return nil
}

func (g *generator) omit(name string, err error) error {
	g.omitted = append(g.omitted, Omitted{name, err})
	return g.take(len(name))
}

// choose returns the symbols by their names, each once.
func (g *generator) choose(f *tmc.File, patterns []string) ([]adscodec.Symbol, error) {
	var all []adscodec.Symbol
	for _, m := range f.Modules {
		all = append(all, m.Symbols...)
	}
	chosen := map[string]adscodec.Symbol{}
	add := func(s adscodec.Symbol) {
		// Of two that differ in upper and lower case only, one, whatever their order is.
		if other, ok := chosen[strings.ToUpper(s.Name)]; !ok || s.Name < other.Name {
			chosen[strings.ToUpper(s.Name)] = s
		}
	}
	if len(patterns) == 0 {
		for _, s := range all {
			add(s)
		}
	}
	for _, p := range patterns {
		found, size := false, 0
		for s, err := range g.types.Find(all, p) {
			if err != nil {
				return nil, fmt.Errorf("symbols %s: %w", quoted(p), err)
			}
			// Each gives more code than its name.
			if size += len(s.Name); size > g.left {
				return nil, g.take(size)
			}
			add(s)
			found = true
		}
		if !found {
			return nil, fmt.Errorf("%w %s", ErrPattern, quoted(p))
		}
	}
	return slices.SortedFunc(maps.Values(chosen), func(a, b adscodec.Symbol) int {
		return cmp.Or(cmp.Compare(strings.ToUpper(a.Name), strings.ToUpper(b.Name)), cmp.Compare(a.Name, b.Name))
	}), nil
}

func (g *generator) symbol(out *Code, b *strings.Builder, s adscodec.Symbol) error {
	t, err := g.of(adscodec.DataType{Type: g.types.TypeOf(s), DataType: s.DataType, Size: s.Size, Attributes: s.Attributes})
	if err != nil {
		return err
	}
	if t.err != nil {
		return g.omit(s.Name, t.err)
	}
	name, err := g.name(g.scoped, s.Name, s.Name)
	if err != nil {
		return err
	}
	kind := "NewSymbol"
	if t.readOnly {
		kind = "NewReadOnlySymbol"
	}
	line := fmt.Sprintf("%s = client.%s[%s](%s, %s)\n", name, kind, t.name, strconv.Quote(s.Name), strconv.Quote(t.text))
	b.WriteString(line)
	out.Symbols = append(out.Symbols, Symbol{s.Name, name, t.readOnly})
	return g.take(len(line))
}

// base has the Go types for the texts of elementary types.
var base = map[string]string{
	"BOOL": "bool", "SINT": "int8", "INT": "int16", "DINT": "int32", "LINT": "int64", "USINT": "uint8", "UINT": "uint16", "UDINT": "uint32", "ULINT": "uint64",
	"REAL": "float32", "LREAL": "float64", "STRING": "string", "WSTRING": "string",
	"TIME": "time.Duration", "LTIME": "time.Duration", "TIME_OF_DAY": "time.Duration", "LTIME_OF_DAY": "time.Duration",
	"DATE": "time.Time", "LDATE": "time.Time", "DATE_AND_TIME": "time.Time", "LDATE_AND_TIME": "time.Time",
}

// of returns the Go type of a member or a symbol. The error is for all of the code, and
// goType.err for this type alone.
func (g *generator) of(item adscodec.DataType) (*goType, error) {
	if item.Size == 0 {
		return without(errors.New("it has no size")), nil
	}
	text, err := g.types.TypeText(item)
	if err != nil {
		return without(err), nil
	}
	word, _, _ := strings.Cut(text, " ")
	word, _, _ = strings.Cut(word, "(")
	switch word {
	case "ARRAY":
		return g.array(item, text)
	case "STRUCT", "UNION", "ENUM":
		e := g.declared(item.Type)
		if t, ok := g.done[strings.ToUpper(e.Name)]; ok {
			return t, nil
		}
		var t *goType
		if word == "ENUM" {
			t, err = g.enumeration(e, text)
		} else {
			t, err = g.structure(e, word)
		}
		g.done[strings.ToUpper(e.Name)] = t
		return t, err
	case "POINTER":
		return &goType{name: map[uint32]string{4: "uint32", 8: "uint64"}[item.Size], text: text, readOnly: true}, nil
	}
	name := base[word]
	if strings.HasPrefix(name, "time.") {
		g.imports["time"] = true
	}
	return &goType{name: name, text: text}, nil
}

// declared follows the aliases of a type to the structure or the enumeration that it is.
func (g *generator) declared(name string) adscodec.DataType {
	for {
		e, ok := g.types.Lookup(name)
		if !ok || len(e.Members)+len(e.Enum) > 0 {
			return e
		}
		name = e.Type // NewTypes has checked that it ends
	}
}

func (g *generator) array(item adscodec.DataType, text string) (*goType, error) {
	a, _ := g.types.Composed(item)
	n := uint32(1)
	for _, d := range a.Dimensions {
		n *= d.Length // TypeText has checked it against the size
	}
	if n == 0 {
		return without(errors.New("it is an array without elements")), nil
	}
	of, err := g.of(adscodec.DataType{Type: a.Type, DataType: a.DataType, Size: a.Size / n, Attributes: slices.Concat(item.Attributes, a.Attributes)})
	if err != nil || of.err != nil {
		return of, err
	}
	name := ""
	for _, d := range a.Dimensions {
		if item.Size > maxArray {
			name += "[]"
		} else {
			name += fmt.Sprintf("[%d]", d.Length)
		}
	}
	return &goType{name: name + of.name, text: text, readOnly: of.readOnly}, nil
}

func (g *generator) enumeration(e adscodec.DataType, text string) (*goType, error) {
	of, _, _ := strings.Cut(strings.TrimPrefix(text, "ENUM "), " ")
	name, err := g.name(g.scoped, e.Name, e.Name)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "// %s is the enumeration %s.\ntype %s %s\n\nconst (\n", name, quoted(e.Name), name, base[of])
	cases := map[string]bool{}
	var names strings.Builder
	for _, v := range e.Enum {
		full := e.Name + "." + v.Name
		value := name + goName(v.Name)
		if renamed, ok := g.rename[strings.ToUpper(full)]; ok {
			value = renamed
		}
		if value, err = g.name(g.scoped, value, full); err != nil {
			return nil, err
		}
		number := fmt.Sprint(v.Value)
		fmt.Fprintf(&b, "%s %s = %s\n", value, name, number)
		if !cases[number] { // of two names for a number, the first one
			cases[number] = true
			fmt.Fprintf(&names, "case %s:\nreturn %s\n", number, strconv.Quote(v.Name))
		}
		if err := g.take(4 * len(full)); err != nil {
			return nil, err
		}
	}
	g.imports["fmt"] = true
	fmt.Fprintf(&b, ")\n\n// String returns the name that the PLC has for the value.\nfunc (v %s) String() string {\nswitch v {\n%s}\nreturn fmt.Sprintf(\"%s(%%d)\", %s(v))\n}\n", name, names.String(), name, base[of])
	fmt.Fprintf(&b, "\n// ADSType returns the type that this one was made for; see adscodec.TypeTexter.\nfunc (%s) ADSType() string {\nreturn %s\n}\n", name, strconv.Quote(text))
	return &goType{name: name, source: b.String()}, g.take(b.Len())
}

func (g *generator) structure(e adscodec.DataType, word string) (*goType, error) {
	name, err := g.name(g.scoped, e.Name, e.Name)
	if err != nil {
		return nil, err
	}
	fields := scope{quoted(e.Name), map[string]string{}}
	var body strings.Builder
	readOnly := word == "UNION" || g.types.CheckBytes(adscodec.Symbol{Name: e.Name, Type: e.Name, DataType: e.DataType, Size: e.Size}) != nil
	members := 0
	for _, m := range e.Members {
		if m.Offset == adscodec.OffsetNone || m.Flags&(adscodec.TypeFlagStatic|adscodec.TypeFlagProperty) != 0 {
			continue // it is not in the bytes of the structure
		}
		t, err := g.of(m)
		if err != nil {
			return nil, err
		}
		if t.err == nil && strings.Contains(m.Name, ",") {
			t = without(errors.New("a tag of Go cannot have its name"))
		}
		if t.err != nil {
			if err := g.omit(e.Name+"."+m.Name, t.err); err != nil {
				return nil, err
			}
			readOnly = true // the bytes of this member are not known
			continue
		}
		field, err := g.name(fields, m.Name, e.Name+"."+m.Name)
		if err != nil {
			return nil, err
		}
		tag := m.Name
		if t.text != "" && t.text != "STRUCT" && t.text != "UNION" {
			tag += ",type=" + t.text
		}
		tag = "ads:" + strconv.Quote(tag)
		if strings.ContainsRune(tag, '`') {
			tag = strconv.Quote(tag)
		} else {
			tag = "`" + tag + "`"
		}
		line := fmt.Sprintf("%s %s %s\n", field, t.name, tag)
		if err := g.take(len(line)); err != nil {
			return nil, err
		}
		body.WriteString(line)
		readOnly = readOnly || t.readOnly
		members++
	}
	if members == 0 {
		return without(errors.New("none of its members has a type for Go")), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "// %s is %s.", name, quoted(e.Name))
	if readOnly {
		b.WriteString(" It can be read and not written.")
	}
	fmt.Fprintf(&b, "\ntype %s struct {\n", name)
	if readOnly {
		// So another member in the project does not stop a program that only reads.
		b.WriteString("_ struct{} `ads:\",partial\"`\n")
	}
	b.WriteString(body.String() + "}\n")
	return &goType{name: name, text: word, readOnly: readOnly, source: b.String()}, g.take(b.Len() - body.Len())
}

func (g *generator) source(o Options, symbols string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("// Code generated by go-ads/tmcgen from a TwinCAT project. DO NOT EDIT.\n\n")
	fmt.Fprintf(&b, "// Package %s has the types and the symbols of a TwinCAT project.\npackage %s\n\n", o.Package, o.Package)
	if symbols != "" {
		b.WriteString("import (\n")
		for _, name := range slices.Sorted(maps.Keys(g.imports)) {
			fmt.Fprintf(&b, "%q\n", name)
		}
		b.WriteString("\n\"github.com/otfabric/go-ads/client\"\n)\n\n// The symbols of the project.\nvar (\n" + symbols + ")\n")
	}
	types := slices.SortedFunc(maps.Values(g.done), func(a, b *goType) int { return cmp.Compare(a.name, b.name) })
	for _, t := range types {
		if t.err == nil {
			b.WriteString("\n" + t.source)
		}
	}
	source, err := format.Source(b.Bytes())
	if err != nil {
		return nil, fmt.Errorf("tmcgen: the code is no Go: %w", err)
	}
	if len(source) > o.Size {
		return nil, g.take(g.left + 1)
	}
	return source, nil
}
