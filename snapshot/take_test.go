// SPDX-License-Identifier: MIT

package snapshot

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/server"
)

var (
	plc = ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	own = ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}
)

// connect gives a test a device and a client of it.
func connect(t *testing.T, opts ...client.Option) (*server.Server, *client.Device) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s, err := server.New(plc, server.WithRoute(own.NetID, netip.MustParseAddr("127.0.0.1")), server.WithInfo(adscodec.DeviceInfo{Name: "PLC", Major: 3, Minor: 1, Build: 4024}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(); <-s.Done() })
	go func() { _ = s.Serve(ln) }()
	c, err := client.Dial(t.Context(), ln.Addr().String(), append([]client.Option{client.WithLocalAddr(own)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(); <-c.Done() })
	return s, c.Device(plc)
}

// plant adds persistent variables of many kinds, and some that are not.
func plant(t *testing.T, s *server.Server) {
	t.Helper()
	member := func(name, typ string, id, offset, size, flags uint32) adscodec.DataType {
		return adscodec.DataType{Name: name, Type: typ, DataType: id, Offset: offset, Size: size, Flags: flags}
	}
	list := append(axisTypes(),
		adscodec.DataType{Name: "ST_Mixed", DataType: 65, Size: 24, Members: []adscodec.DataType{member("count", "DINT", 3, 0, 4, 0), member("next", "POINTER TO DINT", 65, 8, 8, 0),
			member("on", "BIT", 33, 128, 1, adscodec.TypeFlagBitValues), member("wide", "BIT", 33, 129, 3, adscodec.TypeFlagBitValues), member("prop", "INT", 2, 0, 2, adscodec.TypeFlagProperty)}},
		adscodec.DataType{Name: "ARRAY [0..1] OF ST_Mixed", Type: "ST_Mixed", DataType: 65, Size: 48, Dimensions: []adscodec.Dimension{{Length: 2}}},
		adscodec.DataType{Name: "FB_Kept", DataType: 65, Size: 8, Members: []adscodec.DataType{member("run", "INT", 2, 0, 2, 0), member("hours", "DINT", 3, 4, 4, typePersistent)}},
		adscodec.DataType{Name: "ARRAY [1..2] OF FB_Kept", Type: "FB_Kept", DataType: 65, Size: 16, Dimensions: []adscodec.Dimension{{Lower: 1, Length: 2}}},
		adscodec.DataType{Name: "P_Any", Type: "PVOID", DataType: 65, Size: 8},
	)
	if err := s.AddTypes(list...); err != nil {
		t.Fatal(err)
	}
	for _, v := range []server.Symbol{
		{Name: "Main.axis", Type: "ST_Axis", Persistent: true, Writable: true},
		{Name: "Main.axis.mode", Type: "E_Mode", Persistent: true, Writable: true},
		{Name: "Main.count", Type: "DINT", Data: []byte{5, 0, 0, 0}, Persistent: true, Writable: true},
		{Name: "Main.fixed", Type: "INT", Persistent: true},
		{Name: "Main.mixed", Type: "ARRAY [0..1] OF ST_Mixed", Persistent: true, Writable: true},
		{Name: "Main.kept", Type: "ARRAY [1..2] OF FB_Kept", Writable: true},
		{Name: "Main.any", Type: "P_Any", Persistent: true},
		{Name: "Main.volatile", Type: "INT", Writable: true},
	} {
		if err := s.AddSymbol(v); err != nil {
			t.Fatal(err)
		}
	}
}

