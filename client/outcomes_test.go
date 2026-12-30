// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"encoding/binary"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/measure"
)

// An answer of the device of this test, the same for every request.
type answering int

const (
	usable      answering = iota // no error and as many bytes of zero as were asked for
	deviceError                  // an ADS error code
	nothing                      // no error, and nothing after it
	tooMuch                      // no error, and 64 bytes of 0xFF with their length in front
	silence                      // no answer
)

// answerAll answers every request on conn in one way.
func answerAll(conn net.Conn, how answering) {
	head := make([]byte, 6+ams.HeaderLen)
	for {
		if _, err := io.ReadFull(conn, head); err != nil {
			return
		}
		h, _ := ams.ParseHeader(head[6:])
		data := make([]byte, h.Length)
		if _, err := io.ReadFull(conn, data); err != nil {
			return
		}
		if how == silence {
			continue
		}
		var b []byte
		switch {
		case how == deviceError:
			b = make([]byte, 4)
			switch h.Command {
			case adscodec.CmdRead, adscodec.CmdReadWrite, adscodec.CmdReadState, adscodec.CmdAddNotification:
				b = make([]byte, 8)
			case adscodec.CmdReadDeviceInfo:
				b = make([]byte, 24)
			}
			binary.LittleEndian.PutUint32(b, 0x701) // service is not supported
		case how == nothing:
			b = make([]byte, 4)
		case how == tooMuch:
			b = slices.Repeat([]byte{0xFF}, 72)
			binary.LittleEndian.PutUint32(b, 0)
			binary.LittleEndian.PutUint32(b[4:], 64)
		case h.Command == adscodec.CmdRead && len(data) >= 12:
			n := binary.LittleEndian.Uint32(data[8:])
			b = make([]byte, 8+n)
			binary.LittleEndian.PutUint32(b[4:], n)
		case h.Command == adscodec.CmdReadWrite && len(data) >= 12:
			n := binary.LittleEndian.Uint32(data[8:])
			b = make([]byte, 8+n)
			binary.LittleEndian.PutUint32(b[4:], n)
		case h.Command == adscodec.CmdReadDeviceInfo:
			b = make([]byte, 24)
		case h.Command == adscodec.CmdReadState, h.Command == adscodec.CmdAddNotification:
			b = make([]byte, 8)
		default:
			b = make([]byte, 4)
		}
		h.Target, h.Source = h.Source, h.Target
		h.StateFlags |= adscodec.FlagResponse
		h.Length = uint32(len(b))
		frame := binary.LittleEndian.AppendUint32(make([]byte, 2, 6+ams.HeaderLen+len(b)), uint32(ams.HeaderLen+len(b)))
		frame = append(h.Append(frame), b...)
		if _, err := conn.Write(frame); err != nil {
			return
		}
	}
}

// outcomes is the sum of the counters of how requests ended.
func outcomes(s Stats) uint64 {
	return s.DeviceErrors + s.Timeouts + s.Cancelled + s.ConnectionLost + s.NotSent + s.Invalid
}

// The types of the package with calls that take a context, and are not in the table of
// [TestEveryCallCountsItsRequests]. What only an answer of a device gives, a type table
// of this connection and what is opened with it, and a subscription, is called by
// [TestCallsOnWhatADeviceGaveCountTheirRequests], with the calls of a device that take
// one of them. A session makes its requests with the calls of the client that it has
// then, and counts in it.
var (
	givenByADevice = []string{"MethodHandle", "Subscription", "Types", "Variable", "Symbol", "ReadOnlySymbol", "ReadOnlyVariable"}
	withADevice    = []string{"Device.OpenMethod", "Device.CallMethod", "Device.SumUnsubscribe"}
	notCalledHere  = []string{"Session", "SessionSubscription"}
)

