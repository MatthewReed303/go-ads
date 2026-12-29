// SPDX-License-Identifier: MIT

// Package snapshot keeps the values of variables of a device in a file, and compares such
// files.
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

// What [Read] takes of a file when nothing else is said: [Limits] of zero. They are for
// a device with a few hundred MiB of memory that it shares with other programs: reading
// a file within them has 77 MiB in use at one time at most, and LIMITATIONS.md has how
// that is counted. A file is input from a stranger.
const (
	DefaultFile      = 8 << 20 // bytes
	DefaultVariables = 20_000
	DefaultTypes     = 10_000 // with the members of each
)

// The most that [Limits] can allow, and what a snapshot in memory can have: [Limits] with
// more is refused. Where an address has 32 bits a file has [MaxFile32] bytes at most: a
// file of [MaxFile] bytes can have 1.42 GiB in use at one time while it is read, which a
// process with 2 or 3 GiB of addresses in all cannot plan with, and one of MaxFile32
// has 557 MiB at most.
const (
	MaxFile      = 256 << 20 // bytes
	MaxFile32    = 32 << 20  // bytes, where an address has 32 bits
	MaxVariables = 200_000
	MaxTypes     = 100_000 // with the members of each
	maxName      = 4096
	maxLooked    = 5_000_000 // parts of the variables of a device
	maxDepth     = 64
	maxBytes     = 64 << 20 // of all values
)

// Limits are what [ReadWithin] takes of a file at most. A field that is 0 has its
// default. The memory and the work of reading a file are bounded by these three and by
// nothing else: LIMITATIONS.md has the formulas.
type Limits struct {
	File      int // bytes: DefaultFile, and MaxFile at most, MaxFile32 where an address has 32 bits
	Variables int // DefaultVariables, and MaxVariables at most
	Types     int // types with the members of each, inherited ones included: DefaultTypes, and MaxTypes at most
}

// within returns the limits to read with. Limits above the most are refused: no caller
// can ask for more than the package has bounds for.
func (l Limits) within() (limits, error) {
	if l.File < 0 || l.Variables < 0 || l.Types < 0 || l.File > most.file || l.Variables > most.variables || l.Types > most.types {
		return limits{}, fmt.Errorf("%w: limits of %d bytes, %d variables and %d types: the most are %d, %d and %d, and none is negative",
			ErrLimit, l.File, l.Variables, l.Types, most.file, most.variables, most.types)
	}
	return limits{cmp.Or(l.File, DefaultFile), cmp.Or(l.Variables, DefaultVariables), cmp.Or(l.Types, DefaultTypes), maxBytes}, nil
}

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

// The file has names of its own, so that a change of the API does not change it. An
// exactjson.List has things without lists in them. A file can have many of them, and each
// is decoded into memory of its size.
type (
	fileJSON struct {
		Format  string          `json:"format"`
		Version int             `json:"version"`
		SHA256  string          `json:"sha256"` // of content, without white space
		Content json.RawMessage `json:"content"`
	}
	contentJSON      = contentOf[variableJSON]
	contentOf[V any] struct {
		Complete  bool       `json:"complete"`
		Taken     takenJSON  `json:"taken"`
		Device    deviceJSON `json:"device"`
		Program   Program    `json:"program"`
		Strings   string     `json:"strings"` // how the program stores a STRING
		Types     []typeJSON `json:"types"`
		Variables []V        `json:"variables"`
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
		Name       string                             `json:"name"`
		Type       string                             `json:"type,omitempty"`
		Size       uint32                             `json:"size"`
		Offset     uint32                             `json:"offset,omitempty"`
		DataType   uint32                             `json:"dataType"`
		Flags      uint32                             `json:"flags,omitempty"`
		Dimensions exactjson.List[adscodec.Dimension] `json:"dimensions,omitempty"`
		Members    []typeJSON                         `json:"members,omitempty"`
		Enum       exactjson.List[enumJSON]           `json:"enum,omitzero"`
		Attributes exactjson.List[attributeJSON]      `json:"attributes,omitzero"`
	}
	enumJSON struct {
		Name  string      `json:"name"`
		Value json.Number `json:"value"`
	}
	attributeJSON struct {
		Name  string `json:"name"`
		Value string `json:"value,omitempty"`
	}

	// A variable has its bytes as hex, and its value for people: what the bytes convert
	// to, which is not there when no type of the file describes the bytes, or when the
	// variable is missing.
	variableJSON         = variableOf[json.RawMessage, string]
	variableOf[V, H any] struct {
		Name       string                        `json:"name"`
		Type       string                        `json:"type"`
		Group      uint32                        `json:"indexGroup"`
		Offset     uint32                        `json:"indexOffset"`
		Size       uint32                        `json:"size"`
		DataType   uint32                        `json:"dataType"`
		Flags      uint32                        `json:"flags"`
		Attributes exactjson.List[attributeJSON] `json:"attributes,omitzero"`
		Value      V                             `json:"value,omitempty"`
		Hex        H                             `json:"hex,omitempty"`
		Missing    string                        `json:"missing,omitempty"`
	}
	// variableRead is a variable of a file that is read: its value and its bytes stay
	// where they are in the file, which has no copy of them made then.
	variableRead = variableOf[inFile, inFile]
)

