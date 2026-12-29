// SPDX-License-Identifier: MIT

// Package exactjson goes through a JSON document before encoding/json makes
// anything of it. encoding/json takes the name of a member in any case, with the
// letters that Unicode folds to ASCII, and takes the same name any number of
// times. A count of the elements of a document that goes by exact names is then a
// count of something else than what is decoded. Here a name that the Go type of the
// document does not have, letter for letter, is an error, and so is one that an
// object has twice.
//
// It reads the bytes where they are: it makes no value of a name, a text or a
// number, and what it takes of memory does not grow with the document, however deep
// that is. A document
// that is refused here has cost its reader nothing but the bytes themselves.
package exactjson

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync/atomic"
)

// scanned counts the bytes of the documents that this package went through, once for
// each time: it is what the work of a reader is in steps, for the tests that bound it.
var scanned atomic.Int64

// Scanned is how many bytes of documents the package has gone through so far, each
// counted every time that it was gone through.
func Scanned() int64 { return scanned.Load() }

// ErrName is a member that the type does not have with exactly this name, or that
// an object has twice.
var ErrName = errors.New("a member with a name that is not known, or twice")

// ErrSyntax is a document that is no JSON, or that has more levels than MaxDepth.
var ErrSyntax = errors.New("no valid JSON")

// MaxDepth is how many arrays and objects can be inside each other. encoding/json
// has the same limit.
const MaxDepth = 10000

// ErrSize is a document with more bytes than the reader of it takes.
var ErrSize = errors.New("too many bytes")

// Read takes the bytes of a reader that does not say how much it has in parts: the
// first has minPart bytes, each next one twice as many, up to maxPart.
const (
	minPart = 512
	maxPart = 1 << 20
)

