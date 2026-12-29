// SPDX-License-Identifier: MIT

// Package snapshot keeps the values of variables of a device in a file, and compares such
// files. It is experimental: the API and the form of the file can still change.
//
// A snapshot is never a state of one moment. The variables are read one sum command after
// the other, and no source says that a PLC answers even one of them in one cycle.
// ADR 0014 has the rules.
package snapshot

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/exactjson"
)

// Errors of this package. Match them with [errors.Is].
var (
	// ErrFile reports a file that is no snapshot, is damaged, or contradicts itself, and a
	// [Snapshot] in memory that no file could have.
	ErrFile = errors.New("snapshot: invalid")
	// ErrNotFound reports a pattern that no variable of the device has.
	ErrNotFound = errors.New("snapshot: no such variable")
	// ErrLimit reports a file that is larger than this package reads or writes.
	ErrLimit = errors.New("snapshot: over the limit")
)

// Limits of a file. A file is input from a stranger.
const (
	MaxFile      = 256 << 20 // bytes
	MaxVariables = 200_000
	MaxTypes     = 100_000 // with the members of each
	maxName      = 4096
	maxLooked    = 5_000_000 // parts of the variables of a device
	maxDepth     = 64
	maxBytes     = 64 << 20 // of all values
)

const (
	format  = "otfabric-ads-snapshot"
	version = 1
)

// Snapshot is what a device had, and what is needed to compare it with another one without
// the device.
type Snapshot struct {
	Taken   Taken
	Device  Device
	Program Program
	// Types are the types of the variables, and all that are in them.
	Types     *adscodec.Types
	Variables []Variable
}

// Taken says how the values were read.
type Taken struct {
	By         string    // the program, such as "adsctl v0.18.0"
	Begin, End time.Time // before the first command and after the last one
	// Commands is the number of requests for values: sum commands, or one for each variable with
	// [client.WithSingleRequests]. Even with one, the values need not belong together.
	Commands int
	Changing []string // the variables that had another value when they were read again
}

// Device is where the values are from.
type Device struct {
	Addr    ams.Addr // NetID and port
	Name    string
	Version string
}

// Program is the revision of the PLC program. A counter that the device does not have is nil.
type Program struct {
	SymbolVersion uint8   `json:"symbolVersion"`
	OnlineChanges *uint32 `json:"onlineChanges,omitempty"`
	Compiled      *uint32 `json:"compiled,omitempty"` // seconds since 1970, as the device keeps it
}

// Variable is one variable of a snapshot.
type Variable struct {
	Symbol adscodec.Symbol // with the address that it had
	// Data are its bytes. They are nil when it is missing.
	Data []byte
	// Missing says why it has no value: it could not be read, or was left out.
	Missing string
}

// Complete reports whether every variable has its value.
func (s *Snapshot) Complete() bool {
	return !slices.ContainsFunc(s.Variables, func(v Variable) bool { return v.Missing != "" })
}

