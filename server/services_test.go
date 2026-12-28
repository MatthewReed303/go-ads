// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// system gives the test a device for each AMS port, and a client.
func system(t *testing.T, ports []uint16, test func(t *testing.T, on map[uint16]*server.Server, c *client.Client, r *routed), opts ...server.Option) {
	t.Helper()
	route(t, opts, func(t *testing.T, r *routed) {
		on := map[uint16]*server.Server{}
		for _, p := range ports {
			on[p] = device(t, ams.Addr{NetID: plc.NetID, Port: p}, 0)
			join(t, r, on[p])
		}
		c, err := client.Dial(t.Context(), "plc", client.WithDialer(r.ln.Dialer("192.0.2.20:5000")))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close(); <-c.Done() }()
		test(t, on, c, r)
	})
}

func at(c *client.Client, port uint16) *client.Device {
	return c.Device(ams.Addr{NetID: plc.NetID, Port: port})
}

func yields[T any](v T) func(context.Context) (T, error) {
	return func(context.Context) (T, error) { return v, nil }
}

func does(calls *[]string, name string) func(context.Context) error {
	return func(context.Context) error { *calls = append(*calls, name); return nil }
}

func gives[T any](t *testing.T, what string, got T, err error, want T) {
	t.Helper()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: %+v, %v, want %+v", what, got, err, want)
	}
}