func take(t *testing.T, d *client.Device, o Options) *Snapshot {
	t.Helper()
	s, err := Take(t.Context(), d, o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// names returns the variables, and the reason for each that has no value.
func names(s *Snapshot) map[string]string {
	out := map[string]string{}
	for _, v := range s.Variables {
		out[v.Symbol.Name] = v.Missing
	}
	return out
}

const (
	isAddress = "an address, which means nothing after a restart"
	noBytes   = "it has no bytes that can be read on their own"
)

func TestTake(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t)
	plant(t, s)
	got := take(t, d, Options{By: "test"})
	want := map[string]string{"Main.axis.mode": "", "Main.axis.limits": "", "Main.axis.name": "", "Main.axis.wait": "", "Main.axis.raw": "", // raw has a type that nobody describes
		"Main.count": "", "Main.fixed": "", "Main.any": isAddress,
		"Main.mixed[0].count": "", "Main.mixed[0].next": isAddress, "Main.mixed[0].on": noBytes, "Main.mixed[0].wide": noBytes,
		"Main.mixed[1].count": "", "Main.mixed[1].next": isAddress, "Main.mixed[1].on": noBytes, "Main.mixed[1].wide": noBytes,
		"Main.kept[1].hours": "", "Main.kept[2].hours": ""}
	// The server has bits with an address of their own in the group of its symbols.
	for _, v := range got.Variables {
		if v.Symbol.Flags&adscodec.SymbolFlagBitValue != 0 && v.Missing == "" {
			want[v.Symbol.Name] = ""
		}
	}
	if !reflect.DeepEqual(names(got), want) || got.Complete() {
		t.Errorf("%v\nwant %v", names(got), want)
	}
	if want["Main.mixed[0].on"] != "" || want["Main.mixed[0].wide"] == "" {
		t.Error("a bit was not taken, or several were", want)
	}
	if got.Device != (Device{plc, "PLC", "3.1.4024"}) || got.Taken.Commands != 1 || got.Taken.By != "test" || got.Taken.End.Before(got.Taken.Begin) {
		t.Errorf("%+v, %+v", got.Device, got.Taken)
	}
	read, err := Read(bytes.NewReader(written(t, got)))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range Diff(read, got) {
		if d.Status != Same && d.Status != NoValue && (d.Status != TypeUnknown || d.Name != "Main.axis.raw") {
			t.Errorf("%+v", d)
		}
	}
	// It has no type that no variable needs.
	if _, ok := got.Types.Lookup("FB_Kept"); ok {
		t.Error("a type too much")
	}

	got = take(t, d, Options{Patterns: []string{"main.AXIS.limits", "Main.c*", "Main.axis.*", "Main.count"}, Except: []string{"Main.axis.name"}, ReadTwice: true})
	if want := map[string]string{"Main.axis.limits": "", "Main.count": "", "Main.axis.mode": "", "Main.axis.name": "left out", "Main.axis.wait": "", "Main.axis.raw": ""}; !reflect.DeepEqual(names(got), want) || got.Taken.Commands != 2 || got.Taken.Changing != nil {
		t.Errorf("%v, %+v", names(got), got.Taken)
	}
	// The rest of a structure is taken when a part of it is left out.
	if got, again := names(take(t, d, Options{Patterns: []string{"Main.axis"}, Except: []string{"Main.axis.limits[2]"}})), "Main.axis.limits[1]"; got[again] != "" || got["Main.axis.limits[2]"] != "left out" || len(got) != 6 {
		t.Error(got)
	}
	for _, o := range []Options{{Patterns: []string{"Main.nothing"}}, {Except: []string{"Main.nothing"}}} {
		if _, err := Take(t.Context(), d, o); !errors.Is(err, ErrNotFound) {
			t.Error(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Take(ctx, d, Options{}); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

// What the device refuses is in the snapshot, with the reason.
func TestTakeRefused(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t)
	plant(t, s)
	got := take(t, d, Options{Patterns: []string{"Main.count", "Main.fixed"}})
	gone := got.Variables[1]
	gone.Symbol.Group, gone.Data = 0x7777, nil
	list := []Variable{gone, {Symbol: got.Variables[0].Symbol}}
	if n, err := read(t.Context(), d, list); n != 1 || err != nil || list[0].Missing == "" || list[0].Data != nil || list[1].Missing != "" || !bytes.Equal(list[1].Data, []byte{5, 0, 0, 0}) {
		t.Errorf("%d, %v, %+v", n, err, list)
	}
	if err := s.SetValue("Main.count", []byte{6, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	if err := got.again(t.Context(), d); err != nil || !reflect.DeepEqual(got.Taken.Changing, []string{"Main.count"}) || got.Taken.Commands != 2 || got.Variables[0].Data[0] != 5 {
		t.Errorf("%v, %+v", err, got.Taken)
	}
}

// wire calls a function before each write of a client. An error from it ends the connection.
type wire struct {
	net.Conn
	before func(b []byte) error
	lost   *atomic.Bool
}

// errAnswerLost has the device carry out a request whose answer never arrives.
var errAnswerLost = errors.New("the answer is lost")

func (w wire) Write(b []byte) (int, error) {
	if err := w.before(b); errors.Is(err, errAnswerLost) {
		w.lost.Store(true)
	} else if err != nil {
		_ = w.Close()
		return 0, err
	}
	return w.Conn.Write(b)
}

func (w wire) Read(b []byte) (int, error) {
	n, err := w.Conn.Read(b)
	if w.lost.Load() {
		_ = w.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

func dialer(before func(b []byte) error) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := new(net.Dialer).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return wire{c, before, new(atomic.Bool)}, nil
	}
}

// asks reports whether a request is for an index group. The client writes the six bytes of the
// TCP header on their own.
func asks(b []byte, group uint32) bool {
	return len(b) >= 36 && binary.LittleEndian.Uint32(b[32:]) == group
}

// writing returns the index group to which a request writes values first, or 0. The release of
// handles is no such write.
func writing(b []byte) uint32 {
	at := 48 // the first item of a sum command
	if !asks(b, adscodec.GroupSumWrite) {
		if at = 32; len(b) < at || binary.LittleEndian.Uint16(b[16:]) != adscodec.CmdWrite {
			return 0
		}
	}
	if group := binary.LittleEndian.Uint32(b[at:]); group != adscodec.GroupReleaseHandle {
		return group
	}
	return 0
}

// A device that gives less than a variable has: a part of a value is no value.
func TestTakeShort(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t, client.WithSingleRequests())
	if err := s.HandleRead(0x7000, func(_ context.Context, r server.Request) ([]byte, error) { return []byte{1, 2}, nil }); err != nil {
		t.Fatal(err)
	}
	list := []Variable{{Symbol: adscodec.Symbol{Group: 0x7000, Size: 4}}, {Symbol: adscodec.Symbol{Group: 0x7000, Size: 2}}}
	n, err := read(t.Context(), d, list)
	if n != 2 || err != nil || list[0].Data != nil || list[0].Missing != "the device gave 2 bytes of 4" || list[1].Missing != "" || !bytes.Equal(list[1].Data, []byte{1, 2}) {
		t.Errorf("%d, %v, %+v", n, err, list)
	}
	// It is not verified either, and no value to keep before a restore.
	a := access{d: d, at: []adscodec.Symbol{list[0].Symbol}, data: [][]byte{{1, 2, 0, 0}}}
	if a.types, err = d.Types(t.Context()); err != nil {
		t.Fatal(err)
	}
	writes := []Write{{Outcome: Written, Verification: NotVerified}}
	if err := a.verify(t.Context(), writes); err != nil || writes[0].Verification != NotVerified || writes[0].Err == nil {
		t.Errorf("%+v, %v", writes, err)
	}
	p := &Plan{types: a.types, byAddress: true, symbols: a.at, Variables: []Difference{{Status: Differs, Old: a.data[0]}}}
	if err := p.before(t.Context(), d, []int{0}, true); err != nil || len(p.Problems()) != 1 || p.Variables[0].Status != Missing {
		t.Errorf("%+v, %v", p.Variables, err)
	}
}

// Each variable is a request of its own, and counted.
func TestTakeSingle(t *testing.T) {
	leakcheck.Check(t)
	s, d := connect(t, client.WithSingleRequests())
	machine(t, s, 3)
	if got := take(t, d, Options{}); got.Taken.Commands != 3 || !got.Complete() {
		t.Errorf("%+v", got)
	}
}

// The program must not change while it is read.
func TestTakeChanged(t *testing.T) {
	leakcheck.Check(t)
	var s *server.Server
	s, d := connect(t, client.WithDialer(dialer(func(b []byte) error {
		if asks(b, adscodec.GroupSumRead) {
			return s.AddSymbol(server.Symbol{Name: "Main.new", Type: "INT"})
		}
		return nil
	})))
	plant(t, s)
	if got, err := Take(t.Context(), d, Options{}); !errors.Is(err, client.ErrStaleTypes) || got != nil {
		t.Error(got, err)
	}
}

// The connection ends before each request in turn: there is an error and never half a
// snapshot.
func TestTakeCut(t *testing.T) {
	leakcheck.Check(t)
	for at := 1; ; at++ {
		n := 0
		s, d := connect(t, client.WithDialer(dialer(func([]byte) error {
			if n++; n == at {
				return io.ErrClosedPipe
			}
			return nil
		})))
		plant(t, s)
		got, err := Take(t.Context(), d, Options{ReadTwice: true})
		if err == nil {
			if n >= at || at < 8 {
				t.Errorf("a snapshot, although request %d of %d was not sent", at, n)
			}
			return
		}
		if got != nil {
			t.Error("a snapshot and an error")
		}
	}
}

// What the picker does with tables that are larger or stranger than those of a device here.
func TestPicker(t *testing.T) {
	t.Parallel()
	array := func(typ string, size, n uint32) adscodec.DataType {
		return adscodec.DataType{Name: "T_Many", Type: typ, DataType: 65, Size: size * n, Dimensions: []adscodec.Dimension{{Length: n}}}
	}
	member := func(name, typ string, offset, size, flags uint32) adscodec.DataType {
		return adscodec.DataType{Name: name, Type: typ, DataType: 65, Offset: offset, Size: size, Flags: flags}
	}
	const many = MaxVariables + 1
	kept := adscodec.DataType{Name: "T_Kept", DataType: 65, Size: 1, Members: []adscodec.DataType{member("a", "BYTE", 0, 1, typePersistent)}}
	pointer := adscodec.DataType{Name: "T_Pointer", DataType: 65, Size: 4, Members: []adscodec.DataType{member("p", "POINTER TO INT", 0, 4, 0)}}
	property := adscodec.DataType{Name: "T_Property", DataType: 65, Size: 4, Members: []adscodec.DataType{member("p", "INT", 0, 2, adscodec.TypeFlagProperty)}}
	reference := adscodec.DataType{Name: "T_Reference", Type: "UDINT", DataType: 19, Size: 4, Flags: 1 << 2}
	itself := adscodec.DataType{Name: "T_Itself", Type: "T_Itself", DataType: 65, Size: 4}
	deep := []adscodec.DataType{{Name: "T0", Type: "INT", DataType: 2, Size: 2}}
	for i := range maxDepth + 5 {
		deep = append(deep, adscodec.DataType{Name: fmt.Sprintf("T%d", i+1), Type: fmt.Sprintf("T%d", i), DataType: 65, Size: 2})
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	one := []string{"M.x"}
	for name, tt := range map[string]struct {
		ctx    context.Context
		types  []adscodec.DataType
		limits adscodec.TypeLimits
		typ    string
		o      Options
		looked int
		bytes  uint64
		want   error
		names  map[string]string
	}{
		"persistent parts":     {types: []adscodec.DataType{kept, array("T_Kept", 1, many)}, typ: "T_Many", want: ErrLimit},
		"elements":             {types: []adscodec.DataType{array("BYTE", 1, many)}, typ: "T_Many", o: Options{Patterns: []string{"M.x[*]"}}, want: ErrLimit},
		"addresses":            {types: []adscodec.DataType{pointer, array("T_Pointer", 4, many)}, typ: "T_Many", o: Options{Patterns: one}, want: ErrLimit},
		"looking for parts":    {types: []adscodec.DataType{kept, array("T_Kept", 1, 9)}, typ: "T_Many", looked: maxLooked - 5, want: ErrLimit},
		"looking at addresses": {types: []adscodec.DataType{pointer, array("T_Pointer", 4, 9)}, typ: "T_Many", o: Options{Patterns: one}, looked: maxLooked - 5, want: ErrLimit},
		"values":               {types: []adscodec.DataType{array("BYTE", 1, 9)}, typ: "T_Many", o: Options{Patterns: one}, bytes: maxBytes - 8, want: ErrLimit},
		"values, just":         {types: []adscodec.DataType{array("BYTE", 1, 9)}, typ: "T_Many", o: Options{Patterns: one}, bytes: maxBytes - 9, names: map[string]string{"M.x": ""}},
		"values left out":      {types: []adscodec.DataType{array("BYTE", 1, 9)}, typ: "T_Many", o: Options{Patterns: one, Except: one}, bytes: maxBytes, names: map[string]string{"M.x": "left out"}},
		"canceled":             {ctx: canceled, types: []adscodec.DataType{pointer, array("T_Pointer", 4, 9)}, typ: "T_Many", o: Options{Patterns: one}, looked: 1020, want: context.Canceled},
		"pattern":              {types: []adscodec.DataType{array("BYTE", 1, 9)}, limits: adscodec.TypeLimits{Values: 5}, typ: "T_Many", o: Options{Patterns: []string{"M.x[8]"}}, want: adscodec.ErrTypeLimit},
		"exception":            {types: []adscodec.DataType{array("BYTE", 1, 9)}, limits: adscodec.TypeLimits{Values: 5}, typ: "T_Many", o: Options{Patterns: one, Except: []string{"M.x[8]"}}, want: adscodec.ErrTypeLimit},
		"deep":                 {types: deep, limits: adscodec.TypeLimits{Depth: 200}, typ: deep[len(deep)-1].Name, o: Options{Patterns: one}, want: adscodec.ErrTypeLimit},
		"no parts":             {types: []adscodec.DataType{property}, typ: "T_Property", o: Options{Patterns: one}, names: map[string]string{"M.x": "its type is not described"}},
		"flag of the type":     {types: []adscodec.DataType{reference}, typ: "T_Reference", o: Options{Patterns: one}, names: map[string]string{"M.x": isAddress}},
		"itself":               {types: []adscodec.DataType{itself}, typ: "T_Itself", o: Options{Patterns: one}, names: map[string]string{"M.x": ""}},
	} {
		types, err := adscodec.NewTypes(tt.types, tt.limits)
		if err != nil {
			t.Fatal(name, err)
		}
		if tt.ctx == nil {
			tt.ctx = t.Context()
		}
		p := newPicker(tt.ctx, types)
		p.looked, p.bytes = tt.looked, tt.bytes
		size := tt.types[len(tt.types)-1].Size
		list, _, err := p.pick([]adscodec.Symbol{{Name: "M.x", Type: tt.typ, Size: size, DataType: 65, Group: adscodec.GroupMemory}}, tt.o)
		if !errors.Is(err, tt.want) || tt.names != nil && !reflect.DeepEqual(names(&Snapshot{Variables: list}), tt.names) {
			t.Errorf("%s: %d variables, %v", name, len(list), err)
		}
	}
	// A symbol of another size than its type has no value of the type. It is missing, and
	// the others are taken.
	types, err := adscodec.NewTypes([]adscodec.DataType{array("BYTE", 1, 9)}, adscodec.TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	symbols := []adscodec.Symbol{
		{Name: "M.a", Type: "T_Many", Size: 9, DataType: 65}, {Name: "M.b", Type: "T_Many", Size: 8, DataType: 65},
		{Name: "M.c", Type: "INT", Size: 4, DataType: 2}, {Name: "M.d", Type: "T_Unknown", Size: 3, DataType: 65},
	}
	want := map[string]string{"M.a": "", "M.b": "it has 8 bytes, and its type T_Many has 9", "M.c": "it has 4 bytes, and its type INT has 2", "M.d": ""}
	p := newPicker(t.Context(), types)
	if list, _, err := p.pick(symbols, Options{Patterns: []string{"M.*"}}); err != nil || p.bytes != 12 || !reflect.DeepEqual(names(&Snapshot{Variables: list}), want) {
		t.Error(list, p.bytes, err)
	}
	for _, types := range []*adscodec.Types{table(t).WithUTF8Strings(), table(t).WithUnknownStrings()} {
		if got, err := used(types, nil); err != nil || got.StringEncoding() != types.StringEncoding() {
			t.Error(got, err)
		}
	}
	if n, err := read(t.Context(), new(client.Client).Device(plc), []Variable{{Symbol: adscodec.Symbol{Size: 1 << 31}}}); n != 0 || !errors.Is(err, client.ErrLimit) {
		t.Error(n, err)
	}
}