// inFile is a member that is not decoded with the others: it is read where it is.
type inFile struct{}

func (*inFile) UnmarshalJSON([]byte) error { return nil }

// Write writes the snapshot as JSON. It refuses one that [ReadWithin] would not take with
// the most that [Limits] can allow, and nothing is written then. A file of more than
// [DefaultFile] bytes, or with more than the other default limits, is written, and [Read]
// refuses it: ReadWithin reads it.
//
// The text that a value has in the file for people is left out where it is long: over 1 MiB
// for one value, or an eighth of the largest file for all of them. The bytes of the value
// are always there, and comparing and restoring use only them.
//
// The file is made in memory, and read there before it is written. That takes what reading
// the file takes.
func (s *Snapshot) Write(w io.Writer) error { return most.write(s, w) }

func (l limits) write(s *Snapshot, w io.Writer) error {
	if s.Types == nil {
		with := *s
		with.Types, _ = adscodec.NewTypes(nil, adscodec.TypeLimits{}) // a table with nothing in it is one
		s = &with
	}
	// Before anything is made of the snapshot: a text can have many times its bytes.
	if err := l.check(s); err != nil {
		return err
	}
	b, err := l.encode(s, l.texts(), nil)
	if err == nil {
		_, err = l.decode(b)
	}
	if err != nil { // also for a text that reading does not take
		if b, err = l.encode(s, &texts{}, b[:0]); err != nil { // the values as bytes only
			return err
		}
		if _, err = l.decode(b); err != nil {
			return err
		}
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// texts is what there is left for the values as text, for all variables of a snapshot.
// The text is for people and the bytes are what counts, so a value without one is no
// error. What was begun and left out again counts too: the work has this bound, whatever
// the types say.
type texts struct {
	bytes int
	parts int             // of values
	long  map[string]bool // types with a value that had no text: the next one has none either
}

// The text of one value has maxText bytes at most: nobody reads more. All of them have an
// eighth of the largest file, and maxTextParts parts, which take about a second.
const (
	maxText      = 1 << 20
	maxTextParts = 20_000_000
)

func (l limits) texts() *texts {
	return &texts{bytes: l.file / 8, parts: maxTextParts, long: map[string]bool{}}
}

// encode makes the file, in the memory of out when that is enough. Types and variables go
// into it one by one, and values part by part, so there is no second copy of anything
// large.
func (l limits) encode(s *Snapshot, left *texts, out []byte) ([]byte, error) {
	o := &indenter{out: out, most: l.file - 1} // and the end of the line
	var content int
	o.object(fileJSON{Format: format, Version: version, SHA256: sum(nil)}, func() {
		at := len(o.out)
		o.name("content")
		content = len(o.out)
		o.object(contentJSON{
			Complete: s.Complete(), Program: s.Program, Strings: s.Types.StringEncoding(),
			Taken:  takenJSON{s.Taken.By, s.Taken.Begin, s.Taken.End, s.Taken.Commands, s.Taken.Changing},
			Device: deviceJSON{s.Device.Addr.String(), s.Device.Name, s.Device.Version},
		}, func() {
			o.name("types")
			array(o, s.Types.List(), func(t adscodec.DataType) { o.json(toType(t)) })
			o.name("variables")
			array(o, s.Variables, func(v Variable) { o.variable(s.Types, v, left) })
		})
		if o.err == nil {
			h := sha256.New()
			exactjson.Compact(o.out[content:], func(p []byte) { h.Write(p) })
			// The sum has the last place before the content: "..",
			copy(o.out[bytes.LastIndexByte(o.out[:at], '"')-2*sha256.Size:], hex.EncodeToString(h.Sum(nil)))
		}
	})
	return o.out, o.err
}

// variable writes a variable, with its value and its bytes in their places.
func (o *indenter) variable(types *adscodec.Types, v Variable, left *texts) {
	y := v.Symbol
	o.object(variableJSON{Name: y.Name, Type: y.Type, Group: y.Group, Offset: y.Offset, Size: y.Size, DataType: y.DataType,
		Flags: y.Flags &^ undescribed, Attributes: toAttributes(y.Attributes)}, func() {
		if v.Missing != "" {
			o.name("missing")
			o.json(v.Missing)
			return
		}
		o.value(types, v, left)
		if len(v.Data) > 0 {
			o.name("hex")
			o.hex(v.Data)
		}
	})
}

// value writes the value of a variable for people. There is none when no type describes the
// bytes, which can be known in the middle of it, when the text is too long, and when
// there is nothing left for one.
func (o *indenter) value(types *adscodec.Types, v Variable, left *texts) {
	if o.err != nil || left.bytes <= 0 || left.parts <= 0 || left.long[v.Symbol.Type] {
		return
	}
	before, parts := *o, left.parts
	o.name("value")
	begin := len(o.out)
	o.most = min(o.most, begin+maxText, begin+left.bytes)
	text := valueWriter{to: o}
	err := types.WalkSymbol(v.Symbol, v.Data, &left.parts, &text)
	size := len(o.out) - begin
	left.bytes -= size
	// Reading takes a text for so many parts only, see valueWithin.
	long := o.err != nil || parts-left.parts > textParts(size)
	if long {
		left.long[v.Symbol.Type] = true
	}
	if long || err != nil || text.noForm {
		before.out = o.out[:len(before.out)]
		*o = before
	}
	o.most = before.most
}

// These flags announce what the file does not have: it says nothing about a value.
const (
	undescribed = adscodec.SymbolFlagTypeGUID | adscodec.SymbolFlagExtended
	untold      = adscodec.TypeFlagGUID | adscodec.TypeFlagCopyMask | adscodec.TypeFlagRefactor | adscodec.TypeFlagTargets |
		adscodec.TypeFlagEnumInfo | adscodec.TypeFlagExtended
)

func toAttributes(of []adscodec.Attribute) exactjson.List[attributeJSON] {
	if of == nil {
		return nil // the device announced some that could not be read, when the flag is set
	}
	out := exactjson.List[attributeJSON]{}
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
		out.Enum = exactjson.List[enumJSON]{}
	}
	for _, e := range t.Enum {
		out.Enum = append(out.Enum, enumJSON{e.Name, json.Number(fmt.Sprint(e.Value))})
	}
	return out
}

// converted counts the parts of values that reading files has converted, for the tests
// that bound the work of a file by its bytes.
var converted atomic.Int64

// valueWithin reports whether want is the value for people of the bytes b: what Write
// writes for them. A file from a stranger can say anything, so the work is bounded by the
// text that is there: a part of a value that is a structure, a list or a value of its own
// is a byte of the text or more, and the names that types have for other types are parts
// without one, so a value is walked with eight parts for each byte of its text and 64,
// and one that needs more is not that text. The parts are compared with the text as they
// come: no value is made of them. No text needs no walk: the value is for people, and a
// file without it says nothing false.
func valueWithin(types *adscodec.Types, s adscodec.Symbol, b, want []byte) bool {
	if len(want) == 0 {
		return true
	}
	parts := textParts(len(want))
	before := parts
	m := matcher{want: want}
	err := types.WalkSymbol(s, b, &parts, &m)
	converted.Add(int64(before - parts))
	return err == nil && m.matched()
}

// textParts is the number of parts that a value with a text of so many bytes can have.
func textParts(size int) int { return 8*size + 64 }

// matcher compares the parts of a value with a text: with what encoding/json writes for
// plain of the value, with white space between the parts of the text allowed. It keeps
// the text that is left, and nothing of the value.
type matcher struct {
	want    []byte
	differs bool
	more    bool   // a value before this one in its list or structure
	scratch []byte // for one number or text
}

var _ adscodec.ValueWalker = (*matcher)(nil)

// matched says whether the parts were all of the text.
func (m *matcher) matched() bool {
	return !m.differs && exactjson.Space(m.want, 0) == len(m.want)
}

// part takes one part from the text: a sign, a number, a text or a word.
func (m *matcher) part(p []byte) {
	if m.differs {
		return
	}
	m.want = m.want[exactjson.Space(m.want, 0):]
	if m.differs = !bytes.HasPrefix(m.want, p); !m.differs {
		m.want = m.want[len(p):]
	}
}

func (m *matcher) sign(c byte) {
	m.scratch = append(m.scratch[:0], c)
	m.part(m.scratch)
}

// next is before every value: the comma after the one before.
func (m *matcher) next() {
	if m.more {
		m.sign(',')
	}
	m.more = true
}

// Stopped ends the walk at the first part that the text does not have.
func (m *matcher) Stopped() bool { return m.differs }

func (m *matcher) BeginStruct() { m.next(); m.sign('{'); m.more = false }
func (m *matcher) EndStruct()   { m.sign('}'); m.more = true }
func (m *matcher) BeginArray()  { m.next(); m.sign('['); m.more = false }
func (m *matcher) EndArray()    { m.sign(']'); m.more = true }

func (m *matcher) Member(name string) {
	m.next()
	m.scratch = appendText(m.scratch[:0], name)
	m.part(m.scratch)
	m.sign(':')
	m.more = false
}

func (m *matcher) Value(v any) {
	m.next()
	if b, ok := v.([]byte); ok {
		m.hex(b)
		return
	}
	var ok bool
	if m.scratch, ok = appendScalar(m.scratch[:0], v); !ok {
		m.differs = true
		return
	}
	m.part(m.scratch)
}

// hex takes {"hex":".."} with the bytes b from the text, and makes no text of them.
func (m *matcher) hex(b []byte) {
	const digits = "0123456789abcdef"
	m.sign('{')
	m.part([]byte(`"hex"`))
	m.sign(':')
	m.want = m.want[exactjson.Space(m.want, 0):]
	if m.differs = m.differs || len(m.want) < 2*len(b)+2 || m.want[0] != '"' || m.want[2*len(b)+1] != '"'; m.differs {
		return
	}
	for i, c := range b {
		if m.want[2*i+1] != digits[c>>4] || m.want[2*i+2] != digits[c&15] {
			m.differs = true
			return
		}
	}
	m.want = m.want[2*len(b)+2:]
	m.sign('}')
}

// appendScalar appends what encoding/json writes for plain(v), for a value that is no
// structure, no list and no bytes. It reports false for one that JSON has no form for.
func appendScalar(dst []byte, v any) ([]byte, bool) {
	switch v := v.(type) {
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
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			return appendFloat(dst, v), true
		}
	case time.Duration:
		return appendText(dst, v.String()), true
	case time.Time:
		if y := v.Year(); y >= 0 && y <= 9999 { // the years that have a form
			return append(v.AppendFormat(append(dst, '"'), time.RFC3339Nano), '"'), true
		}
	}
	b, err := json.Marshal(plain(v))
	return append(dst, b...), err == nil
}

