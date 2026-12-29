// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
)

// program is a PLC program that can change while a client works with it. The
// device it runs on answers one request after the other.
type program struct {
	vars    map[string][]byte              // the values, by name
	refused map[string]adscodec.ReturnCode // the answers to requests for a handle; none at all for 0
	broken  map[string]adscodec.ReturnCode // the answers to reads by handle
	stuck   map[string]adscodec.ReturnCode // the answers to the release of a handle
	entry   adscodec.Symbol                // of the variable x
	around  map[string]adscodec.Symbol     // the entries of other names; the one of x for all when nil
	entries map[string]adscodec.ReturnCode // the answers to requests for an entry
	types   []byte
	single  adscodec.ReturnCode // the answer to a request for one type, if not 0
	noTable bool
	denied  bool // the code for noTable is 0x704
	busy    bool // the upload information gives an error
	// uploadAsked is called for each request of it; nil for nothing.
	uploadAsked func()
	upload      uint32 // the flags of the upload information
	page        adscodec.CodePage
	version     byte

	names   []string         // the name of each handle, from 1
	open    int              // handles that were not released
	told    bool             // the release of a handle had an answer of stuck
	written [][]byte         // to x
	reads   []string         // the names that were read, or "version"
	asked   int              // requests
	invalid func(n int) bool // the device answers request n with 0x711; nil for never
	fail    func(n int) bool // the device answers request n with an error; nil for never
	silent  func(n int) bool // the device does not answer request n; nil for never
	result  func() []byte    // the answer to a method call; none when it is empty
	called  [][]byte         // the inputs of the calls

	subscribed uint32 // subscriptions that were made: the handle of the last
}

// run serves the program until the connection ends. before is called for each
// request with its number, before the answer.
func (p *program) run(t *testing.T, d *device, before func(n int)) {
	for n := 0; ; n++ {
		h, err := d.Next()
		if err != nil {
			return
		}
		b, _ := d.Body()
		if before != nil {
			before(n)
		}
		p.asked++
		if p.silent != nil && p.silent(n) {
			continue
		}
		if p.fail != nil && p.fail(n) {
			d.send(answerTo(h), codeOnly(adscodec.CodeBusy))
			continue
		}
		if p.invalid != nil && p.invalid(n) {
			d.send(answerTo(h), codeOnly(adscodec.CodeSymbolVersionInvalid))
			continue
		}
		if answer := p.answer(t, h.Command, b); answer != nil {
			d.send(answerTo(h), answer)
		}
	}
}

// sum answers a sum command as the single requests in it.
func (p *program) sum(t *testing.T, r adscodec.ReadWriteRequest) []byte {
	one := func(command uint16, b []byte) adscodec.SumResult {
		b = p.answer(t, command, b)
		if code := adscodec.ReturnCode(binary.LittleEndian.Uint32(b)); code != 0 || command == adscodec.CmdWrite {
			return adscodec.SumResult{Code: code}
		}
		return adscodec.SumResult{Data: b[8:]}
	}
	switch r.Group {
	case adscodec.GroupSumRead:
		items, err := adscodec.ParseSumReadRequest(r.Data, r.Offset)
		if err != nil {
			t.Error(err)
		}
		var head, data []byte
		for _, i := range items {
			got := one(adscodec.CmdRead, i.Append(nil))
			head, data = append(head, number(uint32(got.Code))...), append(data, append(got.Data, make([]byte, int(i.Length)-len(got.Data))...)...)
		}
		return counted(append(head, data...)...)
	case adscodec.GroupSumWrite:
		items, err := adscodec.ParseSumWriteRequest(r.Data, r.Offset)
		if err != nil {
			t.Error(err)
		}
		var out []uint32
		for _, i := range items {
			b, _ := i.Append(nil)
			out = append(out, uint32(one(adscodec.CmdWrite, b).Code))
		}
		return codes(out...)
	}
	items, err := adscodec.ParseSumReadWriteRequest(r.Data, r.Offset)
	if err != nil {
		t.Error(err)
	}
	var out []adscodec.SumResult
	for _, i := range items {
		b, _ := i.Append(nil)
		out = append(out, one(adscodec.CmdReadWrite, b))
	}
	return both(out...)
}