// The file has names of its own, so that a change of the API does not change it.
type (
	fileJSON struct {
		Format  string          `json:"format"`
		Version int             `json:"version"`
		SHA256  string          `json:"sha256"` // of content, without white space
		Content json.RawMessage `json:"content"`
	}
	contentJSON struct {
		Complete  bool           `json:"complete"`
		Taken     takenJSON      `json:"taken"`
		Device    deviceJSON     `json:"device"`
		Program   Program        `json:"program"`
		Strings   string         `json:"strings"` // how the program stores a STRING
		Types     []typeJSON     `json:"types"`
		Variables []variableJSON `json:"variables"`
	}
	takenJSON struct {
		By       string    `json:"by,omitempty"`
		Begin    time.Time `json:"begin"`
		End      time.Time `json:"end"`
		Commands int       `json:"commands"`
		Changing []string  `json:"changing,omitempty"`
	}
	deviceJSON struct {
		Address string `json:"address"`
		Name    string `json:"name,omitempty"`
		Version string `json:"version,omitempty"`
	}
	typeJSON struct {
		Name       string                   `json:"name"`
		Type       string                   `json:"type,omitempty"`
		Size       uint32                   `json:"size"`
		Offset     uint32                   `json:"offset,omitempty"`
		DataType   uint32                   `json:"dataType"`
		Flags      uint32                   `json:"flags,omitempty"`
		Dimensions list[adscodec.Dimension] `json:"dimensions,omitempty"`
		Members    []typeJSON               `json:"members,omitempty"`
		Enum       list[enumJSON]           `json:"enum,omitzero"`
		Attributes list[attributeJSON]      `json:"attributes,omitzero"`
	}
	enumJSON struct {
		Name  string      `json:"name"`
		Value json.Number `json:"value"`
	}
	attributeJSON struct {
		Name  string `json:"name"`
		Value string `json:"value,omitempty"`
	}
	// list is a list of things that have no lists in them. A file can have many of
	// them, and each is decoded into memory of its size.
	list[T any] = exactjson.List[T]

	variableJSON struct {
		Name       string              `json:"name"`
		Type       string              `json:"type"`
		Group      uint32              `json:"indexGroup"`
		Offset     uint32              `json:"indexOffset"`
		Size       uint32              `json:"size"`
		DataType   uint32              `json:"dataType"`
		Flags      uint32              `json:"flags"`
		Attributes list[attributeJSON] `json:"attributes,omitzero"`
		Value      json.RawMessage     `json:"value,omitempty"`
		Hex        string              `json:"hex,omitempty"`
		Missing    string              `json:"missing,omitempty"`
	}
)

// Write writes the snapshot as JSON. It refuses one that Read would not take.
func (s *Snapshot) Write(w io.Writer) error {
	b, err := json.Marshal(s.content())
	if err == nil {
		b, err = json.MarshalIndent(fileJSON{Format: format, Version: version, SHA256: sum(b), Content: b}, "", " ")
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrFile, err)
	}
	if _, err := Read(bytes.NewReader(b)); err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (s *Snapshot) content() contentJSON {
	c := contentJSON{
		Complete: s.Complete(), Program: s.Program, Strings: s.Types.StringEncoding(),
		Taken:  takenJSON{s.Taken.By, s.Taken.Begin, s.Taken.End, s.Taken.Commands, s.Taken.Changing},
		Device: deviceJSON{s.Device.Addr.String(), s.Device.Name, s.Device.Version},
	}
	for _, t := range s.Types.List() {
		c.Types = append(c.Types, toType(t))
	}
	for _, v := range s.Variables {
		y := v.Symbol
		out := variableJSON{Name: y.Name, Type: y.Type, Group: y.Group, Offset: y.Offset, Size: y.Size, DataType: y.DataType,
			Flags: y.Flags &^ undescribed, Attributes: toAttributes(y.Attributes), Hex: hex.EncodeToString(v.Data), Missing: v.Missing}
		if v.Missing == "" {
			out.Value = valueJSON(s.Types, y, v.Data)
		}
		c.Variables = append(c.Variables, out)
	}
	return c
}

// These flags announce what the file does not have: it says nothing about a value.
const (
	undescribed = adscodec.SymbolFlagTypeGUID | adscodec.SymbolFlagExtended
	untold      = adscodec.TypeFlagGUID | adscodec.TypeFlagCopyMask | adscodec.TypeFlagRefactor | adscodec.TypeFlagTargets |
		adscodec.TypeFlagEnumInfo | adscodec.TypeFlagExtended
)

func toAttributes(of []adscodec.Attribute) list[attributeJSON] {
	if of == nil {
		return nil // the device announced some that could not be read, when the flag is set
	}
	out := list[attributeJSON]{}
	for _, a := range of {
		out = append(out, attributeJSON(a))
	}
	return out
}