func works(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

func TestSystemServices(t *testing.T) {
	system(t, []uint16{1, 30, 200, 301, 10000}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, r *routed) {
		var calls []string
		ctx := t.Context()
		rt, task, router, licenses, computer := c.Realtime(plc.NetID), c.Task(ams.Addr{NetID: plc.NetID, Port: 301}), c.RouterService(plc.NetID), c.Licenses(plc.NetID), c.SystemService(plc.NetID)
		if _, err := rt.Load(ctx); !errors.Is(err, adscodec.CodeInvalidIndexGroup) {
			t.Error("a service that nobody enabled:", err)
		}
		settings := adscodec.ProcessorSettings{Shared: 3, Realtime: 1}
		latency := func(name string) func(context.Context, uint32) (adscodec.Latency, error) {
			return func(_ context.Context, cpu uint32) (adscodec.Latency, error) {
				calls = append(calls, name)
				if cpu > 0 {
					return adscodec.Latency{}, adscodec.CodeInvalidParameter
				}
				return adscodec.Latency{Current: 1, Maximum: 2, Limit: 3}, nil
			}
		}
		full := server.RealtimeService{Load: yields(uint32(12)), LoadLimit: yields(uint32(80)), Settings: yields(settings), Latency: latency("latency"), ResetLatency: latency("reset latency")}
		works(t, "serve", on[200].ServeRealtime(full))
		counters := adscodec.TaskCounters{CPU: 5, Total: 7}
		works(t, "serve", on[301].ServeTask(server.TaskService{Counters: yields(counters), Exceeded: yields(uint32(4)), ResetExceeded: does(&calls, "reset exceeded")}))
		status := adscodec.RouterStatus{Ports: 3}
		ports := []adscodec.RouterPort{{Port: 851, Name: []byte("PLC")}, {Port: 852}}
		found := []adscodec.PCIDevice{{}}
		works(t, "serve", on[1].ServeRouterInfo(server.RouterInfo{Status: yields(status), Ports: yields(ports), SearchPCI: func(_ context.Context, id adscodec.PCIID) ([]adscodec.PCIDevice, error) {
			if id.Vendor != 0x15EC {
				return nil, adscodec.CodeNotFound
			}
			return found, nil
		}}))
		id := adscodec.GUID{1, 2}
		license := adscodec.License{ID: id}
		works(t, "serve", on[30].ServeLicenses(server.LicenseService{SystemID: yields(adscodec.GUID{9}), Platform: yields(uint16(50)), Volume: yields(uint32(6)), List: yields([]adscodec.License{license}),
			Product: func(_ context.Context, g adscodec.GUID) (server.Product, error) {
				if g != id {
					return server.Product{}, adscodec.CodeNotFound
				}
				return server.Product{Name: "TC1200" + strings.Repeat("x", 100), OrderNumber: "TC1200"}, nil
			}}))
		var started server.ProgramStart
		var down server.ShutDownRequest
		var cores []server.SharedCoresRequest
		version := adscodec.ProductVersion{Major: 3, Minor: 1, Build: 4024, Revision: 11}
		works(t, "serve", on[10000].ServeComputer(server.ComputerService{HostName: yields("CX-01"), ProductVersion: yields(version),
			StartProgram:   func(_ context.Context, p server.ProgramStart) error { started = p; return nil },
			ShutDown:       func(_ context.Context, r server.ShutDownRequest) error { down = r; return nil },
			SetSharedCores: func(_ context.Context, r server.SharedCoresRequest) error { cores = append(cores, r); return nil }}))

		load, err := rt.Load(ctx)
		gives(t, "load", load, err, 12)
		limit, err := rt.LoadLimit(ctx)
		gives(t, "limit", limit, err, 80)
		got, err := rt.Settings(ctx)
		gives(t, "settings", got, err, settings)
		l, err := rt.Latency(ctx, 0)
		gives(t, "latency", l, err, adscodec.Latency{Current: 1, Maximum: 2, Limit: 3})
		_, err = rt.Latency(ctx, 1)
		code(t, "another processor", err, adscodec.CodeInvalidParameter)
		tc, err := task.Counters(ctx)
		gives(t, "counters", tc, err, counters)
		n, err := task.Exceeded(ctx)
		gives(t, "exceeded", n, err, 4)
		rs, err := router.Status(ctx)
		gives(t, "router", rs, err, status)
		rp, err := router.Ports(ctx)
		if err != nil || len(rp) != 2 || rp[0].Port != 851 || string(rp[0].Name) != "PLC" {
			t.Error(rp, err)
		}
		pci, total, err := router.SearchPCI(ctx, adscodec.PCIID{Vendor: 0x15EC})
		if err != nil || len(pci) != 1 || total != 1 {
			t.Error(pci, total, err)
		}
		sys, err := licenses.SystemID(ctx)
		gives(t, "system ID", sys, err, adscodec.GUID{9})
		platform, err := licenses.Platform(ctx)
		gives(t, "platform", platform, err, 50)
		volume, err := licenses.Volume(ctx)
		gives(t, "volume", volume, err, 6)
		all, err := licenses.List(ctx)
		if err != nil || len(all) != 1 || all[0].ID != id {
			t.Error(all, err)
		}
		product, err := at(c, 30).ReadWrite(ctx, adscodec.GroupLicenseName, 0, adscodec.LicenseNameLen, id[:])
		if err != nil || len(product) != 64 || product[63] != 0 || !bytes.HasPrefix(product, []byte("TC1200xx")) {
			t.Errorf("%q, %v", product, err)
		}
		order, err := licenses.OrderNumber(ctx, id)
		gives(t, "order number", order, err, "TC1200")
		_, err = at(c, 30).ReadWrite(ctx, adscodec.GroupLicenseOrder, 0, adscodec.LicenseOrderLen, make([]byte, 16))
		code(t, "a licence that is not known", err, adscodec.CodeNotFound)
		host, err := computer.HostName(ctx)
		gives(t, "name", host, err, "CX-01")
		v, err := computer.ProductVersion(ctx)
		gives(t, "version", v, err, version)

		// None of the requests before is a change.
		r.mu.Lock()
		for _, e := range r.events {
			if e.Kind == server.ChangeDone || e.Kind == server.ChangeRefused {
				t.Errorf("%+v", e)
			}
		}
		r.mu.Unlock()
		calls = nil

		_, err = rt.ResetLatency(ctx, 0)
		works(t, "reset", err)
		works(t, "reset", task.ResetExceeded(ctx))
		works(t, "start", computer.StartProgram(ctx, client.StartProgram{Path: "a.exe", Arguments: "-v", Hidden: true, Confirm: true}))
		if started.Path != "a.exe" || started.Arguments != "-v" || !started.Hidden {
			t.Errorf("%+v", started)
		}
		works(t, "shut down", computer.ShutDown(ctx, client.ShutDown{Restart: true, After: 5 * time.Second, Confirm: true}))
		if down != (server.ShutDownRequest{Restart: true, After: 5 * time.Second}) {
			t.Errorf("%+v", down)
		}
		works(t, "cores", computer.SetSharedCores(ctx, client.SharedCores{Count: 2, Confirm: true}))
		works(t, "cores", computer.SetSharedCores(ctx, client.SharedCores{Reset: true, Confirm: true}))
		if !slices.Equal(cores, []server.SharedCoresRequest{{Count: 2}, {Reset: true}}) || !slices.Equal(calls, []string{"reset latency", "reset exceeded"}) {
			t.Errorf("%+v %q", cores, calls)
		}

		// Requests that do not fit.
		short := adscodec.CodeInvalidSize
		for name, x := range map[string]struct {
			port          uint16
			group, offset uint32
			length        int // -1: a Write
			data          []byte
			want          adscodec.ReturnCode
		}{
			"load":            {200, 1, 6, 3, nil, short},
			"offset":          {200, 1, 5, 4, nil, adscodec.CodeInvalidIndexOffset},
			"latency":         {200, 1, 2, 12, []byte{0}, short},
			"latency, short":  {200, 1, 2, 11, make([]byte, 4), short},
			"reset":           {301, 0xF200, 0x100, -1, []byte{0}, short},
			"PCI":             {1, 5, 3, 4000, []byte{0}, short},
			"PCI not found":   {1, 5, 3, 4000, make([]byte, 8), adscodec.CodeNotFound},
			"licences":        {30, adscodec.GroupLicenses, 0, 47, nil, short},
			"product":         {30, adscodec.GroupLicenseName, 0, 63, id[:], short},
			"program":         {10000, 500, 0, -1, []byte("a"), short},
			"program, offset": {10000, 500, 1, -1, []byte("a\x00\x00\x00"), adscodec.CodeInvalidIndexOffset},
			"cores":           {10000, 1200, 0, -1, []byte{1}, short},
		} {
			var err error
			switch d := at(c, x.port); {
			case x.length < 0:
				err = d.Write(ctx, x.group, x.offset, x.data)
			case x.data == nil:
				_, err = d.Read(ctx, x.group, x.offset, x.length)
			default:
				_, err = d.ReadWrite(ctx, x.group, x.offset, x.length, x.data)
			}
			code(t, name, err, x.want)
		}
		code(t, "shut down without a time", at(c, 10000).WriteControl(ctx, adscodec.StateShutdown, 0, nil), short)
		code(t, "shut down in another way", at(c, 10000).WriteControl(ctx, adscodec.StateShutdown, 2, make([]byte, 4)), adscodec.CodeInvalidState)
		code(t, "another control command", at(c, 10000).WriteControl(ctx, adscodec.StateReset, 0, nil), adscodec.CodeServiceNotSupported)

		// Only the reads.
		failing := func(context.Context) (uint32, error) { return 0, errors.New("private") }
		works(t, "serve", on[200].ServeRealtime(server.RealtimeService{Load: failing}))
		_, err = rt.Load(ctx)
		code(t, "a function that fails", err, adscodec.CodeDeviceError)
		_, err = rt.ResetLatency(ctx, 0)
		code(t, "not enabled", err, adscodec.CodeInvalidAccess)
		works(t, "serve", on[200].ServeRealtime(server.RealtimeService{ResetLatency: latency("")}))
		_, err = rt.Latency(ctx, 0)
		code(t, "not enabled", err, adscodec.CodeInvalidIndexOffset)
		failList := func(context.Context) ([]adscodec.License, error) { return nil, adscodec.CodeBusy }
		works(t, "serve", on[30].ServeLicenses(server.LicenseService{List: failList}))
		_, err = licenses.List(ctx)
		code(t, "licences that fail", err, adscodec.CodeBusy)

		works(t, "serve nothing", on[10000].ServeComputer(server.ComputerService{}))
		_, err = computer.HostName(ctx)
		code(t, "taken away", err, adscodec.CodeInvalidIndexGroup)
		code(t, "taken away", computer.ShutDown(ctx, client.ShutDown{Confirm: true}), adscodec.CodeServiceNotSupported)
	})
}