// Read reads all of r, which has most bytes at most: more is an error that matches
// ErrSize. A reader that says how much is left of it, as the readers of bytes and of
// strings do with Len, is read into memory of that size, and 16 KiB at most, and is
// refused without that when it has more than most. Another one is read part by
// part, and what Read allocates for it is at most three times what it read and 64 KiB,
// and at most twice what it read and 4 MiB.
func Read(r io.Reader, most int) ([]byte, error) {
	next := minPart
	if l, ok := r.(interface{ Len() int }); ok {
		if l.Len() > most {
			return nil, fmt.Errorf("%w: more than %d", ErrSize, most)
		}
		if l.Len() < 0 {
			return nil, fmt.Errorf("%w: a reader that says that it has %d bytes", ErrSize, l.Len())
		}
		next = l.Len() + 1 // one more: it ends there
	}
	var parts [][]byte
	for total := 0; ; next = min(max(2*next, minPart), maxPart) {
		p := make([]byte, next)
		n, err := 0, error(nil)
		for n < len(p) && err == nil {
			var m int
			m, err = r.Read(p[n:])
			n += m
		}
		if total += n; total > most {
			return nil, fmt.Errorf("%w: more than %d", ErrSize, most)
		}
		parts = append(parts, p[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if len(parts) == 1 {
		return parts[0], nil
	}
	return bytes.Join(parts, nil), nil
}

// Schema says which names the objects of a document can have.
type Schema struct {
	fields map[string]*field // of an object of a struct; nil otherwise
	elem   *Schema           // of an array, and of the values of a map
	object bool              // a map, or a struct
}

type field struct {
	bit uint64
	of  *Schema
}

var (
	unmarshaler     = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// Of is the schema of what encoding/json decodes into a value of type t. What
// decodes itself, an interface, and what has no members have no names to check:
// anything can be there, and the decoder has the last word about it. A struct with
// more than 64 fields, or with an embedded one, is not for this package.
func Of(t reflect.Type) *Schema {
	return of(t, map[reflect.Type]*Schema{})
}

func of(t reflect.Type, seen map[reflect.Type]*Schema) *Schema {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if s, ok := seen[t]; ok {
		return s
	}
	if _, list := reflect.Zero(t).Interface().(interface{ sized() }); list {
		// A List decodes itself, as the list that it is.
	} else if reflect.PointerTo(t).Implements(unmarshaler) || reflect.PointerTo(t).Implements(textUnmarshaler) {
		return nil
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		s := &Schema{object: t.Kind() == reflect.Map}
		seen[t] = s
		s.elem = of(t.Elem(), seen)
		return s
	case reflect.Struct:
		s := &Schema{fields: map[string]*field{}, object: true}
		seen[t] = s
		if t.NumField() > 64 {
			panic("exactjson: more than 64 fields in " + t.String())
		}
		for i := range t.NumField() {
			f := t.Field(i)
			if f.Anonymous {
				panic("exactjson: an embedded field in " + t.String())
			}
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || name == "-" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			s.fields[name] = &field{bit: 1 << i, of: of(f.Type, seen)}
		}
		return s
	}
	return nil
}

// List is a list that encoding/json decodes into memory of its size. A list of
// another type grows while it is decoded, and is allocated some five times for
// that. The JSON of a List is read twice, so it is for lists that have no lists in
// them: of those in a List of Lists, every level is read once more.
type List[T any] []T

func (List[T]) sized() {}

// UnmarshalJSON decodes an array as encoding/json does, and null as no list.
func (l *List[T]) UnmarshalJSON(b []byte) error {
	scanned.Add(int64(len(b)))
	n := 0
	if i := space(b, 0); i < len(b) && b[i] == '[' {
		for i = space(b, i+1); i < len(b) && b[i] != ']'; n++ {
			if i = value(b, i); i < 0 {
				break // no JSON: the decoder says so
			}
			if i = space(b, i); i < len(b) && b[i] == ',' {
				i = space(b, i+1)
			}
		}
		*l = make(List[T], 0, n)
	}
	return json.Unmarshal(b, (*[]T)(l))
}

// open is an array or an object that has begun.
type open struct {
	of  *Schema // nil: anything
	had uint64  // the members that an object had
}

// Deep is how many levels of a document a Schema can describe: the formats of this
// module have far fewer. Below them a document is JSON of any kind, as in a value of
// type any, down to MaxDepth; a level that a Schema describes there is an error that
// matches ErrSyntax. The names that Elements gives are those of the first Deep levels.
const Deep = 160

// What comes next in a document.
const (
	aValue = iota
	aName  // of a member, after a comma
	anEnd  // of a value: a comma or the end of what it is in
)

// Elements goes through the JSON in b, and calls each for every element of an
// array, with the names of the members that lead to the array: they are the bytes
// between the quotes in b, and each must not keep them. It ends with the error of
// each, with one that matches ErrName for a member that s does not have under
// exactly its name, or that an object has twice, and with one that matches
// ErrSyntax for what is no JSON document. A name that s knows is written without
// escapes: one with an escape is not that name here. A value of another kind than
// s expects ends nothing: the decoder says what is wrong with it.
func Elements(b []byte, s *Schema, each func(keys [][]byte) error) error {
	scanned.Add(int64(len(b)))
	// All of this has its size from the start, whatever the document is: what a level
	// needs beyond the first Deep is one bit, for whether it is an array.
	var (
		levels [Deep]open
		names  [Deep][]byte
		arrays [MaxDepth/64 + 1]uint64
	)
	keys, n := names[:0], 0 // n levels are open
	next := s               // of the value that comes
	i, state := space(b, 0), aValue
	for {
		switch state {
		case aName:
			key, plain, end := text(b, i)
			if end < 0 {
				return syntax(i)
			}
			if i = space(b, end); i == len(b) || b[i] != ':' {
				return syntax(i)
			}
			i = space(b, i+1)
			next = nil
			if n > Deep {
				state = aValue
				continue
			}
			top := &levels[n-1]
			switch {
			case top.of == nil:
			case top.of.fields == nil:
				next = top.of.elem // a map
			default:
				f := top.of.fields[string(key)]
				if f == nil || !plain || top.had&f.bit != 0 {
					return fmt.Errorf("%w: %.100q", ErrName, key)
				}
				top.had |= f.bit
				next = f.of
			}
			keys, state = append(keys, key), aValue
		case aValue:
			if n > 0 && arrays[(n-1)/64]&(1<<((n-1)%64)) != 0 {
				next = nil
				if n <= Deep && levels[n-1].of != nil {
					next = levels[n-1].of.elem
				}
				if err := each(keys); err != nil {
					return err
				}
			}
			if i == len(b) {
				return syntax(i)
			}
			c := b[i]
			if c != '{' && c != '[' {
				end := scalar(b, i)
				if end < 0 {
					return syntax(i)
				}
				i, state = space(b, end), anEnd
				continue
			}
			if n == MaxDepth {
				return fmt.Errorf("%w: more than %d levels", ErrSyntax, MaxDepth)
			}
			i = space(b, i+1)
			switch {
			case i < len(b) && b[i] == c+2: // nothing in it: ] and } are two after [ and {
				i, state = space(b, i+1), anEnd
				continue
			case c == '{':
				state = aName
			}
			// An object where an array is expected, or the other way round, is not
			// decoded: nothing is made of what is in it.
			if next != nil && (c == '{') != next.object {
				next = nil
			}
			switch {
			case n < Deep:
				levels[n] = open{of: next}
			case next != nil:
				return fmt.Errorf("%w: more than %d levels of what the format describes", ErrSyntax, Deep)
			}
			arrays[n/64] &^= 1 << (n % 64)
			if c == '[' {
				arrays[n/64] |= 1 << (n % 64)
			}
			n++
		case anEnd: // of a value
			if n == 0 && i == len(b) {
				return nil
			}
			if n == 0 || i == len(b) {
				return syntax(i)
			}
			array, closes := arrays[(n-1)/64]&(1<<((n-1)%64)) != 0, byte('}')
			switch {
			case array:
				closes = ']'
			case n <= Deep:
				keys = keys[:len(keys)-1] // it was the value of a member
			}
			switch c := b[i]; {
			case c == closes:
				n--
			case c == ',' && array:
				state = aValue
			case c == ',':
				state = aName
			default:
				return syntax(i)
			}
			i = space(b, i+1)
		}
	}
}

// Members calls each for every member of the object that b is, with its name and
// its value as they are in b. It is for a document that Elements took: of another
// one it says nothing that can be relied on.
func Members(b []byte, each func(name, value []byte)) {
	scanned.Add(int64(len(b)))
	i := space(b, 0)
	if i == len(b) || b[i] != '{' {
		return
	}
	for i = space(b, i+1); i < len(b); i = space(b, i+1) { // behind the comma
		name, _, end := text(b, i)
		if end < 0 {
			return
		}
		i = space(b, space(b, end)+1) // behind the colon
		if end = value(b, i); end < 0 {
			return
		}
		each(name, b[i:end])
		i = space(b, end)
	}
}

// Each calls each for every element of the array that b is, as it is in b, and ends with
// the first error of each. It is for a document that Elements took, as Members is.
func Each(b []byte, each func(element []byte) error) error {
	scanned.Add(int64(len(b)))
	i := space(b, 0)
	if i == len(b) || b[i] != '[' {
		return nil
	}
	for i = space(b, i+1); i < len(b) && b[i] != ']'; i = space(b, i+1) { // behind the comma
		end := value(b, i)
		if end < 0 {
			return nil
		}
		if err := each(b[i:end]); err != nil {
			return err
		}
		if i = space(b, end); i == len(b) || b[i] != ',' {
			return nil
		}
	}
	return nil
}

// Compact calls write for the parts of the JSON document in b that are no white
// space between its values, in their order: together they are what json.Compact
// makes of it. It is for a document that Elements took.
func Compact(b []byte, write func([]byte)) {
	scanned.Add(int64(len(b)))
	from := 0
	for i := 0; i < len(b); {
		switch b[i] {
		case '"':
			_, _, end := text(b, i)
			if end < 0 {
				end = len(b)
			}
			i = end
		case ' ', '\t', '\r', '\n':
			if i > from {
				write(b[from:i])
			}
			i++
			from = i
		default:
			i++
		}
	}
	if from < len(b) {
		write(b[from:])
	}
}

func syntax(at int) error {
	return fmt.Errorf("%w at byte %d", ErrSyntax, at)
}

// Space is where the white space at i ends, between the values of a document.
func Space(b []byte, i int) int { return space(b, i) }

// space is where the white space at i ends.
func space(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\n' || b[i] == '\t' || b[i] == '\r') {
		i++
	}
	return i
}

// text reads the text that begins with the quote at i. It returns what is between
// the quotes, whether that is plain, without an escape, and where the text ends:
// below zero if there is no text at i. Bytes that are no UTF-8 are for the decoder,
// which makes the replacement character of them.
func text(b []byte, i int) (in []byte, plain bool, end int) {
	if i >= len(b) || b[i] != '"' {
		return nil, false, -1
	}
	plain = true
	for j := i + 1; j < len(b); j++ {
		switch c := b[j]; {
		case c == '"':
			return b[i+1 : j], plain, j + 1
		case c < ' ':
			return nil, false, -1
		case c == '\\':
			plain = false
			if j++; j == len(b) {
				return nil, false, -1
			}
			switch b[j] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				if len(b)-j < 5 || !hex(b[j+1]) || !hex(b[j+2]) || !hex(b[j+3]) || !hex(b[j+4]) {
					return nil, false, -1
				}
				j += 4
			default:
				return nil, false, -1
			}
		}
	}
	return nil, false, -1
}

func hex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

// scalar is where the text, number, true, false or null at i ends: below zero if
// none is there.
func scalar(b []byte, i int) int {
	switch b[i] {
	case '"':
		_, _, end := text(b, i)
		return end
	case 't':
		return word(b, i, "true")
	case 'f':
		return word(b, i, "false")
	case 'n':
		return word(b, i, "null")
	case '-':
		i++
	}
	switch {
	case i < len(b) && b[i] == '0':
		i++
	case i < len(b) && '1' <= b[i] && b[i] <= '9':
		i = digits(b, i)
	default:
		return -1
	}
	if i < len(b) && b[i] == '.' {
		if i = digits(b, i+1); i < 0 {
			return -1
		}
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		if i++; i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		i = digits(b, i)
	}
	return i
}

func word(b []byte, i int, w string) int {
	if len(b)-i < len(w) || string(b[i:i+len(w)]) != w {
		return -1
	}
	return i + len(w)
}

// digits is where the digits at i end: below zero if there is none.
func digits(b []byte, i int) int {
	from := i
	for i < len(b) && '0' <= b[i] && b[i] <= '9' {
		i++
	}
	if i == from {
		return -1
	}
	return i
}

// value is where the value of a valid document at i ends: below zero if it does
// not end.
func value(b []byte, i int) int {
	if i >= len(b) {
		return -1
	}
	if b[i] != '{' && b[i] != '[' {
		return scalar(b, i)
	}
	for depth := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			_, _, end := text(b, i)
			if end < 0 {
				return -1
			}
			i = end - 1
		case '{', '[':
			depth++
		case '}', ']':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}
