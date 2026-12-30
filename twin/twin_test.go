// SPDX-License-Identifier: MIT

package twin_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/tmc"
	"github.com/otfabric/go-ads/twin"
)

const press = `<TcModuleClass><DataTypes>
<DataType><Name>E_State</Name><BitSize>16</BitSize><BaseType>INT</BaseType>
 <EnumInfo><Text>Idle</Text><Enum>0</Enum></EnumInfo><EnumInfo><Text>Run</Text><Enum>1</Enum></EnumInfo></DataType>
<DataType><Name>ST_Limits</Name><BitSize>128</BitSize>
 <SubItem><Name>fLow</Name><Type>LREAL</Type><BitSize>64</BitSize><BitOffs>0</BitOffs><Default><Value>5</Value></Default></SubItem>
 <SubItem><Name>tMax</Name><Type>TIME</Type><BitSize>32</BitSize><BitOffs>64</BitOffs></SubItem>
 <SubItem><Name>dBuilt</Name><Type>DT</Type><BitSize>32</BitSize><BitOffs>96</BitOffs></SubItem></DataType>
<DataType><Name>FB_Press</Name><BitSize>64</BitSize><SubItem><Name>n</Name><Type>INT</Type><BitSize>16</BitSize><BitOffs>0</BitOffs></SubItem>
 <Method><Name RpcEnable="plc">Reset</Name><ReturnType>BOOL</ReturnType><ReturnBitSize>8</ReturnBitSize></Method>
 <Method><Name RpcEnable="plc">Other</Name><ReturnType>BOOL</ReturnType><ReturnBitSize>8</ReturnBitSize></Method></DataType>
<DataType><Name>PlcAppSystemInfo</Name><BitSize>64</BitSize><SubItem><Name>OnlineChangeCnt</Name><Type>UDINT</Type><BitSize>32</BitSize><BitOffs>0</BitOffs></SubItem>
 <SubItem><Name>AppTimestamp</Name><Type>DT</Type><BitSize>32</BitSize><BitOffs>32</BitOffs></SubItem></DataType>
</DataTypes><Modules><Module><DataAreas><DataArea><AreaNo CreateSymbols="1"/>
<Symbol><Name>TwinCAT_SystemInfoVarList._AppInfo</Name><BitSize>64</BitSize><BaseType>PlcAppSystemInfo</BaseType></Symbol>
<Symbol><Name>Main.fTemp</Name><BitSize>64</BitSize><BaseType>LREAL</BaseType></Symbol>
<Symbol><Name>Main.rTemp</Name><BitSize>32</BitSize><BaseType>REAL</BaseType></Symbol>
<Symbol><Name>Main.nParts</Name><BitSize>16</BitSize><BaseType>INT</BaseType><Default><Value>7</Value></Default></Symbol>
<Symbol><Name>Main.nCopy</Name><BitSize>16</BitSize><BaseType>INT</BaseType><Default><Value>7</Value></Default></Symbol>
<Symbol><Name>Main.nBig</Name><BitSize>64</BitSize><BaseType>ULINT</BaseType></Symbol>
<Symbol><Name>Main.bOn</Name><BitSize>8</BitSize><BaseType>BOOL</BaseType></Symbol>
<Symbol><Name>Main.sName</Name><BitSize>88</BitSize><BaseType>STRING(10)</BaseType></Symbol>
<Symbol><Name>Main.eState</Name><BitSize>16</BitSize><BaseType>E_State</BaseType></Symbol>
<Symbol><Name>Main.stLimits</Name><BitSize>128</BitSize><BaseType>ST_Limits</BaseType></Symbol>
<Symbol><Name>Main.list</Name><BitSize>96</BitSize><BaseType>TIME</BaseType><ArrayInfo><LBound>1</LBound><Elements>3</Elements></ArrayInfo></Symbol>
<Symbol><Name>Main.fbPress</Name><BitSize>64</BitSize><BaseType>FB_Press</BaseType></Symbol>
<Symbol><Name>Main.p</Name><BitSize>64</BitSize><BaseType PointerTo="1">INT</BaseType></Symbol>
<Symbol><Name>Main.bad</Name><BitSize>16</BitSize><BaseType>INT</BaseType><Default><Value>70000</Value></Default></Symbol>
<Symbol><Name>Main.none</Name><BaseType>ST_Gone</BaseType></Symbol>
</DataArea></DataAreas></Module></Modules></TcModuleClass>`

var (
	clientID = ams.NetID{192, 0, 2, 20, 1, 1}
	route    = server.WithRoute(clientID, netip.MustParseAddr("192.0.2.20"))
)

