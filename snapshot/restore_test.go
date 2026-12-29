// SPDX-License-Identifier: MIT

package snapshot

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/internal/measure"
	"github.com/otfabric/go-ads/server"
)

// machine is a PLC in Stop with an online-change counter and count persistent variables of the type DINT.
func machine(t *testing.T, s *server.Server, count int) {
	t.Helper()
	s.SetState(adscodec.DeviceState{ADS: adscodec.StateStop})
	if err := s.AddSymbol(server.Symbol{Name: "TwinCAT_SystemInfoVarList._AppInfo.OnlineChangeCnt", Type: "UDINT"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSymbol(server.Symbol{Name: "TwinCAT_SystemInfoVarList._AppInfo.AppTimestamp", Type: "DT", Data: dint(77)}); err != nil {
		t.Fatal(err)
	}
	for i := range count {
		if err := s.AddSymbol(server.Symbol{Name: fmt.Sprintf("M.v%d", i), Type: "DINT", Persistent: true, Writable: true}); err != nil {
			t.Fatal(err)
		}
	}
}

func dint(v int) []byte { return binary.LittleEndian.AppendUint32(nil, uint32(v)) }

func set(t *testing.T, s *server.Server, name string, b []byte) {
	t.Helper()
	if err := s.SetValue(name, b); err != nil {
		t.Fatal(err)
	}
}

func holds(t *testing.T, s *server.Server, name string, want []byte) {
	t.Helper()
	if b, err := s.Value(name); err != nil || !bytes.Equal(b, want) {
		t.Errorf("%s holds % x, %v; want % x", name, b, err, want)
	}
}

func statuses(p *Plan) map[string]Status {
	out := map[string]Status{}
	for _, v := range p.Variables {
		out[v.Name] = v.Status
	}
	return out
}

func TestRestore(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t)
	machine(t, s, 3)
	saved := take(t, d, Options{})
	set(t, s, "M.v0", dint(7))
	set(t, s, "M.v2", dint(9))
	if saved.Program.Compiled == nil || *saved.Program.Compiled != 77 || *saved.Program.OnlineChanges != 0 {
		t.Errorf("%+v", saved.Program)
	}
	var kept *Snapshot
	r, err := saved.Restore(t.Context(), d, RestoreOptions{Backup: func(_ context.Context, b *Snapshot) error {
		kept = b
		holds(t, s, "M.v0", dint(7)) // nothing is written yet
		return nil
	}})
	if err != nil || !r.Complete() {
		t.Fatalf("%+v, %v", r, err)
	}
	if want := []Write{{"M.v0", Written, Verified, nil}, {"M.v2", Written, Verified, nil}}; !reflect.DeepEqual(r.Writes, want) || r.Covered != nil {
		t.Errorf("%+v", r)
	}
	holds(t, s, "M.v0", dint(0))
	holds(t, s, "M.v2", dint(0))

	// The backup is a snapshot like any other, and brings the values back.
	kept, err = Read(bytes.NewReader(written(t, kept)))
	if err != nil || len(kept.Variables) != 2 {
		t.Fatal(kept, err)
	}
	if r, err := kept.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup}); err != nil || !r.Complete() {
		t.Error(r, err)
	}
	holds(t, s, "M.v2", dint(9))

	// With nothing to write, there is nothing to keep.
	if r, err := kept.Restore(t.Context(), d, RestoreOptions{Backup: func(context.Context, *Snapshot) error { return io.ErrShortWrite }}); err != nil || !r.Complete() || len(r.Writes) != 0 {
		t.Error(r, err)
	}
}

// Everything that the caller has to agree to: without it, nothing is written.
func TestRestoreRefused(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t)
	machine(t, s, 2)
	saved := take(t, d, Options{})
	set(t, s, "M.v0", dint(7))
	try := func(name string, snap *Snapshot, o RestoreOptions, want error) {
		t.Helper()
		if r, err := snap.Restore(t.Context(), d, o); r != nil || !errors.Is(err, want) {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
		holds(t, s, "M.v0", dint(7))
	}
	yes := RestoreOptions{Backup: NoBackup}
	try("no backup", saved, RestoreOptions{}, ErrBackup)
	try("a backup that fails", saved, RestoreOptions{Backup: func(context.Context, *Snapshot) error { return io.ErrShortWrite }}, io.ErrShortWrite)
	for name, edit := range map[string]func(d *Device){"NetID": func(d *Device) { d.Addr.NetID[3]++ }, "port": func(d *Device) { d.Addr.Port++ }} {
		other := *saved
		edit(&other.Device)
		try(name, &other, yes, ErrOtherDevice)
	}
	missing := *saved
	missing.Variables = slices.Clone(saved.Variables)
	missing.Variables[1] = Variable{Symbol: saved.Variables[1].Symbol, Missing: "refused"}
	try("incomplete", &missing, yes, ErrNotRestorable)
	if _, err := missing.Restore(t.Context(), d, yes); err == nil || !strings.HasSuffix(err.Error(), "1 of them, such as M.v1: not in the snapshot refused") {
		t.Error(err)
	}
	try("a pattern without a variable", saved, RestoreOptions{Backup: NoBackup, Except: []string{"M.x"}}, ErrNotFound)
	s.SetState(adscodec.DeviceState{ADS: adscodec.StateRun})
	try("Run", saved, yes, ErrState)
	s.SetState(adscodec.DeviceState{ADS: adscodec.StateConfig})
	try("Config", saved, RestoreOptions{Backup: NoBackup, WhileRunning: true}, ErrState)

	// With the consent, it is written.
	s.SetState(adscodec.DeviceState{ADS: adscodec.StateRun})
	missing.Device.Addr.Port++
	r, err := missing.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup, WhileRunning: true, OtherDevice: true, Except: []string{"m.V1"}})
	if err != nil || !r.Complete() || r.Plan.Variables[1].Status != LeftOut {
		t.Errorf("%+v, %v", r, err)
	}
	holds(t, s, "M.v0", dint(0))
}