// answer is nil for no answer at all.
func (p *program) answer(t *testing.T, command uint16, b []byte) []byte {
	answer := number(uint32(adscodec.CodeInvalidIndexGroup))
	switch command {
	case adscodec.CmdRead:
		r, _ := adscodec.ParseReadRequest(b)
		switch r.Group {
		case adscodec.GroupSymbolVersion:
			p.reads = append(p.reads, "version")
			answer = counted(p.version)
		case adscodec.GroupUploadInfo2:
			if p.uploadAsked != nil {
				p.uploadAsked()
			}
			if p.busy {
				answer = codeOnly(adscodec.CodeBusy)
				break
			}
			if p.noTable {
				if p.denied {
					answer = codeOnly(adscodec.CodeInvalidAccess)
				}
				break
			}
			count := uint32(0)
			for rest := p.types; len(rest) >= 4; count++ {
				rest = rest[min(len(rest), max(4, int(binary.LittleEndian.Uint32(rest)))):]
			}
			answer = counted(adscodec.UploadInfo{Types: count, TypeBytes: uint32(len(p.types)), Flags: p.upload, CodePage: p.page}.Append(nil)...)
		case adscodec.GroupTypeUpload:
			answer = counted(p.types...)
		case adscodec.GroupValueByHandle:
			name := p.names[r.Offset-1]
			p.reads = append(p.reads, name)
			if answer = counted(p.vars[name]...); p.broken[name] != 0 {
				answer = number(uint32(p.broken[name]))
			}
		}
	case adscodec.CmdReadWrite:
		r, _ := adscodec.ParseReadWriteRequest(b)
		if r.Group == adscodec.GroupSumRead || r.Group == adscodec.GroupSumWrite || r.Group == adscodec.GroupSumReadWrite {
			return p.sum(t, r)
		}
		if r.Group == adscodec.GroupSumDeleteNotification {
			return counted(make([]byte, 4*r.Offset)...) // each has ended
		}
		if r.Group == adscodec.GroupValueByHandle {
			p.called = append(p.called, r.Data)
			if answer = p.result(); len(answer) == 0 {
				return nil
			}
			break
		}
		name := string(bytes.TrimSuffix(r.Data, []byte{0}))
		if r.Group == adscodec.GroupTypeByName {
			if answer = codeOnly(adscodec.CodeSymbolNotFound); p.single != 0 {
				answer = codeOnly(p.single)
				break
			}
			for rest := p.types; len(rest) > 0; {
				e, tail, err := p.page.ParseDataType(rest)
				if err != nil {
					t.Error(err)
					break
				}
				if e.Name == name {
					answer = counted(rest[:len(rest)-len(tail)]...)
				}
				rest = tail
			}
			break
		}
		if r.Group == adscodec.GroupInfoByNameEx {
			symbol, ok := p.around[name]
			if p.around == nil {
				symbol, ok = p.entry, true
			}
			e, _ := p.page.AppendSymbol(nil, symbol)
			if answer = counted(e...); !ok {
				answer = codeOnly(adscodec.CodeSymbolNotFound)
			}
			if c := p.entries[name]; c != 0 {
				answer = codeOnly(c)
			}
			break
		}
		if value, there := p.vars[name]; r.Group == adscodec.GroupValueByName && there {
			answer = counted(value[:min(len(value), int(r.ReadLength))]...)
			break
		}
		code, refused := p.refused[name]
		if refused && code == 0 {
			return nil
		}
		if _, ok := p.vars[name]; !ok && !refused {
			code = adscodec.CodeSymbolNotFound
		}
		if answer = number(uint32(code)); code == 0 {
			p.names = append(p.names, name)
			p.open++
			answer = counted(number(uint32(len(p.names)))...)
		}
	case adscodec.CmdWrite:
		r, _ := adscodec.ParseWriteRequest(b)
		if answer = ok(); r.Group == adscodec.GroupReleaseHandle {
			p.open--
			if number, _ := adscodec.ParseHandle(r.Data); p.stuck[p.names[number-1]] != 0 {
				answer, p.told = codeOnly(p.stuck[p.names[number-1]]), true
			}
		} else {
			p.written = append(p.written, r.Data)
		}
	case adscodec.CmdAddNotification:
		p.subscribed++
		answer = ok(number(p.subscribed)...)
	case adscodec.CmdDeleteNotification:
		answer = ok()
	default:
		t.Errorf("request %d", command)
	}
	return answer
}

func codeOnly(c adscodec.ReturnCode) []byte { return number(uint32(c)) }

func newProgram(t *testing.T) *program {
	return &program{version: 7, entry: adscodec.Symbol{Name: "x", Type: "S", Size: 4},
		vars: map[string][]byte{onlineChanges: number(3), appTimestamp: number(1700000000), "x": {1, 0, 2, 0}},
		types: typeTable(t, adscodec.DataType{Name: "S", DataType: 65, Size: 4, Members: []adscodec.DataType{
			{Name: "a", Type: "INT", DataType: 2, Size: 2}, {Name: "b", Type: "INT", DataType: 2, Offset: 2, Size: 2}}})}
}