func TestTime(t *testing.T) {
	system(t, []uint16{10000}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, _ *routed) {
		ctx, computer := t.Context(), c.SystemService(plc.NetID)
		now := time.Date(2026, 12, 28, 23, 30, 0, 100, time.UTC)
		there := now.In(time.FixedZone("", 3600))
		shows := time.Date(2026, 12, 29, 0, 30, 0, 100, time.UTC)
		var set []server.SetTimeRequest
		works(t, "serve", on[10000].ServeComputer(server.ComputerService{Time: yields(there), LocalTime: yields(there), SetTime: func(_ context.Context, r server.SetTimeRequest) error { set = append(set, r); return nil }}))
		got, err := computer.Time(ctx)
		gives(t, "time", got, err, now)
		got, err = computer.LocalTime(ctx)
		gives(t, "local time", got, err, shows)
		works(t, "set", computer.SetTime(ctx, client.SetTime{Time: there, Confirm: true}))
		works(t, "set local", computer.SetTime(ctx, client.SetTime{Time: there, Local: true, Confirm: true}))
		if want := []server.SetTimeRequest{{now, false}, {shows, true}}; !reflect.DeepEqual(set, want) {
			t.Errorf("%v, want %v", set, want)
		}
		code(t, "short", computer.Device().Write(ctx, adscodec.GroupTime, adscodec.OffsetTimeUTC, make([]byte, 7)), adscodec.CodeInvalidSize)

		works(t, "only read", on[10000].ServeComputer(server.ComputerService{Time: yields(time.Time{})}))
		if _, err := computer.Time(ctx); !errors.Is(err, client.ErrInvalidAnswer) {
			t.Error("a time that is none:", err)
		}
		code(t, "set, not enabled", computer.SetTime(ctx, client.SetTime{Time: now, Confirm: true}), adscodec.CodeInvalidAccess)
	})
}

func TestTargetDescription(t *testing.T) {
	system(t, []uint16{10000}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, _ *routed) {
		ctx, computer := t.Context(), c.SystemService(plc.NetID)
		works(t, "serve", on[10000].ServeComputer(server.ComputerService{TargetDescription: yields("<TcTargetDesc/>"), Platform: yields("TwinCAT RT (x64)"), Project: yields("Line 1")}))
		text, err := computer.TargetDescription(ctx)
		gives(t, "description", text, err, "<TcTargetDesc/>")
		text, err = computer.Platform(ctx)
		gives(t, "platform", text, err, "TwinCAT RT (x64)")
		text, err = computer.Project(ctx)
		gives(t, "project", text, err, "Line 1")
		b, err := computer.Device().Read(ctx, adscodec.GroupTargetDescription, 1, 4)
		gives(t, "length", b, err, []byte{15, 0, 0, 0})

		works(t, "serve", on[10000].ServeComputer(server.ComputerService{TargetDescription: func(context.Context) (string, error) { return "", adscodec.CodeNotReady }}))
		if _, err := computer.TargetDescription(ctx); !errors.Is(err, adscodec.CodeNotReady) {
			t.Error(err)
		}
		if _, err := computer.Platform(ctx); err == nil {
			t.Error("a platform that nobody gives")
		}
	})
}

// A group belongs to one service, or to the application.
func TestServicesOfOneGroup(t *testing.T) {
	s := device(t, plc, 0)
	h := func(context.Context, server.Request) ([]byte, error) { return nil, nil }
	works(t, "handler", s.HandleRead(702, h))
	if err := s.ServeComputer(server.ComputerService{HostName: yields("x"), ProductVersion: yields(adscodec.ProductVersion{})}); err == nil {
		t.Error("two handlers for the name")
	}
	works(t, "the group of the version is free still", s.HandleRead(160, h))
	works(t, "without handler", s.HandleRead(702, nil))
	works(t, "without handler", s.HandleRead(160, nil))
	works(t, "computer", s.ServeComputer(server.ComputerService{HostName: yields("x")}))
	if err := s.HandleRead(702, h); err == nil || !strings.Contains(err.Error(), "computer") {
		t.Error(err)
	}
	works(t, "real-time system", s.ServeRealtime(server.RealtimeService{Load: yields(uint32(1))}))
	if err := s.ServeLog(server.LogService{Subscribe: true}); err == nil {
		t.Error("the log and the real-time system have the same group")
	}
	if err := s.Log(adscodec.LogEntry{}); err == nil {
		t.Error("a message without a log")
	}
}