// A device that says nothing about online changes needs a consent.
func TestRestoreWithoutDetection(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t)
	s.SetState(adscodec.DeviceState{ADS: adscodec.StateStop})
	if err := s.AddSymbol(server.Symbol{Name: "M.v0", Type: "DINT", Persistent: true, Writable: true}); err != nil {
		t.Fatal(err)
	}
	saved := take(t, d, Options{})
	set(t, s, "M.v0", dint(7))
	if r, err := saved.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup}); r != nil || !errors.Is(err, client.ErrNoOnlineChangeDetection) {
		t.Error(r, err)
	}
	holds(t, s, "M.v0", dint(7))
	if r, err := saved.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup, UndetectedOnlineChange: true}); err != nil || !r.Complete() {
		t.Error(r, err)
	}
}

func TestValidate(t *testing.T) {
	leakcheck.Check(t)
	var saved *Snapshot
	t.Run("take", func(t *testing.T) {
		s, d := connect(t)
		plant(t, s)
		saved = take(t, d, Options{Except: []string{"Main.any", "Main.mixed"}})
	})
	saved.Variables = append(saved.Variables, Variable{Symbol: adscodec.Symbol{Name: "Main.gone.x", Type: "INT", Size: 2, DataType: 2}, Data: []byte{1, 0}},
		// By hand: a function block as a whole, with the hidden bytes in front of its member.
		Variable{Symbol: adscodec.Symbol{Name: "Main.block", Type: "FB_Kept", Size: 8, DataType: 65}, Data: make([]byte, 8)},
		Variable{Symbol: adscodec.Symbol{Name: "Main.axis.nothing", Type: "INT", Size: 2, DataType: 2}, Data: []byte{1, 0}})

	block := adscodec.DataType{Name: "FB_Kept", DataType: 65, Size: 8, Members: []adscodec.DataType{{Name: "hours", Type: "DINT", DataType: 3, Offset: 4, Size: 4, Flags: typePersistent}}}
	saved.Types = table(t, slices.Concat(slices.DeleteFunc(saved.Types.List(), func(e adscodec.DataType) bool { return e.Name == block.Name }), []adscodec.DataType{block})...)
	s, d := connect(t)
	list := axisTypes()
	list[1].Dimensions[0].Lower = 0
	list = append(list, block,
		adscodec.DataType{Name: "ARRAY [1..2] OF FB_Kept", Type: "FB_Kept", DataType: 65, Size: 16, Dimensions: []adscodec.Dimension{{Lower: 1, Length: 2}}})
	if err := s.AddTypes(list...); err != nil {
		t.Fatal(err)
	}
	for _, v := range []server.Symbol{{Name: "Main.axis", Type: "ST_Axis", Writable: true}, {Name: "Main.count", Type: "DINT", Writable: true}, {Name: "Main.block", Type: "FB_Kept", Writable: true}, {Name: "Main.fixed", Type: "INT", Data: []byte{3, 0}}, {Name: "Main.kept", Type: "ARRAY [1..2] OF FB_Kept", Writable: true}} {
		if err := s.AddSymbol(v); err != nil {
			t.Fatal(err)
		}
	}
	p, err := saved.Validate(t.Context(), d, []string{"Main.axis.w*"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Status{"Main.axis.mode": Same, "Main.axis.limits": TypeChanged, "Main.axis.name": Same, "Main.axis.wait": LeftOut, "Main.axis.raw": TypeUnknown,
		"Main.count": Differs, "Main.fixed": ReadOnly, "Main.any": NoValue, "Main.mixed": NoValue, "Main.kept[1].hours": Same, "Main.kept[2].hours": Same, "Main.block": TypeUnknown, "Main.gone.x": Missing, "Main.axis.nothing": Missing}
	if got := statuses(p); !reflect.DeepEqual(got, want) || len(p.Problems()) != 8 {
		t.Errorf("%v\nwant %v", got, want)
	}
	if p.State.ADS != adscodec.StateRun {
		t.Error(p.State)
	}
	x := Difference{Name: "M.x", Old: []byte{1}}
	if x.compare(Variable{Missing: "refused"}); x.Status != Missing || x.Detail != "refused" {
		t.Errorf("%+v", x)
	}
}

// Variables that are the same bytes are written once, whatever their order is.
func TestRestoreOverlap(t *testing.T) {
	leakcheck.Check(t)
	member := func(name, typ string, id, offset, size, flags uint32) adscodec.DataType {
		return adscodec.DataType{Name: name, Type: typ, DataType: id, Offset: offset, Size: size, Flags: flags}
	}
	for _, backwards := range []bool{false, true} {
		s, d := connect(t)
		machine(t, s, 0)
		if err := s.AddTypes(adscodec.DataType{Name: "ST", DataType: 65, Size: 4, Members: []adscodec.DataType{member("a", "INT", 2, 0, 2, 0), member("on", "BIT", 33, 17, 1, adscodec.TypeFlagBitValues), member("b", "BYTE", 17, 3, 1, 0)}}); err != nil {
			t.Fatal(err)
		}
		if err := s.AddSymbol(server.Symbol{Name: "M.s", Type: "ST", Writable: true}); err != nil {
			t.Fatal(err)
		}
		set(t, s, "M.s", []byte{1, 0, 2, 5})
		saved := take(t, d, Options{Patterns: []string{"M.s"}})
		whole := saved.Variables[0]
		for part := range saved.Types.Children(whole.Symbol) {
			b, err := d.Read(t.Context(), part.Group, part.Offset, int(part.Size))
			if err != nil {
				t.Fatal(err)
			}
			saved.Variables = append(saved.Variables, Variable{Symbol: part, Data: b})
		}
		if backwards {
			slices.Reverse(saved.Variables)
		}
		set(t, s, "M.s", make([]byte, 4))
		r, err := saved.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup})
		if err != nil || !r.Complete() || len(r.Writes) != 1 || r.Writes[0].Name != "M.s" || !reflect.DeepEqual(r.Covered, []string{"M.s.a", "M.s.on", "M.s.b"}) {
			t.Fatalf("%+v, %v", r, err)
		}
		holds(t, s, "M.s", []byte{1, 0, 2, 5})

		// One that says something else stops all.
		for i, v := range saved.Variables {
			if v.Symbol.Name == "M.s" {
				continue
			}
			set(t, s, "M.s", make([]byte, 4))
			other := *saved
			other.Variables = slices.Clone(saved.Variables)
			other.Variables[i].Data = slices.Clone(v.Data)
			other.Variables[i].Data[0] ^= 1
			if r, err := other.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup}); r != nil || !errors.Is(err, ErrOverlap) {
				t.Errorf("%s: %+v, %v", v.Symbol.Name, r, err)
			}
			holds(t, s, "M.s", make([]byte, 4))
		}
	}
}