func toType(t adscodec.DataType) typeJSON {
	out := typeJSON{Name: t.Name, Type: t.Type, Size: t.Size, Offset: t.Offset, DataType: t.DataType, Flags: t.Flags &^ untold,
		Dimensions: t.Dimensions, Attributes: toAttributes(t.Attributes)}
	for _, m := range t.Members {
		out.Members = append(out.Members, toType(m))
	}
	if t.Enum != nil {
		out.Enum = list[enumJSON]{}
	}
	for _, e := range t.Enum {
		out.Enum = append(out.Enum, enumJSON{e.Name, json.Number(fmt.Sprint(e.Value))})
	}
	return out
}

// valueJSON returns the value for people, and nil when no type describes the bytes.
func valueJSON(types *adscodec.Types, s adscodec.Symbol, b []byte) json.RawMessage {
	v, err := types.DecodeSymbol(s, b)
	if err != nil {
		return nil
	}
	out, _ := json.Marshal(plain(v)) // nil for a value that JSON has no form for
	return out
}

// converted counts the parts of values that reading files has converted, for the tests
// that bound the work of a file by its bytes.
var converted atomic.Int64

// valueWithin reports whether want is the value for people of the bytes b: what valueJSON
// gives for them. A file from a stranger can say anything, so the work is bounded by the
// text that is there: a part of a value that is a structure, a list or a value of its own
// is a byte of the text or more, and the names that types have for other types are parts
// without one, so a value is converted with eight parts for each byte of its text and 64,
// and one that needs more is not that text. No text needs no conversion: the value is for
// people, and a file without it says nothing false.
func valueWithin(types *adscodec.Types, s adscodec.Symbol, b, want []byte) bool {
	if len(want) == 0 {
		return true
	}
	parts := 8*len(want) + 64
	before := parts
	v, err := types.DecodeSymbolWithin(s, b, &parts)
	converted.Add(int64(before - parts))
	if err != nil {
		return false
	}
	got, ok := appendValue(make([]byte, 0, len(want)), v, len(want))
	return ok && same(want, got)
}

// appendValue appends what encoding/json writes for plain(v), and stops when that is more
// than most bytes: it makes no copy of the value for it.
func appendValue(dst []byte, v any, most int) ([]byte, bool) {
	if len(dst) > most {
		return dst, false
	}
	var ok bool
	switch v := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		dst = append(dst, '{')
		for i, k := range keys {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = append(appendText(dst, k), ':')
			if dst, ok = appendValue(dst, v[k], most); !ok {
				return dst, false
			}
		}
		return append(dst, '}'), true
	case []any:
		dst = append(dst, '[')
		for i, x := range v {
			if i > 0 {
				dst = append(dst, ',')
			}
			if dst, ok = appendValue(dst, x, most); !ok {
				return dst, false
			}
		}
		return append(dst, ']'), true
	case []byte:
		if len(dst)+2*len(v)+len(`{"hex":""}`) > most {
			return dst, false
		}
		return append(hex.AppendEncode(append(dst, `{"hex":"`...), v), `"}`...), true
	case bool:
		return strconv.AppendBool(dst, v), true
	case int8:
		return strconv.AppendInt(dst, int64(v), 10), true
	case int16:
		return strconv.AppendInt(dst, int64(v), 10), true
	case int32:
		return strconv.AppendInt(dst, int64(v), 10), true
	case int64:
		return strconv.AppendInt(dst, v, 10), true
	case uint8:
		return strconv.AppendUint(dst, uint64(v), 10), true
	case uint16:
		return strconv.AppendUint(dst, uint64(v), 10), true
	case uint32:
		return strconv.AppendUint(dst, uint64(v), 10), true
	case uint64:
		return strconv.AppendUint(dst, v, 10), true
	case string:
		return appendText(dst, v), true
	}
	b, err := json.Marshal(plain(v))
	return append(dst, b...), err == nil
}

