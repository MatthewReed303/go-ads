// SPDX-License-Identifier: MIT

package twin_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/tmc"
	"github.com/otfabric/go-ads/twin"
)

// changed is the project of the tests after somebody worked on it: every address moves, one
// symbol is gone, one has another type, and one has another start value.
func changed(t testing.TB, more ...string) *tmc.File {
	t.Helper()
	text := strings.NewReplacer(append([]string{
		`<Symbol><Name>TwinCAT_`, `<Symbol><Name>Main.nNew</Name><BitSize>16</BitSize><BaseType>INT</BaseType><Default><Value>3</Value></Default></Symbol><Symbol><Name>TwinCAT_`,
		`<Symbol><Name>Main.nCopy</Name><BitSize>16</BitSize><BaseType>INT</BaseType><Default><Value>7</Value></Default></Symbol>`, ``,
		`<Symbol><Name>Main.rTemp</Name><BitSize>32</BitSize><BaseType>REAL</BaseType></Symbol>`, `<Symbol><Name>Main.rTemp</Name><BitSize>32</BitSize><BaseType>DINT</BaseType></Symbol>`,
		`<Value>5</Value>`, `<Value>6</Value>`}, more...)...).Replace(press)
	f, err := tmc.Parse([]byte(text), tmc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// diary keeps what a twin tells, and is asked when nothing runs.
type diary struct{ lines []string }

func (l *diary) add(e twin.Event) {
	line := fmt.Sprintf("%v %v", e.Time, e.Kind)
	for _, s := range []string{e.Task, e.Fault} {
		if s != "" {
			line += " " + s
		}
	}
	l.lines = append(l.lines, line)
}

func (l *diary) want(t *testing.T, lines ...string) {
	t.Helper()
	synctest.Wait()
	if !slices.Equal(l.lines, lines) {
		t.Errorf("%q, want %q", l.lines, lines)
	}
	l.lines = nil
}

func count(s *twin.Step) error {
	twin.Set(s, "Main.nParts", int16(s.Count()))
	return nil
}

func done(t testing.TB, errs ...error) {
	t.Helper()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}

func TestStopAndStart(t *testing.T) {
	for _, simulated := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			l := &diary{}
			w := start(t, twin.Options{Simulated: simulated, Events: l.add, Writable: true, Server: []server.Option{route}})
			d := connect(t, w)
			pass := func(by time.Duration) {
				if simulated {
					advance(t, w, by)
				} else {
					time.Sleep(by)
				}
				synctest.Wait()
			}
			k, err := w.Every("count", 10*time.Millisecond, count)
			done(t, err)
			pass(25 * time.Millisecond) // at 0, 10 and 20
			done(t, w.Stop(), w.Stop()) // the second does nothing
			if s, err := d.State(t.Context()); err != nil || s.ADS != adscodec.StateStop {
				t.Error(s, err)
			}
			late, err := w.Every("late", 10*time.Millisecond, func(*twin.Step) error { return nil })
			done(t, err)
			pass(30 * time.Millisecond) // without 30, 40 and 50
			if s := k.Stats(); s.Running || s.Steps != 3 || late.Stats().Running {
				t.Errorf("%+v", s)
			}
			done(t, client.Write(t.Context(), d, "Main.bOn", true)) // the values are there
			done(t, w.Start(), w.Start())
			pass(6 * time.Millisecond) // at 60
			if s := k.Stats(); !s.Running || s.Steps != 4 || s.Missed != 3 || late.Stats().Steps == 0 {
				t.Errorf("%+v, %+v", s, late.Stats())
			}
			want(t, w, "Main.nParts", int16(3))
			if s, err := d.State(t.Context()); err != nil || s.ADS != adscodec.StateRun {
				t.Error(s, err)
			}
			// A task that was stopped stays so, and one that is started while the device is
			// stopped waits for it.
			k.Stop()
			late.Stop()
			done(t, w.Stop(), late.Start())
			if late.Stats().Running {
				t.Error("it runs on a device that is stopped")
			}
			done(t, w.Start())
			if k.Stats().Running || !late.Stats().Running {
				t.Error(k.Stats(), late.Stats())
			}
			l.want(t, "25ms device stopped", "55ms device started", "61ms device stopped", "61ms device started")
		})
	}
}

func TestRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &diary{}
		w := start(t, twin.Options{Simulated: true, Events: l.add, Writable: true, Server: []server.Option{route},
			Persistent: []string{"Main.nBig"},
			Scenario:   scenario(t, `{"version":1,"persistent":["Main.st*"],"values":{"Main.sName":"Press 1"},"signals":[{"symbol":"Main.fTemp","form":"ramp","from":0,"to":1,"over":"1s"}]}`)})
		d := connect(t, w)
		k, err := w.Every("count", 10*time.Millisecond, count)
		done(t, err)
		bad, err := w.Every("bad", time.Second, func(s *twin.Step) error {
			if s.Time() > 0 {
				return errors.New("a mistake")
			}
			return nil
		})
		done(t, err)
		off, err := w.Every("off", time.Second, count)
		done(t, err)
		off.Stop()
		if err := w.Advance(t.Context(), 1005*time.Millisecond); err == nil {
			t.Error("no mistake")
		}
		done(t, client.Write(t.Context(), d, "Main.sName", "x"), client.Write(t.Context(), d, "Main.nBig", uint64(5)), client.Write(t.Context(), d, "Main.stLimits.fLow", 4.0), client.Write(t.Context(), d, "Main.nCopy", int16(4)), w.Stop())
		h, err := d.Open(t.Context(), "Main.nParts")
		done(t, err)
		if r, err := w.Restart(); err != nil || r.Handles != 1 {
			t.Errorf("%+v, %v", r, err)
		}
		if w.Now() != 0 {
			t.Error(w.Now())
		}
		want(t, w, "Main.sName", "Press 1")
		want(t, w, "Main.nBig", uint64(5))
		want(t, w, "Main.stLimits.fLow", 4.0)
		want(t, w, "Main.nCopy", int16(7))
		want(t, w, "Main.nParts", int16(7))
		if _, err := h.Read(t.Context()); err == nil {
			t.Error("the connection is still there")
		}
		if s := w.Server().State(); s.ADS != adscodec.StateRun || !bad.Stats().Running || off.Stats().Running {
			t.Error(s, bad.Stats(), off.Stats())
		}
		advance(t, w, 500*time.Millisecond)
		want(t, w, "Main.fTemp", 0.5)
		want(t, w, "Main.nParts", int16(50)) // the count is from the restart
		if s := k.Stats(); s.Steps != 101+51 || s.Missed != 0 {
			t.Errorf("%+v", s)
		}
		l.want(t, "1s task failed bad", "1.005s device stopped", "1.005s device restarted")
	})
}

// A step that does something to the device is cancelled, and Advance goes on when it has
// returned.
func TestStepThatRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := start(t, twin.Options{Simulated: true})
		var steps []string
		for _, name := range []string{"a", "b"} {
			_, err := w.Every(name, 10*time.Millisecond, func(s *twin.Step) error {
				steps = append(steps, fmt.Sprint(name, s.Time().Milliseconds()))
				if name == "a" && len(steps) == 5 {
					twin.Set(s, "Main.nParts", int16(9))
					if _, err := w.Restart(); err != nil {
						t.Error(err)
					}
					if s.Context().Err() == nil {
						t.Error("the step was not cancelled")
					}
					time.Sleep(time.Second)
					steps = append(steps, "returned")
				}
				return nil
			})
			done(t, err)
		}
		advance(t, w, 35*time.Millisecond) // 20 before the restart, and 15 after it
		if want := []string{"a0", "b0", "a10", "b10", "a20", "returned", "a0", "b0", "a10", "b10"}; !slices.Equal(steps, want) || w.Now() != 15*time.Millisecond {
			t.Error(steps, w.Now())
		}
		want(t, w, "Main.nParts", int16(7))
	})
}

func TestOnlineChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &diary{}
		w := start(t, twin.Options{Simulated: true, Events: l.add, Server: []server.Option{route}, Persistent: []string{"Main.nCopy"},
			Scenario: scenario(t, `{"version":1,"values":{"Main.sName":"Press 1","Main.nCopy":4,"Main.rTemp":2},
				"methods":[{"symbol":"Main.fbPress","method":"Reset","return":true}],
				"signals":[{"symbol":"Main.fTemp","form":"ramp","from":0,"to":1,"over":"1s"},{"symbol":"Main.bOn","form":"toggle","every":"1s"}]}`)})
		d := connect(t, w)
		types, err := d.Types(t.Context())
		done(t, err)
		typed, err := client.Open[int16](t.Context(), types, "Main.nParts")
		done(t, err)
		h, err := d.Open(t.Context(), "Main.nParts")
		done(t, err)
		revision, err := d.Revision(t.Context())
		done(t, err)
		_, err = w.Every("count", 10*time.Millisecond, count)
		done(t, err)
		copies, err := w.Every("copy", 10*time.Millisecond, func(s *twin.Step) error { twin.Set(s, "Main.nCopy", int16(1)); return nil })
		done(t, err)
		advance(t, w, 100*time.Millisecond)

		// What is not valid changes nothing.
		if _, err := w.OnlineChange(&tmc.File{Types: []adscodec.DataType{{}}}); err == nil {
			t.Error("a type without a name")
		}
		want(t, w, "Main.nCopy", int16(1))

		r, err := w.OnlineChange(changed(t))
		if err != nil || len(r.Methods) != 0 {
			t.Errorf("%+v, %v", r, err)
		}
		want(t, w, "Main.nParts", int16(10))
		want(t, w, "Main.nNew", int16(3))
		want(t, w, "Main.stLimits.fLow", 5.0)
		want(t, w, "Main.rTemp", int32(2))
		if v, err := h.Read(t.Context()); err != nil || v[0] != 10 {
			t.Error(v, err)
		}
		// Whoever has the types of before finds out.
		if v, err := typed.Read(t.Context()); !errors.Is(err, client.ErrStaleTypes) {
			t.Error(v, err)
		}
		now, err := d.Revision(t.Context())
		if err != nil || now.OnlineChanges != revision.OnlineChanges+1 || now.Timestamp <= revision.Timestamp || now.SymbolVersion != revision.SymbolVersion {
			t.Errorf("%+v, before %+v, %v", now, revision, err)
		}
		if report := w.Report(); len(report.Misfits) != 2 || !strings.Contains(report.Misfits[0].Error(), "Main.nCopy") || !strings.Contains(report.Misfits[1].Error(), "Main.nCopy") {
			t.Errorf("%+v", report)
		}
		if err := w.Advance(t.Context(), 100*time.Millisecond); !errors.Is(err, adscodec.CodeSymbolNotFound) || copies.Stats().Running {
			t.Error(err)
		}
		want(t, w, "Main.fTemp", 0.2)
		want(t, w, "Main.nParts", int16(20))
		l.want(t, "100ms program changed", "110ms task failed copy")

		// A restart keeps the new program, and the client can tell it from the first one.
		_, err = w.Restart()
		done(t, err)
		want(t, w, "Main.stLimits.fLow", 6.0)
		want(t, w, "TwinCAT_SystemInfoVarList._AppInfo.OnlineChangeCnt", uint32(0))
		if s := value[time.Time](t, w, "TwinCAT_SystemInfoVarList._AppInfo.AppTimestamp"); uint32(s.Unix()) != now.Timestamp {
			t.Error(s, now.Timestamp)
		}
		// A signal that does not fit stops the scenario, and nothing else.
		_, err = w.OnlineChange(changed(t, "Main.bOn", "Main.bOff"))
		done(t, err)
		if err := w.Advance(t.Context(), 200*time.Millisecond); !errors.Is(err, twin.ErrScenario) {
			t.Error(err)
		}
		want(t, w, "Main.nParts", int16(20))
	})
}

// A project without the variables that tell of an online change can have one too.
func TestOnlineChangeUntold(t *testing.T) {
	w := start(t, twin.Options{Simulated: true})
	_, err := w.OnlineChange(changed(t, "SystemInfoVarList._AppInfo", "Info"))
	done(t, err)
	_, err = w.Restart()
	done(t, err)
	_, err = w.OnlineChange(changed(t))
	done(t, err)
	want(t, w, "TwinCAT_SystemInfoVarList._AppInfo.OnlineChangeCnt", uint32(1))
}