// appendFloat appends a number as encoding/json writes a float64: without an exponent
// from 1e-6 to 1e21, and with one of the fewest digits otherwise.
func appendFloat(dst []byte, f float64) []byte {
	format := byte('f')
	if abs := math.Abs(f); abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	dst = strconv.AppendFloat(dst, f, format, -1, 64)
	if n := len(dst); format == 'e' && n >= 4 && dst[n-4] == 'e' && dst[n-2] == '0' {
		dst[n-2] = dst[n-1] // e-09 is e-9
		dst = dst[:n-1]
	}
	return dst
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
//
// It reads with the default limits, [DefaultFile], [DefaultVariables] and [DefaultTypes]:
// a larger file is [ErrLimit], and [ReadWithin] reads it.
func Read(r io.Reader) (*Snapshot, error) {
	return ReadWithin(r, Limits{})
}

// ReadWithin is [Read] with other limits, up to [MaxFile] ([MaxFile32] where an address
// has 32 bits), [MaxVariables] and [MaxTypes]. Limits above those are [ErrLimit], and
// nothing is read then.
func ReadWithin(r io.Reader, l Limits) (*Snapshot, error) {
	in, err := l.within()
	if err != nil {
		return nil, err
	}
	return in.read(r)
}

// most is the most that a file and a snapshot in memory can have.
var most = limits{maxFile(strconv.IntSize), MaxVariables, MaxTypes, maxBytes}

func maxFile(bits int) int {
	if bits < 64 {
		return MaxFile32
	}
	return MaxFile
}

type limits struct{ file, variables, types, bytes int }

func (l limits) read(r io.Reader) (*Snapshot, error) {
	b, err := exactjson.Read(r, l.file)
	if errors.Is(err, exactjson.ErrSize) {
		return nil, fmt.Errorf("%w: more than %d bytes: ReadWithin reads up to %d", ErrLimit, l.file, most.file)
	}
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	return l.decode(b)
}

func (l limits) decode(b []byte) (*Snapshot, error) {
	// Nothing is made of the file before it is known to be JSON with the names of a
	// snapshot, and to have no more of anything than the limits: until then it costs
	// its bytes and no more.
	if err := exact(b, fileNames); err != nil {
		return nil, err
	}
	var err error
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
	c := contentOf[variableRead]{Types: make([]typeJSON, 0, types), Variables: make([]variableRead, 0, variables)}
	if err := json.Unmarshal(f.Content, &c); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFile, err)
	}
	var inFile []byte // the variables, for their values and their bytes
	exactjson.Members(f.Content, func(name, value []byte) {
		if string(name) == "variables" {
			inFile = value
		}
	})
	return l.snapshot(c, inFile)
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
			return fmt.Errorf("%w: more than %d variables, or than %d types and members, or than %d times as many values, attributes and dimensions of them: ReadWithin reads up to %d and %d",
				ErrLimit, l.variables, l.types, smallParts, most.variables, most.types)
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

