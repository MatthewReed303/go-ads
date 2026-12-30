// SPDX-License-Identifier: MIT

package twin

import (
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/tmc"
)

// Stop puts the device in the ADS state Stop: clients can still read and write its values.
// No task runs until [Twin.Start]. A step that runs is cancelled, also the one that calls
// Stop, and nothing of it is applied. The time goes on, and the periods that pass are counted
// as missed.
func (t *Twin) Stop() error {
	t.control.Lock()
	defer t.control.Unlock()
	if ok, err := t.rest(true); !ok {
		return err
	}
	t.srv.SetState(adscodec.DeviceState{ADS: adscodec.StateStop})
	t.tell(DeviceStopped)
	return nil
}

// Start puts the device in the state Run after [Twin.Stop], and lets the tasks go on.
func (t *Twin) Start() error {
	t.control.Lock()
	defer t.control.Unlock()
	if ok, err := t.rest(false); !ok {
		return err
	}
	t.srv.SetState(adscodec.DeviceState{ADS: adscodec.StateRun})
	t.tell(DeviceStarted)
	t.goOn(false)
	return nil
}

// Restart does what the restart of a PLC does: see [server.Server.Restart]. Persistent
// values stay, and all others are the start values of the project and of the scenario.
// Every connection ends. The device is in the state Run, and the clock at zero: every task
// begins again, also one that failed, but none that [Task.Stop] stopped. A step that runs is
// cancelled as by [Twin.Stop]. Faults stay as they are.
func (t *Twin) Restart() (server.Replaced, error) {
	t.control.Lock()
	defer t.control.Unlock()
	if _, err := t.rest(true); err != nil {
		return server.Replaced{}, err
	}
	p := t.program
	if b, err := t.srv.Value(stampName); err == nil { // of the build, so it stays
		p.Set = []server.Value{{Name: stampName, Data: b}}
	}
	r, err := t.replace(func() (server.Replaced, error) { return t.srv.Restart(p) })
	if err == nil {
		t.srv.SetState(adscodec.DeviceState{ADS: adscodec.StateRun})
		t.tell(DeviceRestarted)
	}
	t.goOn(err == nil)
	return r, err
}

// OnlineChange gives the device another version of its project, as an online change does:
// see [server.Server.OnlineChange]. Symbols that are the same keep their values, handles and
// subscriptions, and the others begin with the start values of f and of the scenario.
// TwinCAT_SystemInfoVarList._AppInfo tells the clients, when f has it. When f is not
// valid, nothing changes.
//
// The tasks and the clock go on. A step that runs meanwhile applies nothing, because it
// began with the other program, and the next one comes in its time. One that needs a symbol
// that is not there any more fails. [Twin.Report] is about f from now on.
func (t *Twin) OnlineChange(f *tmc.File) (server.Replaced, error) {
	t.control.Lock()
	defer t.control.Unlock()
	if err := t.open(); err != nil {
		return server.Replaced{}, err
	}
	p, report, err := t.read(f)
	if err != nil {
		return server.Replaced{}, err
	}
	// Whatever is wrong with it is found on a device that nobody sees.
	trial, err := server.New(t.srv.Addr())
	if err == nil {
		defer func() { _ = trial.Close() }()
		_, err = trial.OnlineChange(p)
	}
	if err != nil {
		return server.Replaced{}, err
	}
	if t.scenario != nil {
		values, misfits := t.scenario.values(device{trial}, t.limits)
		p.Values = append(p.Values, values...)
		report.Misfits = append(report.Misfits, misfits...)
	}
	changed := p
	for _, name := range []string{changesName, stampName} {
		if v, ok := t.revised(trial, name); ok {
			changed.Set = append(changed.Set, v)
		}
	}
	r, err := t.replace(func() (server.Replaced, error) { return t.srv.OnlineChange(changed) })
	if err == nil {
		t.program = p
		t.reported(report)
		t.tell(ProgramChanged)
	}
	return r, err
}

// The variables by which a client finds out about an online change.
const (
	changesName = "TwinCAT_SystemInfoVarList._AppInfo.OnlineChangeCnt"
	stampName   = "TwinCAT_SystemInfoVarList._AppInfo.AppTimestamp"
)

// revised returns a variable of the new program with a number that the device did not have.
func (t *Twin) revised(trial *server.Server, name string) (server.Value, bool) {
	_, s, err := device{trial}.find(name)
	if err != nil || s.Size != 4 {
		return server.Value{}, false
	}
	number := func(s *server.Server) uint32 {
		b, _ := s.Value(name)
		n, _ := adscodec.ParseHandle(b) // 0 when it did not have the variable
		return n
	}
	return server.Value{Name: name, Data: adscodec.AppendHandle(nil, max(number(t.srv)+1, number(trial)))}, true
}

// replace gives the device another program, when no step is being applied.
func (t *Twin) replace(fn func() (server.Replaced, error)) (server.Replaced, error) {
	t.changing.Lock()
	defer t.changing.Unlock()
	r, err := fn()
	if err == nil {
		t.epoch++
	}
	return r, err
}

func (t *Twin) open() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	return nil
}

// rest notes that the device is stopped or not, and stops the tasks for the former. It
// returns false when that was so before.
func (t *Twin) rest(stopped bool) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false, ErrClosed
	}
	was := t.stopped
	t.stopped = stopped
	for _, k := range t.tasks {
		if !stopped || k.plan {
			continue
		}
		k.again = false
		if k.running {
			k.restLocked()
			if k.busy {
				k.step.cancelled()
			}
		}
	}
	return was != stopped, nil
}

// goOn lets the tasks run, from the beginning after a restart.
func (t *Twin) goOn(restart bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopped = false
	if restart {
		t.past += t.now
		t.now, t.began = 0, time.Now()
	}
	for _, k := range t.tasks {
		if restart {
			if k.plan && k.running {
				k.restLocked()
			}
			k.next, k.first = k.at, k.stats.Steps
			if k.failed {
				k.off, k.failed = false, false
			}
		}
		if !k.plan || restart {
			k.beginAgainLocked(!restart)
		}
	}
}

func (t *Twin) reported(r Report) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report = r
}

func (t *Twin) tell(k EventKind) { t.events.add(Event{Time: t.Now(), Kind: k}) }