// appendText appends a string as encoding/json writes it.
func appendText(dst []byte, s string) []byte {
	for i := range len(s) {
		if c := s[i]; c < 0x20 || c >= utf8.RuneSelf || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			b, _ := json.Marshal(s) // a string has a form
			return append(dst, b...)
		}
	}
	return append(append(append(dst, '"'), s...), '"')
}

// same says whether the JSON in b is want, which has no white space.
func same(b, want []byte) bool {
	ok := true
	exactjson.Compact(b, func(p []byte) {
		if ok = ok && bytes.HasPrefix(want, p); ok {
			want = want[len(p):]
		}
	})
	return ok && len(want) == 0
}

// plain returns a value that JSON has a form for.
func plain(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = plain(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = plain(x)
		}
		return out
	case []byte:
		return map[string]any{"hex": hex.EncodeToString(v)}
	case float32:
		if f := float64(v); math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Sprint(v)
		}
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Sprint(v)
		}
	case time.Duration:
		return v.String()
	}
	return v
}

// Read reads a snapshot, and checks that it is whole and does not contradict itself. The
// file can be from anybody: nothing in it proves who made it.
func Read(r io.Reader) (*Snapshot, error) {
	return most.read(r)
}

var most = limits{maxFile, MaxVariables, MaxTypes, maxBytes}

// maxFile is the limit of a file on this platform: MaxFile, and an eighth of it where
// an address has 32 bits. Reading a file of MaxFile has more in use at one time than
// such a program can have: there it is refused for its size, as any file that is too
// large, and not when its memory is gone.
const maxFile = MaxFile >> (3 * (1 - ^uint(0)>>63))

type limits struct{ file, variables, types, bytes int }

func (l limits) read(r io.Reader) (*Snapshot, error) {
	b, err := exactjson.Read(r, l.file)
	if errors.Is(err, exactjson.ErrSize) {
		return nil, fmt.Errorf("%w: more than %d bytes", ErrLimit, l.file)
	}
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	// Nothing is made of the file before it is known to be JSON with the names of a
	// snapshot, and to have no more of anything than the limits: until then it costs
	// its bytes and no more.
	if err := exact(b, fileNames); err != nil {
		return nil, err
	}
	var f fileJSON // its content stays where it is in b
	exactjson.Members(b, func(name, value []byte) {
		switch string(name) {
		case "format":
			err = cmp.Or(err, json.Unmarshal(value, &f.Format))
		case "version":
			err = cmp.Or(err, json.Unmarshal(value, &f.Version))
		case "sha256":
			err = cmp.Or(err, json.Unmarshal(value, &f.SHA256))
		case "content":
			f.Content = value
		}
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFile, err)
	}
	if f.Format != format {
		return nil, fmt.Errorf("%w: it is no snapshot", ErrFile)
	}
	if f.Version != version {
		return nil, fmt.Errorf("%w: version %d, and this program reads %d", ErrFile, f.Version, version)
	}
	h := sha256.New()
	exactjson.Compact(f.Content, func(p []byte) { h.Write(p) })
	if hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return nil, fmt.Errorf("%w: it was damaged or changed: SHA-256 differs", ErrFile)
	}
	variables, types, err := l.counted(f.Content)
	if err != nil {
		return nil, err
	}
	// The lists have their size from the start: one that grows is allocated several times.
	c := contentJSON{Types: make([]typeJSON, 0, types), Variables: make([]variableJSON, 0, variables)}
	if err := json.Unmarshal(f.Content, &c); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFile, err)
	}
	return c.snapshot(l)
}

// smallParts is how many enumeration values, attributes and dimensions a file can have for
// each type or member that it may have.
const smallParts = 16