// snapshot makes the snapshot of the content of a file. variables is its list of
// variables as the file has it: the elements of it are those of c, one for one.
func (l limits) snapshot(c contentOf[variableRead], variables []byte) (*Snapshot, error) {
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
	if s.Types, err = adscodec.NewTypes(list, adscodec.TypeLimits{Depth: maxDepth, Bytes: maxBytes, Entries: l.types}); errors.Is(err, adscodec.ErrTypeLimit) {
		return nil, fmt.Errorf("%w: %w: %w", ErrFile, ErrLimit, err)
	} else if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFile, err)
	}
	switch c.Strings {
	case "UTF-8":
		s.Types = s.Types.WithUTF8Strings()
	case "":
		s.Types = s.Types.WithUnknownStrings()
	case "Latin-1":
	default:
		return nil, fmt.Errorf("%w: strings %.100q", ErrFile, c.Strings)
	}
	s.Variables = make([]Variable, 0, len(c.Variables))
	if err := exactjson.Each(variables, func(element []byte) error {
		var value, bytes []byte
		exactjson.Members(element, func(name, in []byte) {
			switch string(name) {
			case "value":
				value = in
			case "hex":
				bytes = in
			}
		})
		var v variableRead
		if n := len(s.Variables); n < len(c.Variables) {
			v = c.Variables[n]
		}
		out, err := v.variable(s.Types, value, bytes)
		s.Variables = append(s.Variables, out)
		return err
	}); err != nil {
		return nil, err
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
		case name == "" || len(name) > maxName || len(v.Symbol.Type) > maxName || seen[key]:
			return fmt.Errorf("%w: variable %.100q is there twice, or has no name or type that a variable can have", ErrFile, name)
		case v.Missing != "" && len(v.Data) > 0:
			return fmt.Errorf("%w: %s is missing and has a value", ErrFile, name)
		case v.Missing == "" && (len(v.Data) == 0 || uint64(len(v.Data)) != uint64(v.Symbol.Size)):
			return fmt.Errorf("%w: %s has %d bytes, and a size of %d", ErrFile, name, len(v.Data), v.Symbol.Size)
		}
		seen[key] = true
		if total += len(v.Data); total > l.bytes {
			return fmt.Errorf("%w: more than %d bytes of values", ErrLimit, l.bytes)
		}
		// The bytes are what a snapshot is: they are compared and written back, with or
		// without a text of the value beside them. So they have the size of their type
		// where the table has the type, whatever the text says.
		if size, err := s.Types.SizeOfSymbol(v.Symbol); v.Missing == "" && err == nil && size != len(v.Data) {
			return fmt.Errorf("%w: %s has %d bytes, and its type %s has %d", ErrFile, name, len(v.Data), v.Symbol.Type, size)
		}
	}
	return nil
}