func TestRevision(t *testing.T) {
	all := Revision{SymbolVersion: 7, OnlineChanges: 3, Timestamp: 1700000000, HasOnlineChanges: true, HasTimestamp: true}
	for name, c := range map[string]struct {
		change func(p *program)
		want   Revision
		text   string
		err    error
	}{
		"all":          {func(*program) {}, all, "symbol version 7, 3 online changes, compiled at 1700000000", nil},
		"zero":         {func(p *program) { p.vars[onlineChanges] = number(0) }, Revision{7, 0, 1700000000, true, true}, "symbol version 7, 0 online changes, compiled at 1700000000", nil},
		"no counter":   {func(p *program) { delete(p.vars, onlineChanges) }, Revision{7, 0, 1700000000, false, true}, "symbol version 7, compiled at 1700000000", nil},
		"no timestamp": {func(p *program) { delete(p.vars, appTimestamp) }, Revision{7, 3, 0, true, false}, "symbol version 7, 3 online changes", nil},
		"no handles": {func(p *program) {
			p.refused = map[string]adscodec.ReturnCode{onlineChanges: adscodec.CodeServiceNotSupported, appTimestamp: adscodec.CodeInvalidIndexGroup}
		}, Revision{SymbolVersion: 7}, "symbol version 7", nil},
		// Whatever else a device answers, it is not known whether it has them.
		"no access":       {func(p *program) { p.refused = map[string]adscodec.ReturnCode{onlineChanges: 0x704} }, Revision{}, "", adscodec.ReturnCode(0x704)},
		"no access, time": {func(p *program) { p.refused = map[string]adscodec.ReturnCode{appTimestamp: 0x704} }, Revision{}, "", adscodec.ReturnCode(0x704)},
		"no answer":       {func(p *program) { p.refused = map[string]adscodec.ReturnCode{onlineChanges: 0} }, Revision{}, "", ErrTimeout},
		"lost handle": {func(p *program) {
			p.broken = map[string]adscodec.ReturnCode{onlineChanges: adscodec.CodeSymbolVersionInvalid}
		}, Revision{}, "", adscodec.CodeSymbolVersionInvalid},
		// The handle was given, so the variable is there: this is no device without it.
		"not readable": {func(p *program) {
			p.broken = map[string]adscodec.ReturnCode{onlineChanges: adscodec.CodeSymbolNotFound}
		}, Revision{}, "", adscodec.CodeSymbolNotFound},
		"short": {func(p *program) { p.vars[onlineChanges] = []byte{3, 0} }, Revision{}, "", ErrInvalidAnswer},
	} {
		run(t, []Option{WithRequestTimeout(time.Second)}, func(t *testing.T, cl *Client, d *device) {
			p := newProgram(t)
			c.change(p)
			go p.run(t, d, nil)
			got, err := cl.Device(plcAddr).Revision(t.Context())
			if got != c.want || !errors.Is(err, c.err) || err == nil && got.String() != c.text {
				t.Errorf("%s: %v, %v", name, got, err)
			}
			if n := cl.Stats().Handles; n != 0 || p.open != 0 {
				t.Errorf("%s: %d handles in the client, %d on the device", name, n, p.open)
			}
		})
	}
	run(t, []Option{WithLimits(Limits{Handles: 1})}, func(t *testing.T, cl *Client, d *device) {
		go newProgram(t).run(t, d, nil)
		dev := cl.Device(plcAddr)
		if _, err := dev.Open(t.Context(), "x"); err != nil {
			t.Fatal(err)
		}
		_, err := dev.Revision(t.Context())
		want(t, err, ErrLimit)
	})
}