// argument makes a value for a parameter of a call, with which the call asks for a request.
func argument(t reflect.Type, method string, h *Handle) reflect.Value {
	switch v := reflect.New(t).Elem(); t.Kind() {
	case reflect.String:
		v.SetString("Main.x")
		switch {
		case strings.HasSuffix(method, "Address"):
			v.SetString("%MD10")
		case method == "DeleteKey", method == "SetValue":
			v.SetString(`Software\Key`)
		}
		return v
	case reflect.Bool:
		v.SetBool(true) // such as the confirmation of a call that can stop a machine
		return v
	case reflect.Int, reflect.Int64, reflect.Int32:
		if t == reflect.TypeFor[time.Duration]() {
			v.SetInt(int64(time.Second))
		} else {
			v.SetInt(4)
		}
		return v
	case reflect.Uint32, reflect.Uint16, reflect.Uint8, reflect.Uint64:
		v.SetUint(1)
		switch method {
		case "AreaSize":
			v.SetUint(uint64(adscodec.GroupMemorySize))
		case "SetValue":
			v.SetUint(4) // a registry value of four bytes
		}
		if t == reflect.TypeFor[adscodec.RegistryRoot]() {
			v.SetUint(1)
		}
		return v
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			v.SetBytes(make([]byte, 4))
			return v
		}
		v = reflect.MakeSlice(t, 1, 1)
		v.Index(0).Set(argument(t.Elem(), method, h))
		return v
	case reflect.Struct:
		if t == reflect.TypeFor[time.Time]() {
			return reflect.ValueOf(time.Unix(1_800_000_000, 0))
		}
		for i := range t.NumField() {
			if name := t.Field(i).Name; strings.HasPrefix(name, "Queue") || name == "Reset" {
				continue // the default, and what stands in place of another field
			}
			if f := v.Field(i); f.CanSet() && f.Kind() != reflect.Interface && f.Kind() != reflect.Map && f.Kind() != reflect.Chan {
				f.Set(argument(f.Type(), method, h))
			}
		}
		return v
	case reflect.Interface:
		switch t {
		case reflect.TypeFor[io.Writer]():
			v.Set(reflect.ValueOf(io.Discard))
		case reflect.TypeFor[io.Reader]():
			v.Set(reflect.ValueOf(strings.NewReader("data")))
		}
		return v
	case reflect.Func: // a handler
		return reflect.MakeFunc(t, func([]reflect.Value) []reflect.Value { return nil })
	case reflect.Pointer:
		if t == reflect.TypeFor[*Handle]() {
			return reflect.ValueOf(h)
		}
		return v
	default:
		return v
	}
}

// counting is a state of a device and a client, and what the counters of a call are in it.
type counting struct {
	name     string
	how      answering
	opts     []Option
	before   func(c *Client, cancel context.CancelFunc)
	expected func(t *testing.T, call string, sent uint64, d Stats, err error, asks bool)
}

// countingStates are the states that a call is made in, with what it must count there.
func countingStates() []counting {
	only := func(t *testing.T, call, name string, got, all uint64) {
		t.Helper()
		if got != all {
			t.Errorf("%s: %d outcomes, of which %d are %s", call, all, got, name)
		}
	}
	return []counting{
		{name: "an answer", how: usable, expected: func(t *testing.T, call string, sent uint64, d Stats, err error, _ bool) {
			if n := outcomes(d); err == nil && n != 0 || n > sent || err != nil && sent == 1 && n != 1 {
				t.Errorf("%s: %d requests, %d outcomes, %v", call, sent, n, err)
			}
			only(t, call, "invalid", d.Invalid, outcomes(d))
		}},
		{name: "an error of the device", how: deviceError, expected: func(t *testing.T, call string, sent uint64, d Stats, err error, _ bool) {
			if outcomes(d) != sent {
				t.Errorf("%s: %d requests, %d outcomes, %v", call, sent, outcomes(d), err)
			}
			only(t, call, "device errors", d.DeviceErrors, outcomes(d))
		}},
		{name: "an answer with nothing", how: nothing, expected: func(t *testing.T, call string, sent uint64, d Stats, err error, _ bool) {
			if n := outcomes(d); err == nil && n != 0 || n > sent || err != nil && sent == 1 && n != 1 || err != nil && sent > 0 && n == 0 {
				t.Errorf("%s: %d requests, %d outcomes, %v", call, sent, n, err)
			}
			only(t, call, "invalid", d.Invalid, outcomes(d))
		}},
		{name: "an answer with more than fits", how: tooMuch, expected: func(t *testing.T, call string, sent uint64, d Stats, err error, _ bool) {
			if n := outcomes(d); err == nil && n != 0 || n > sent || err != nil && sent == 1 && n != 1 || err != nil && sent > 0 && n == 0 {
				t.Errorf("%s: %d requests, %d outcomes, %v", call, sent, n, err)
			}
			only(t, call, "invalid", d.Invalid, outcomes(d))
		}},
		{name: "no answer", how: silence, opts: []Option{WithRequestTimeout(5 * time.Millisecond)}, expected: func(t *testing.T, call string, sent uint64, d Stats, err error, _ bool) {
			// One more when the time was over before the last request left.
			unsent := errors.Is(err, ErrNotSent) && outcomes(d) == sent+1
			if outcomes(d) != sent && !unsent || err == nil && sent > 0 {
				t.Errorf("%s: %d requests, %d outcomes, %v", call, sent, outcomes(d), err)
			}
			only(t, call, "timeouts", d.Timeouts, outcomes(d))
		}},
		{name: "a context that was cancelled", how: usable, before: func(_ *Client, cancel context.CancelFunc) { cancel() }, expected: func(t *testing.T, call string, sent uint64, d Stats, err error, asks bool) {
			if n := outcomes(d); sent != 0 || asks && n == 0 || err == nil && n != 0 {
				t.Errorf("%s: %d requests, %d outcomes, %v", call, sent, n, err)
			}
			only(t, call, "cancelled", d.Cancelled, outcomes(d))
		}},
		{name: "a connection that ended", how: usable, before: func(c *Client, _ context.CancelFunc) { _ = c.Close() }, expected: func(t *testing.T, call string, sent uint64, d Stats, err error, asks bool) {
			if n := outcomes(d); sent != 0 || asks && n == 0 || err == nil && n != 0 {
				t.Errorf("%s: %d requests, %d outcomes, %v", call, sent, n, err)
			}
			only(t, call, "connection lost", d.ConnectionLost, outcomes(d))
		}},
		{name: "no memory for a request", how: usable, opts: []Option{WithLimits(Limits{Memory: 1})}, expected: func(t *testing.T, call string, sent uint64, d Stats, err error, asks bool) {
			if n := outcomes(d); sent != 0 || asks && n == 0 || err == nil && n != 0 {
				t.Errorf("%s: %d requests, %d outcomes, %v", call, sent, n, err)
			}
			only(t, call, "not sent", d.NotSent, outcomes(d))
		}},
	}
}

