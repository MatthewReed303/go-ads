// SPDX-License-Identifier: MIT

package twin_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/twin"
)

func TestFaultsOfATwin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &diary{}
		w := start(t, twin.Options{Simulated: true, Events: l.add, Writable: true, Server: []server.Option{route}})
		d := connect(t, w)
		write := func(name string) error { return client.Write(t.Context(), d, name, int16(1)) }

		// By a call, and in the order in which they were set.
		busy := twin.Fault{Name: "busy", Kind: server.FaultRefuse, Code: adscodec.CodeBusy, Symbols: []string{"Main.nParts"}, Operations: []server.Operation{server.OperationWrite}}
		done(t, w.SetFault(busy), w.SetFault(twin.Fault{Name: "all", Kind: server.FaultRefuse, Code: adscodec.CodeNotReady, Operations: []server.Operation{server.OperationWrite}}))
		if err := write("Main.nParts"); !errors.Is(err, adscodec.CodeBusy) {
			t.Error(err)
		}
		if err := write("Main.nCopy"); !errors.Is(err, adscodec.CodeNotReady) {
			t.Error(err)
		}
		if n, ok := w.EndFault("all"); n == 0 || !ok || w.FaultCount("busy") != 1 {
			t.Error(n, ok, w.FaultCount("busy"))
		}
		if n, ok := w.EndFault("all"); n != 0 || ok || w.FaultCount("all") != 0 {
			t.Error(n, ok)
		}
		done(t, write("Main.nCopy"))
		// By time, and with another one in the place of a fault with its name.
		busy.From, busy.Until = 2*time.Second, 3*time.Second
		done(t, w.SetFault(busy))
		for range 4 {
			err := write("Main.nParts")
			if now := w.Now(); errors.Is(err, adscodec.CodeBusy) != (now == 2*time.Second) {
				t.Errorf("%v: %v", now, err)
			}
			advance(t, w, time.Second)
		}
		synctest.Wait()
		if n := len(l.lines); n < 3 || l.lines[0] != "0s fault happened busy" || l.lines[n-1] != "2s fault happened busy" {
			t.Errorf("%q", l.lines)
		}
		// Samples stop when nothing answers, and come again.
		var got []byte
		s, err := d.Subscribe(t.Context(), client.SubscribeRequest{Group: adscodec.GroupMemory, Offset: place(t, w, "Main.nCopy"), Length: 2, Cycle: time.Millisecond}, func(s client.Sample) { got = append(got, s.Data[0]) })
		done(t, err)
		time.Sleep(time.Second)
		done(t, w.SetFault(twin.Fault{Name: "silent", Kind: server.FaultSilence}))
		for n := range int16(3) {
			done(t, w.Do(t.Context(), func(s *twin.Step) error { twin.Set(s, "Main.nCopy", n+7); return nil }))
			time.Sleep(time.Second)
		}
		if _, ok := w.EndFault("silent"); !ok {
			t.Error("no fault")
		}
		time.Sleep(time.Second)
		done(t, s.Unsubscribe(t.Context()))
		if !bytes.Equal(got, []byte{1, 9}) {
			t.Error(got)
		}
	})
}

func place(t *testing.T, w *twin.Twin, name string) uint32 {
	t.Helper()
	s, ok := w.Server().Lookup(name)
	if !ok {
		t.Fatal(name)
	}
	return s.Offset
}

// Each client has its own count, which goes on when it connects again.
func TestFaultsAreCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		other := ams.NetID{192, 0, 2, 21, 1, 1}
		w := start(t, twin.Options{Server: []server.Option{server.InsecureAllowAnyClient()}, Limits: twin.Limits{Faults: 1}})
		ln := pipe.Listen("192.0.2.10:48898")
		go func() { _ = w.Server().Serve(ln) }()
		defer func() { _ = w.Close(context.Background()) }()
		ask := func(id ams.NetID, port uint16) error {
			c, err := client.Dial(t.Context(), "plc", client.WithDialer(ln.Dialer("192.0.2.20:5000")), client.WithLocalAddr(ams.Addr{NetID: id, Port: port}))
			done(t, err)
			defer func() { _ = c.Close(); <-c.Done() }()
			_, err = c.Device(twin.DefaultAddr).State(t.Context())
			return err
		}
		f := twin.Fault{Name: "second and third", Kind: server.FaultDisconnect, After: 1, Times: 2}
		done(t, w.SetFault(f))
		for _, id := range []ams.NetID{clientID, other} {
			for i, fails := range []bool{false, true, true, false, false} {
				if err := ask(id, 1); (err != nil) != fails {
					t.Errorf("%v, request %d: %v", id, i+1, err)
				}
			}
		}
		if n := w.FaultCount(f.Name); n != 4 {
			t.Error(n)
		}
		if err := w.SetFault(twin.Fault{Name: "more", Kind: server.FaultSilence}); !errors.Is(err, twin.ErrLimit) {
			t.Error(err)
		}
		// More clients than are counted.
		f.After, f.Times = 1, 0
		done(t, w.SetFault(f))
		failed := 0
		for i := range 10_003 {
			if ask(ams.NetID{10, 0, byte(i >> 8), byte(i), 1, 1}, 1) != nil {
				failed++
			}
		}
		if failed != 2 {
			t.Errorf("%d of the last three", failed)
		}
	})
}

