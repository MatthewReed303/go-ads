// SPDX-License-Identifier: MIT

// Package exactjson goes through a JSON document before encoding/json makes
// anything of it. encoding/json takes the name of a member in any case, with the
// letters that Unicode folds to ASCII, and takes the same name any number of
// times. A count of the elements of a document that goes by exact names is then a
// count of something else than what is decoded. Here a name that the Go type of the
// document does not have, letter for letter, is an error, and so is one that an
// object has twice.
package exactjson

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// ErrName is a member that the type does not have with exactly this name, or that
// an object has twice.
var ErrName = errors.New("a member with a name that is not known, or twice")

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
	if reflect.PointerTo(t).Implements(unmarshaler) || reflect.PointerTo(t).Implements(textUnmarshaler) {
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

// open is an array or an object that has begun.
type open struct {
	array bool
	of    *Schema // nil: anything
	had   uint64  // the members that an object had
}

// Elements goes through the JSON in b, and calls each for every element of an
// array, with the names of the members that lead to the array. It ends with the
// error of each, and with one that matches ErrName for a member that s does not
// have under exactly its name, or that an object has twice. JSON that is not valid
// ends it without an error, and so does a value of another kind than s expects:
// the decoder says what is wrong with it.
func Elements(b []byte, s *Schema, each func(keys []string) error) error {
	d := json.NewDecoder(bytes.NewReader(b))
	var stack []open
	var keys []string
	next := s     // of the value that comes
	name := false // the next text is the name of a member
	for t, err := d.Token(); err == nil; t, err = d.Token() {
		n := len(stack)
		delim, opens := t.(json.Delim)
		switch {
		case delim == '}' || delim == ']':
			stack, n = stack[:n-1], n-1
		case n > 0 && !stack[n-1].array && name:
			key := t.(string)
			top := &stack[n-1]
			next = nil
			switch {
			case top.of == nil:
			case top.of.fields == nil:
				next = top.of.elem // a map
			default:
				f := top.of.fields[key]
				if f == nil || top.had&f.bit != 0 {
					return fmt.Errorf("%w: %q", ErrName, key)
				}
				top.had |= f.bit
				next = f.of
			}
			keys, name = append(keys, key), false
			continue
		default: // a value begins
			if n > 0 && stack[n-1].array {
				next = nil
				if of := stack[n-1].of; of != nil {
					next = of.elem
				}
				if err := each(keys); err != nil {
					return err
				}
			}
			if opens {
				// An object where an array is expected, or the other way round, is
				// not decoded: nothing is made of what is in it.
				if next != nil && (delim == '{') != next.object {
					next = nil
				}
				stack, name = append(stack, open{array: delim == '[', of: next}), delim == '{'
				continue
			}
		}
		if n > 0 && !stack[n-1].array { // the value of a member has ended
			keys, name = keys[:len(keys)-1], true
		}
	}
	return nil
}