// Two variables at one address, and two that share only some bytes.
func TestOrder(t *testing.T) {
	at := func(group, offset, size uint32) adscodec.Symbol {
		return adscodec.Symbol{Group: group, Offset: offset, Size: size}
	}
	plan := func(symbols []adscodec.Symbol, old [][]byte, status ...Status) *Plan {
		p := &Plan{symbols: symbols}
		for i := range symbols {
			p.Variables = append(p.Variables, Difference{Name: string(rune('a' + i)), Old: old[i], Status: status[i]})
		}
		return p
	}
	const m, bit, data = adscodec.GroupMemory, adscodec.GroupMemoryBit, adscodec.GroupData
	for name, tt := range map[string]struct {
		plan  *Plan
		order []int
		err   error
	}{
		"apart":             {plan([]adscodec.Symbol{at(m, 4, 2), at(m, 0, 4), at(data, 0, 4)}, [][]byte{{1, 2}, {1, 2, 3, 4}, {5, 6, 7, 8}}, Differs, Differs, Differs), []int{1, 0, 2}, nil},
		"one address":       {plan([]adscodec.Symbol{at(m, 4, 2), at(m, 4, 2)}, [][]byte{{1, 2}, {1, 2}}, Differs, Differs), []int{0}, nil},
		"one address, two":  {plan([]adscodec.Symbol{at(m, 4, 2), at(m, 4, 2)}, [][]byte{{1, 2}, {1, 3}}, Differs, Differs), nil, ErrOverlap},
		"union":             {plan([]adscodec.Symbol{at(m, 4, 1), at(m, 4, 2)}, [][]byte{{1}, {1, 3}}, Differs, Differs), []int{1}, nil},
		"half":              {plan([]adscodec.Symbol{at(m, 4, 4), at(m, 6, 4)}, [][]byte{{1, 2, 3, 4}, {3, 4, 5, 6}}, Differs, Differs), nil, ErrOverlap},
		"one bit twice":     {plan([]adscodec.Symbol{at(bit, 35, 1), at(bit, 35, 1)}, [][]byte{{1}, {1}}, Differs, Differs), []int{0}, nil},
		"one bit, two":      {plan([]adscodec.Symbol{at(bit, 35, 1), at(bit, 35, 1)}, [][]byte{{1}, {0}}, Differs, Differs), nil, ErrOverlap},
		"two bits":          {plan([]adscodec.Symbol{at(bit, 36, 1), at(bit, 35, 1)}, [][]byte{{1}, {0}}, Differs, Differs), []int{1, 0}, nil},
		"a bit of data":     {plan([]adscodec.Symbol{at(adscodec.GroupDataBit0+3, 4, 1), at(data, 4, 1)}, [][]byte{{1}, {8}}, Differs, Differs), []int{1}, nil},
		"changed meanwhile": {plan([]adscodec.Symbol{at(m, 4, 2), at(m, 4, 1), at(m, 5, 1)}, [][]byte{{1, 2}, {1}, {2}}, Same, Differs, Differs), []int{0}, nil},
		"nothing":           {plan([]adscodec.Symbol{at(m, 4, 2), at(m, 4, 1)}, [][]byte{{1, 2}, {1}}, Same, Same), nil, nil},
		"left out":          {plan([]adscodec.Symbol{at(m, 4, 2), at(m, 4, 1)}, [][]byte{{1, 2}, {5}}, Differs, LeftOut), []int{0}, nil},
	} {
		if got, err := (&Snapshot{}).order(tt.plan, &Result{}); !reflect.DeepEqual(got, tt.order) || !errors.Is(err, tt.err) {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

// What the answers of the device say about each write.
func TestSend(t *testing.T) {
	leakcheck.Check(t)
	const group = 0x7000
	stopped := RestoreOptions{}
	codes := map[uint32]adscodec.ReturnCode{1: adscodec.CodeBusy, 2: adscodec.CodeSymbolVersionInvalid, 3: adscodec.CodeDeviceTimeout}
	for name, tt := range map[string]struct {
		o     []client.Option
		items []uint32 // offsets: those of codes, or another one that is written
		size  int
		want  []Outcome
		err   error
	}{
		"refused":        {nil, []uint32{9, 1, 9}, 1, []Outcome{Written, Refused, Written}, nil},
		"changed":        {nil, []uint32{9, 2, 9}, 1, []Outcome{Written, Refused, Written}, client.ErrStaleTypes},
		"changed, more":  {[]client.Option{client.WithLimits(client.Limits{SumItems: 2})}, []uint32{9, 2, 9}, 1, []Outcome{Written, Refused, NotSent}, client.ErrStaleTypes},
		"one by one":     {[]client.Option{client.WithSingleRequests()}, []uint32{9, 1, 2, 9}, 1, []Outcome{Written, Refused, Refused, NotSent}, client.ErrStaleTypes},
		"no answer":      {[]client.Option{client.WithSingleRequests()}, []uint32{9, 3, 9}, 1, []Outcome{Written, OutcomeUnknown, NotSent}, client.ErrOutcomeUnknown},
		"larger than it": {[]client.Option{client.WithLimits(client.Limits{FrameData: 1 << 16})}, []uint32{9}, 1 << 16, []Outcome{NotSent}, client.ErrLimit},
	} {
		s, d := connect(t, tt.o...)
		machine(t, s, 0)
		if err := s.HandleChange(group, func(_ context.Context, r server.Request) ([]byte, error) {
			if c := codes[r.Offset]; c != 0 {
				return nil, c
			}
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
		types, err := d.Types(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		r, p := &Result{}, &Plan{types: types, byAddress: true}
		var order []int
		for i, offset := range tt.items {
			p.symbols = append(p.symbols, adscodec.Symbol{Group: group, Offset: offset, Size: uint32(tt.size)})
			p.Variables = append(p.Variables, Difference{Old: make([]byte, tt.size)})
			order = append(order, i)
		}
		err = (&Snapshot{}).write(t.Context(), d, p, stopped, order, r)
		var got []Outcome
		for _, w := range r.Writes {
			got = append(got, w.Outcome)
		}
		if !reflect.DeepEqual(got, tt.want) || !errors.Is(err, tt.err) {
			t.Errorf("%s: %v, %v; want %v", name, got, err, tt.want)
		}
	}
}

// counter reports whether a request names a variable that tells about online changes: the client
// reads these by their handles.
func counter(b []byte) bool { return bytes.Contains(b, []byte("_AppInfo")) }

// noHandles makes a request for the handle of a variable one for something that the device does
// not have.
func noHandles(b []byte) {
	if asks(b, adscodec.GroupHandleByName) && !counter(b) {
		binary.LittleEndian.PutUint32(b[32:], 0x7777)
	}
	if asks(b, adscodec.GroupSumReadWrite) {
		for at := 48; at+16 <= len(b) && binary.LittleEndian.Uint32(b[at:]) == adscodec.GroupHandleByName; at += 16 {
			binary.LittleEndian.PutUint32(b[at:], 0x7777)
		}
	}
}

const batch = 10 // items of a sum command in the tests below

// steps restores 25 variables in three commands. before is called ahead of each write
// command, with its number.
func steps(t *testing.T, o RestoreOptions, before func(s *server.Server, n int) error, opts ...client.Option) (*server.Server, *Result, error) {
	t.Helper()
	var s *server.Server
	n := 0
	s, d := connect(t, append(opts, client.WithLimits(client.Limits{SumItems: batch}), client.WithDialer(dialer(func(b []byte) error {
		if o.ByAddress {
			noHandles(b)
		}
		group := writing(b)
		if group == 0 {
			return nil
		}
		if byHandle := group == adscodec.GroupValueByHandle; byHandle == o.ByAddress {
			t.Errorf("a write to the index group %#x, by address: %t", group, o.ByAddress)
		}
		n++
		return before(s, n)
	})))...)
	machine(t, s, 25)
	saved := take(t, d, Options{})
	for i := range saved.Variables {
		saved.Variables[i].Data = dint(i + 1)
	}
	o.Backup = NoBackup
	r, err := saved.Restore(t.Context(), d, o)
	return s, r, err
}

// The program changes, or the PLC goes to another state, between two commands: the ones
// before are written, and nothing more is sent.
func TestRestoreStops(t *testing.T) {
	leakcheck.Check(t)
	for name, tt := range map[string]struct {
		do   func(s *server.Server) error
		want error
	}{
		"program": {func(s *server.Server) error { return s.AddSymbol(server.Symbol{Name: "M.new", Type: "INT"}) }, client.ErrStaleTypes},
		"online change": {func(s *server.Server) error {
			return s.SetValue("TwinCAT_SystemInfoVarList._AppInfo.OnlineChangeCnt", dint(1))
		}, client.ErrStaleTypes},
		"Run": {func(s *server.Server) error { s.SetState(adscodec.DeviceState{ADS: adscodec.StateRun}); return nil }, ErrState},
	} {
		for _, how := range []struct {
			byAddress bool
			each      int // variables of a request
			opts      []client.Option
		}{{false, batch, nil}, {true, batch, nil}, {false, 1, []client.Option{client.WithSingleRequests()}}, {true, 1, []client.Option{client.WithSingleRequests()}}} {
			at := fmt.Sprintf("%s, by address: %t, %d together", name, how.byAddress, how.each)
			s, r, err := steps(t, RestoreOptions{ByAddress: how.byAddress}, func(s *server.Server, n int) error {
				if n == 2 {
					return tt.do(s)
				}
				return nil
			}, how.opts...)
			if !errors.Is(err, tt.want) || r == nil || r.Complete() {
				t.Fatalf("%s: %+v, %v", at, r, err)
			}
			for i, w := range r.Writes {
				want := Written
				if i >= 2*how.each {
					want = NotSent
					holds(t, s, w.Name, dint(0))
				} else {
					holds(t, s, w.Name, dint(i+1))
				}
				if w.Outcome != want || want == NotSent && !errors.Is(w.Err, tt.want) {
					t.Errorf("%s: %+v, want %s", at, w, want)
				}
				// What was read after the program changed can be something else.
				if verified := i < how.each || want == Written && errors.Is(tt.want, ErrState); (w.Verification == Verified) != verified {
					t.Errorf("%s: %+v", at, w)
				}
			}
		}
	}
}

// The connection ends at every request of a restore in turn. What the result says is what
// the device has.
func TestRestoreCut(t *testing.T) {
	leakcheck.Check(t) // of both, which run at the same time
	for name, how := range map[string]error{"not sent": io.ErrClosedPipe, "answer lost": errAnswerLost} {
		t.Run(name, func(t *testing.T) { t.Parallel(); testRestoreCut(t, how) })
	}
}

func testRestoreCut(t *testing.T, how error) {
	seen := map[Outcome]bool{}
	carriedOut := 0 // of the writes whose outcome is unknown
	for at, cut := 1, true; cut; at++ {
		n, begun := 0, false
		cut = false
		s, d := connect(t, client.WithLimits(client.Limits{SumItems: batch}), client.WithDialer(dialer(func([]byte) error {
			if begun {
				if n++; n == at {
					cut = true
					return how
				}
			}
			return nil
		})))
		machine(t, s, 25)
		saved := take(t, d, Options{})
		for i := range saved.Variables {
			saved.Variables[i].Data = dint(i + 1)
		}
		begun = true
		r, err := saved.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup})
		// A connection that ends when the handles are released changes nothing.
		if (err != nil) != cut && (r == nil || !r.Complete()) {
			t.Fatalf("request %d: %v", at, err)
		}
		if r == nil {
			for i := range 25 {
				holds(t, s, fmt.Sprintf("M.v%d", i), dint(0))
			}
			continue
		}
		if r.Complete() != (err == nil) {
			t.Errorf("request %d: complete: %t", at, r.Complete())
		}
		for i, w := range r.Writes {
			seen[w.Outcome] = true
			b, _ := s.Value(w.Name)
			if w.Outcome == OutcomeUnknown && bytes.Equal(b, dint(i+1)) {
				carriedOut++
			}
			switch {
			case w.Outcome == Written && !bytes.Equal(b, dint(i+1)), w.Outcome == NotSent && !bytes.Equal(b, dint(0)), w.Outcome == Refused:
				t.Errorf("request %d: %+v, and the device has % x", at, w, b)
			case w.Outcome != Written && w.Err == nil, w.Verification == Verified && !bytes.Equal(b, dint(i+1)):
				t.Errorf("request %d: %+v", at, w)
			}
		}
	}
	if !seen[Written] || !seen[NotSent] || !seen[OutcomeUnknown] {
		t.Error("some outcomes never came:", seen)
	}
	if (carriedOut > 0) != errors.Is(how, errAnswerLost) {
		t.Errorf("%d writes with an unknown outcome were carried out", carriedOut)
	}
}

// The addresses are used only with the consent of the caller, and only when the device has no
// handles at all.
func TestRestoreNoHandle(t *testing.T) {
	leakcheck.Check(t)
	const handle, address = adscodec.GroupValueByHandle, adscodec.GroupData
	first := func(group uint32) func(b []byte) { // the first of several handles
		return func(b []byte) {
			if asks(b, adscodec.GroupSumReadWrite) && binary.LittleEndian.Uint32(b[48:]) == adscodec.GroupHandleByName {
				binary.LittleEndian.PutUint32(b[48:], group)
			}
		}
	}
	noSum := func(b []byte) {
		if asks(b, adscodec.GroupSumReadWrite) {
			binary.LittleEndian.PutUint32(b[32:], 0x7777)
		}
	}
	one := client.WithSingleRequests()
	for name, tt := range map[string]struct {
		change          func(b []byte)
		opts            []client.Option
		without, agreed uint32 // the group of the writes, without consent and with it; 0 for none
	}{
		"handles":                   {func([]byte) {}, nil, handle, handle},
		"none":                      {noHandles, nil, 0, address},
		"none, single requests":     {noHandles, []client.Option{one}, 0, address},
		"one of two is not given":   {first(0x7777), nil, 0, 0},
		"no sum command for them":   {noSum, nil, handle, handle},
		"no sum command and none":   {func(b []byte) { noSum(b); noHandles(b) }, nil, 0, address},
		"refused":                   {first(0x7778), []client.Option{client.WithLimits(client.Limits{SumItems: 1})}, 0, 0},
		"refused, no sum command":   {func(b []byte) { noSum(b); refused(b) }, nil, 0, 0},
		"refused, single requests":  {refused, []client.Option{one}, 0, 0},
		"in two parts, one without": {first(0x7777), []client.Option{client.WithLimits(client.Limits{SumItems: 2})}, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			for _, agreed := range []bool{false, true} {
				want := tt.without
				if agreed {
					want = tt.agreed
				}
				var groups []uint32
				s, d := connect(t, append([]client.Option{client.WithDialer(dialer(func(b []byte) error {
					tt.change(b)
					if g := writing(b); g != 0 {
						groups = append(groups, g)
					}
					return nil
				}))}, tt.opts...)...)
				if err := s.HandleChange(0x7778, func(context.Context, server.Request) ([]byte, error) { return nil, adscodec.CodeInvalidAccess }); err != nil {
					t.Fatal(err)
				}
				machine(t, s, 3)
				saved := take(t, d, Options{})
				for i := range 3 {
					set(t, s, fmt.Sprintf("M.v%d", i), dint(7))
				}
				kept := 0
				r, err := saved.Restore(t.Context(), d, RestoreOptions{ByAddress: agreed, Backup: func(context.Context, *Snapshot) error { kept++; return nil }})
				if want == 0 {
					problems, ok := errors.AsType[*ProblemsError](err)
					if r != nil || !ok || problems.Problems[0].Status != NoHandle || kept != 0 || len(groups) != 0 {
						t.Errorf("agreed %t: %+v, %v, wrote to %#x", agreed, r, err, groups)
					}
					holds(t, s, "M.v2", dint(7))
					continue
				}
				if err != nil || !r.Complete() || len(r.Writes) != 3 || kept != 1 || len(groups) == 0 {
					t.Fatalf("agreed %t: %+v, %v", agreed, r, err)
				}
				for _, g := range groups {
					if (g == handle) != (want == handle) {
						t.Errorf("agreed %t: a write to %#x", agreed, g)
					}
				}
				for _, v := range r.Plan.Variables {
					if (v.Detail != "") != (want == address) {
						t.Errorf("agreed %t: %+v", agreed, v)
					}
				}
				holds(t, s, "M.v0", dint(0))
			}
		})
	}
}

// The client reads the counter of online changes by a handle, so a device without any needs both
// consents.
func TestRestoreNoHandleAtAll(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t, client.WithSingleRequests(), client.WithDialer(dialer(func(b []byte) error {
		if asks(b, adscodec.GroupHandleByName) {
			binary.LittleEndian.PutUint32(b[32:], 0x7777)
		}
		return nil
	})))
	machine(t, s, 1)
	saved := take(t, d, Options{})
	set(t, s, "M.v0", dint(7))
	o := RestoreOptions{Backup: NoBackup, ByAddress: true}
	if r, err := saved.Restore(t.Context(), d, o); r != nil || !errors.Is(err, client.ErrNoOnlineChangeDetection) {
		t.Errorf("%+v, %v", r, err)
	}
	o.UndetectedOnlineChange = true
	if r, err := saved.Restore(t.Context(), d, o); err != nil || !r.Complete() || len(r.Writes) != 1 {
		t.Errorf("%+v, %v", r, err)
	}
	holds(t, s, "M.v0", dint(0))
}

// refused makes every request for a handle one that the device refuses to us.
func refused(b []byte) {
	if asks(b, adscodec.GroupHandleByName) && !counter(b) {
		binary.LittleEndian.PutUint32(b[32:], 0x7778)
	}
}

// Without an answer to the request for handles, nothing says that the device has none.
func TestRestoreHandleNoAnswer(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t, client.WithDialer(dialer(func(b []byte) error {
		if asks(b, adscodec.GroupSumReadWrite) {
			return errAnswerLost
		}
		if writing(b) != 0 {
			t.Error("a write")
		}
		return nil
	})))
	machine(t, s, 1)
	saved := take(t, d, Options{})
	set(t, s, "M.v0", dint(7))
	if r, err := saved.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup, ByAddress: true}); r != nil || err == nil || errors.Is(err, ErrNotRestorable) {
		t.Errorf("%+v, %v", r, err)
	}
}