// Every call of a client, a device and the services of a device that takes a context is
// made here against a device that answers in one way, and a client in one state. Each
// request that was sent and did not give the call what it asked for counts in one of the
// outcomes, and none counts twice; a request that was not sent counts once too. The calls
// are found in the types, and the types in the source of the package: a new one is
// called here, or the test fails for it.
func TestEveryCallCountsItsRequests(t *testing.T) {
	states := countingStates()
	receivers := func(c *Client) []any {
		d, sys, master := c.Device(plcAddr), c.SystemService(plcAddr.NetID), c.EtherCATMaster(plcAddr.NetID)
		_, of := d.hold(context.Background())
		return []any{
			c, d, sys, sys.Diagnosis(), sys.Files(), sys.Registry(), master, master.Slave(1001),
			c.IO(plcAddr.NetID), c.Log(plcAddr.NetID), c.NC(plcAddr.NetID), c.NC(plcAddr.NetID).Axis(1),
			c.Realtime(plcAddr.NetID), c.Task(plcAddr), c.RouterService(plcAddr.NetID), c.Licenses(plcAddr.NetID),
			&Handle{d: d, of: of, handle: 1, symbol: adscodec.Symbol{Name: "Main.x", Size: 4}},
		}
	}
	// Those that end the client, or wait for its end, ask for nothing. The others are
	// called by the test of what a device gave.
	without := append([]string{"Client.Shutdown", "Client.Wait"}, withADevice...)
	// Those that go on to a limit of the client with a device that always has more.
	endless := []string{"Files.ReadFile", "Registry.Keys", "EtherCATMaster.Slaves"}
	// A message for the log of a device has no answer, and ends when it is sent.
	oneWay := []string{"Log.Write"}
	asks := map[string]bool{}
	var types []string
	for _, st := range states {
		t.Run(st.name, func(t *testing.T) {
			for i := 0; ; i++ {
				near, far := net.Pipe()
				go answerAll(far, st.how)
				opts := append([]Option{WithLocalAddr(localAddr), WithDialer(func(context.Context, string, string) (net.Conn, error) { return near, nil })}, st.opts...)
				total := new(counters) // as the one of a session, which has to count the same
				opts = append(opts, func(c *config) { c.total = total })
				c, err := Dial(t.Context(), "192.0.2.10", opts...)
				if err != nil {
					t.Fatal(err)
				}
				all := receivers(c)
				if i == 0 && types == nil {
					for _, r := range all {
						types = append(types, reflect.TypeOf(r).Elem().Name())
					}
				}
				// One client for each call: what a call leaves behind does not count for the next.
				var calls []reflect.Value
				var names []string
				for _, r := range all {
					v := reflect.ValueOf(r)
					for m := range v.NumMethod() {
						if ft := v.Type().Method(m).Type; ft.NumIn() > 1 && ft.In(1) == reflect.TypeFor[context.Context]() {
							calls, names = append(calls, v.Method(m)), append(names, v.Type().Elem().Name()+"."+v.Type().Method(m).Name)
						}
					}
				}
				if i >= len(calls) {
					_ = c.Close()
					break
				}
				call, name := calls[i], names[i]
				if measure.Race && st.name == "an answer" && slices.Contains(endless, name) {
					_ = c.Close() // tens of thousands of requests: without the race detector only
					asks[name] = true
					continue
				}
				if slices.Contains(without, name) {
					_ = c.Close()
					continue
				}
				ctx, cancel := context.WithCancel(t.Context())
				if st.before != nil {
					st.before(c, cancel)
				}
				in := []reflect.Value{reflect.ValueOf(ctx)}
				for p := 1; p < call.Type().NumIn(); p++ {
					if call.Type().IsVariadic() && p == call.Type().NumIn()-1 {
						break
					}
					in = append(in, argument(call.Type().In(p), name[strings.Index(name, ".")+1:], all[len(all)-1].(*Handle)))
				}
				before := c.Stats()
				out := call.Call(in)
				after := c.Stats()
				cancel()
				var both Stats
				total.load(&both)
				if outcomes(both) < outcomes(after) || both.Requests < after.Requests {
					t.Errorf("%s: the client counted %+v, and its session %+v", name, after, both)
				}
				err, _ = out[len(out)-1].Interface().(error)
				d := Stats{
					DeviceErrors: after.DeviceErrors - before.DeviceErrors, Timeouts: after.Timeouts - before.Timeouts,
					Cancelled: after.Cancelled - before.Cancelled, ConnectionLost: after.ConnectionLost - before.ConnectionLost,
					NotSent: after.NotSent - before.NotSent, Invalid: after.Invalid - before.Invalid,
				}
				sent := after.Requests - before.Requests
				if st.how == usable && st.before == nil && st.opts == nil || st.how == deviceError {
					asks[name] = asks[name] || sent > 0
				}
				if slices.Contains(oneWay, name) && err == nil && outcomes(d) == 0 {
					_ = c.Close()
					continue
				}
				st.expected(t, name, sent, d, err, asks[name])
				_ = c.Close()
			}
		})
	}
	// Every type with such a call is in the table, or is named as one that is not.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !fn.Name.IsExported() || len(fn.Type.Params.List) == 0 {
				continue
			}
			if sel, ok := fn.Type.Params.List[0].Type.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Context" {
				continue
			}
			recv := fn.Recv.List[0].Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			if index, ok := recv.(*ast.IndexExpr); ok {
				recv = index.X
			}
			if id, ok := recv.(*ast.Ident); ok && !slices.Contains(types, id.Name) && !slices.Contains(givenByADevice, id.Name) && !slices.Contains(notCalledHere, id.Name) {
				t.Errorf("%s.%s is not called by this test", id.Name, fn.Name.Name)
			}
		}
	}
	for name, asked := range asks {
		if !asked {
			t.Errorf("%s asked for no request: the test has no arguments for it", name)
		}
	}
}

