// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

var systemID = ams.NetID{5, 1, 2, 3, 1, 1}

func writeRequest(group, offset uint32, data ...byte) []byte {
	return append(readRequest(group, offset, uint32(len(data))), data...)
}

// Every operation that changes a state is sent once, and an answer of a router for a
// silent device leaves the outcome unknown.
func TestChangesOfTheSystem(t *testing.T) {
	const w, rw = adscodec.CmdWrite, adscodec.CmdReadWrite
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		s, m := c.SystemService(systemID), c.EtherCATMaster(systemID)
		reg, slave := s.Registry(), m.Slave(1001)
		command := adscodec.EtherCATCommand{Type: adscodec.EtherCATAPWR, Position: 1, Offset: 0x120, Data: [4]byte{8}}
		for name, x := range map[string]struct {
			port, command uint16
			request       []byte
			do            func(context.Context) error
		}{
			"registry value": {10000, w, writeRequest(200, 0, []byte("A\\B\x00n\x00\x04\x00\x00\x00\x01\x00\x00\x00")...), func(ctx context.Context) error {
				return reg.SetValue(ctx, adscodec.RegistryLocalMachine, `A\B`, adscodec.RegistryValue{Name: "n", Type: adscodec.RegistryDWord, Data: []byte{1, 0, 0, 0}})
			}},
			"registry key": {10000, w, writeRequest(207, 0, []byte("A\\B\x00")...), func(ctx context.Context) error {
				return reg.DeleteKey(ctx, DeleteKey{adscodec.RegistryCurrentUser, `A\B`, true})
			}},
			"time": {10000, w, writeRequest(400, 7, 0x00, 0x80, 0x3E, 0xD5, 0xDE, 0xB1, 0x9D, 0x01), func(ctx context.Context) error {
				return s.SetTime(ctx, SetTime{Time: time.Unix(0, 0), Confirm: true})
			}},
			"local time": {10000, w, writeRequest(400, 5, 0x00, 0x80, 0x3E, 0xD5, 0xDE, 0xB1, 0x9D, 0x01), func(ctx context.Context) error {
				return s.SetTime(ctx, SetTime{Time: time.Date(1970, 1, 1, 0, 0, 0, 0, time.FixedZone("", 3600)), Local: true, Confirm: true})
			}},
			"program": {10000, w, writeRequest(500, 0, []byte("\x05\x00\x00\x00\x02\x00\x00\x00\x04\x00\x00\x00p.exe\x00C:\x00-x 1\x00")...), func(ctx context.Context) error {
				return s.StartProgram(ctx, StartProgram{Path: "p.exe", Directory: "C:", Arguments: "-x 1", Confirm: true})
			}},
			"hidden program": {10000, w, writeRequest(500, 0x10000, []byte("\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00p\x00\x00\x00")...), func(ctx context.Context) error {
				return s.StartProgram(ctx, StartProgram{Path: "p", Hidden: true, Confirm: true})
			}},
			"shut down": {10000, adscodec.CmdWriteControl, []byte{12, 0, 0, 0, 4, 0, 0, 0, 5, 0, 0, 0}, func(ctx context.Context) error {
				return s.ShutDown(ctx, ShutDown{After: 5 * time.Second, Confirm: true})
			}},
			"restart": {10000, adscodec.CmdWriteControl, []byte{12, 0, 1, 0, 4, 0, 0, 0, 0, 0, 0, 0}, func(ctx context.Context) error { return s.ShutDown(ctx, ShutDown{Restart: true, Confirm: true}) }},
			"cores":   {10000, w, writeRequest(1200, 0, 2, 0, 0, 0), func(ctx context.Context) error { return s.SetSharedCores(ctx, SharedCores{Count: 2, Confirm: true}) }},
			"all cores": {10000, w, writeRequest(1200, 0, 0xFF, 0xFF, 0xFF, 0xFF), func(ctx context.Context) error {
				return s.SetSharedCores(ctx, SharedCores{Reset: true, Confirm: true})
			}},
			"master state": {0xFFFF, w, writeRequest(3, 8), func(ctx context.Context) error { return m.SetState(ctx, SetEtherCATState{adscodec.EtherCATOp, true}) }},
			"slave state":  {0xFFFF, w, writeRequest(9, 1001, 2, 0), func(ctx context.Context) error { return m.SetSlaveState(ctx, 1001, adscodec.EtherCATPreOp) }},
			"frames":       {0xFFFF, w, writeRequest(0xC, 0), m.ResetFrames},
			"start clocks": {0xFFFF, w, writeRequest(0x2F, 1), m.StartClocks},
			"stop clocks":  {0xFFFF, w, writeRequest(0x2F, 2), m.StopClocks},
			"clear clocks": {0xFFFF, w, writeRequest(0x2F, 0), m.ClearClocks},
			"object":       {1001, w, writeRequest(0xF302, 0x80100101, 7), func(ctx context.Context) error { return slave.WriteObject(ctx, Object{0x8010, 1, true}, []byte{7}) }},
			"parameter": {1001, w, writeRequest(0xF420, 0x01400020, 7), func(ctx context.Context) error {
				return slave.WriteParameter(ctx, Parameter{Drive: 1, IDN: 32}, []byte{7})
			}},
			"module": {10000, w, writeRequest(0xF302, 0x80310002, 7), func(ctx context.Context) error {
				return s.Diagnosis().Write(ctx, Object{Index: 0x8031, Subindex: 2}, []byte{7})
			}},
			"latency reset": {200, rw, readWriteRequest(1, 0xB, 12, 1, 0, 0, 0), func(ctx context.Context) error { _, err := c.Realtime(systemID).ResetLatency(ctx, 1); return err }},
			"exceeded":      {301, w, writeRequest(0xF200, 0x100, 0, 0, 0, 0), c.Task(ams.Addr{NetID: systemID, Port: 301}).ResetExceeded},
			"command": {0xFFFF, rw, readWriteRequest(0x2C, 0, 16, 2, 0xFF, 1, 0, 0x20, 1, 4, 0, 0, 0, 8, 0, 0, 0, 0, 0), func(ctx context.Context) error {
				_, err := m.ChangeCommand(ctx, EtherCATChange{command, true})
				return err
			}},
		} {
			exchange := func(answer []byte) error {
				done := make(chan struct{})
				go func() {
					defer close(done)
					h, data := d.next()
					if h.Target.Port != x.port || h.Command != x.command || !bytes.Equal(data, x.request) {
						t.Errorf("%s: port %d, command %d, % x, want % x", name, h.Target.Port, h.Command, data, x.request)
					}
					d.send(answerTo(h), answer)
				}()
				err := x.do(t.Context())
				<-done
				return err
			}
			answer := ok()
			if x.command == rw {
				answer = counted(x.request[16:]...)
				if name == "latency reset" {
					answer = counted(adscodec.Latency{}.Append(nil)...)
				}
			}
			if err := exchange(answer); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if err := exchange(refusal); !errors.Is(err, adscodec.CodeInvalidIndexGroup) || errors.Is(err, ErrOutcomeUnknown) {
				t.Errorf("%s, refused: %v", name, err)
			}
			if err := exchange([]byte{0x19, 7, 0, 0}); !errors.Is(err, adscodec.CodeDeviceTimeout) || !errors.Is(err, ErrOutcomeUnknown) {
				t.Errorf("%s, a silent device: %v", name, err)
			}
			if x.command == rw {
				if err := exchange(counted(1)); !errors.Is(err, ErrInvalidAnswer) {
					t.Errorf("%s, a short answer: %v", name, err)
				}
			}
		}
	})
}

