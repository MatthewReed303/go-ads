// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/internal/transport"
	"github.com/otfabric/go-ads/server"
)

// accepts takes what a client asks for.
func accepts[T any](context.Context, T) error { return nil }

// FuzzServices sends any request to a server with every service. Each one but a line for
// the logger has an answer, and nothing stays in the memory.
func FuzzServices(f *testing.F) {
	program, _ := adscodec.ProgramStart{Path: `C:\a.exe`}.Append(nil)
	line, _ := adscodec.LogLine{Kind: adscodec.LogHint, Sender: "a", Text: "b"}.Append(nil)
	value, _ := adscodec.AppendRegistryWrite(nil, `Software\a`, adscodec.RegistryValue{Name: "v", Type: adscodec.RegistryDWord, Data: []byte{1, 0, 0, 0}})
	write := func(group, offset uint32, data []byte) []byte {
		return append(adscodec.ReadRequest{Group: group, Offset: offset, Length: uint32(len(data))}.Append(nil), data...)
	}
	f.Add(true, adscodec.CmdNotification, line)
	f.Add(true, adscodec.CmdAddNotification, append([]byte{1, 0, 0, 0, 0xFF, 0xFF, 0, 0, 0, 4, 0, 0, 3}, make([]byte, 27)...))
	f.Add(false, adscodec.CmdWrite, write(adscodec.GroupStartProgram, 0, program))
	f.Add(false, adscodec.CmdWrite, write(adscodec.GroupRegistry, 0, value))
	f.Add(false, adscodec.CmdWrite, write(adscodec.GroupEtherCATState, 0, []byte{8, 0}))
	f.Add(false, adscodec.CmdWrite, write(adscodec.GroupCoE, 0x1000<<16, []byte{8, 0}))
	for _, group := range []uint32{adscodec.GroupRealtime, adscodec.GroupTask, adscodec.GroupLicenses, adscodec.GroupIODevices, adscodec.GroupEtherCATSlaveStates, adscodec.GroupCoEList, adscodec.GroupSoE, adscodec.GroupHostName} {
		f.Add(false, adscodec.CmdRead, adscodec.ReadRequest{Group: group, Length: 1024}.Append(nil))
	}
	key := append(adscodec.ReadRequest{Group: adscodec.GroupRegistry, Length: 64}.Append(nil), 11, 0, 0, 0)
	f.Add(false, adscodec.CmdReadWrite, append(key, "Software\\a\x00"...))
	f.Fuzz(func(t *testing.T, logger bool, cmd uint16, data []byte) {
		if len(data) > 1<<16 {
			return
		}
		ln := pipe.Listen("192.0.2.10:1")
		s, _ := server.New(plc, server.WithRoute(clientID, clientIP), server.WithLimits(server.Limits{FrameData: 1 << 16}))
		registry, bad := server.NewRegistry(server.RegistryOptions{Write: true, Delete: true, Keys: 8, Values: 8, Bytes: 1 << 12})
		done := func(context.Context) error { return nil }
		latency := func(context.Context, uint32) (adscodec.Latency, error) { return adscodec.Latency{}, nil }
		// The two have the same index group, at AMS ports of their own.
		own := func() error {
			return s.ServeRealtime(server.RealtimeService{Load: yields(uint32(1)), LoadLimit: yields(uint32(1)), Settings: yields(adscodec.ProcessorSettings{}), Latency: latency, ResetLatency: latency})
		}
		if logger {
			own = func() error {
				return s.ServeLog(server.LogService{Subscribe: true, Receive: func(context.Context, server.LogLine) {}})
			}
		}
		if err := errors.Join(bad,
			registry.SetValue(adscodec.RegistryLocalMachine, `Software\a`, adscodec.RegistryValue{Name: "v", Type: adscodec.RegistryBinary, Data: []byte{1}}),
			s.ServeRegistry(registry),
			s.ServeTask(server.TaskService{Counters: yields(adscodec.TaskCounters{}), Exceeded: yields(uint32(1)), ResetExceeded: done}),
			s.ServeComputer(server.ComputerService{
				HostName: yields("a"), ProductVersion: yields(adscodec.ProductVersion{}), TargetDescription: yields("a"), Platform: yields("a"), Project: yields("a"), Time: yields(time.Unix(1, 0)), LocalTime: yields(time.Unix(1, 0)), SetTime: accepts[server.SetTimeRequest],
				StartProgram: accepts[server.ProgramStart], SetSharedCores: accepts[server.SharedCoresRequest], ShutDown: accepts[server.ShutDownRequest],
			}),
			own(),
			s.ServeIO(server.IODevice{ID: 1, Name: "EtherCAT"}),
			s.ServeMailbox(server.MailboxService{
				ReadObject:    func(context.Context, server.Object) ([]byte, error) { return []byte{1}, nil },
				WriteObject:   func(context.Context, server.Object, []byte) error { return nil },
				Objects:       yields([]uint16{0x1000}),
				ReadParameter: func(context.Context, server.Parameter) ([]byte, error) { return []byte{1}, nil },
			}),
			s.ServeEtherCAT(server.EtherCATService{
				State: yields(adscodec.EtherCATState(8)), Slaves: yields([]server.EtherCATSlave{{Address: 1001}}), Frames: yields(adscodec.FrameCounters{}), Clocks: yields(adscodec.ClockStatistics{}),
				Command:  func(_ context.Context, c adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error) { return c, nil },
				SetState: accepts[adscodec.EtherCATState], ResetFrames: done, StartClocks: done, StopClocks: done, ClearClocks: done,
			}),
		); err != nil {
			t.Fatal(err)
		}
		go func() { _ = s.Serve(ln) }()
		c, err := ln.Dialer("192.0.2.20:7")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		r := raw{nil, transport.NewTCP(c, 1<<17, time.Second), c}
		if err := r.send(cmd, 4, data); err != nil {
			t.Fatal(err)
		}
		next := func() (ams.Header, error) {
			for {
				if h, err := r.Next(); err != nil || h.Command != adscodec.CmdNotification { // not a sample
					return h, err
				}
			}
		}
		if cmd != adscodec.CmdNotification {
			if h, err := next(); err != nil || h.InvokeID != 5 {
				t.Fatalf("no answer: %+v %v", h, err)
			}
		}
		if err := r.send(adscodec.CmdReadState, 4, nil); err != nil {
			t.Fatal(err)
		}
		if h, err := next(); err != nil || h.Command != adscodec.CmdReadState {
			t.Fatalf("no answer after it: %+v %v", h, err)
		}
		_ = c.Close()
		_ = s.Close()
		if err := s.Wait(t.Context()); err != nil { // for the function that got a line
			t.Fatal(err)
		}
		if m := s.Stats().Memory; m != 0 {
			t.Fatalf("%d bytes still counted", m)
		}
	})
}
