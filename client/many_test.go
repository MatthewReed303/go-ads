// SPDX-License-Identifier: MIT

package client

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
)

// pair is a program with two structures and the members of the first.
func pair(t *testing.T) *program {
	p := newProgram(t)
	p.vars["y"], p.vars["x.a"], p.vars["x.b"] = []byte{3, 0, 4, 0}, []byte{1, 0}, []byte{2, 0}
	p.around = map[string]adscodec.Symbol{
		"x": {Name: "x", Type: "S", Size: 4}, "y": {Name: "y", Type: "S", Size: 4},
		"x.a": {Name: "x.a", Type: "INT", Size: 2}, "x.b": {Name: "x.b", Type: "INT", Size: 2},
	}
	return p
}

// Whichever request fails, or finds another program, no handle is left in the client,
// and a write that says it was not sent was not.
func TestManyFails(t *testing.T) {
	type s struct{ A, B int16 }
	names := []string{"x.a", "x.b"}
	for name, op := range map[string]func(t *testing.T, types *Types) error{
		"read": func(t *testing.T, types *Types) error {
			got, err := ReadMany[int16](t.Context(), types, names)
			if (err == nil) != slices.Equal(got, []int16{1, 2}) {
				t.Errorf("%v, %v", got, err)
			}
			return err
		},
		"write": func(t *testing.T, types *Types) error {
			return WriteMany(t.Context(), types, names, []int16{5, 6})
		},
		"open": func(t *testing.T, types *Types) error {
			vars, err := OpenMany[s](t.Context(), types, []string{"x", "y"})
			if (err == nil) != (len(vars) == 2) {
				t.Errorf("%v, %v", vars, err)
			}
			if err == nil {
				err = CloseMany(t.Context(), vars)
			}
			return err
		},
	} {
		for kind, set := range map[string]func(p *program, at int){
			"busy":    func(p *program, at int) { p.fail = func(n int) bool { return n == at } },
			"invalid": func(p *program, at int) { p.invalid = func(n int) bool { return n == at } },
		} {
			failed := 0
			for n := 0; ; n++ {
				last := false
				run(t, nil, func(t *testing.T, cl *Client, d *device) {
					p := pair(t)
					go p.run(t, d, nil)
					types, err := cl.Device(plcAddr).Types(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					at := p.asked + n
					set(p, at)
					err = op(t, types)
					if last = p.asked <= at; last {
						if err != nil {
							t.Errorf("%s: %v without a failure", name, err)
						}
						return
					}
					if err != nil {
						failed++
					}
					if cl.Stats().Handles != 0 {
						t.Errorf("%s, %s at %d: %d handles left", name, kind, n, cl.Stats().Handles)
					}
					if errors.Is(err, ErrNotSent) && len(p.written) != 0 {
						t.Errorf("%s, %s at %d: wrote %x and says %v", name, kind, n, p.written, err)
					}
				})
				if last {
					break
				}
			}
			if failed < 8 {
				t.Errorf("%s, %s: only %d failed", name, kind, failed)
			}
		}
	}
}

// Without a table, the types of the device are read when a variable needs them.
func TestManyOfDevice(t *testing.T) {
	type s struct{ A, B int16 }
	for n := 0; ; n++ {
		last := false
		run(t, nil, func(t *testing.T, cl *Client, d *device) {
			p := pair(t)
			p.fail = func(i int) bool { return i == n }
			go p.run(t, d, nil)
			got, err := ReadMany[s](t.Context(), cl.Device(plcAddr), []string{"x", "y"})
			if last = p.asked <= n; last && (err != nil || !slices.Equal(got, []s{{1, 2}, {3, 4}})) {
				t.Errorf("%v, %v", got, err)
			}
			if cl.Stats().Handles != 0 {
				t.Errorf("request %d: %d handles left", n, cl.Stats().Handles)
			}
		})
		if last {
			break
		}
	}
}

func TestManyItems(t *testing.T) {
	type s struct{ A, B int16 }
	run(t, nil, func(t *testing.T, cl *Client, d *device) {
		p := pair(t)
		go p.run(t, d, nil)
		types, err := cl.Device(plcAddr).Types(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		errorsOf := func(err error, n int) []error {
			t.Helper()
			e, ok := errors.AsType[*ItemsError](err)
			if !ok || len(e.Errors) != n {
				t.Fatalf("%v, want one of %d", err, n)
			}
			return e.Errors
		}
		// The device gives a handle, and then not the entry around it, the value or the release.
		p.broken = map[string]adscodec.ReturnCode{"x": adscodec.CodeBusy}
		got, err := ReadMany[s](t.Context(), types, []string{"x", "y"})
		if e := errorsOf(err, 2); !errors.Is(e[0], adscodec.CodeBusy) || e[1] != nil || got[0] != (s{}) || got[1] != (s{3, 4}) {
			t.Error(got, err)
		}
		// Without the entry around a member, and with a type that does not hold the value.
		p.broken = nil
		p.entries = map[string]adscodec.ReturnCode{"x": adscodec.CodeBusy}
		_, err = ReadMany[int16](t.Context(), types, []string{"x.a", "y"})
		if e := errorsOf(err, 2); !errors.Is(e[0], adscodec.CodeBusy) || !errors.Is(e[1], adscodec.ErrMapping) {
			t.Error(err)
		}
		p.entries = nil
		p.stuck = map[string]adscodec.ReturnCode{"y": adscodec.CodeBusy}
		vars, err := OpenMany[s](t.Context(), types, []string{"x", "y"})
		if err != nil {
			t.Fatal(err)
		}
		if e := errorsOf(CloseMany(t.Context(), append([]*Variable[s]{nil}, vars...)), 3); e[0] != nil || e[1] != nil || !errors.Is(e[2], adscodec.CodeBusy) {
			t.Error(e)
		}
	})
}

// A command has no more names than its answer has room for.
func TestManySplit(t *testing.T) {
	for _, l := range []Limits{{SumItems: 1}, {FrameData: 2 * maxSymbolEntry}} {
		run(t, []Option{WithLimits(l)}, func(t *testing.T, cl *Client, d *device) {
			go pair(t).run(t, d, nil)
			types, err := cl.Device(plcAddr).Types(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got, err := ReadMany[int16](t.Context(), types, []string{"x.a", "x.b", "x.a"}); err != nil || !slices.Equal(got, []int16{1, 2, 1}) {
				t.Error(got, err)
			}
			if cl.Stats().Handles != 0 {
				t.Error(cl.Stats())
			}
		})
	}
	for _, c := range []struct{ frame, items, names, length, want int }{
		{1 << 20, 500, 3, 60, 3}, {1 << 20, 2, 3, 60, 2}, {8, 500, 3, 60, 1}, {8 + 2*(8+maxSymbolEntry), 500, 3, 60, 2},
		{3 * (8 + maxSymbolEntry), 500, 2, 2 * maxSymbolEntry, 1}, {4 * (8 + maxSymbolEntry), 500, 3, 6000, 2}, // long names
	} {
		name := string(make([]byte, c.length))
		d := &Device{c: &Client{cfg: config{limits: Limits{FrameData: c.frame, SumItems: c.items}}}}
		if n := d.entries(slices.Repeat([]string{name}, c.names)); n != c.want {
			t.Errorf("%+v: %d", c, n)
		}
	}
}

// The answer to a request for a handle can have the size and the type.
func TestOpenHandle(t *testing.T) {
	long, err := adscodec.CodePageUTF8.AppendHandleInfo(nil, adscodec.HandleInfo{Handle: 9, Size: 4, Type: "S"})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		data []byte
		err  error
	}{"all": {long, nil}, "handle alone": {long[:4], ErrInvalidAnswer}, "cut": {long[:15], ErrInvalidAnswer}, "no handle": {long[:3], ErrInvalidAnswer}} {
		run(t, []Option{WithUTF8Strings()}, func(t *testing.T, cl *Client, d *device) {
			released := false
			go func() {
				for {
					h, err := d.Next()
					if err != nil {
						return
					}
					b, _ := d.Body()
					answer := codeOnly(adscodec.CodeServiceNotSupported)
					switch h.Command {
					case adscodec.CmdReadWrite:
						if r, _ := adscodec.ParseReadWriteRequest(b); r.Group == adscodec.GroupHandleByName {
							answer = counted(c.data...)
						}
					case adscodec.CmdWrite:
						released, answer = true, ok()
					}
					d.send(answerTo(h), answer)
				}
			}()
			h, err := cl.Device(plcAddr).OpenHandle(t.Context(), "x")
			if want(t, err, c.err); err == nil {
				if s := h.Symbol(); s.Name != "x" || s.Type != "S" || s.Size != 4 {
					t.Errorf("%s: %+v", name, s)
				}
				if err := h.Close(t.Context()); err != nil {
					t.Error(err)
				}
			}
			if cl.Stats().Handles != 0 || released != (name != "no handle") {
				t.Errorf("%s: %+v, released %t", name, cl.Stats(), released)
			}
		})
	}
}

// A request that fails before the table of the device was read for a second time, and a
// value that the types do not allow.
func TestReadOfDeviceFails(t *testing.T) {
	type s struct{ A, B int16 }
	for n := 0; ; n++ {
		last := false
		run(t, nil, func(t *testing.T, cl *Client, d *device) {
			p := pair(t)
			p.fail = func(i int) bool { return i == n }
			go p.run(t, d, nil)
			got, err := Read[s](t.Context(), cl.Device(plcAddr), "x")
			if last = p.asked <= n; last && (err != nil || got != s{1, 2}) {
				t.Errorf("%v, %v", got, err)
			}
			if cl.Stats().Handles != 0 {
				t.Errorf("request %d: %d handles left", n, cl.Stats().Handles)
			}
		})
		if last {
			return
		}
	}
}

func TestItemOutOfRange(t *testing.T) {
	run(t, nil, func(t *testing.T, cl *Client, d *device) {
		p := pair(t)
		p.vars["x"] = []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
		p.around["x"] = adscodec.Symbol{Name: "x", Type: "LTIME", Size: 8}
		p.around["y"], p.vars["y"] = p.around["x"], make([]byte, 8)
		go p.run(t, d, nil)
		dev := cl.Device(plcAddr)
		got, err := ReadMany[time.Duration](t.Context(), dev, []string{"x", "y"})
		if e, ok := errors.AsType[*ItemsError](err); !ok || !errors.Is(e.Errors[0], adscodec.ErrValue) || e.Errors[1] != nil || got[1] != 0 {
			t.Error(got, err)
		}
		types, err := dev.Types(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		p.busy = true // when it is asked for the symbols
		_, err = types.Find(t.Context(), "*")
		want(t, err, adscodec.CodeBusy)
	})
}