// Nothing is sent without the confirmation, or with what cannot be right.
func TestSystemNotSent(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, _ *device) {
		s, m, ctx := c.SystemService(systemID), c.EtherCATMaster(systemID), t.Context()
		reg, slave := s.Registry(), m.Slave(1)
		value := adscodec.RegistryValue{}
		_, change := m.ChangeCommand(ctx, EtherCATChange{EtherCATCommand: adscodec.EtherCATCommand{Type: adscodec.EtherCATBWR}})
		for name, err := range map[string]error{
			"key": reg.DeleteKey(ctx, DeleteKey{Key: `A\B`}), "program": s.StartProgram(ctx, StartProgram{Path: "p"}), "shut down": s.ShutDown(ctx, ShutDown{}), "time": s.SetTime(ctx, SetTime{Time: time.Unix(0, 0)}),
			"cores": s.SetSharedCores(ctx, SharedCores{Count: 1}), "master": m.SetState(ctx, SetEtherCATState{State: adscodec.EtherCATOp}), "command": change,
		} {
			if !errors.Is(err, ErrNotSent) || !errors.Is(err, ErrNotConfirmed) {
				t.Errorf("%s without confirmation: %v", name, err)
			}
		}
		_, keys := reg.Keys(ctx, adscodec.RegistryLocalMachine, "é")
		_, root := reg.Values(ctx, 3, "A")
		_, data := reg.Data(ctx, 3, "A", "n")
		_, name := reg.Data(ctx, 0, "A", "é")
		_, reads := m.Command(ctx, adscodec.EtherCATCommand{Type: adscodec.EtherCATFPWR})
		_, unknown := m.ChangeCommand(ctx, EtherCATChange{Confirm: true})
		_, state := m.SlaveState(ctx, 0)
		_, crc := m.Errors(ctx, 0)
		_, drive := slave.ReadParameter(ctx, Parameter{Drive: 8}, 1)
		for name, err := range map[string]error{
			"keys": keys, "root": root, "data": data, "name": name, "a command that writes": reads, "a command without type": unknown, "state of slave 0": state, "errors of slave 0": crc,
			"drive": drive, "write to a drive": slave.WriteParameter(ctx, Parameter{Drive: 8}, nil),
			"value of a root": reg.SetValue(ctx, 0, "", value), "value of root 3": reg.SetValue(ctx, 3, "A", value), "value of no type": reg.SetValue(ctx, 0, "A", adscodec.RegistryValue{Type: 99}),
			"delete below root 3": reg.DeleteKey(ctx, DeleteKey{3, `A\B`, true}), "delete all": reg.DeleteKey(ctx, DeleteKey{0, "", true}), "delete SOFTWARE": reg.DeleteKey(ctx, DeleteKey{0, "SOFTWARE", true}), `delete SOFTWARE\`: reg.DeleteKey(ctx, DeleteKey{0, `SOFTWARE\`, true}),
			"time that is none": s.SetTime(ctx, SetTime{Confirm: true}), "program without path": s.StartProgram(ctx, StartProgram{Confirm: true}), "half a second": s.ShutDown(ctx, ShutDown{After: time.Second / 2, Confirm: true}), "a past time": s.ShutDown(ctx, ShutDown{After: -time.Second, Confirm: true}),
			"too long": s.ShutDown(ctx, ShutDown{After: (math.MaxUint32 + 1) * time.Second, Confirm: true}),
			"no cores": s.SetSharedCores(ctx, SharedCores{Confirm: true}), "all bits": s.SetSharedCores(ctx, SharedCores{Count: math.MaxUint32, Confirm: true}), "cores and reset": s.SetSharedCores(ctx, SharedCores{Count: 1, Reset: true, Confirm: true}),
			"master state": m.SetState(ctx, SetEtherCATState{5, true}), "slave state": m.SetSlaveState(ctx, 1, 0), "slave 0": m.SetSlaveState(ctx, 0, adscodec.EtherCATOp),
			"log": c.Log(systemID).Write(ctx, adscodec.LogLine{Text: "é"}),
		} {
			if !errors.Is(err, ErrNotSent) || !errors.Is(err, adscodec.ErrValue) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if n := c.Stats().Requests; n != 0 {
			t.Error(n, "requests")
		}
	})
}

func TestReadsOfTheSystem(t *testing.T) {
	const r, rw = adscodec.CmdRead, adscodec.CmdReadWrite
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		s, m := c.SystemService(systemID), c.EtherCATMaster(systemID)
		slave := m.Slave(1001)
		version := adscodec.ProductVersion{Major: 3, Minor: 1, Build: 4024, Revision: 11}
		frames, clocks := adscodec.FrameCounters{Cyclic: 5}, adscodec.ClockStatistics{Count: 3}
		read := adscodec.EtherCATCommand{Type: adscodec.EtherCATAPRD}
		back := read
		back.Position, back.Counter = 3, 3
		for name, x := range map[string]serviceCall{
			"version":  {10000, r, readRequest(160, 0, 8), []byte{1, 0, 3, 0, 11, 0, 0xB8, 0x0F}, version, asAny(s.ProductVersion), false},
			"name":     {10000, r, readRequest(702, 0, 1024), []byte("CX_01\x00"), "CX_01", asAny(s.HostName), true},
			"platform": {10000, r, readRequest(700, 4, 1024), []byte("x64\x00"), "x64", asAny(s.Platform), true},
			"project":  {10000, r, readRequest(700, 7, 1024), []byte("Press\x00"), "Press", asAny(s.Project), true},
			// As it was recorded, but for the length: a value without its type.
			"registry data": {10000, rw, readWriteRequest(200, 0, 1<<16, []byte("Software\\X\x00n\x00")...), []byte{5}, []byte{5}, asAny(func(ctx context.Context) ([]byte, error) {
				return s.Registry().Data(ctx, adscodec.RegistryLocalMachine, `Software\X`, "n")
			}), true},
			"master state": {0xFFFF, r, readRequest(3, 0x100, 2), []byte{8, 0}, adscodec.EtherCATOp, asAny(m.State), false},
			"slave state":  {0xFFFF, r, readRequest(9, 1001, 2), []byte{8, 0}, adscodec.SlaveState{State: adscodec.EtherCATOp}, asAny(func(ctx context.Context) (adscodec.SlaveState, error) { return m.SlaveState(ctx, 1001) }), false},
			"frames":       {0xFFFF, r, readRequest(0xC, 0, 20), frames.Append(nil), frames, asAny(m.Frames), false},
			"clocks":       {0xFFFF, r, readRequest(0x2F, 0, 96), clocks.Append(nil), clocks, asAny(m.Clocks), false},
			"CRC":          {0xFFFF, r, readRequest(0x12, 1001, 16), []byte{1, 0, 0, 0, 2, 0, 0, 0, 3, 0, 0, 0, 4, 0, 0, 0}, [4]uint32{1, 2, 3, 4}, asAny(func(ctx context.Context) ([4]uint32, error) { return m.Errors(ctx, 1001) }), false},
			"command":      {0xFFFF, rw, readWriteRequest(0x2C, 0, 16, read.Append(nil)...), back.Append(nil), back, asAny(func(ctx context.Context) (adscodec.EtherCATCommand, error) { return m.Command(ctx, read) }), false},
			"objects":      {1001, r, readRequest(0xF3FC, 0x10000, 131072), []byte{1, 0, 0, 0x10, 0x18, 0x10}, []uint16{0x1000, 0x1018}, asAny(slave.Objects), false},
			"object": {1001, r, readRequest(0xF302, 0x10180001, 4), []byte{2, 0, 0, 0}, []byte{2, 0, 0, 0}, asAny(func(ctx context.Context) ([]byte, error) {
				return slave.ReadObject(ctx, Object{Index: 0x1018, Subindex: 1}, 4)
			}), true},
			"parameter": {1001, r, readRequest(0xF420, 0x00080064, 4), []byte("rpm"), []byte("rpm"), asAny(func(ctx context.Context) ([]byte, error) {
				return slave.ReadParameter(ctx, Parameter{IDN: 100, Element: adscodec.SoEUnit}, 4)
			}), true},
			"no devices": {300, r, readRequest(0x5000, 2, 4), []byte{0, 0, 0, 0}, []IODevice(nil), asAny(c.IO(systemID).Devices), false},
		} {
			t.Log(name)
			x.check(t, d)
		}
		// An answer that is no fit in another way than its length.
		d.answers(t, counted(8, 0, 8, 0))
		if _, err := m.SlaveState(t.Context(), 1); !errors.Is(err, ErrInvalidAnswer) {
			t.Errorf("two states: %v", err)
		}
		d.answers(t, counted(1, 0, 0))
		if _, err := slave.Objects(t.Context()); !errors.Is(err, ErrInvalidAnswer) {
			t.Errorf("half an index: %v", err)
		}
		d.answers(t, counted(back.Append(nil)...))
		if _, err := m.Command(t.Context(), adscodec.EtherCATCommand{Type: adscodec.EtherCATBRD}); !errors.Is(err, ErrInvalidAnswer) {
			t.Errorf("another command: %v", err)
		}
	})
}

func TestRegistryLists(t *testing.T) {
	run(t, []Option{WithLimits(Limits{FileEntries: 2})}, func(t *testing.T, c *Client, d *device) {
		reg, ctx := c.SystemService(systemID).Registry(), t.Context()
		const root = adscodec.RegistryLocalMachine
		end := []byte{0x0C, 7, 0, 0}
		commands := d.answers(t, counted('a', 0), counted('b', 0), end)
		if got, err := reg.Keys(ctx, root, "K"); err != nil || !reflect.DeepEqual(got, []string{"a", "b"}) || len(commands()) != 3 {
			t.Error(got, err)
		}
		v := adscodec.RegistryValue{Name: "v", Type: adscodec.RegistryBinary, Data: []byte{1}}
		raw, _ := v.Append(nil)
		d.answers(t, counted(raw...), end)
		if got, err := reg.Values(ctx, root, "K"); err != nil || !reflect.DeepEqual(got, []adscodec.RegistryValue{v}) {
			t.Error(got, err)
		}
		d.answers(t, counted('a', 0), counted('b', 0), counted('c', 0))
		if _, err := reg.Keys(ctx, root, "K"); !errors.Is(err, ErrLimit) {
			t.Errorf("a list without an end: %v", err)
		}
		d.answers(t, counted('a'))
		if _, err := reg.Keys(ctx, root, "K"); !errors.Is(err, ErrInvalidAnswer) {
			t.Errorf("a name without an end: %v", err)
		}
		d.answers(t, refusal)
		if _, err := reg.Values(ctx, root, "K"); !errors.Is(err, adscodec.CodeInvalidIndexGroup) {
			t.Error(err)
		}
	})
}

func TestIODevices(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		o, ctx := c.IO(systemID), t.Context()
		count, ids := counted(2, 0, 0, 0), counted(2, 0, 1, 0, 4, 0)
		kind, name := counted(111, 0), counted([]byte("Device 1\x00\x00")...)
		d.answers(t, count, ids, kind, name, counted(0, 0, 0, 0, 2, 1), kind, name, refusal)
		got, err := o.Devices(ctx)
		if err != nil || len(got) != 2 {
			t.Fatal(got, err)
		}
		if g := got[0]; g.ID != 1 || g.Type != 111 || string(g.Name) != "Device 1" || g.NetID != (ams.NetID{5, 1, 2, 3, 2, 1}) || g.NoNetID != nil {
			t.Errorf("%+v", g)
		}
		if g := got[1]; g.ID != 4 || g.NetID != (ams.NetID{}) || !errors.Is(g.NoNetID, adscodec.CodeInvalidIndexGroup) {
			t.Errorf("%+v", g)
		}
		silent := []byte{0x19, 7, 0, 0}
		for what, answers := range map[string][][]byte{
			"count": {refusal}, "a count that is no count": {counted(0, 0, 1, 0)}, "IDs": {count, refusal}, "one ID of two": {count, counted(2, 0, 1, 0)}, "half an ID": {count, counted(2)}, "no IDs": {count, counted()},
			"type": {count, ids, refusal}, "name": {count, ids, kind, refusal}, "NetID": {count, ids, kind, name, counted(1)}, "NetID, silent": {count, ids, kind, name, silent},
		} {
			d.answers(t, answers...)
			if got, err := o.Devices(ctx); err == nil || got != nil {
				t.Errorf("%s: %+v, %v", what, got, err)
			}
		}
	})
	if id := (ams.NetID{0, 0, 0, 0, 2, 0}); absolute(id, systemID) != id {
		t.Error("only a NetID of the form 0.0.0.0.x.y is relative")
	}
}

func TestSlaves(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		m, ctx := c.EtherCATMaster(systemID), t.Context()
		addresses, swapped := counted(0xE9, 3, 0xEA, 3), counted(0xEA, 3, 0xE9, 3)
		id := func(serial uint32) []byte {
			return counted(adscodec.SlaveIdentity{Vendor: 2, Serial: serial}.Append(nil)...)
		}
		states := counted(8, 0, 0x12, 0x24)
		silent := []byte{0x19, 7, 0, 0}
		d.answers(t, addresses, id(1), refusal, states, addresses, id(1), refusal)
		got, err := m.Slaves(ctx)
		if err != nil || len(got) != 2 {
			t.Fatal(got, err)
		}
		if g := got[0]; g.Address != 1001 || g.Identity.Serial != 1 || g.State != adscodec.EtherCATOp || g.NoIdentity != nil {
			t.Errorf("%+v", g)
		}
		if g := got[1]; g.Address != 1002 || g.Fault != adscodec.SlaveFaultError || g.Link != adscodec.LinkMissing|adscodec.LinkPortB || !errors.Is(g.NoIdentity, adscodec.CodeInvalidIndexGroup) {
			t.Errorf("%+v", g)
		}
		d.answers(t, counted())
		if got, err := m.Slaves(ctx); err != nil || got != nil {
			t.Error("no slaves:", got, err)
		}
		// The same number of slaves is not enough.
		for what, answers := range map[string][][]byte{
			"another order":                {addresses, id(1), id(2), states, swapped, id(2), id(1)},
			"one was exchanged":            {addresses, id(1), id(2), states, addresses, id(1), id(3)},
			"one has no identity any more": {addresses, id(1), id(2), states, addresses, id(1), refusal},
			"one is gone":                  {addresses, id(1), id(2), states, counted(0xE9, 3), id(1)},
			"one state":                    {addresses, id(1), id(2), counted(8, 0), addresses, id(1), id(2)},
		} {
			d.answers(t, answers...)
			if got, err := m.Slaves(ctx); got != nil || !errors.Is(err, ErrSlavesChanged) {
				t.Errorf("%s: %+v, %v", what, got, err)
			}
		}
		for what, answers := range map[string][][]byte{"addresses": {refusal}, "a silent slave": {addresses, silent}, "states": {addresses, id(1), id(2), refusal}, "again": {addresses, id(1), id(2), states, refusal}} {
			d.answers(t, answers...)
			if got, err := m.Slaves(ctx); got != nil || err == nil || errors.Is(err, ErrSlavesChanged) {
				t.Errorf("%s: %+v, %v", what, got, err)
			}
		}
	})
}

func TestDiagnosis(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		g, ctx := c.SystemService(systemID).Diagnosis(), t.Context()
		// The example of Beckhoff: module type 0x0002, a network card, has ID 3, and the
		// address of its table 1 is 0x8031.
		d.answers(t, counted(2, 0), counted(0, 0, 0x0C, 0), counted(3, 0, 2, 0))
		got, err := g.Modules(ctx)
		if err != nil || !reflect.DeepEqual(got, []Module{{0xC, 0}, {2, 3}}) {
			t.Fatal(got, err)
		}
		if o, err := got[1].Object(1, 2); err != nil || o != (Object{Index: 0x8031, Subindex: 2}) {
			t.Errorf("%+v, %v", o, err)
		}
		_, module := Module{2, 0x103}.Object(1, 2)
		_, table := Module{2, 3}.Object(0x11, 2)
		if !errors.Is(module, adscodec.ErrValue) || !errors.Is(table, adscodec.ErrValue) {
			t.Error("the entry of another module:", module, table)
		}
		for what, answers := range map[string][][]byte{"length": {refusal}, "no length": {counted(1)}, "too many": {counted(0, 1)}, "entry": {counted(1, 0), refusal}, "short entry": {counted(1, 0), counted(1, 0)}} {
			d.answers(t, answers...)
			if got, err := g.Modules(ctx); err == nil || got != nil {
				t.Errorf("%s: %v, %v", what, got, err)
			}
		}
	})
}

// What a device does not send whole is no result.
func TestSystemAnswerNotWhole(t *testing.T) {
	run(t, []Option{WithLimits(Limits{Memory: 1 << 20, FileEntries: 200})}, func(t *testing.T, c *Client, d *device) {
		ctx, s := t.Context(), c.SystemService(systemID)
		for _, licenses := range []int{0, 1} {
			d.answers(t, counted(3, 0, 0, 0), counted(make([]byte, licenses*adscodec.LicenseLen)...))
			if all, err := c.Licenses(systemID).List(ctx); !errors.Is(err, ErrInvalidAnswer) || all != nil {
				t.Errorf("%d of 3 licences: %v, %v", licenses, all, err)
			}
		}
		d.answers(t, counted(bytes.Repeat([]byte("a"), 1024)...))
		if name, err := s.HostName(ctx); !errors.Is(err, ErrInvalidAnswer) || name != "" {
			t.Errorf("a name without an end: %.20q, %v", name, err)
		}
		value := append([]byte("v\x00\x03\x00\x00\x00"), make([]byte, 60_000)...)
		d.answers(t, slices.Repeat([][]byte{counted(value...)}, 18)...)
		if all, err := s.Registry().Values(ctx, adscodec.RegistryLocalMachine, "A"); !errors.Is(err, ErrLimit) || all != nil {
			t.Errorf("%d values without an end, %v", len(all), err)
		}
		if _, err := s.Registry().Data(ctx, adscodec.RegistryLocalMachine, "A", ""); !errors.Is(err, ErrNotSent) || !errors.Is(err, adscodec.ErrValue) {
			t.Error("a value without a name:", err)
		}
	})
}

func TestLog(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		l, ctx := c.Log(systemID), t.Context()
		if _, err := l.Subscribe(ctx, nil); !errors.Is(err, ErrNotSent) {
			t.Error("no handler:", err)
		}
		entry := adscodec.LogEntry{Time: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC), Kind: adscodec.LogHint, Port: 851, Sender: []byte("PLC"), Text: []byte("started")}
		got := make(chan LogMessage, 2)
		go func() {
			h, b := d.next()
			// As it was recorded.
			if h.Target.Port != 100 || h.Command != adscodec.CmdAddNotification || !bytes.Equal(b[:24], []byte{1, 0, 0, 0, 0xFF, 0xFF, 0, 0, 0, 4, 0, 0, 3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}) {
				t.Errorf("%+v % x", h, b)
			}
			d.send(answerTo(h), append(ok(), 7, 0, 0, 0))
			line, _ := entry.Append(nil)
			samples, _ := adscodec.AppendNotification(nil, []adscodec.Sample{{Handle: 7, Data: line}, {Handle: 7, Data: []byte{1}}})
			d.send(ams.Header{Target: c.LocalAddr(), Source: h.Target, Command: adscodec.CmdNotification, StateFlags: adscodec.FlagCommand}, samples)
		}()
		sub, err := l.Subscribe(ctx, func(m LogMessage) { got <- m })
		if err != nil {
			t.Fatal(err)
		}
		if m := <-got; m.Err != nil || !reflect.DeepEqual(m.LogEntry, entry) {
			t.Errorf("%+v", m)
		}
		if m := <-got; !errors.Is(m.Err, ErrInvalidAnswer) {
			t.Errorf("%+v", m)
		}
		if err := sub.Err(); err != nil {
			t.Error("a message that cannot be read ends nothing:", err)
		}
	})
}

// A line for the logger has no answer, and none is waited for.
func TestLogWrite(t *testing.T) {
	run(t, []Option{WithLimits(Limits{Requests: 1})}, func(t *testing.T, c *Client, d *device) {
		l, ctx := c.Log(systemID), t.Context()
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			for i := range 2 {
				h, b := d.next()
				line, format, text, err := adscodec.ParseLogLine(b)
				if h.Target.Port != 100 || h.Command != adscodec.CmdNotification || err != nil || line.Time.IsZero() || string(format) != "%s" || string(text) != "50 %d" {
					t.Errorf("%+v %+v %q %q %v", h, line, format, text, err)
				}
				if i == 1 { // an answer that nobody waits for
					d.send(answerTo(h), ok())
				}
			}
		}()
		for range 2 { // the first one does not take the only place for a request
			if err := l.Write(ctx, adscodec.LogLine{Kind: adscodec.LogHint, Sender: "test", Text: "50 %d"}); err != nil {
				t.Error(err)
			}
		}
		<-sent
		synctest.Wait()
		if c.Err() != nil || c.Stats().Requests != 2 {
			t.Errorf("%v, %+v", c.Err(), c.Stats())
		}
		_ = c.Close()
		if err := l.Write(ctx, adscodec.LogLine{Text: "x"}); !errors.Is(err, ErrNotSent) || !strings.Contains(err.Error(), "write to the log") {
			t.Error(err)
		}
	})
}

// The same codes of a router for what else may have changed the device.
func TestUnansweredElsewhere(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		silent, ctx := binary.LittleEndian.AppendUint32(nil, 0x719), t.Context()
		d.answers(t, silent)
		if _, err := c.Device(plcAddr).Open(ctx, "Main.x"); !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, adscodec.CodeDeviceTimeout) || errors.Is(err, ErrNoHandle) {
			t.Error("a handle:", err)
		}
		d.answers(t, silent)
		if _, err := c.SystemService(systemID).Files().List(ctx, "*"); !errors.Is(err, ErrSearchOpen) || !errors.Is(err, adscodec.CodeDeviceTimeout) {
			t.Error("a search:", err)
		}
		d.answers(t, silent)
		if _, err := c.SystemService(systemID).Files().open(ctx, "a", adscodec.FileModeRead); !errors.Is(err, ErrFileOpen) || !errors.Is(err, adscodec.CodeDeviceTimeout) {
			t.Error("a file:", err)
		}
	})
}
