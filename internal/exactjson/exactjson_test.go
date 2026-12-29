// SPDX-License-Identifier: MIT

package exactjson

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type node struct {
	Name     string           `json:"name"`
	Children []*node          `json:"children,omitempty"`
	ByName   map[string]node  `json:"byName"`
	At       time.Time        `json:"at"`
	Raw      json.RawMessage  `json:"raw"`
	Any      any              `json:"any"`
	Plain    [2]int           // under its own name
	Hidden   string           `json:"-"`
	private  string           // not a member
	Numbers  map[string][]int `json:"numbers"`
}

func TestElements(t *testing.T) {
	s := Of(reflect.TypeFor[*node]())
	_ = node{private: "it is no member"}.private
	for text, want := range map[string]bool{
		`{"name":"a","children":[{"name":"b","children":[{"name":"c"}]}]}`: true,
		`{"Name":"a"}`:                               false,
		`{"NAME":"a"}`:                               false,
		`{"name":"a","name":"b"}`:                    false,
		`{"children":[{"name":"b","name":"c"}]}`:     false,
		`{"children":[{"Children":[]}]}`:             false,
		`{"byName":{"X":{"name":"a"},"x":{}}}`:       true, // the names of a map are its own
		`{"byName":{"X":{"Name":"a"}}}`:              false,
		`{"raw":{"Name":1,"Name":2}}`:                true,
		`{"any":{"Name":1,"Name":[{"x":1}]}}`:        true,
		`{"at":"2026-01-01T00:00:00Z"}`:              true,
		`{"Plain":[1,2]}`:                            true,
		`{"plain":[1,2]}`:                            false,
		`{"Hidden":"x"}`:                             false,
		`{"private":"x"}`:                            false,
		`{"numbers":{"a":[1,2],"A":[3]}}`:            true,
		`{"children":{"Name":1}}`:                    true, // not decoded: the decoder refuses it
		`{"byName":[{"Name":1}]}`:                    true,
		`{"name":{"Name":1}}`:                        true,
		`[{"Name":1}]`:                               true,
		`{"children":[[{"Name":1}]]}`:                true,
		`{"name":"a"`:                                true, // not valid: the decoder says so
		`{"children":[null,{"name":"b"}],"at":null}`: true,
	} {
		err := Elements([]byte(text), s, func([]string) error { return nil })
		if (err == nil) != want || err != nil && !errors.Is(err, ErrName) {
			t.Errorf("%s: %v", text, err)
		}
	}
	// Nothing is checked without a schema.
	if err := Elements([]byte(`{"a":1,"a":2}`), nil, func([]string) error { return nil }); err != nil {
		t.Error(err)
	}
}

func TestElementsAreCounted(t *testing.T) {
	s := Of(reflect.TypeFor[node]())
	var got []string
	stop := errors.New("stop")
	err := Elements([]byte(`{"children":[{"children":[{},{}]},{}],"Plain":[1,2],"any":[[3]]}`), s, func(keys []string) error {
		got = append(got, strings.Join(keys, "."))
		if len(got) == 8 {
			return stop
		}
		return nil
	})
	if want := "children children.children children.children children Plain Plain any any"; strings.Join(got, " ") != want || !errors.Is(err, stop) {
		t.Errorf("%q, %v", got, err)
	}
}

func TestOfRefuses(t *testing.T) {
	for name, typ := range map[string]reflect.Type{
		"embedded": reflect.TypeFor[struct{ node }](),
		"wide": reflect.StructOf(func() (f []reflect.StructField) {
			for i := range 65 {
				f = append(f, reflect.StructField{Name: "F" + strings.Repeat("x", i), Type: reflect.TypeFor[int]()})
			}
			return f
		}()),
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error(name)
				}
			}()
			Of(typ)
		}()
	}
}