// The calls that need what only an answer of a device gives are made here, each against a
// device that has a type table with a method, a variable and a subscription, and that
// answers every request after those in one way, with a client in one state: the calls of
// a type table, of a method that was opened, of a variable that was opened and of a
// subscription, and those of a device that take one of them. They count as the others
// do. The calls are found in the types, so a new one is called here. Two states of the
// other test are not here: an answer that is no answer of its kind is one that this
// device does not make, and a client without memory for a request cannot ask for what
// the calls need.
func TestCallsOnWhatADeviceGaveCountTheirRequests(t *testing.T) {
	type call struct {
		name string
		do   func(ctx context.Context) error
	}
	special := map[string][]any{
		"MethodHandle.Call":         {inputs},
		"Variable.ReadInto":         {new(any)},
		"Variable.Write":            {any(int16(5))},
		"Symbol.Write":              {any(int16(5))},
		"ReadOnlyVariable.ReadInto": {new(any)},
	}
	// It waits for the end of a subscription, and asks for nothing.
	without := []string{"Subscription.Wait"}
	asks, called := map[string]bool{}, map[string]bool{}
	for _, st := range countingStates() {
		mode, here := map[answering]int32{usable: 0, deviceError: 1, silence: 2}[st.how]
		if !here || st.name == "no memory for a request" {
			continue
		}
		t.Run(st.name, func(t *testing.T) {
			for i, total := 0, 1; i < total; i++ {
				run(t, []Option{WithRequestTimeout(5 * time.Millisecond)}, func(t *testing.T, c *Client, d *device) {
					p := methodProgram(t)
					p.around = map[string]adscodec.Symbol{"x": p.entry, "y": {Name: "y", Type: "INT", Size: 2, DataType: 2}}
					p.vars["y"] = []byte{1, 0}
					var how atomic.Int32
					p.fail, p.silent = func(int) bool { return how.Load() == 1 }, func(int) bool { return how.Load() == 2 }
					go p.run(t, d, nil)
					dev := c.Device(plcAddr)
					types, err := dev.Types(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					m, err := dev.OpenMethod(t.Context(), types, "x", "START")
					if err != nil {
						t.Fatal(err)
					}
					v, err := Open[any](t.Context(), types, "y")
					if err != nil {
						t.Fatal(err)
					}
					subscription, err := dev.Subscribe(t.Context(), SubscribeRequest{Length: 1}, func(Sample) {})
					if err != nil {
						t.Fatal(err)
					}
					calls := []call{
						{"Device.OpenMethod", func(ctx context.Context) error { _, err := dev.OpenMethod(ctx, types, "x", "START"); return err }},
						{"Device.CallMethod", func(ctx context.Context) error {
							_, err := dev.CallMethod(ctx, types, "x", "START", inputs)
							return err
						}},
						{"Device.SumUnsubscribe", func(ctx context.Context) error {
							_, err := dev.SumUnsubscribe(ctx, []*Subscription{subscription})
							return err
						}},
					}
					symbol := NewSymbol[any]("y", "INT")
					readOnly := symbol.ReadOnly()
					fixed, err := readOnly.Open(t.Context(), types)
					if err != nil {
						t.Fatal(err)
					}
					for _, r := range []any{types, m, v, subscription, &symbol, &readOnly, fixed} {
						rv := reflect.ValueOf(r)
						kind, _, _ := strings.Cut(rv.Type().Elem().Name(), "[")
						for n := range rv.NumMethod() {
							method, name := rv.Method(n), kind+"."+rv.Type().Method(n).Name
							if ft := method.Type(); ft.NumIn() == 0 || ft.In(0) != reflect.TypeFor[context.Context]() || slices.Contains(without, name) {
								continue
							}
							calls = append(calls, call{name, func(ctx context.Context) error {
								in := []reflect.Value{reflect.ValueOf(ctx)}
								if method.Type().NumIn() > 1 && method.Type().In(1) == reflect.TypeFor[Source]() {
									in = append(in, reflect.ValueOf(types))
								}
								for _, a := range special[name] {
									in = append(in, reflect.ValueOf(a))
								}
								for p := len(in); p < method.Type().NumIn(); p++ {
									in = append(in, argument(method.Type().In(p), rv.Type().Method(n).Name, nil))
								}
								out := method.Call(in)
								err, _ := out[len(out)-1].Interface().(error)
								return err
							}})
						}
					}
					total = len(calls)
					one := calls[i]
					called[one.name] = true
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					how.Store(mode)
					if st.before != nil {
						st.before(c, cancel)
					}
					before := c.Stats()
					err = one.do(ctx)
					after := c.Stats()
					delta := Stats{
						DeviceErrors: after.DeviceErrors - before.DeviceErrors, Timeouts: after.Timeouts - before.Timeouts,
						Cancelled: after.Cancelled - before.Cancelled, ConnectionLost: after.ConnectionLost - before.ConnectionLost,
						NotSent: after.NotSent - before.NotSent, Invalid: after.Invalid - before.Invalid,
					}
					sent := after.Requests - before.Requests
					if st.before == nil && st.how != silence {
						asks[one.name] = asks[one.name] || sent > 0
					}
					if strings.HasSuffix(one.name, "nsubscribe") && st.name == "a connection that ended" && err == nil && sent+outcomes(delta) == 0 {
						return // the subscription ended with the connection: there is nothing to ask for
					}
					if err != nil && st.before == nil && st.how == usable {
						t.Errorf("%s: %v", one.name, err)
					}
					st.expected(t, one.name, sent, delta, err, asks[one.name])
				})
			}
		})
	}
	for _, name := range withADevice {
		if !called[name] {
			t.Errorf("%s is not called by this test", name)
		}
	}
	for _, kind := range givenByADevice {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(called)), func(name string) bool { return strings.HasPrefix(name, kind+".") }) {
			t.Errorf("no call of %s is made by this test", kind)
		}
	}
	for name, asked := range asks {
		if !asked {
			t.Errorf("%s asked for no request: the test has no arguments for it", name)
		}
	}
}