func TestLogger(t *testing.T) {
	received := make(chan server.LogLine, 4)
	system(t, []uint16{100}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, r *routed) {
		ctx, log, s := t.Context(), c.Log(plc.NetID), on[100]
		if err := log.Write(ctx, adscodec.LogLine{Text: "nobody"}); err != nil {
			t.Error(err)
		}
		synctest.Wait()
		if n := c.Stats().Unmatched; n != 1 { // the server refuses it, and that is no answer to the client
			t.Errorf("%d unmatched frames", n)
		}
		_, err := log.Subscribe(ctx, func(client.LogMessage) {})
		code(t, "no log", err, adscodec.CodeInvalidIndexGroup)
		works(t, "serve", s.ServeLog(server.LogService{Subscribe: true, Receive: func(_ context.Context, l server.LogLine) { received <- l }}))
		works(t, "before the subscription", s.Log(adscodec.LogEntry{Text: []byte("old")}))
		var got []client.LogMessage
		sub, err := log.Subscribe(ctx, func(m client.LogMessage) { got = append(got, m) })
		if err != nil {
			t.Fatal(err)
		}
		entry := adscodec.LogEntry{Time: time.Now().UTC(), Kind: adscodec.LogError, Port: 851, Sender: []byte("PLC"), Text: []byte("same")}
		works(t, "log", s.Log(entry))
		works(t, "log", s.Log(entry))
		long := entry
		long.Text = bytes.Repeat([]byte("x"), 5000)
		works(t, "log", s.Log(long))
		time.Sleep(time.Second)
		synctest.Wait()
		if len(got) != 3 || !reflect.DeepEqual(got[0].LogEntry, entry) || !reflect.DeepEqual(got[1].LogEntry, entry) || len(got[2].Text) != 1024-37 {
			t.Fatalf("%d messages: %+v", len(got), got)
		}
		// More than the server keeps.
		before := r.Stats().Delayed
		for range 300 {
			works(t, "log", s.Log(entry))
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if n := r.Stats().Delayed - before; len(got) != 3+256 || n != 44 {
			t.Errorf("%d messages, %d lost", len(got), n)
		}
		works(t, "close", sub.Unsubscribe(ctx))

		for name, x := range map[string]struct {
			offset uint32
			length int
			want   adscodec.ReturnCode
		}{"offset": {1, 1024, adscodec.CodeInvalidIndexOffset}, "length": {0xFFFF, 36, adscodec.CodeInvalidSize}} {
			_, err := at(c, 100).Subscribe(ctx, client.SubscribeRequest{Group: 1, Offset: x.offset, Length: x.length}, func(client.Sample) {})
			code(t, name, err, x.want)
		}
		_, err = at(c, 100).Read(ctx, 1, 0xFFFF, 100)
		code(t, "a read", err, adscodec.CodeServiceNotSupported)

		synctest.Wait()
		sofar := c.Stats()
		works(t, "write", log.Write(ctx, adscodec.LogLine{Kind: adscodec.LogHint, Sender: "me", Text: "100 %d"}))
		l := <-received
		synctest.Wait() // the client counts the request after it was written
		if l.Sender != "me" || string(l.Format) != "%s" || string(l.Argument) != "100 %d" || l.Source.NetID != clientID || l.ConnID == 0 || c.Stats().Requests != sofar.Requests+1 {
			t.Errorf("%+v", l)
		}
		synctest.Wait()
		if n := r.Stats().Handlers; n != 0 {
			t.Errorf("%d handlers", n)
		}
		// The connection lives on, without an answer that the client did not expect.
		if _, err := at(c, 100).State(ctx); err != nil || c.Stats().Unmatched != sofar.Unmatched {
			t.Error(err, c.Stats())
		}
		works(t, "take away", s.ServeLog(server.LogService{}))
	})
}

func TestLineThatIsNone(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		called := make(chan struct{}, 1)
		works(t, "serve", b.ServeLog(server.LogService{Receive: func(context.Context, server.LogLine) { called <- struct{}{} }}))
		r := rawDial(t, b)
		works(t, "send", r.send(adscodec.CmdNotification, 4, []byte{1, 2, 3}))
		works(t, "send", r.send(adscodec.CmdReadState, 4, nil))
		if c := r.code(); c != 0 || b.Stats().Malformed != 1 || len(called) != 0 {
			t.Error(c, b.Stats())
		}
	})
}

// The request for the messages of the logger that the engineering tools of TwinCAT send, as
// it was recorded.
func TestRecordedLogSubscription(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		works(t, "serve", b.ServeLog(server.LogService{Subscribe: true}))
		r := rawDial(t, b)
		q := []byte{1, 0, 0, 0, 0xFF, 0xFF, 0, 0, 0, 4, 0, 0, 3, 0, 0, 0}
		works(t, "send", r.send(adscodec.CmdAddNotification, 4, append(q, make([]byte, 24)...)))
		if c := r.code(); c != 0 {
			t.Error(c)
		}
	})
}

