// SPDX-License-Identifier: MIT

package client

import (
	"errors"
	"slices"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

// When one variable fails and the program changed as well, there is no value for any: the
// error is that of all, and is not taken for one of some variables.
func TestReadManyChangedProgram(t *testing.T) {
	type s struct{ A, B int16 }
	for name, broken := range map[string]map[string]adscodec.ReturnCode{
		"one fails":                       {"x": adscodec.CodeBusy},
		"one says so":                     {"y": adscodec.CodeSymbolVersionInvalid},
		"none fails, only the check does": nil,
	} {
		run(t, nil, func(t *testing.T, cl *Client, d *device) {
			p := pair(t)
			changes := false
			go p.run(t, d, func(int) {
				if changes && slices.Contains(p.reads, "y") {
					p.vars[onlineChanges] = number(4)
				}
			})
			types, err := cl.Device(plcAddr).Types(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			whole := func(err error) {
				t.Helper()
				if _, partly := errors.AsType[*ItemsError](err); partly || !errors.Is(err, ErrStaleTypes) {
					t.Errorf("%s: %v, want an error for all", name, err)
				}
				for _, code := range broken {
					if !errors.Is(err, code) {
						t.Errorf("%s: %v does not say %v", name, err, code)
					}
				}
			}
			vars, err := OpenMany[s](t.Context(), types, []string{"x", "y"})
			if err != nil {
				t.Fatal(err)
			}
			p.broken, p.reads, changes = broken, nil, true
			before := s{8, 9}
			a, b := before, before
			whole(ReadAll(t.Context(), vars[0].Into(&a), vars[1].Into(&b)))
			if a != before || b != before {
				t.Errorf("%s: changed to %v and %v", name, a, b)
			}

			p.broken, changes = nil, false
			if err := CloseMany(t.Context(), vars); err != nil {
				t.Error(err)
			}
			p.vars[onlineChanges] = number(3)
			if types, err = cl.Device(plcAddr).Types(t.Context()); err != nil {
				t.Fatal(err)
			}
			p.broken, p.reads, changes = broken, nil, true
			got, err := ReadMany[s](t.Context(), types, []string{"x", "y"})
			if whole(err); got != nil {
				t.Errorf("%s: values %v", name, got)
			}
			if cl.Stats().Handles != 0 || p.open != 0 {
				t.Errorf("%s: %d handles in the client, %d on the device", name, cl.Stats().Handles, p.open)
			}
		})
	}
}

// A write of nothing is no write of some.
func TestWriteManyNotOpened(t *testing.T) {
	run(t, nil, func(t *testing.T, cl *Client, d *device) {
		p := pair(t)
		go p.run(t, d, nil)
		err := WriteMany(t.Context(), cl.Device(plcAddr), []string{"x.a", "nope"}, []int16{5, 6})
		if _, partly := errors.AsType[*ItemsError](err); partly || !errors.Is(err, ErrNotSent) || !errors.Is(err, adscodec.CodeSymbolNotFound) {
			t.Error(err)
		}
		if len(p.written) != 0 || p.open != 0 {
			t.Errorf("wrote %x, %d handles on the device", p.written, p.open)
		}
	})
}

// Whichever request fails, each handle is released once: also one that was given up before,
// because nothing describes its type, or it has no entry.
func TestManyReleasesHandles(t *testing.T) {
	for _, stuck := range []string{"", "odd", "no entry"} { // its release says that the program changed
		for n := 0; ; n++ {
			last := false
			run(t, nil, func(t *testing.T, cl *Client, d *device) {
				p := pair(t)
				p.vars["odd"], p.vars["no entry"], p.vars["no fit"] = []byte{0}, []byte{0}, []byte{0, 0}
				p.around["odd"], p.around["no fit"] = adscodec.Symbol{Name: "odd", Type: "NOPE", Size: 1}, adscodec.Symbol{Name: "no fit", Type: "WORD", Size: 2}
				p.entries = map[string]adscodec.ReturnCode{"no entry": adscodec.CodeBusy}
				if stuck != "" {
					p.stuck = map[string]adscodec.ReturnCode{stuck: adscodec.CodeSymbolVersionInvalid}
				}
				go p.run(t, d, nil)
				types, err := cl.Device(plcAddr).Types(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				at := p.asked + n
				p.fail = func(i int) bool { return i == at }
				vars, err := OpenMany[int16](t.Context(), types, []string{"odd", "no entry", "no fit", "x.a", "x.b"})
				last = p.asked <= at
				if err == nil {
					t.Error("no error")
				}
				if p.told && (vars != nil || types.usable() == nil) {
					t.Errorf("%s, request %d: the device said that the program changed: %v, %v", stuck, n, vars, err)
				}
				if stuck == "" && last && (vars == nil || vars[3] == nil || vars[4] == nil) {
					t.Errorf("%v, %v", vars, err)
				}
				if err := CloseMany(t.Context(), vars); err != nil && stuck == "" && p.asked <= at {
					t.Error(err)
				}
				if cl.Stats().Handles != 0 {
					t.Errorf("request %d: %d handles left in the client", n, cl.Stats().Handles)
				}
				if p.open < 0 {
					t.Errorf("request %d: released twice", n)
				}
			})
			if last {
				break
			}
		}
	}
}