// What a name opens has to be what the symbol table says.
func TestRestoreOtherEntry(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t)
	machine(t, s, 1)
	p, err := take(t, d, Options{}).Validate(t.Context(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.symbols[0].Type = "UDINT"
	if err := p.before(t.Context(), d, []int{0}, false); err != nil || p.Variables[0].Status != NoHandle {
		t.Errorf("%+v, %v", p.Variables, err)
	}
	p.symbols[0].Size = 1 << 31
	if err := p.before(t.Context(), d, []int{0}, false); !errors.Is(err, client.ErrLimit) {
		t.Error(err)
	}
}

// The backup has what the device has right before the restore.
func TestRestoreKeepsTheLast(t *testing.T) {
	leakcheck.Check(t)
	var s *server.Server
	changed := false
	s, d := connect(t, client.WithDialer(dialer(func(b []byte) error {
		if !changed && asks(b, adscodec.GroupSumReadWrite) { // the first handle is asked for
			changed = true
			return s.SetValue("M.v0", dint(8))
		}
		return nil
	})))
	machine(t, s, 1)
	saved := take(t, d, Options{})
	set(t, s, "M.v0", dint(7))
	var kept []byte
	r, err := saved.Restore(t.Context(), d, RestoreOptions{Backup: func(_ context.Context, b *Snapshot) error { kept = b.Variables[0].Data; return nil }})
	if err != nil || !r.Complete() || !bytes.Equal(kept, dint(8)) {
		t.Errorf("%+v, %v, kept % x", r, err, kept)
	}
}

// A write that the device acknowledges and that is not there afterwards is no success.
func TestRestoreNotKept(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t)
	machine(t, s, 1)
	saved := take(t, d, Options{})
	p, err := saved.Validate(t.Context(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, byAddress := range []bool{false, true} {
		p.byAddress = byAddress
		a, err := p.open(t.Context(), d, []int{0})
		if err != nil {
			t.Fatal(err)
		}
		a.data[0] = dint(5)
		r := &Result{Plan: p, Writes: []Write{{Name: "M.v0", Outcome: Written, Verification: NotVerified}}}
		if err := a.verify(t.Context(), r.Writes); err != nil || r.Writes[0].Verification != DiffersNow || r.Complete() {
			t.Errorf("%+v, %v", r.Writes, err)
		}
		a.close(t.Context())
	}
	// It cannot be read again.
	p.symbols[0].Group = 0x7777
	a, err := p.open(t.Context(), d, []int{0})
	if err != nil {
		t.Fatal(err)
	}
	r := &Result{Plan: p, Writes: []Write{{Name: "M.v0", Outcome: Written, Verification: NotVerified}}}
	if err := a.verify(t.Context(), r.Writes); err != nil || r.Writes[0].Verification != NotVerified || r.Writes[0].Err == nil || r.Complete() {
		t.Errorf("%+v, %v", r.Writes, err)
	}
}

func TestSettle(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want Outcome
	}{
		{nil, Written},
		{fmt.Errorf("closed: %w", client.ErrNotSent), NotSent},
		{adscodec.CodeInvalidAccess, Refused},
		{errors.Join(client.ErrOutcomeUnknown, adscodec.CodeDeviceTimeout), OutcomeUnknown},
		{io.ErrUnexpectedEOF, OutcomeUnknown},
	} {
		var w Write
		if w.settle(tt.err); w.Outcome != tt.want || !errors.Is(w.Err, tt.err) {
			t.Errorf("%v: %+v", tt.err, w)
		}
	}
}

// A name below an array of the device is found by its index: the other elements, which can
// be very many, are not looked at.
func TestFinderTakesOneElement(t *testing.T) {
	const n = 10_000_000
	types := table(t,
		adscodec.DataType{Name: "T_Buf", Type: "BYTE", DataType: 17, Size: n, Dimensions: []adscodec.Dimension{{Length: n}}},
		adscodec.DataType{Name: "ST_Motor", DataType: 65, Size: 8, Members: []adscodec.DataType{{Name: "speed", Type: "REAL", DataType: 4, Size: 4, Offset: 4}}},
		adscodec.DataType{Name: "T_Motors", Type: "ST_Motor", DataType: 65, Size: 8 * n, Dimensions: []adscodec.Dimension{{Lower: 1, Length: n}}},
	)
	symbols := []adscodec.Symbol{
		{Name: "Main.buf", Type: "T_Buf", Size: n, Group: 0x4040, Offset: 16},
		{Name: "Main.motors", Type: "T_Motors", Size: 8 * n, Group: 0x4040, Offset: 1 << 28},
	}
	var find func(string) (adscodec.Symbol, bool)
	check := func() {
		find = finder(types, symbols)
		for name, want := range map[string]uint32{"Main.buf[9999999]": 16 + 9999999, "MAIN.BUF[0]": 16, "Main.motors[10000000].speed": 1<<28 + 8*9999999 + 4, "Main.motors[1]": 1 << 28} {
			if s, ok := find(name); !ok || s.Offset != want || !strings.EqualFold(s.Name, name) {
				t.Errorf("%s: %+v, %t", name, s, ok)
			}
		}
		for _, name := range []string{"Main.buf[10000000]", "Main.buf.x", "Main.motors[0]", "Main.motors[2].none", "Main.motors[2].speed.x", "Main.none[1]"} {
			if s, ok := find(name); ok {
				t.Errorf("%s: %+v", name, s)
			}
		}
	}
	if looked := testing.AllocsPerRun(1, check); looked > 1000 {
		t.Errorf("%v allocations to find a few names", looked)
	}
}

// A snapshot from a file without the texts of its values is restored as the one with
// them: the same comparison with the device, the same writes, the same bytes in the
// device afterwards. The texts are for people, and no check of a restore reads them.
func TestRestoreWithoutTheTexts(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t)
	machine(t, s, 3)
	file := written(t, take(t, d, Options{}))
	with, err := Read(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	bare := withoutTexts(t, file)
	if bytes.Contains(bare, []byte(`"value"`)) || !bytes.Contains(file, []byte(`"value"`)) {
		t.Fatalf("%s", bare)
	}
	without, err := Read(bytes.NewReader(bare))
	if err != nil {
		t.Fatal(err)
	}
	set(t, s, "M.v0", dint(7))
	set(t, s, "M.v2", dint(9))
	plans := [2]*Plan{}
	for i, saved := range []*Snapshot{with, without} {
		if plans[i], err = saved.Validate(t.Context(), d, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(plans[0].Variables, plans[1].Variables) || !reflect.DeepEqual(statuses(plans[1]), map[string]Status{"M.v0": Differs, "M.v1": Same, "M.v2": Differs}) {
		t.Errorf("%+v\nwant %+v", plans[1].Variables, plans[0].Variables)
	}
	r, err := without.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup})
	if err != nil || !r.Complete() {
		t.Fatalf("%+v, %v", r, err)
	}
	if want := []Write{{"M.v0", Written, Verified, nil}, {"M.v2", Written, Verified, nil}}; !reflect.DeepEqual(r.Writes, want) {
		t.Errorf("%+v", r)
	}
	holds(t, s, "M.v0", dint(0))
	holds(t, s, "M.v2", dint(0))

	// Bytes of another size than the variable and its type have are refused where the
	// file is read, and in a snapshot in memory before the device is asked: nothing is
	// written.
	set(t, s, "M.v0", dint(7))
	short := changed(t, bare, func(c map[string]any) {
		v := c["variables"].([]any)[0].(map[string]any)
		v["hex"], v["size"] = "0000", 2
	})
	if got, err := Read(bytes.NewReader(short)); got != nil || !errors.Is(err, ErrFile) {
		t.Error(err)
	}
	without.Variables[0].Data, without.Variables[0].Symbol.Size = []byte{0, 0}, 2
	if r, err := without.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup}); r != nil || !errors.Is(err, ErrFile) {
		t.Error(r, err)
	}
	without.Variables[0].Data = []byte{0, 0, 0, 0} // and the size that the variable says is not that of its bytes
	if r, err := without.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup}); r != nil || !errors.Is(err, ErrFile) {
		t.Error(r, err)
	}
	// A variable that says another size than the device has for it, with the bytes of
	// an unknown type that no table can contradict: the comparison with the device
	// finds it, and nothing is written.
	without.Variables[0].Symbol.Size, without.Variables[0].Symbol.Type, without.Variables[0].Data = 2, "T_Other", []byte{0, 0}
	if r, err := without.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup}); !errors.Is(err, ErrNotRestorable) {
		t.Error(r, err)
	}
	holds(t, s, "M.v0", dint(7))
}