// counted refuses a content with more variables, types or members than the limits before
// anything is made of them: each is small in the file and larger in memory.
// The names are those of the content letter for letter, so what is counted here is what
// is decoded afterwards. It returns how many variables and types the content has.
func (l limits) counted(content []byte) (variables, listed int, err error) {
	types, small := 0, 0
	err = named(exactjson.Elements(content, contentNames, func(keys [][]byte) error {
		if len(keys) == 0 {
			return nil
		}
		if string(keys[0]) == "variables" && string(keys[1%len(keys)]) == "value" {
			return nil // of a value, which is kept as the bytes that it is in the file
		}
		if len(keys) > maxDepth+1 {
			return fmt.Errorf("%w: members in members, more than %d deep", ErrLimit, maxDepth)
		}
		switch first, last := string(keys[0]), string(keys[len(keys)-1]); {
		case len(keys) == 1 && last == "variables":
			variables++
		case len(keys) == 1 && last == "types":
			types++
			listed++
		case first == "types" && last == "members":
			types++
		default: // what a type, a variable or the record of the taking has a list of
			small++
		}
		if variables > l.variables || types > l.types || small/smallParts > l.types {
			return fmt.Errorf("%w: more than %d variables, or than %d types and members, or than %d times as many values, attributes and dimensions of them",
				ErrLimit, l.variables, l.types, smallParts)
		}
		return nil
	}))
	return variables, listed, err
}

// The names of a file, and of its content: a member under another name, in other letters
// or twice, is refused before anything is decoded.
var (
	fileNames    = exactjson.Of(reflect.TypeFor[fileJSON]())
	contentNames = exactjson.Of(reflect.TypeFor[contentJSON]())
)

// exact refuses what is no JSON document, and a document with a member that names does
// not have under exactly its name, or twice. encoding/json would take both.
func exact(b []byte, names *exactjson.Schema) error {
	return named(exactjson.Elements(b, names, func([][]byte) error { return nil }))
}

func named(err error) error {
	if errors.Is(err, exactjson.ErrName) || errors.Is(err, exactjson.ErrSyntax) {
		return fmt.Errorf("%w: %w", ErrFile, err)
	}
	return err
}

func (c contentJSON) snapshot(l limits) (*Snapshot, error) {
	addr, err := ams.ParseAddr(c.Device.Address)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFile, err)
	}
	s := &Snapshot{Taken: Taken(c.Taken), Device: Device{addr, c.Device.Name, c.Device.Version}, Program: c.Program}
	left := l.types
	list := make([]adscodec.DataType, 0, len(c.Types))
	for _, t := range c.Types {
		entry, err := t.entry(&left, 0)
		if err != nil {
			return nil, err
		}
		list = append(list, entry)
	}
	if s.Types, err = adscodec.NewTypes(list, adscodec.TypeLimits{Depth: maxDepth, Bytes: maxBytes}); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFile, err)
	}
	switch c.Strings {
	case "UTF-8":
		s.Types = s.Types.WithUTF8Strings()
	case "":
		s.Types = s.Types.WithUnknownStrings()
	case "Latin-1":
	default:
		return nil, fmt.Errorf("%w: strings %q", ErrFile, c.Strings)
	}
	s.Variables = make([]Variable, 0, len(c.Variables))
	for _, v := range c.Variables {
		out, err := v.variable(s.Types)
		if err != nil {
			return nil, err
		}
		s.Variables = append(s.Variables, out)
	}
	if err := l.values(s); err != nil { // the types were counted before they were made
		return nil, err
	}
	if s.Complete() != c.Complete {
		return nil, fmt.Errorf("%w: it says complete: %t, and its variables do not", ErrFile, c.Complete)
	}
	return s, nil
}

// check says what is wrong with a snapshot, whether it is from a file or was made in memory.
func (l limits) check(s *Snapshot) error {
	if s.Types == nil {
		return fmt.Errorf("%w: it has no types", ErrFile)
	}
	types := 0
	for _, t := range s.Types.List() {
		types += 1 + len(t.Members)
	}
	if types > l.types {
		return fmt.Errorf("%w: more than %d types and members", ErrLimit, l.types)
	}
	return l.values(s)
}