func (t typeJSON) entry(left *int, depth int) (adscodec.DataType, error) {
	if *left--; *left < 0 || depth > maxDepth || len(t.Name) > maxName || len(t.Type) > maxName || len(t.Enum) > MaxTypes {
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
			return out, fmt.Errorf("%w: type %.100q: %w", ErrFile, t.Name, err)
		}
		out.Enum = append(out.Enum, adscodec.EnumValue{Name: e.Name, Value: value})
	}
	return out, nil
}

func fromAttributes(of exactjson.List[attributeJSON]) []adscodec.Attribute {
	if of == nil {
		return nil
	}
	out := make([]adscodec.Attribute, 0, len(of))
	for _, a := range of {
		out = append(out, adscodec.Attribute(a))
	}
	return out
}

// variable makes the variable of one of a file. value and text are its value for people
// and its bytes as hex, as the file has them.
func (v variableOf[V, H]) variable(types *adscodec.Types, value, text []byte) (Variable, error) {
	out := Variable{Missing: v.Missing, Symbol: adscodec.Symbol{Name: v.Name, Type: v.Type, Group: v.Group, Offset: v.Offset, Size: v.Size,
		DataType: v.DataType, Flags: v.Flags, Attributes: fromAttributes(v.Attributes)}}
	b, err := fromHex(text)
	if err != nil {
		return out, fmt.Errorf("%w: %s: %w", ErrFile, v.Name, err)
	}
	matches := len(value) == 0 // of a missing one, none
	if len(b) > 0 {
		out.Data, matches = b, valueWithin(types, out.Symbol, b, value)
	}
	if !matches {
		return out, fmt.Errorf("%w: the value of %s is not that of its bytes", ErrFile, v.Name)
	}
	return out, nil
}

// fromHex decodes the bytes of a variable from the text that a file has for them: a JSON
// string of hex digits, null or nothing. The digits are read where they are.
func fromHex(text []byte) ([]byte, error) {
	if len(text) == 0 || string(text) == "null" {
		return nil, nil
	}
	if n := len(text); n < 2 || text[0] != '"' || bytes.IndexByte(text, '\\') >= 0 {
		var s string // another kind of value, or digits that are written with escapes
		if err := json.Unmarshal(text, &s); err != nil {
			return nil, err
		}
		return hex.DecodeString(s)
	}
	text = text[1 : len(text)-1]
	b := make([]byte, hex.DecodedLen(len(text)))
	if len(text)%2 != 0 {
		return nil, hex.ErrLength
	}
	if _, err := hex.Decode(b, text); err != nil {
		return nil, err
	}
	return b, nil
}