func TestRegistry(t *testing.T) {
	const machine, user = adscodec.RegistryLocalMachine, adscodec.RegistryCurrentUser
	dword := func(name string, n byte) adscodec.RegistryValue {
		return adscodec.RegistryValue{Name: name, Type: adscodec.RegistryDWord, Data: []byte{n, 0, 0, 0}}
	}
	system(t, []uint16{10000}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, _ *routed) {
		ctx, reg, s := t.Context(), c.SystemService(plc.NetID).Registry(), on[10000]
		tree, err := server.NewRegistry(server.RegistryOptions{})
		works(t, "new", err)
		works(t, "set", tree.SetValue(machine, `Software\B\C`, dword("One", 1)))
		works(t, "set", tree.SetValue(machine, `software\a`, dword("", 2)))
		works(t, "serve", s.ServeRegistry(tree))
		keys, err := reg.Keys(ctx, machine, `SOFTWARE`)
		gives(t, "keys", keys, err, []string{"a", "B"})
		keys, err = reg.Keys(ctx, machine, "")
		gives(t, "keys of the root", keys, err, []string{"Software"})
		keys, err = reg.Keys(ctx, user, "")
		gives(t, "another root", keys, err, nil)
		keys, err = reg.Keys(ctx, machine, "None")
		gives(t, "no key", keys, err, nil)
		values, err := reg.Values(ctx, machine, `Software\b\c`)
		gives(t, "values", values, err, []adscodec.RegistryValue{dword("One", 1)})
		data, err := reg.Data(ctx, machine, `Software\B\C`, "ONE")
		gives(t, "data", data, err, []byte{1, 0, 0, 0})
		_, err = reg.Data(ctx, machine, `Software\B\C`, "two")
		code(t, "no value", err, adscodec.CodeNotFound)
		code(t, "write", reg.SetValue(ctx, machine, `Software\B`, dword("x", 1)), adscodec.CodeInvalidAccess)
		code(t, "delete", reg.DeleteKey(ctx, client.DeleteKey{Root: machine, Key: `Software\B`, Confirm: true}), adscodec.CodeInvalidIndexGroup)

		d := at(c, 10000)
		for name, x := range map[string]struct {
			offset uint32
			length int
			data   string
		}{"no end": {0, 10, "Software"}, "short": {0, 1, "Software\x00"}, "short value": {0, 3, "Software\\B\\C\x00One\x00"}, "more": {0, 10, "a\x00b\x00c\x00"}, "a value at an offset": {1, 10, "Software\\B\\C\x00One\x00"}} {
			_, err := d.ReadWrite(ctx, 200, x.offset, x.length, []byte(x.data))
			if name == "more" {
				code(t, name, err, adscodec.CodeNotFound)
				continue
			}
			code(t, name, err, adscodec.CodeInvalidSize)
		}
		_, err = d.ReadWrite(ctx, 200, 0, 10, []byte("a\\\\b\x00"))
		code(t, "an empty name", err, adscodec.CodeInvalidData)

		open, err := server.NewRegistry(server.RegistryOptions{Write: true, Delete: true, Keys: 3, Values: 2, Bytes: 20})
		works(t, "new", err)
		works(t, "serve", s.ServeRegistry(open))
		works(t, "write", reg.SetValue(ctx, user, `A\B`, dword("v", 1)))
		works(t, "write again", reg.SetValue(ctx, user, `a\b`, dword("V", 3)))
		mine, err := open.Values(user, `A\B`)
		gives(t, "values", mine, err, []adscodec.RegistryValue{dword("v", 3)})
		code(t, "too many keys", reg.SetValue(ctx, user, `A\C\D`, dword("v", 1)), adscodec.CodeNoMemory)
		works(t, "a second value", reg.SetValue(ctx, user, `A\B`, dword("w", 1)))
		code(t, "too many values", reg.SetValue(ctx, user, `A\B`, dword("x", 1)), adscodec.CodeNoMemory)
		code(t, "too many bytes", reg.SetValue(ctx, user, `A\B`, adscodec.RegistryValue{Name: "v", Type: adscodec.RegistryBinary, Data: make([]byte, 14)}), adscodec.CodeNoMemory)
		code(t, "write at an offset", d.Write(ctx, 201, 1, nil), adscodec.CodeInvalidIndexOffset)
		code(t, "write nothing", d.Write(ctx, 201, 0, nil), adscodec.CodeInvalidSize)
		code(t, "write a wrong value", d.Write(ctx, 201, 0, []byte("A\x00v\x00\x04\x00\x00\x00\x01")), adscodec.CodeInvalidData)
		code(t, "delete nothing", d.Write(ctx, 207, 0, []byte("A")), adscodec.CodeInvalidSize)
		code(t, "delete at an offset", d.Write(ctx, 207, 1, []byte("A\x00")), adscodec.CodeInvalidIndexOffset)
		code(t, "delete no key", reg.DeleteKey(ctx, client.DeleteKey{Root: user, Key: `A\X`, Confirm: true}), adscodec.CodeNotFound)
		code(t, "delete the root", d.Write(ctx, 207, 0, []byte("\x00")), adscodec.CodeInvalidData)
		works(t, "delete", reg.DeleteKey(ctx, client.DeleteKey{Root: user, Key: `A\B`, Confirm: true}))
		names, err := open.Keys(user, "")
		gives(t, "keys", names, err, []string{"A"})
		names, err = open.Keys(user, "A")
		gives(t, "keys", names, err, []string{})
		// What was deleted counts no more.
		works(t, "delete", open.DeleteKey(user, "A"))
		works(t, "fill", open.SetValue(user, `1\2\3`, adscodec.RegistryValue{Name: "v", Type: adscodec.RegistryBinary, Data: make([]byte, 16)}))
		works(t, "delete all", open.DeleteKey(user, "1"))
		works(t, "fill", open.SetValue(user, `1\2\3`, adscodec.RegistryValue{Name: "v", Type: adscodec.RegistryBinary, Data: make([]byte, 16)}))

		works(t, "take away", s.ServeRegistry(nil))
		_, err = reg.Keys(ctx, user, "")
		code(t, "taken away", err, adscodec.CodeInvalidIndexGroup)
	})
	if _, err := server.NewRegistry(server.RegistryOptions{Keys: -1}); !errors.Is(err, server.ErrRegistry) {
		t.Error(err)
	}
	tree, _ := server.NewRegistry(server.RegistryOptions{})
	_, keys := tree.Keys(3, "")
	_, none := tree.Keys(user, "x")
	_, values := tree.Values(user, "é")
	for name, err := range map[string]error{
		"root": tree.SetValue(3, "A", dword("", 1)), "no key": tree.SetValue(user, "", dword("", 1)), "type": tree.SetValue(user, "A", adscodec.RegistryValue{Type: 99}), "name": tree.SetValue(user, "A", dword("é", 1)),
		"deep": tree.SetValue(user, strings.Repeat(`a\`, 32)+"a", dword("", 1)), "keys of root 3": keys, "keys of none": none, "values": values,
		"delete below root 3": tree.DeleteKey(3, "A"), "delete a root": tree.DeleteKey(user, ""), "delete nothing": tree.DeleteKey(user, "A"),
	} {
		if !errors.Is(err, server.ErrRegistry) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestEtherCATServices(t *testing.T) {
	const master = adscodec.PortEtherCATMaster
	system(t, []uint16{300, master, 1001, 10000}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, _ *routed) {
		ctx := t.Context()
		works(t, "serve", on[300].ServeIO(server.IODevice{ID: 1, Type: 111, Name: "Device 1", NetID: ams.NetID{0, 0, 0, 0, 2, 1}}, server.IODevice{ID: 3, Name: "Device 3"}))
		devices, err := c.IO(plc.NetID).Devices(ctx)
		if err != nil || len(devices) != 2 || string(devices[0].Name) != "Device 1" || devices[0].Type != 111 || devices[0].NetID != (ams.NetID{192, 0, 2, 10, 2, 1}) || !errors.Is(devices[1].NoNetID, adscodec.CodeInvalidIndexOffset) {
			t.Errorf("%+v, %v", devices, err)
		}
		for name, d := range map[string][]server.IODevice{"ID 0": {{}}, "a high ID": {{ID: 0x9000}}, "twice": {{ID: 1}, {ID: 1}}, "a long name": {{ID: 1, Name: strings.Repeat("x", 254)}}} {
			if err := on[300].ServeIO(d...); err == nil {
				t.Error(name)
			}
		}
		works(t, "take away", on[300].ServeIO())

		slaves := []server.EtherCATSlave{
			{Address: 1001, Identity: adscodec.SlaveIdentity{Vendor: 2, Product: 3}, SlaveState: adscodec.SlaveState{State: adscodec.EtherCATOp}, Errors: [4]uint32{1, 2}},
			{Address: 1002, SlaveState: adscodec.SlaveState{State: adscodec.EtherCATPreOp, Fault: adscodec.SlaveFaultError}},
		}
		var calls []string
		var states []adscodec.EtherCATState
		command := func(_ context.Context, c adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error) {
			c.Position += uint16(len(slaves))
			c.Counter = 1
			return c, nil
		}
		frames, clocks := adscodec.FrameCounters{Cyclic: 4}, adscodec.ClockStatistics{Count: 4}
		full := server.EtherCATService{State: yields(adscodec.EtherCATOp), Slaves: yields(slaves), Frames: yields(frames), Clocks: yields(clocks), Command: command, ChangeCommand: command,
			SetState: func(_ context.Context, s adscodec.EtherCATState) error { states = append(states, s); return nil },
			SetSlaveState: func(_ context.Context, a uint16, s adscodec.EtherCATState) error {
				states = append(states, s, adscodec.EtherCATState(a-1000))
				return nil
			},
			ResetFrames: does(&calls, "frames"), StartClocks: does(&calls, "start"), StopClocks: does(&calls, "stop"), ClearClocks: does(&calls, "clear")}
		works(t, "serve", on[master].ServeEtherCAT(full))
		m, d := c.EtherCATMaster(plc.NetID), at(c, master)
		state, err := m.State(ctx)
		gives(t, "state", state, err, adscodec.EtherCATOp)
		all, err := m.Slaves(ctx)
		if err != nil || len(all) != 2 || all[0].Identity != slaves[0].Identity || all[1].Address != 1002 || all[1].SlaveState != slaves[1].SlaveState {
			t.Errorf("%+v, %v", all, err)
		}
		one, err := m.SlaveState(ctx, 1002)
		gives(t, "state of a slave", one, err, slaves[1].SlaveState)
		crc, err := m.Errors(ctx, 1001)
		gives(t, "errors", crc, err, [4]uint32{1, 2})
		sums, err := d.Read(ctx, 0x12, 0, 100)
		gives(t, "sums", sums, err, []byte{3, 0, 0, 0, 0, 0, 0, 0})
		for length, want := range map[int][]byte{2: {2, 0}, 3: {2, 0}, 4: {2, 0, 0, 0}, 100: {2, 0, 0, 0}} {
			n, err := d.Read(ctx, 6, 0, length)
			gives(t, "count", n, err, want)
		}
		_, err = d.Read(ctx, 6, 0, 1)
		code(t, "a short count", err, adscodec.CodeInvalidSize)
		_, err = m.Identity(ctx, 1003)
		code(t, "no slave", err, adscodec.CodeInvalidIndexOffset)
		f, err := m.Frames(ctx)
		gives(t, "frames", f, err, frames)
		k, err := m.Clocks(ctx)
		gives(t, "clocks", k, err, clocks)
		got, err := m.Command(ctx, adscodec.EtherCATCommand{Type: adscodec.EtherCATAPRD})
		gives(t, "command", got, err, adscodec.EtherCATCommand{Type: adscodec.EtherCATAPRD, Position: 2, Counter: 1})
		_, err = m.ChangeCommand(ctx, client.EtherCATChange{EtherCATCommand: adscodec.EtherCATCommand{Type: adscodec.EtherCATBWR}, Confirm: true})
		works(t, "command that writes", err)
		works(t, "set state", m.SetState(ctx, client.SetEtherCATState{State: adscodec.EtherCATSafeOp, Confirm: true}))
		works(t, "set state of a slave", m.SetSlaveState(ctx, 1002, adscodec.EtherCATInit))
		for _, do := range []func(context.Context) error{m.ResetFrames, m.StartClocks, m.StopClocks, m.ClearClocks} {
			works(t, "change", do(ctx))
		}
		if !slices.Equal(calls, []string{"frames", "start", "stop", "clear"}) || !slices.Equal(states, []adscodec.EtherCATState{4, 1, 2}) {
			t.Error(calls, states)
		}
		code(t, "state with data", d.Write(ctx, 3, 8, []byte{1}), adscodec.CodeInvalidSize)
		code(t, "state 5", d.Write(ctx, 3, 5, nil), adscodec.CodeInvalidIndexOffset)
		code(t, "slave state of 1 byte", d.Write(ctx, 9, 1001, []byte{1}), adscodec.CodeInvalidSize)
		code(t, "slave 0", d.Write(ctx, 9, 0, []byte{1, 0}), adscodec.CodeInvalidIndexOffset)
		code(t, "slave state 0", d.Write(ctx, 9, 1001, []byte{0, 0}), adscodec.CodeInvalidData)
		_, err = d.ReadWrite(ctx, 0x2C, 0, 16, []byte{1})
		code(t, "half a command", err, adscodec.CodeInvalidSize)

		fails := func(_ context.Context, c adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error) {
			return c, adscodec.CodeDeviceTimeout
		}
		none := func(context.Context) ([]server.EtherCATSlave, error) { return nil, adscodec.CodeBusy }
		works(t, "serve", on[master].ServeEtherCAT(server.EtherCATService{Command: fails, Slaves: none}))
		_, err = m.Command(ctx, adscodec.EtherCATCommand{Type: adscodec.EtherCATBRD})
		code(t, "no slave answers", err, adscodec.CodeDeviceTimeout)
		_, err = m.ChangeCommand(ctx, client.EtherCATChange{EtherCATCommand: adscodec.EtherCATCommand{Type: adscodec.EtherCATBWR}, Confirm: true})
		code(t, "not enabled", err, adscodec.CodeInvalidAccess)
		_, err = m.Slaves(ctx)
		code(t, "slaves that fail", err, adscodec.CodeBusy)
		_, err = d.Read(ctx, 6, 0, 2)
		code(t, "a count that fails", err, adscodec.CodeBusy)
		works(t, "serve", on[master].ServeEtherCAT(server.EtherCATService{State: yields(adscodec.EtherCATOp)}))
		_, err = m.Slaves(ctx)
		code(t, "slaves that are not enabled", err, adscodec.CodeInvalidIndexGroup)
		code(t, "not enabled", m.SetState(ctx, client.SetEtherCATState{State: adscodec.EtherCATOp, Confirm: true}), adscodec.CodeInvalidAccess)
	})
}

func TestMailbox(t *testing.T) {
	system(t, []uint16{1001, 10000}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, _ *routed) {
		ctx := t.Context()
		slave := c.EtherCATMaster(plc.NetID).Slave(1001)
		_, err := slave.Objects(ctx)
		code(t, "not enabled", err, adscodec.CodeInvalidIndexGroup)
		objects := map[server.Object][]byte{{Index: 0x1018, Subindex: 1}: {2, 0, 0, 0}, {Index: 0xF020}: {1, 0}, {Index: 0xF020, Subindex: 1}: {3, 0, 2, 0}}
		parameters := map[server.Parameter][]byte{{Drive: 1, IDN: 100, Element: adscodec.SoEUnit}: []byte("rpm")}
		m := server.MailboxService{
			ReadObject: func(_ context.Context, o server.Object) ([]byte, error) {
				if b, ok := objects[o]; ok {
					return b, nil
				}
				return nil, adscodec.CodeNotFound
			},
			Objects:        yields([]uint16{0x1000, 0x1018}),
			ReadParameter:  func(_ context.Context, p server.Parameter) ([]byte, error) { return parameters[p], nil },
			WriteObject:    func(_ context.Context, o server.Object, b []byte) error { objects[o] = b; return nil },
			WriteParameter: func(_ context.Context, p server.Parameter, b []byte) error { parameters[p] = b; return nil },
		}
		works(t, "serve", on[1001].ServeMailbox(m))
		works(t, "serve", on[10000].ServeMailbox(server.MailboxService{ReadObject: m.ReadObject}))
		all, err := slave.Objects(ctx)
		gives(t, "objects", all, err, []uint16{0x1000, 0x1018})
		b, err := slave.ReadObject(ctx, client.Object{Index: 0x1018, Subindex: 1}, 100)
		gives(t, "object", b, err, []byte{2, 0, 0, 0})
		_, err = slave.ReadObject(ctx, client.Object{Index: 0x1018, Subindex: 1}, 3)
		code(t, "a short object", err, adscodec.CodeInvalidSize)
		_, err = slave.ReadObject(ctx, client.Object{Index: 1}, 3)
		code(t, "no object", err, adscodec.CodeNotFound)
		works(t, "write", slave.WriteObject(ctx, client.Object{Index: 0x8000, Complete: true}, []byte{9}))
		if !bytes.Equal(objects[server.Object{Index: 0x8000, Complete: true}], []byte{9}) {
			t.Error(objects)
		}
		b, err = slave.ReadParameter(ctx, client.Parameter{Drive: 1, IDN: 100, Element: adscodec.SoEUnit}, 100)
		gives(t, "parameter", b, err, []byte("rpm"))
		works(t, "write", slave.WriteParameter(ctx, client.Parameter{IDN: 5}, []byte{9}))
		if !bytes.Equal(parameters[server.Parameter{IDN: 5, Element: adscodec.SoEValue}], []byte{9}) {
			t.Error(parameters)
		}
		modules, err := c.SystemService(plc.NetID).Diagnosis().Modules(ctx)
		gives(t, "modules", modules, err, []client.Module{{Type: 2, ID: 3}})
		d := at(c, 1001)
		_, err = d.Read(ctx, 0xF302, 1<<9, 4)
		code(t, "a bit that nobody knows", err, adscodec.CodeInvalidIndexOffset)
		code(t, "a bit that nobody knows", d.Write(ctx, 0xF420, 1<<31, nil), adscodec.CodeInvalidIndexOffset)
		_, err = d.ReadWrite(ctx, 0xF302, 0, 4, nil)
		code(t, "a ReadWrite", err, adscodec.CodeServiceNotSupported)
	})
}

func TestServeRoutes(t *testing.T) {
	system(t, []uint16{10000}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, _ *routed) {
		ctx, d := t.Context(), at(c, 10000)
		table := []adscodec.RouteEntry{{Name: "first", NetID: clientID, Address: "192.0.2.20", Transport: 1, Flags: adscodec.RouteFlagTemporary, Timeout: 5}}
		full := server.RouteService{
			List: func(context.Context) ([]adscodec.RouteEntry, error) { return table, nil },
			Add: func(_ context.Context, r adscodec.RouteEntry) error {
				if r.Name == "no" {
					return adscodec.CodeInvalidAccess
				}
				table = append(table, r)
				return nil
			},
			Remove: func(_ context.Context, name string) error {
				i := slices.IndexFunc(table, func(r adscodec.RouteEntry) bool { return r.Name == name })
				if i < 0 {
					return adscodec.CodeNotFound
				}
				table = slices.Delete(table, i, i+1)
				return nil
			},
		}
		works(t, "serve", on[10000].ServeRoutes(full))
		second := adscodec.RouteEntry{Name: "second", NetID: plc.NetID, Address: "plc.example", Transport: 1}
		works(t, "add", d.AddRoute(ctx, second))
		got, err := d.Routes(ctx)
		gives(t, "two routes", got, err, []adscodec.RouteEntry{{Name: "first", NetID: clientID, Address: "192.0.2.20", Transport: 1, Flags: adscodec.RouteFlagTemporary, Timeout: 5}, second})
		works(t, "remove", d.RemoveRoute(ctx, "first"))
		got, err = d.Routes(ctx)
		gives(t, "one route", got, err, []adscodec.RouteEntry{second})
		code(t, "remove again", d.RemoveRoute(ctx, "first"), adscodec.CodeNotFound)
		code(t, "refused", d.AddRoute(ctx, adscodec.RouteEntry{Name: "no", Address: "a"}), adscodec.CodeInvalidAccess)
		_, err = d.Read(ctx, adscodec.GroupListRoutes, 0, 20)
		code(t, "too short to read", err, adscodec.CodeInvalidSize)
		nameless, err := adscodec.RouteEntry{Address: "a"}.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		code(t, "no name", d.Write(ctx, adscodec.GroupAddRoute, 0, nameless), adscodec.CodeInvalidData)
		code(t, "no route", d.Write(ctx, adscodec.GroupAddRoute, 0, []byte{1}), adscodec.CodeInvalidData)
		code(t, "remove nothing", d.Write(ctx, adscodec.GroupRemoveRoute, 0, []byte{0}), adscodec.CodeInvalidData)
		_, err = d.ReadWrite(ctx, adscodec.GroupRemoveRoute, 0, 4, []byte("second\x00"))
		code(t, "no write", err, adscodec.CodeInvalidData)

		table = []adscodec.RouteEntry{{Name: "Ä"}}
		_, err = d.Routes(ctx)
		code(t, "a name that cannot be sent", err, adscodec.CodeDeviceError)
		full.List = func(context.Context) ([]adscodec.RouteEntry, error) { return nil, adscodec.CodeBusy }
		works(t, "serve", on[10000].ServeRoutes(full))
		_, err = d.Routes(ctx)
		code(t, "busy", err, adscodec.CodeBusy)

		switched := ""
		works(t, "serve", on[10000].ServeRoutes(server.RouteService{Switch: func(_ context.Context, route string, to adscodec.RouteSwitch) error {
			if route == "MQTT:none" {
				return adscodec.CodeNotFound
			}
			switched = fmt.Sprint(route, " ", to)
			return nil
		}}))
		works(t, "disable", d.SwitchRoute(ctx, adscodec.MQTTRoute("a", "b"), adscodec.RouteDisable))
		gives(t, "disabled", switched, nil, "MQTT:a:b 1")
		works(t, "with a zero byte", d.Write(ctx, adscodec.GroupSwitchRoute, 4, []byte("MQTT:c\x00")))
		gives(t, "enabled", switched, nil, "MQTT:c 4")
		code(t, "no such route", d.SwitchRoute(ctx, "MQTT:none", adscodec.RouteEnable), adscodec.CodeNotFound)
		code(t, "no text", d.Write(ctx, adscodec.GroupSwitchRoute, 1, nil), adscodec.CodeInvalidData)
		code(t, "no such switch", d.Write(ctx, adscodec.GroupSwitchRoute, 5, []byte("MQTT:c")), adscodec.CodeInvalidIndexOffset)
		_, err = d.ReadWrite(ctx, adscodec.GroupSwitchRoute, 1, 4, []byte("MQTT:c"))
		code(t, "no write", err, adscodec.CodeInvalidData)

		// Without the functions that change it, the table can only be read.
		works(t, "serve", on[10000].ServeRoutes(server.RouteService{List: yields([]adscodec.RouteEntry(nil))}))
		got, err = d.Routes(ctx)
		gives(t, "no routes", got, err, nil)
		if err := d.AddRoute(ctx, second); err == nil {
			t.Error("added")
		}
		works(t, "serve", on[10000].ServeRoutes(server.RouteService{}))
		_, err = d.Routes(ctx)
		code(t, "gone", err, adscodec.CodeInvalidIndexGroup)
	})
}