// values says what is wrong with the variables of a snapshot.
func (l limits) values(s *Snapshot) error {
	if len(s.Variables) > l.variables {
		return fmt.Errorf("%w: more than %d variables", ErrLimit, l.variables)
	}
	seen, total := make(map[string]bool, len(s.Variables)), 0
	for _, v := range s.Variables {
		name := v.Symbol.Name
		key := strings.ToLower(name)
		switch {
		case name == "" || len(name) > maxName || seen[key]:
			return fmt.Errorf("%w: variable %.100q is there twice, or has no name that a variable can have", ErrFile, name)
		case v.Missing != "" && len(v.Data) > 0:
			return fmt.Errorf("%w: %s is missing and has a value", ErrFile, name)
		case v.Missing == "" && (len(v.Data) == 0 || uint64(len(v.Data)) != uint64(v.Symbol.Size)):
			return fmt.Errorf("%w: %s has %d bytes, and a size of %d", ErrFile, name, len(v.Data), v.Symbol.Size)
		}
		seen[key] = true
		if total += len(v.Data); total > l.bytes {
			return fmt.Errorf("%w: more than %d bytes of values", ErrLimit, l.bytes)
		}
	}
	return nil
}

func (t typeJSON) entry(left *int, depth int) (adscodec.DataType, error) {
	if *left--; *left < 0 || depth > maxDepth || len(t.Name) > maxName || len(t.Enum) > MaxTypes {
		return adscodec.DataType{}, fmt.Errorf("%w: type %.100q: too many types, members or names, or a name that is too long", ErrLimit, t.Name)
	}
	out := adscodec.DataType{Name: t.Name, Type: t.Type, Size: t.Size, Offset: t.Offset, DataType: t.DataType, Flags: t.Flags,
		Dimensions: t.Dimensions, Attributes: fromAttributes(t.Attributes)}
	if len(t.Members) > 0 {
		out.Members = make([]adscodec.DataType, 0, len(t.Members))
	}
	for _, m := range t.Members {
		member, err := m.entry(left, depth+1)
		if err != nil {
			return out, err
		}
		out.Members = append(out.Members, member)
	}
	if t.Enum != nil {
		out.Enum = make([]adscodec.EnumValue, 0, len(t.Enum))
	}
	for _, e := range t.Enum {
		var value any
		var err error
		if value, err = strconv.ParseInt(e.Value.String(), 10, 64); err != nil {
			value, err = strconv.ParseUint(e.Value.String(), 10, 64)
		}
		if err != nil {
			return out, fmt.Errorf("%w: type %q: %w", ErrFile, t.Name, err)
		}
		out.Enum = append(out.Enum, adscodec.EnumValue{Name: e.Name, Value: value})
	}
	return out, nil
}

func fromAttributes(of list[attributeJSON]) []adscodec.Attribute {
	if of == nil {
		return nil
	}
	out := make([]adscodec.Attribute, 0, len(of))
	for _, a := range of {
		out = append(out, adscodec.Attribute(a))
	}
	return out
}

func (v variableJSON) variable(types *adscodec.Types) (Variable, error) {
	out := Variable{Missing: v.Missing, Symbol: adscodec.Symbol{Name: v.Name, Type: v.Type, Group: v.Group, Offset: v.Offset, Size: v.Size,
		DataType: v.DataType, Flags: v.Flags, Attributes: fromAttributes(v.Attributes)}}
	b, err := hex.DecodeString(v.Hex)
	if err != nil {
		return out, fmt.Errorf("%w: %s: %w", ErrFile, v.Name, err)
	}
	matches := len(v.Value) == 0 // of a missing one, none
	if len(b) > 0 {
		out.Data, matches = b, valueWithin(types, out.Symbol, b, v.Value)
	}
	if !matches {
		return out, fmt.Errorf("%w: the value of %s is not that of its bytes", ErrFile, v.Name)
	}
	return out, nil
}
