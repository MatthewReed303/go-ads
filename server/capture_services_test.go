// SPDX-License-Identifier: MIT

//go:build captures

package server_test

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/capture"
	"github.com/otfabric/go-ads/server"
)

// TestCaptureServices sends the recorded requests to the services of the system to a
// server that has the content of the recorded answers, and compares the bytes.
func TestCaptureServices(t *testing.T) {
	m, err := capture.Load(captures)
	if err != nil {
		t.Fatal(err)
	}
	n := map[uint16]int{}
	for _, c := range m.Captures {
		f, err := capture.Open(filepath.Join(captures, c.File))
		if err != nil {
			t.Fatal(err)
		}
		all, _ := f.Exchanges()
		for _, x := range all {
			if x.Request == nil || x.Response == nil {
				continue
			}
			q, a := x.Request.Data, x.Response.Data
			h, err := ams.ParseHeader(q[6:])
			if err != nil {
				t.Fatal(err)
			}
			if len(a) < capture.HeaderLen+8 || binary.LittleEndian.Uint32(a[capture.HeaderLen:]) != 0 {
				continue
			}
			if enable := recorded(t, h, q[capture.HeaderLen:], a[capture.HeaderLen:]); enable != nil {
				replayOne(t, c.File, h, adscodec.DeviceInfo{}, enable, q, a)
				n[h.Target.Port]++
			}
		}
	}
	if n[200] != 1123 || n[10000] != 41 {
		t.Error(n)
	}
}

// replayOne sends a recorded request to a server, and compares the answer.
func replayOne(t *testing.T, file string, h ams.Header, info adscodec.DeviceInfo, enable func(*server.Server) error, q, a []byte) {
	t.Helper()
	route(t, []server.Option{server.WithRoute(h.Source.NetID, clientIP)}, func(t *testing.T, r *routed) {
		one, err := server.New(h.Target, server.WithInfo(info))
		if err != nil {
			t.Fatal(err)
		}
		if enable != nil {
			works(t, "serve", enable(one))
		}
		join(t, r, one)
		conn, err := r.ln.Dialer(clientIP.String()+":50000")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		if got := exchange(t, conn, q); !bytes.Equal(got, a) {
			t.Errorf("%s is answered\n%x, want\n%x", file, got, a)
		}
		_ = conn.Close()
	})
}

// recorded returns what gives a server the service of a recorded request, with the content
// of the answer. It returns nil for another request.
func recorded(t *testing.T, h ams.Header, q, a []byte) func(*server.Server) error {
	t.Helper()
	if h.Command != adscodec.CmdRead && h.Command != adscodec.CmdReadWrite {
		return nil
	}
	le := binary.LittleEndian
	group, offset, b := le.Uint32(q), le.Uint32(q[4:]), a[8:]
	switch {
	case h.Target.Port == adscodec.PortRealtime && group == adscodec.GroupRealtime && offset == adscodec.OffsetRealtimeLoad:
		return func(s *server.Server) error {
			return s.ServeRealtime(server.RealtimeService{Load: yields(le.Uint32(b))})
		}
	case group == adscodec.GroupTask && offset == adscodec.OffsetTaskCounters:
		c, err := adscodec.ParseTaskCounters(b)
		works(t, "counters", err)
		return func(s *server.Server) error { return s.ServeTask(server.TaskService{Counters: yields(c)}) }
	case group == adscodec.GroupTask && offset == adscodec.OffsetTaskExceeded:
		return func(s *server.Server) error { return s.ServeTask(server.TaskService{Exceeded: yields(le.Uint32(b))}) }
	case h.Target.Port != adscodec.PortSystemService:
		return nil
	case group == adscodec.GroupHostName:
		name, _, _ := bytes.Cut(b, []byte{0})
		return func(s *server.Server) error {
			return s.ServeComputer(server.ComputerService{HostName: yields(string(name))})
		}
	case group == adscodec.GroupTargetDescription && offset == 1:
		text := string(b)
		if len(b) == 4 {
			text = strings.Repeat("x", int(le.Uint32(b)))
		}
		return func(s *server.Server) error {
			return s.ServeComputer(server.ComputerService{TargetDescription: yields(text)})
		}
	case group == adscodec.GroupRegistry && offset == 0:
		parts := bytes.Split(q[16:], []byte{0})
		if len(parts) != 3 {
			t.Fatalf("registry request %x", q)
		}
		return func(s *server.Server) error {
			r, err := server.NewRegistry(server.RegistryOptions{})
			works(t, "registry", err)
			// The answer does not have the type.
			works(t, "value", r.SetValue(adscodec.RegistryLocalMachine, string(parts[0]), adscodec.RegistryValue{Name: string(parts[1]), Type: adscodec.RegistryBinary, Data: b}))
			return s.ServeRegistry(r)
		}
	}
	return nil
}