// A step that began with another program applies nothing, and its task goes on.
func TestStepAcrossAChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := start(t, twin.Options{Simulated: true})
		k, err := w.Every("slow", 10*time.Millisecond, func(s *twin.Step) error {
			if s.Count() == 0 {
				twin.Set(s, "Main.nBig", uint64(1))
				_, err := w.OnlineChange(changed(t))
				twin.Get[int16](s, "Main.nCopy") // it is not there any more
				return err
			}
			twin.Set(s, "Main.nParts", int16(1))
			return nil
		})
		done(t, err)
		advance(t, w, 0)
		want(t, w, "Main.nBig", uint64(0))
		if s := k.Stats(); !s.Running || s.Err != nil {
			t.Errorf("%+v", s)
		}
		advance(t, w, 10*time.Millisecond)
		want(t, w, "Main.nParts", int16(1))
		if err := w.Do(t.Context(), func(s *twin.Step) error {
			twin.Set(s, "Main.nBig", uint64(1))
			_, err := w.OnlineChange(project(t))
			return err
		}); !errors.Is(err, twin.ErrReplaced) {
			t.Error(err)
		}
		want(t, w, "Main.nBig", uint64(0))
	})
}

func TestLifecycleOfClosed(t *testing.T) {
	w := start(t, twin.Options{Simulated: true})
	done(t, w.Close(context.Background()))
	_, restart := w.Restart()
	_, change := w.OnlineChange(project(t))
	for _, err := range []error{w.Stop(), w.Start(), restart, change} {
		if !errors.Is(err, twin.ErrClosed) {
			t.Error(err)
		}
	}
	if k := twin.EventKind(0).String(); k != "EventKind(0)" {
		t.Error(k)
	}
}

// In real time a task that ran is there again after a restart, from zero.
func TestRestartInRealTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &diary{}
		w := start(t, twin.Options{Events: l.add, Budget: time.Millisecond,
			Scenario: scenario(t, `{"version":1,"faults":[{"name":"pause","kind":"stop","from":"25ms","until":"35ms"},{"name":"power","kind":"restart","from":"55ms"}]}`)})
		k, err := w.Every("count", 10*time.Millisecond, count)
		done(t, err)
		time.Sleep(125 * time.Millisecond)
		synctest.Wait()
		if s := k.Stats(); !s.Running || s.Steps != 12 || s.Missed != 2 || w.Now() != 15*time.Millisecond {
			t.Errorf("%+v at %v", s, w.Now())
		}
		l.want(t, "25ms device stopped", "35ms device started", "55ms device restarted", "25ms device stopped", "35ms device started", "55ms device restarted")
	})
}

// What is planned begins again too, and each limit is for the next project as well.
func TestRestartBeforeAPlan(t *testing.T) {
	enough := 0
	for ; ; enough++ {
		w, err := twin.New(project(t), twin.Options{Limits: twin.Limits{StartMemory: enough + 1}})
		if err == nil {
			enough++
			done(t, w.Close(context.Background()))
			break
		}
		if !errors.Is(err, adscodec.ErrTypeLimit) {
			t.Fatal(err)
		}
	}
	w := start(t, twin.Options{Simulated: true, Limits: twin.Limits{StartMemory: enough}, Scenario: scenario(t, `{"version":1,"faults":[{"name":"pause","kind":"stop","from":"10ms"}]}`)})
	advance(t, w, 5*time.Millisecond)
	_, err := w.Restart()
	done(t, err)
	for _, state := range []adscodec.State{adscodec.StateRun, adscodec.StateStop} {
		advance(t, w, 5*time.Millisecond)
		if s := w.Server().State(); s.ADS != state {
			t.Errorf("%v at %v", s, w.Now())
		}
	}
	const more = `<Symbol><Name>Main.x</Name><BitSize>16</BitSize><BaseType>INT</BaseType><Default><Value>1</Value></Default></Symbol>`
	if _, err := w.OnlineChange(changed(t, `<Symbol><Name>Main.fTemp`, more+`<Symbol><Name>Main.fTemp`, `<Symbol><Name>Main.sName`, strings.ReplaceAll(more, "Main.x", "Main.y")+`<Symbol><Name>Main.sName`)); !errors.Is(err, adscodec.ErrTypeLimit) {
		t.Error(err)
	}
}