// The program changes before request n of a typed write, for each n. The write
// has to be refused, except when what changed was read for the last time already:
// the check is a series of requests and not a snapshot. It looks twice: before it
// opens the symbol and before it writes.
func TestOnlineChangeBeforeWrite(t *testing.T) {
	value := map[string]any{"a": 5, "b": 6}
	online := func(p *program) { p.vars[onlineChanges] = number(4) }
	for name, c := range map[string]struct {
		change func(p *program)
		reads  string // the last read that notices it
	}{
		"online change": {online, onlineChanges},
		"compiled":      {func(p *program) { p.vars[appTimestamp] = number(1700000001) }, appTimestamp},
		"download":      {func(p *program) { p.version++ }, "version"},
		// A download starts the count again, and the version is only a byte.
		"256 downloads":       {func(p *program) { p.vars[onlineChanges], p.vars[appTimestamp] = number(0), number(1700000001) }, onlineChanges},
		"the counter is gone": {func(p *program) { delete(p.vars, onlineChanges) }, onlineChanges},
	} {
		refusals := 0
		for n := range 21 {
			run(t, nil, func(t *testing.T, cl *Client, d *device) {
				p := newProgram(t)
				start, noticed := -1, false
				last := 0
				go p.run(t, d, func(request int) {
					last = request
					if start >= 0 && request == start+n {
						c.change(p)
						times := 0
						for _, name := range p.reads {
							if name == c.reads {
								times++
							}
						}
						noticed = times < 2 || c.reads == "version" && times < 4
					}
				})
				dev := cl.Device(plcAddr)
				types, err := dev.Types(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if r := types.Revision(); !r.HasOnlineChanges || r.OnlineChanges != 3 {
					t.Errorf("%v", r)
				}
				start, p.reads = last+1, nil
				err = Write[any](t.Context(), types, "x", value)
				if noticed {
					refusals++
					want(t, err, ErrNotSent)
					// A variable that goes after its handle was given cannot be read.
					if !errors.Is(err, ErrStaleTypes) && !errors.Is(err, ErrInvalidAnswer) || len(p.written) != 0 {
						t.Errorf("%s before request %d: %v, wrote %x", name, n, err, p.written)
					}
				} else if err != nil || len(p.written) != 1 {
					t.Errorf("%s before request %d: %v, wrote %x", name, n, err, p.written)
				}
				if p.open != 0 {
					t.Errorf("%s before request %d: %d handles left", name, n, p.open)
				}
			})
		}
		if refusals < 3 {
			t.Errorf("%s: only %d writes were refused", name, refusals)
		}
	}
}

// The device refuses to release the handle of a variable: it says that the
// program is another one now. That is a failed check, and nothing is written.
func TestReleaseRefusedBeforeWrite(t *testing.T) {
	for _, name := range []string{onlineChanges, appTimestamp} {
		run(t, nil, func(t *testing.T, cl *Client, d *device) {
			p := newProgram(t)
			go p.run(t, d, nil)
			dev := cl.Device(plcAddr)
			types, err := dev.Types(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			p.stuck = map[string]adscodec.ReturnCode{name: adscodec.CodeSymbolVersionInvalid}
			err = Write[any](t.Context(), types, "x", map[string]any{"a": 5, "b": 6})
			want(t, err, ErrNotSent, adscodec.CodeSymbolVersionInvalid)
			if len(p.written) != 0 {
				t.Errorf("%s: wrote %x", name, p.written)
			}
			// An error of the read before it comes first, and that the program
			// changed is not lost.
			p.broken = map[string]adscodec.ReturnCode{name: adscodec.CodeBusy}
			_, err = dev.Revision(t.Context())
			want(t, err, adscodec.CodeBusy, adscodec.CodeSymbolVersionInvalid)
			if code, _ := errors.AsType[adscodec.ReturnCode](err); code != adscodec.CodeBusy {
				t.Error(err)
			}
			p.stuck[name] = adscodec.CodeInvalidAccess
			_, err = dev.Revision(t.Context())
			if want(t, err, adscodec.CodeBusy); errors.Is(err, adscodec.CodeInvalidAccess) {
				t.Error(err)
			}
			if n := cl.Stats().Handles; n != 0 {
				t.Errorf("%s: %d handles", name, n)
			}
		})
	}
}

// The symbol version is asked for before and after the variables. When it
// changed in between, there is no revision.
func TestDownloadDuringRevision(t *testing.T) {
	for n := range 9 {
		run(t, nil, func(t *testing.T, cl *Client, d *device) {
			p := newProgram(t)
			go p.run(t, d, func(request int) {
				if request == n {
					p.version++
				}
			})
			r, err := cl.Device(plcAddr).Revision(t.Context())
			switch {
			case n == 0 && (err != nil || r.SymbolVersion != 8), n == 8 && (err != nil || r.SymbolVersion != 7):
				t.Errorf("request %d: %v, %v", n, r, err)
			case n > 0 && n < 8 && (!errors.Is(err, ErrProgramChanged) || errors.Is(err, ErrStaleTypes) || r != Revision{}):
				t.Errorf("request %d: %v, %v", n, r, err)
			}
			if p.open != 0 {
				t.Errorf("request %d: %d handles left", n, p.open)
			}
		})
	}
	run(t, nil, func(t *testing.T, cl *Client, d *device) {
		p := newProgram(t)
		go p.run(t, d, func(request int) {
			if request == 3 {
				p.version++
			}
		})
		_, err := cl.Device(plcAddr).Types(t.Context())
		want(t, err, ErrStaleTypes, ErrProgramChanged)
	})
}

// A program that changes while its types are read gives no table.
func TestOnlineChangeWhileReadingTypes(t *testing.T) {
	for n := range 19 {
		run(t, nil, func(t *testing.T, cl *Client, d *device) {
			p := newProgram(t)
			at := ""
			go p.run(t, d, func(request int) {
				if request == n {
					p.vars[onlineChanges] = number(4)
					at = "before the first count"
					if i := slices.Index(p.reads, onlineChanges); i >= 0 {
						at = "between"
						if slices.Contains(p.reads[i+1:], onlineChanges) {
							at = "after the last count"
						}
					}
				}
			})
			types, err := cl.Device(plcAddr).Types(t.Context())
			if at == "between" {
				want(t, err, ErrStaleTypes)
			} else if err != nil {
				t.Errorf("request %d, %s: %v", n, at, err)
			} else if got := types.Revision().OnlineChanges; at == "before the first count" && got != 4 {
				t.Errorf("request %d: %d online changes", n, got)
			}
		})
	}
	if (*Types)(nil).Revision() != (Revision{}) {
		t.Error("no table has a revision")
	}
}

// A TwinCAT 2 has the name INT16 for the type of an INT, and does not describe it.
// A program can have a type with that name, which can be a reference. The device
// has to say which it is before anything is written.
func TestIntOfTwinCAT2(t *testing.T) {
	const reference = 1 << 2 // the type is a reference
	own := adscodec.DataType{Name: "INT16", Type: "INT", DataType: 2, Size: 2, Flags: adscodec.TypeFlagDataType | reference}
	alias := adscodec.DataType{Name: "INT16", Type: "UINT", DataType: 18, Size: 2, Flags: adscodec.TypeFlagDataType}
	for name, c := range map[string]struct {
		types    []adscodec.DataType
		single   adscodec.ReturnCode // the answer to a question for one type, if not 0
		noTable  bool
		elements error // what access with a table of the elementary types gives; nil when it works
		whole    error
	}{
		"no such type":                           {nil, 0, false, nil, nil},
		"no single types":                        {nil, adscodec.CodeInvalidIndexGroup, false, nil, nil},
		"service not supported":                  {nil, adscodec.CodeServiceNotSupported, false, nil, nil},
		"a reference":                            {[]adscodec.DataType{own}, 0, false, adscodec.ErrUnsupportedType, adscodec.ErrUnsupportedType},
		"a reference, no single types":           {[]adscodec.DataType{own}, adscodec.CodeInvalidIndexGroup, false, adscodec.ErrUnsupportedType, adscodec.ErrUnsupportedType},
		"another type":                           {[]adscodec.DataType{alias}, 0, false, adscodec.ErrUnsupportedType, nil},
		"the device does not say":                {nil, adscodec.CodeInvalidIndexGroup, true, adscodec.CodeInvalidIndexGroup, adscodec.CodeInvalidIndexGroup},
		"the device refuses, for another reason": {nil, adscodec.CodeAccessDenied, false, adscodec.CodeAccessDenied, nil},
	} {
		t.Run(name, func(t *testing.T) {
			run(t, nil, func(t *testing.T, cl *Client, d *device) {
				p := newProgram(t)
				p.entry = adscodec.Symbol{Name: "x", Type: "INT16", DataType: 2, Size: 2}
				p.vars["x"] = []byte{5, 0}
				p.types, p.single, p.noTable = typeTable(t, c.types...), c.single, c.noTable
				go p.run(t, d, nil)
				dev := cl.Device(plcAddr)
				check := func(how string, write func() error, want error) {
					t.Helper()
					p.written = nil
					err := write()
					if want == nil && (err != nil || len(p.written) != 1 || !bytes.Equal(p.written[0], []byte{7, 0})) {
						t.Errorf("%s: %x, %v", how, p.written, err)
					}
					if want != nil && (!errors.Is(err, want) || !errors.Is(err, ErrNotSent) || len(p.written) != 0) {
						t.Errorf("%s: %x, %v, want %v", how, p.written, err, want)
					}
				}
				elements, err := dev.ElementaryTypes(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				check("elementary types", func() error { return Write[any](t.Context(), elements, "x", 7) }, c.elements)
				if v, err := Read[any](t.Context(), elements, "x"); !errors.Is(err, c.elements) || err == nil && v != int64(5) {
					t.Errorf("%v, %v", v, err)
				}
				device := c.elements
				if errors.Is(device, adscodec.ErrUnsupportedType) {
					device = c.whole // the whole table was read
				}
				check("without types", func() error { return Write[any](t.Context(), dev, "x", 7) }, device)
				types, err := dev.Types(t.Context())
				if c.noTable {
					if !errors.Is(err, c.whole) {
						t.Errorf("%v, want %v", err, c.whole)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				check("with the table", func() error { return Write[any](t.Context(), types, "x", 7) }, c.whole)
				h, err := Open[any](t.Context(), types, "x")
				if err != nil {
					t.Fatal(err)
				}
				if got := h.Symbol().Type; got != "INT16" {
					t.Errorf("the entry has the type %s", got)
				}
				if err := h.Close(t.Context()); err != nil || p.open != 0 {
					t.Errorf("%d handles open, %v", p.open, err)
				}
			})
		})
	}
}

// The client asks once for each state of the program how a STRING is stored.
func TestUTF8Strings(t *testing.T) {
	const flag = adscodec.UploadFlagUTF8Strings
	text := map[bool]string{true: "\u00e9", false: "\u00c3\u00a9"}
	for name, c := range map[string]struct {
		opts   []Option
		upload uint32
		none   bool // no upload information
		utf8   bool
	}{
		"flag":            {nil, flag, false, true},
		"no flag":         {nil, 3, false, false},
		"no information":  {nil, flag, true, false},
		"option":          {[]Option{WithUTF8Strings()}, 0, false, true},
		"option, no info": {[]Option{WithUTF8Strings()}, 0, true, true},
	} {
		run(t, c.opts, func(t *testing.T, cl *Client, d *device) {
			p := newProgram(t)
			p.upload, p.noTable = c.upload, c.none
			p.entry.Type, p.entry.Size, p.entry.DataType = "STRING(3)", 4, 30
			p.vars["x"] = []byte{0xc3, 0xa9, 0, 0}
			go p.run(t, d, nil)
			dev, ctx := cl.Device(plcAddr), t.Context()
			read := func(utf8 bool) {
				t.Helper()
				if v, err := Read[any](ctx, dev, "x"); err != nil || v != text[utf8] {
					t.Errorf("%s: %q, %v", name, v, err)
				}
			}
			read(c.utf8)
			asked := p.asked
			read(c.utf8)
			if first := p.asked - asked; len(c.opts) == 0 && asked != first+1 {
				t.Errorf("%s: %d requests, then %d", name, asked, first)
			}
			if err := Write[any](ctx, dev, "x", "\u00e9"); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if want := map[bool][]byte{true: {0xc3, 0xa9, 0, 0}, false: {0xe9, 0, 0, 0}}[c.utf8]; len(p.written) != 1 || !bytes.Equal(p.written[0], want) {
				t.Errorf("%s: wrote %x, want %x", name, p.written, want)
			}
			if def, err := dev.define(ctx, p.entry); err != nil || (def.text == stringsUTF8) != c.utf8 {
				t.Errorf("%s: %+v, %v", name, def, err)
			}
			if !c.none {
				types, err := dev.Types(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if v, err := types.Decode("STRING(3)", p.vars["x"]); err != nil || v != text[c.utf8] {
					t.Errorf("%s: the whole table: %q, %v", name, v, err)
				}
			}
			if len(c.opts) == 0 && !c.none { // a download with the other setting
				p.version, p.upload = 8, p.upload^flag
				read(!c.utf8)
			}
		})
	}
}

// When it is not known how the text is stored, nothing is read as text.
func TestUTF8StringsNotKnown(t *testing.T) {
	run(t, nil, func(t *testing.T, cl *Client, d *device) {
		p := newProgram(t)
		p.entry.Type, p.entry.Size, p.entry.DataType = "STRING(3)", 4, 30
		p.fail = func(n int) bool { return n == 0 || n == 11 }
		go p.run(t, d, nil)
		dev := cl.Device(plcAddr)
		_, err := dev.define(t.Context(), adscodec.Symbol{Name: "x", Type: "STRING(3)", Size: 4})
		want(t, err, adscodec.CodeBusy)
		err = Write[any](t.Context(), dev, "x", "a") // after the eight requests of the revision, the handle and the entry
		want(t, err, adscodec.CodeBusy)
		want(t, err, ErrNotSent)
		if len(p.written) != 0 || p.open != 0 {
			t.Errorf("wrote %x, %d handles open", p.written, p.open)
		}
	})
}

// The program changes between the revision and the answer about the text: that answer
// is not kept.
func TestUTF8StringsOfOldState(t *testing.T) {
	run(t, nil, func(t *testing.T, cl *Client, d *device) {
		p, dev := newProgram(t), cl.Device(plcAddr)
		p.upload = adscodec.UploadFlagUTF8Strings
		go p.run(t, d, func(n int) {
			if n == 0 {
				dev.program().changed(dev.program().now())
			}
		})
		dev.program().known = true
		if e, err := dev.encodings(t.Context()); err != nil || e.strings != stringsUTF8 || dev.program().textState != 0 {
			t.Error(e, err)
		}
	})
}

// What was asked before a revision was known is of no use for typed access: nothing
// tells that the program is still the same. Both for a STRING and for names.
func TestEncodingFromBeforeTheRevision(t *testing.T) {
	const name = "M.\u00e9"
	run(t, nil, func(t *testing.T, cl *Client, d *device) {
		p := newProgram(t)
		p.page = adscodec.CodePageWindows1252
		p.entry = adscodec.Symbol{Name: "x", Type: "STRING(3)", Size: 4, DataType: 30, Comment: "\u00e9"}
		p.vars["x"] = make([]byte, 4)
		p.vars[name], p.vars["M.\xe9"] = p.vars["x"], p.vars["x"]
		go p.run(t, d, nil)
		dev, ctx := cl.Device(plcAddr), t.Context()
		if s, err := dev.Symbol(ctx, "x"); err != nil || s.Comment != "\u00e9" {
			t.Fatalf("%+v, %v", s, err)
		}
		p.version, p.upload, p.page = 8, adscodec.UploadFlagUTF8Strings, adscodec.CodePageUTF8 // a download
		if err := Write[any](ctx, dev, name, "\u00e9"); err != nil || len(p.written) != 1 || !bytes.Equal(p.written[0], []byte{0xc3, 0xa9, 0, 0}) {
			t.Errorf("wrote %x, %v", p.written, err)
		}
		if !slices.Contains(p.names, name) || slices.Contains(p.names, "M.\xe9") {
			t.Errorf("asked for %q", p.names)
		}
		// The next download is seen, and what is known is asked for again.
		p.version, p.upload, p.page = 9, 0, adscodec.CodePageWindows1252
		if err := Write[any](ctx, dev, name, "\u00e9"); err != nil || len(p.written) != 2 || !bytes.Equal(p.written[1], []byte{0xe9, 0, 0, 0}) {
			t.Errorf("wrote %x, %v", p.written, err)
		}
		if !slices.Contains(p.names, "M.\xe9") {
			t.Errorf("asked for %q", p.names)
		}
	})
}

// A device that refuses to say how it writes text is not one that is too old to know:
// nothing is guessed. Numbers do not depend on it.
func TestEncodingRefused(t *testing.T) {
	const name = "M.\u00e9"
	run(t, nil, func(t *testing.T, cl *Client, d *device) {
		p := newProgram(t)
		p.noTable, p.denied, p.page = true, true, adscodec.CodePageUTF8
		text := adscodec.Symbol{Name: "s", Type: "STRING(3)", Size: 4, DataType: 30}
		declared := text
		declared.Flags, declared.Attributes = adscodec.SymbolFlagAttributes, []adscodec.Attribute{{Name: "TcEncoding", Value: "UTF-8"}}
		p.around = map[string]adscodec.Symbol{"n": {Name: "n", Type: "INT", Size: 2, DataType: 2, Comment: "\u00e9"}, "s": text, "u": declared}
		p.vars["n"], p.vars["s"], p.vars["u"] = []byte{1, 0}, []byte{0xc3, 0xa9, 0, 0}, []byte{0xc3, 0xa9, 0, 0}
		go p.run(t, d, nil)
		dev, ctx := cl.Device(plcAddr), t.Context()
		if v, err := Read[any](ctx, dev, "n"); err != nil || v != int64(1) {
			t.Errorf("a number: %v, %v", v, err)
		}
		if s, err := dev.Symbol(ctx, "n"); err != nil || s.Comment != "\ufffd\ufffd" {
			t.Errorf("its comment: %+v, %v", s, err)
		}
		_, err := Read[any](ctx, dev, "s")
		want(t, err, adscodec.ErrUnsupportedType)
		err = Write[any](ctx, dev, "s", "\u00e9")
		want(t, err, adscodec.ErrUnsupportedType)
		want(t, err, ErrNotSent)
		_, err = dev.Open(ctx, name)
		want(t, err, adscodec.ErrUnsupportedType)
		want(t, err, ErrNotSent)
		if len(p.written) != 0 || slices.Contains(p.names, name) {
			t.Errorf("wrote %x, asked for %q", p.written, p.names)
		}
		if err := Write[any](ctx, dev, "s", "abc"); err != nil || len(p.written) != 1 || !bytes.Equal(p.written[0], []byte("abc\x00")) {
			t.Errorf("ASCII: %x, %v", p.written, err)
		}
		if v, err := Read[any](ctx, dev, "u"); err != nil || v != "\u00e9" {
			t.Errorf("a declaration that says it: %v, %v", v, err)
		}
		types, err := dev.ElementaryTypes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = types.Encode("STRING(3)", "\u00e9")
		want(t, err, adscodec.ErrUnsupportedType)
		if def, err := dev.define(ctx, text); err != nil || def.gap == "" {
			t.Errorf("a subscription to text: %+v, %v", def, err)
		}
	})
}

// A number needs nothing about text: no request for it, and no failure of one.
func TestNumbersDoNotAskForText(t *testing.T) {
	run(t, nil, func(t *testing.T, cl *Client, d *device) {
		p := newProgram(t)
		p.entry = adscodec.Symbol{Name: "x", Type: "INT", Size: 2, DataType: 2, Group: 0x4040, Offset: 0xf0}
		p.vars["x"] = []byte{1, 0}
		asked := 0
		p.uploadAsked = func() { asked++ }
		go p.run(t, d, nil)
		dev, ctx := cl.Device(plcAddr), t.Context()
		if err := Write[any](ctx, dev, "x", 5); err != nil || asked != 0 {
			t.Errorf("%v, asked %d times", err, asked)
		}
		if def, err := dev.define(ctx, adscodec.Symbol{Name: "y", Type: "S", Size: 4, DataType: 65}); err != nil || def.gap != "" || asked != 0 {
			t.Errorf("a structure without text: %+v, %v, asked %d times", def, err, asked)
		}
		p.types = typeTable(t, adscodec.DataType{Name: "S", DataType: 65, Size: 4, Members: []adscodec.DataType{{Name: "a", Type: "STRING(3)", DataType: 30, Size: 4}, {Name: "b", Type: "STRING(3)", DataType: 30, Size: 4}}})
		if def, err := dev.define(ctx, adscodec.Symbol{Name: "y", Type: "S", Size: 4, DataType: 65}); err != nil || def.gap != "" || !def.asked || asked != 1 {
			t.Errorf("a structure with text: %+v, %v, asked %d times", def, err, asked)
		}
		p.noTable, p.denied = true, true
		if def, err := dev.define(ctx, adscodec.Symbol{Name: "y", Type: "S", Size: 4, DataType: 65}); err != nil || def.gap == "" {
			t.Errorf("refused: %+v, %v", def, err)
		}
		p.denied = false
		p.uploadAsked = func() { asked++; p.busy = true }
		_, err := dev.define(ctx, adscodec.Symbol{Name: "y", Type: "S", Size: 4, DataType: 65})
		want(t, err, adscodec.CodeBusy)
	})
}

// A name goes out in the code page of the device, which is asked for once, and only
// when a name or an entry has other characters than ASCII.
func TestNamesInUTF8(t *testing.T) {
	const name = "M.\u20ac"
	run(t, nil, func(t *testing.T, cl *Client, d *device) {
		p := newProgram(t)
		p.page = adscodec.CodePageUTF8
		p.vars[name], p.entry.Name, p.entry.Comment = []byte{1, 0}, name, "\u00e9"
		typ, err := p.page.AppendDataType(nil, adscodec.DataType{Name: "T_\u20ac", Type: "INT", DataType: 2, Size: 2})
		if err != nil {
			t.Fatal(err)
		}
		p.types = typ
		p.fail = func(n int) bool { return n < 3 }
		go p.run(t, d, nil)
		dev, ctx := cl.Device(plcAddr), t.Context()
		_, err = dev.Symbol(ctx, name)
		want(t, err, adscodec.CodeBusy)
		_, err = dev.SumOpen(ctx, []string{name})
		want(t, err, adscodec.CodeBusy)
		_, err = dev.Open(ctx, name)
		want(t, err, adscodec.CodeBusy)
		// Without a known revision, it is asked each time: for the name, and for the entry.
		if s, err := dev.Symbol(ctx, name); err != nil || s.Name != name || p.asked != 3+3 {
			t.Errorf("%+v, %v, %d requests", s, err, p.asked)
		}
		if _, err := dev.Revision(ctx); err != nil {
			t.Fatal(err)
		}
		p.asked, p.names = 0, nil
		if s, err := dev.Symbol(ctx, name); err != nil || s.Name != name || s.Comment != "\u00e9" || p.asked != 2 {
			t.Errorf("%+v, %v, %d requests", s, err, p.asked)
		}
		h, err := dev.Open(ctx, name)
		if err != nil || p.names[0] != name || p.asked != 4 {
			t.Fatalf("%v, %q, %d requests", err, p.names, p.asked)
		}
		if err := h.Close(ctx); err != nil {
			t.Error(err)
		}
		if e, err := dev.Type(ctx, "T_\u20ac"); err != nil || e.Name != "T_\u20ac" {
			t.Errorf("%+v, %v", e, err)
		}
		types, err := dev.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := types.Lookup("T_\u20ac"); !ok {
			t.Error("the table has no such type")
		}
		_, err = dev.Symbol(ctx, "\xff")
		want(t, err, ErrNotSent)
	})
	run(t, nil, func(t *testing.T, cl *Client, d *device) { // the code page is not known
		p := newProgram(t)
		p.page = adscodec.CodePageUTF8
		p.entry.Comment = name
		p.types, _ = p.page.AppendDataType(nil, adscodec.DataType{Name: "T", Comment: name, Type: "INT", DataType: 2, Size: 2})
		p.fail = func(n int) bool { return n == 1 || n == 3 }
		go p.run(t, d, nil)
		_, err := cl.Device(plcAddr).Symbol(t.Context(), "x")
		want(t, err, adscodec.CodeBusy)
		_, err = cl.Device(plcAddr).Type(t.Context(), "T")
		want(t, err, adscodec.CodeBusy)
	})
}