// Validate goes through a type once, however many variables have it, and says the same of
// each of them.
func TestValidateGoesThroughATypeOnce(t *testing.T) {
	const members, variables = 2000, 300
	of := func(name string) adscodec.DataType {
		d := adscodec.DataType{Name: name, DataType: 65, Size: 4 * members}
		for i := range members {
			d.Members = append(d.Members, adscodec.DataType{Name: fmt.Sprint("m", i), Type: "DINT", DataType: 3, Size: 4, Offset: uint32(4 * i)})
		}
		return d
	}
	hole := of("ST_Hole")
	hole.Members = slices.Delete(hole.Members, members-2, members-1) // bytes that nothing describes
	types := table(t, of("ST_Whole"), hole)
	c := &checked{types: types}
	ask := func(from int) {
		for i := range variables {
			for typ, whole := range map[string]bool{"ST_Whole": true, "ST_Hole": false} {
				v := adscodec.Symbol{Name: fmt.Sprint("Main.v", from+i), Type: typ, DataType: 65, Size: 4 * members}
				if err := c.check(v); (err == nil) != whole || err != nil && !errors.Is(err, adscodec.ErrUnsupportedType) {
					t.Errorf("%s: %v", typ, err)
				}
			}
		}
	}
	ask(0)
	took := measure.Sum(func() any { ask(variables); return nil })
	if took.Allocated > 1<<20 { // going through them each time takes 130 MB
		t.Errorf("%d bytes allocated for types that are known", took.Allocated)
	}
	for _, v := range []adscodec.Symbol{
		{Name: "Main.a", Type: "ST_Hole", DataType: 65, Size: 4 * members},
		{Name: "Main.b", Type: "ST_Whole", DataType: 65, Size: 4 * members, Flags: adscodec.SymbolFlagReference},
		{Name: "Main.c", Type: "ST_Whole", DataType: 65, Size: 4 * members, Flags: adscodec.SymbolFlagReference},
		{Name: "Main.d", Type: "Nothing", DataType: 65, Size: 4},
		{Name: "Main.e", Type: "NOTHING", DataType: 65, Size: 4},
		{Name: "Main.f", Type: "Nothing", DataType: 3, Size: 4}, // a number, as its data type says
		{Name: "Main.g", Type: "Nothing", DataType: 3, Size: 5},
	} {
		if got, want := fmt.Sprint(c.check(v)), fmt.Sprint(types.CheckBytes(v)); got != want {
			t.Errorf("%s: %s, want %s", v.Name, got, want)
		}
	}
}

// The same through Validate: many variables of a large type take about as much as one.
func TestValidateManyOfALargeType(t *testing.T) {
	const members, variables = 2000, 200
	s, d := connect(t)
	machine(t, s, 0)
	typ := adscodec.DataType{Name: "ST_Large", DataType: 65, Size: members}
	for i := range members {
		typ.Members = append(typ.Members, adscodec.DataType{Name: fmt.Sprint("m", i), Type: "BYTE", DataType: 17, Size: 1, Offset: uint32(i)})
	}
	if err := s.AddTypes(typ); err != nil {
		t.Fatal(err)
	}
	for i := range variables {
		if err := s.AddSymbol(server.Symbol{Name: fmt.Sprint("M.v", i), Type: "ST_Large", Persistent: true, Writable: true}); err != nil {
			t.Fatal(err)
		}
	}
	snap := take(t, d, Options{})
	var p *Plan
	var err error
	took := measure.Sum(func() any { p, err = snap.Validate(t.Context(), d, nil); return nil })
	if err != nil || len(p.Variables) != variables || len(p.Problems()) != 0 {
		t.Fatal(p, err)
	}
	if took.Allocated > 10<<20 {
		t.Errorf("%d bytes allocated", took.Allocated)
	}
}