func project(t testing.TB) *tmc.File {
	t.Helper()
	f, err := tmc.Parse([]byte(press), tmc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func start(t testing.TB, o twin.Options) *twin.Twin {
	t.Helper()
	w, err := twin.New(project(t), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return w
}

func value[T any](t testing.TB, w *twin.Twin, name string) (v T) {
	t.Helper()
	if err := w.Do(context.Background(), func(s *twin.Step) error { v = twin.Get[T](s, name); return nil }); err != nil {
		t.Error(err)
	}
	return v
}

func want[T any](t testing.TB, w *twin.Twin, name string, v T) {
	t.Helper()
	if got := value[T](t, w, name); !reflect.DeepEqual(got, v) {
		t.Errorf("%s at %v is %v, want %v", name, w.Now(), got, v)
	}
}

func advance(t testing.TB, w *twin.Twin, d time.Duration) {
	t.Helper()
	if err := w.Advance(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

func TestNew(t *testing.T) {
	w := start(t, twin.Options{})
	want(t, w, "Main.nParts", int16(7))
	want(t, w, "Main.stLimits.fLow", 5.0)
	want(t, w, "main.BAD", int16(0))
	r := w.Report()
	if len(r.Unused) != 1 || r.Unused[0].Name != "Main.bad" || !slices.Equal(r.Omitted, []string{"Main.none"}) || len(r.Incomplete) != 0 {
		t.Errorf("%+v", r)
	}
	if w.Server().Addr() != twin.DefaultAddr {
		t.Error(w.Server().Addr())
	}
	if err := w.Advance(t.Context(), 1); err == nil {
		t.Error("real time was advanced")
	}

	f := project(t)
	twice := project(t)
	twice.Modules = append(twice.Modules, twice.Modules[0])
	types := project(t)
	types.Types = append(types.Types, adscodec.DataType{Size: 2})
	for name, c := range map[string]struct {
		file *tmc.File
		o    twin.Options
	}{
		"an option":        {f, twin.Options{Server: []server.Option{server.WithInfo(adscodec.DeviceInfo{Name: "a name that is far too long"})}}},
		"the start memory": {f, twin.Options{Limits: twin.Limits{StartMemory: 1}}},
		"a symbol twice":   {twice, twin.Options{}},
		"a type":           {types, twin.Options{}},
		"the scenario":     {f, twin.Options{Scenario: scenario(t, `{"version":1,"values":{"Main.gone":1}}`)}},
	} {
		if w, err := twin.New(c.file, c.o); err == nil || w != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Every .tmc file of the tests makes a twin.
func TestProjects(t *testing.T) {
	for _, name := range []string{"beckhoff_dotnet-sample", "beckhoff_java-sample", "plc-design-patterns_strategy"} {
		b, err := os.ReadFile("../tmc/testdata/" + name + ".tmc")
		if err != nil {
			t.Fatal(err)
		}
		f, err := tmc.Parse(b, tmc.Options{})
		if err != nil {
			t.Fatal(err)
		}
		w, err := twin.New(f, twin.Options{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err := w.Close(t.Context()); err != nil {
			t.Error(err)
		}
	}
}

func TestTasks(t *testing.T) {
	var got []string
	var events []twin.Event
	w := start(t, twin.Options{Simulated: true, Events: func(e twin.Event) { events = append(events, e) }})
	add := func(name string, period time.Duration, fail func(*twin.Step) error) *twin.Task {
		t.Helper()
		k, err := w.Every(name, period, func(s *twin.Step) error {
			got = append(got, fmt.Sprintf("%s@%v#%d", name, s.Time(), s.Count()))
			return fail(s)
		})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	bad := errors.New("no pressure")
	count := func(s *twin.Step) error {
		twin.Set(s, "Main.nParts", twin.Get[int16](s, "Main.nParts")+1)
		return nil
	}
	a := add("a", 20*time.Millisecond, count)
	b := add("b", 10*time.Millisecond, func(s *twin.Step) error {
		twin.Set(s, "Main.bOn", true)
		if s.Count() == 1 {
			return bad
		}
		twin.Set(s, "Main.nCopy", int16(s.Count()))
		twin.Set(s, "Main.bOn", false)
		return nil
	})
	advance(t, w, 0)
	if err := w.Advance(t.Context(), 25*time.Millisecond); !errors.Is(err, bad) || !strings.Contains(err.Error(), `"b" at 10ms`) {
		t.Error(err)
	}
	if want := []string{"a@0s#0", "b@0s#0", "b@10ms#1", "a@20ms#1"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if len(events) != 1 || events[0].Task != "b" || events[0].Time != 10*time.Millisecond || events[0].Kind != twin.TaskFailed || !errors.Is(events[0].Err, bad) {
		t.Errorf("%+v", events)
	}
	want(t, w, "Main.nParts", int16(9))
	want(t, w, "Main.bOn", false)
	if s := b.Stats(); s.Running || s.Steps != 2 || !errors.Is(s.Err, bad) || !a.Stats().Running {
		t.Errorf("%+v", s)
	}
	// It goes on from now, and two periods that passed are not made up for.
	got = nil
	if err := errors.Join(b.Start(), b.Start()); err != nil {
		t.Error(err)
	}
	a.Stop()
	a.Stop()
	advance(t, w, 10*time.Millisecond)
	if want := []string{"b@25ms#2", "b@35ms#3"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	want(t, w, "Main.nCopy", int16(3))
	if w.Now() != 35*time.Millisecond {
		t.Error(w.Now())
	}

	for name, err := range map[string]error{
		"no name":     second(w.Every("", time.Second, count)),
		"no function": second(w.Every("x", time.Second, nil)),
		"period":      second(w.Every("x", twin.MinPeriod-1, count)),
		"same name":   second(w.Every("a", time.Second, count)),
	} {
		if !errors.Is(err, twin.ErrTask) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := w.Advance(t.Context(), -1); err == nil {
		t.Error("time went back")
	}
	if err := w.Advance(t.Context(), 1<<62); !errors.Is(err, twin.ErrLimit) {
		t.Error(err)
	}
	over, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.Advance(over, time.Hour); !errors.Is(err, context.Canceled) || w.Now() != 35*time.Millisecond {
		t.Error(err, w.Now())
	}
	if twin.TaskFailed.String() != "task failed" || twin.EventKind(9).String() != "EventKind(9)" {
		t.Error("the names of the kinds")
	}
	if err := w.Close(t.Context()); err != nil {
		t.Error(err)
	}
	for name, err := range map[string]error{"add": second(w.Every("x", time.Second, count)), "start": a.Start(), "advance": w.Advance(t.Context(), 1), "do": w.Do(t.Context(), count)} {
		if !errors.Is(err, twin.ErrClosed) {
			t.Errorf("%s after Close: %v", name, err)
		}
	}
}

func second[T any](_ T, err error) error { return err }

// Whatever ends a step early, nothing of it is applied, and the other task goes on.
func TestFailedSteps(t *testing.T) {
	for name, c := range map[string]struct {
		fn   func(*twin.Step) error
		want error
		text string
	}{
		"error":          {func(*twin.Step) error { return adscodec.CodeDeviceError }, adscodec.CodeDeviceError, ""},
		"panic":          {func(*twin.Step) error { panic("a\x00b") }, twin.ErrPanic, `a\u0000b`},
		"goexit":         {func(*twin.Step) error { runtime.Goexit(); return nil }, twin.ErrPanic, ""},
		"no such symbol": {func(s *twin.Step) error { twin.Set(s, "Main.gone", 1); return nil }, adscodec.CodeSymbolNotFound, "Main.gone"},
		"nothing to get": {func(s *twin.Step) error { _ = 1 / twin.Get[int16](s, "Main.gone"); return nil }, adscodec.CodeSymbolNotFound, "then: twin: the step did not return: panic: runtime error: integer divide by zero"},
		"another type":   {func(s *twin.Step) error { twin.Get[string](s, "Main.nCopy"); return nil }, adscodec.ErrMapping, "Main.nCopy"},
		"set another":    {func(s *twin.Step) error { twin.Set(s, "Main.nCopy", "x"); return nil }, adscodec.ErrMapping, "Main.nCopy"},
		"out of range":   {func(s *twin.Step) error { twin.Set[any](s, "Main.nCopy", 70000); return nil }, adscodec.ErrValue, "Main.nCopy"},
		"the first of 2": {func(s *twin.Step) error { twin.Set(s, "Main.x", 1); twin.Set(s, "Main.y", 1); return nil }, adscodec.CodeSymbolNotFound, "Main.x"},
		"too many":       {func(s *twin.Step) error { twin.Set(s, "Main.nCopy", int16(1)); return nil }, twin.ErrLimit, "2 values"},
	} {
		w := start(t, twin.Options{Simulated: true, Limits: twin.Limits{Values: 2}})
		if _, err := w.Every(name, time.Second, func(s *twin.Step) error {
			twin.Set(s, "Main.nParts", int16(100))
			if name == "too many" {
				twin.Set(s, "Main.bOn", true)
			}
			return c.fn(s)
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Every("other", time.Second, func(s *twin.Step) error { twin.Set[any](s, "Main.sName", "ok"); return nil }); err != nil {
			t.Fatal(err)
		}
		if err := w.Advance(t.Context(), 0); !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: %v", name, err)
		}
		want(t, w, "Main.nParts", int16(7))
		want(t, w, "Main.sName", "ok")
	}
}

func TestLimits(t *testing.T) {
	w := start(t, twin.Options{Limits: twin.Limits{Tasks: 2, Bytes: 10}, Simulated: true})
	idle := func(*twin.Step) error { return nil }
	for i, limit := range []bool{false, false, true} {
		if _, err := w.Every(fmt.Sprint(i), time.Second, idle); errors.Is(err, twin.ErrLimit) != limit {
			t.Errorf("task %d: %v", i, err)
		}
	}
	bytes := func(last any) error {
		return w.Do(t.Context(), func(s *twin.Step) error {
			twin.Set(s, "Main.fTemp", 1.0)
			twin.Set(s, "Main.bOn", true)
			twin.Set(s, "Main.bOn", false)
			if last != nil {
				twin.Set(s, "Main.bOn", last)
			}
			return nil
		})
	}
	if err := bytes(nil); err != nil {
		t.Error(err)
	}
	if err := bytes(true); !errors.Is(err, twin.ErrLimit) {
		t.Error(err)
	}
}

// A step that hangs is given up by the context in simulated time. Its task can start again
// when it has returned, and what it sets late is not applied.
func TestGivenUpInSimulatedTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := start(t, twin.Options{Simulated: true})
		release := make(chan struct{})
		k, err := w.Every("hangs", time.Second, func(s *twin.Step) error {
			if s.Count() == 0 {
				<-s.Context().Done()
				<-release
			}
			twin.Set(s, "Main.nParts", int16(100+s.Count()))
			return errors.New("late")
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := w.Advance(ctx, time.Hour); !errors.Is(err, twin.ErrBudget) || !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
		if err := k.Start(); !errors.Is(err, twin.ErrTask) {
			t.Error(err)
		}
		close(release)
		synctest.Wait()
		want(t, w, "Main.nParts", int16(7))
		if s := k.Stats(); !errors.Is(s.Err, twin.ErrBudget) {
			t.Errorf("%+v", s)
		}
		if err := k.Start(); err != nil {
			t.Error(err)
		}
	})
}

func TestRealTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var events []twin.Event
		w := start(t, twin.Options{Budget: 10 * time.Second, Events: func(e twin.Event) { mu.Lock(); defer mu.Unlock(); events = append(events, e) }})
		var at []time.Duration
		k, err := w.Every("slow", time.Second, func(s *twin.Step) error {
			mu.Lock()
			at = append(at, s.Time())
			mu.Unlock()
			switch s.Count() {
			case 1:
				time.Sleep(3500 * time.Millisecond) // from 1 s to 4.5 s: those at 2, 3 and 4 s come once
			case 4:
				<-s.Context().Done()
				time.Sleep(time.Second)
				twin.Set(s, "Main.nParts", int16(100))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Second)
		synctest.Wait()
		mu.Lock()
		if want := []time.Duration{0, time.Second, 4 * time.Second, 5 * time.Second, 6 * time.Second}; !slices.Equal(at, want) {
			t.Errorf("%v, want %v", at, want)
		}
		if len(events) != 1 || !errors.Is(events[0].Err, twin.ErrBudget) {
			t.Errorf("%+v", events)
		}
		mu.Unlock()
		if s := k.Stats(); s.Missed != 2 || s.Steps != 5 || s.Running {
			t.Errorf("%+v", s)
		}
		want(t, w, "Main.nParts", int16(7))
		if err := k.Start(); err != nil {
			t.Error(err)
		}
		time.Sleep(1500 * time.Millisecond)
		if s := k.Stats(); s.Steps != 7 || !s.Running || s.Missed != 2 {
			t.Errorf("%+v", s)
		}
		k.Stop() // between two steps
		time.Sleep(5 * time.Second)
		if s := k.Stats(); s.Steps != 7 || s.Running {
			t.Errorf("%+v", s)
		}
	})
}

// Close and Stop cancel a step, and Close waits for it as long as its context lasts.
func TestCloseWaits(t *testing.T) {
	for _, simulated := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			w, err := twin.New(project(t), twin.Options{Simulated: simulated, Events: func(e twin.Event) { t.Errorf("%+v", e) }})
			if err != nil {
				t.Fatal(err)
			}
			slow := func(s *twin.Step) error {
				<-s.Context().Done()
				time.Sleep(time.Minute)
				twin.Set(s, "Main.nParts", int16(100))
				return nil
			}
			stopped, err := w.Every("stopped", time.Hour, slow)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Every("closed", time.Hour, slow); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 2)
			go func() { done <- w.Do(context.Background(), slow) }()
			if simulated {
				go func() { done <- w.Advance(context.Background(), 0) }()
				synctest.Wait()
				short, cancel := context.WithTimeout(context.Background(), time.Second)
				if err := w.Advance(short, 0); !errors.Is(err, context.DeadlineExceeded) { // one at a time
					t.Error(err)
				}
				cancel()
			} else {
				done <- twin.ErrClosed
			}
			synctest.Wait()
			stopped.Stop()
			synctest.Wait()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := w.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Error(err)
			}
			for range 2 {
				if err := <-done; !errors.Is(err, twin.ErrClosed) {
					t.Error(err)
				}
			}
			if err := w.Close(context.Background()); err != nil {
				t.Error(err)
			}
			if b, err := w.Server().Value("Main.nParts"); err != nil || binary.LittleEndian.Uint16(b) != 7 {
				t.Error(b, err)
			}
		})
	}
}

func TestDo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := start(t, twin.Options{})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := w.Do(ctx, func(s *twin.Step) error { twin.Set(s, "Main.bOn", true); <-s.Context().Done(); return nil }); !errors.Is(err, twin.ErrBudget) || !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
		want(t, w, "Main.bOn", false)
	})
}

// Advance waits for the events, and a function that is slow, panics or ends its goroutine
// stops nothing.
func TestEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		release := make(chan struct{})
		w := start(t, twin.Options{Simulated: true, Limits: twin.Limits{Events: 1}, Events: func(twin.Event) {
			switch calls++; calls {
			case 1:
				panic("no")
			case 2:
				runtime.Goexit()
			case 3:
				<-release
			}
		}})
		k, err := w.Every("fails", time.Second, func(*twin.Step) error { return adscodec.CodeDeviceError })
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := w.Advance(t.Context(), time.Second); !errors.Is(err, adscodec.CodeDeviceError) {
				t.Error(err)
			}
			if err := k.Start(); err != nil {
				t.Error(err)
			}
		}
		if w.EventsDropped() != 2 {
			t.Error(w.EventsDropped())
		}
		for range 3 { // one that is called, one that waits, and one that is left out
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			if err := w.Advance(ctx, time.Second); !errors.Is(err, context.DeadlineExceeded) {
				t.Error(err)
			}
			cancel()
			if err := k.Start(); err != nil {
				t.Error(err)
			}
		}
		if w.EventsDropped() != 3 {
			t.Error(w.EventsDropped())
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := w.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
		close(release)
	})
	if n := start(t, twin.Options{}).EventsDropped(); n != 0 {
		t.Error(n)
	}
}

// connect serves the twin and returns it as a client has it.
func connect(t *testing.T, w *twin.Twin) *client.Device {
	t.Helper()
	ln := pipe.Listen("192.0.2.10:48898")
	served := make(chan error, 1)
	go func() { served <- w.Server().Serve(ln) }()
	c, err := client.Dial(t.Context(), "plc", client.WithDialer(ln.Dialer("192.0.2.20:5000")), client.WithLocalAddr(ams.Addr{NetID: clientID, Port: 33000}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(c.Close(), w.Close(context.Background())); err != nil {
			t.Error(err)
		}
		if err := <-served; !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
	})
	return c.Device(twin.DefaultAddr)
}

// Clients that read, read sums and subscribe never see a part of a step.
func TestStepsAreWhole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := start(t, twin.Options{Server: []server.Option{route}})
		d := connect(t, w)
		if _, err := w.Every("both", twin.MinPeriod, func(s *twin.Step) error {
			n := int16(s.Count())
			twin.Set(s, "Main.nParts", n)
			twin.Set(s, "Main.stLimits.fLow", float64(n))
			twin.Set(s, "Main.nCopy", n)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if i, err := d.Info(t.Context()); err != nil || i.Name != twin.Name {
			t.Error(i, err)
		}
		types, err := d.Types(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		seen := map[int16]bool{}
		for range 300 {
			got, err := client.ReadMany[int16](t.Context(), types, []string{"Main.nParts", "Main.nCopy"})
			if err != nil || got[0] != got[1] {
				t.Fatal(got, err)
			}
			seen[got[0]] = true
			time.Sleep(400 * time.Microsecond)
		}
		if len(seen) < 50 {
			t.Errorf("%d values seen", len(seen))
		}
	})
}