func TestFaultErrors(t *testing.T) {
	w := start(t, twin.Options{Simulated: true})
	refuse := twin.Fault{Name: "a", Kind: server.FaultRefuse, Code: adscodec.CodeBusy}
	for name, change := range map[string]func(*twin.Fault){
		"name":     func(f *twin.Fault) { f.Name = "" },
		"kind":     func(f *twin.Fault) { f.Kind = 0 },
		"kinds":    func(f *twin.Fault) { f.Kind = 7 },
		"no code":  func(f *twin.Fault) { f.Code = 0 },
		"code":     func(f *twin.Fault) { f.Kind = server.FaultSilence },
		"delay":    func(f *twin.Fault) { f.Delay = time.Second },
		"no delay": func(f *twin.Fault) { f.Kind, f.Code = server.FaultDelay, 0 },
		"past":     func(f *twin.Fault) { f.Kind, f.Code, f.Delay = server.FaultDelay, 0, -1 },
		"from":     func(f *twin.Fault) { f.From = -1 },
		"until":    func(f *twin.Fault) { f.From, f.Until = 2, 2 },
		"after":    func(f *twin.Fault) { f.After = -1 },
		"times":    func(f *twin.Fault) { f.Times = -1 },
		"symbol":   func(f *twin.Fault) { f.Symbols = []string{"Main.gone"} },
	} {
		f := refuse
		change(&f)
		if err := w.SetFault(f); !errors.Is(err, twin.ErrFault) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for text, want := range map[string]string{
		`"name":"a"`:                          `"" is not known`,
		`"name":"a","kind":"stop","code":"1"`: "only times",
		`"kind":"stop"`:                       "a name",
		`"name":"a","kind":"restart"`:         "some time after",
		`"name":"a","kind":"restart","from":"1s","until":"2s"`:         "some time after",
		`"name":"a","kind":"stop","from":"1s","until":"1s"`:            "ends before",
		`"name":"a","kind":"refuse"`:                                   "code",
		`"name":"a","kind":"refuse","code":"busy"`:                     "no number",
		`"name":"a","kind":"silence","operations":["reading"]`:         `"reading" is not known`,
		`"name":"a","kind":"silence"},{"name":"a","kind":"disconnect"`: "two with that name",
	} {
		s := scenario(t, `{"version":1,"faults":[{`+text+`}]}`)
		if _, err := twin.New(project(t), twin.Options{Scenario: s}); !errors.Is(err, twin.ErrScenario) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", text, err)
		}
	}
	if _, err := twin.New(project(t), twin.Options{Persistent: []string{"Main.stLimits.fLow", "Main.*"}}); !errors.Is(err, adscodec.CodeSymbolNotFound) || !strings.Contains(err.Error(), "fLow") || strings.Contains(err.Error(), "*") {
		t.Error(err)
	}
	two := scenario(t, `{"version":1,"faults":[{"name":"a","kind":"silence"},{"name":"b","kind":"silence"}]}`)
	if _, err := twin.New(project(t), twin.Options{Scenario: two, Limits: twin.Limits{Faults: 1}}); !errors.Is(err, twin.ErrLimit) {
		t.Error(err)
	}
}

// A scenario with everything in it, against a client that has to survive it.
func TestFaultsOfAScenario(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &diary{}
		w := start(t, twin.Options{Simulated: true, Events: l.add, Writable: true, Server: []server.Option{route}, Scenario: scenario(t, `{"version":1,
			"signals":[{"symbol":"Main.nParts","form":"counter","from":0,"to":100,"step":1,"every":"1s"}],
			"faults":[
				{"name":"busy","kind":"refuse","code":"0x708","symbols":["Main.nCopy"],"operations":["read","method"],"from":"1s","until":"2s"},
				{"name":"lost","kind":"lose answer","operations":["write"],"from":"2s","until":"3s","times":1},
				{"name":"pause","kind":"stop","from":"4s","until":"6s"},
				{"name":"power","kind":"restart","from":"10s"}]}`)})
		d := connect(t, w)
		read := func() error { _, err := client.Read[int16](t.Context(), d, "Main.nCopy"); return err }
		done(t, read())
		advance(t, w, time.Second)
		if err := read(); !errors.Is(err, adscodec.CodeBusy) {
			t.Error(err)
		}
		advance(t, w, time.Second)
		if err := d.Write(t.Context(), adscodec.GroupMemory, place(t, w, "Main.nCopy"), []byte{5, 0}); !errors.Is(err, client.ErrOutcomeUnknown) {
			t.Error(err)
		}
		want(t, w, "Main.nCopy", int16(5))
		advance(t, w, 3*time.Second)
		want(t, w, "Main.nParts", int16(3))
		advance(t, w, 2*time.Second)
		want(t, w, "Main.nParts", int16(7))
		advance(t, w, 4*time.Second)
		want(t, w, "Main.nParts", int16(1))
		l.want(t, "1s fault happened busy", "2s fault happened lost", "4s device stopped", "6s device started", "10s device restarted")
	})
}
