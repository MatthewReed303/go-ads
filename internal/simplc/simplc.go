// SPDX-License-Identifier: MIT

// Package simplc is the simulated PLC of the examples: a server of this module on a
// loopback port, with a small program of symbols and types. Nothing else may import it.
//
// It is no model of a controller. Values change only when a client or the example
// writes them, and a restart is a new device: see [PLC.Restart].
package simplc

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

// The addresses of every example. A device answers only the NetID that it has a route
// for, so both sides have to agree on them.
var (
	Device = ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	Local  = ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}
)

// GroupBatch is an index group that the application of the PLC answers itself: offset 0
// is the number of the batch, a UDINT that is 1001.
const GroupBatch = 0x8000

// Target says where a client finds a device: what the flags of an example give, or a
// PLC of this package.
type Target struct {
	Address string   // of the AMS router, a host with an optional port
	Device  ams.Addr // the PLC behind it
	Local   ams.Addr // of the client; the device needs a route for its NetID

	// dial is set for a PLC in memory.
	dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// Options returns the options that a client of the target needs, before those of the
// caller: its own AMS address, which ADS does not find out by itself.
func (t Target) Options(opts ...client.Option) []client.Option {
	all := []client.Option{client.WithLocalAddr(t.Local)}
	if t.dial != nil {
		all = append(all, client.WithDialer(t.dial))
	}
	return append(all, opts...)
}

// Dial connects to the router of the target.
func (t Target) Dial(ctx context.Context, opts ...client.Option) (*client.Client, error) {
	return client.Dial(ctx, t.Address, t.Options(opts...)...)
}

// Types are the types of the program, as a device lists them. ST_Motor is what a PLC
// lays out for
//
//	speed : LREAL; bEnabled : BOOL; mode : E_Mode; temps : ARRAY [0..2] OF REAL;
func Types() []adscodec.DataType {
	const (
		idInt   = 2
		idReal  = 4
		idLReal = 5
		idBool  = 33
		idStruc = 65
	)
	return []adscodec.DataType{
		{Name: "E_Mode", Type: "INT", DataType: idInt, Size: 2, Enum: []adscodec.EnumValue{
			{Name: "Off", Value: int64(0)}, {Name: "Manual", Value: int64(1)}, {Name: "Auto", Value: int64(2)}}},
		{Name: "ARRAY [0..2] OF REAL", Type: "REAL", DataType: idReal, Size: 12, Dimensions: []adscodec.Dimension{{Lower: 0, Length: 3}}},
		{Name: "ST_Motor", DataType: idStruc, Size: 24, Members: []adscodec.DataType{
			{Name: "speed", Type: "LREAL", DataType: idLReal, Offset: 0, Size: 8},
			{Name: "bEnabled", Type: "BOOL", DataType: idBool, Offset: 8, Size: 1},
			{Name: "mode", Type: "E_Mode", DataType: idInt, Offset: 10, Size: 2},
			{Name: "temps", Type: "ARRAY [0..2] OF REAL", DataType: idReal, Offset: 12, Size: 12},
		}},
	}
}

// program is what the PLC has at its start.
var program = []struct {
	server.Symbol
	value any
}{
	{server.Symbol{Name: "Main.counter", Type: "DINT", Comment: "cycles since the start"}, 7},
	{server.Symbol{Name: "Main.level", Type: "INT", Writable: true}, 0},
	{server.Symbol{Name: "Main.name", Type: "STRING(80)", Writable: true}, "line 1"},
	{server.Symbol{Name: "Main.motor", Type: "ST_Motor", Writable: true},
		map[string]any{"speed": 1200.0, "bEnabled": true, "mode": "Auto", "temps": []float32{40, 41.5, 39}}},
	{server.Symbol{Name: "Main.pump", Type: "ST_Motor", Writable: true},
		map[string]any{"speed": 0.0, "bEnabled": false, "mode": "Off", "temps": []float32{20, 20, 20}}},
	// What TwinCAT 3 has in every program, and what tells a client that the program
	// changed. Without the counter, a restore of a snapshot asks the caller to agree
	// to an online change that nobody reports.
	{server.Symbol{Name: "TwinCAT_SystemInfoVarList._AppInfo.OnlineChangeCnt", Type: "UDINT"}, 0},
	{server.Symbol{Name: "TwinCAT_SystemInfoVarList._AppInfo.AppTimestamp", Type: "DT"}, 1767225600},
	{server.Symbol{Name: "Recipe.setpoint", Type: "LREAL", Writable: true, Persistent: true}, 72.5},
	{server.Symbol{Name: "Recipe.batch", Type: "DINT", Writable: true, Persistent: true}, 1001},
	{server.Symbol{Name: "Recipe.product", Type: "STRING(80)", Writable: true, Persistent: true}, "amber"},
}

// PLC is a running simulated device.
type PLC struct {
	Server *server.Server
	served chan error
	target Target
	types  *adscodec.Types
	opts   []server.Option
	memory *memory       // nil with TCP
	files  *server.Files // of StartSystem
	temp   string        // a directory to remove
}

// memory is the network of a PLC without one: the listener of the moment.
type memory struct {
	mu sync.Mutex
	ln *pipe.Listener
}

func (m *memory) dial(ctx context.Context, network, address string) (net.Conn, error) {
	m.mu.Lock()
	ln := m.ln
	m.mu.Unlock()
	// A listener that was closed refuses, as the port of a device that is off does.
	return ln.Dialer("127.0.0.1:50000")(ctx, network, address)
}

// Start serves a PLC on a free loopback port. The options come after the route for
// [Local].
func Start(opts ...server.Option) (*PLC, error) {
	return start("127.0.0.1:0", nil, opts)
}

// StartInMemory is [Start] without a network, for a test in a testing/synctest
// bubble, where time is not real: only clients of [Target.Dial] and
// [Target.Options] reach the PLC.
func StartInMemory(opts ...server.Option) (*PLC, error) {
	return start("127.0.0.1:48898", &memory{}, opts)
}

// Restart closes the PLC and returns a new one at the same address, which is all
// that a client can tell them apart by. It is a new device: the values are those of
// the start again, and no handle or subscription of before exists. A server cannot
// serve again after Close, so this is how a restart of a device is simulated.
func (p *PLC) Restart() (*PLC, error) {
	if err := p.Close(); err != nil {
		return nil, err
	}
	return start(p.target.Address, p.memory, p.opts)
}

// System is the system service of the device, which has its files: AMS port 10000
// of the same NetID.
var System = ams.Addr{NetID: Device.NetID, Port: adscodec.PortSystemService}

// Project is the boot project that [StartSystem] puts into an empty directory, by
// path below the boot directory.
var Project = map[string]string{
	"CurrentConfig.xml":     "<TcConfig project=\"line 1\"/>\n",
	"Plc/Port_851.app":      "compiled program, build 7\n",
	"Plc/Port_851.bootdata": "persistent data\n",
}

// StartSystem serves the system service of the device in place of its PLC: the files
// below root, with root/Boot as the boot directory of TwinCAT, and the state of
// TwinCAT, which is Run. It makes root/Boot with [Project] when there is none. Clients
// may write and delete files. Without a root it uses a temporary directory, which
// Close removes.
func StartSystem(root string) (*PLC, error) {
	if root == "" {
		temp, err := os.MkdirTemp("", "simplc")
		if err != nil {
			return nil, err
		}
		p, err := StartSystem(temp)
		if err != nil {
			return nil, errors.Join(err, os.RemoveAll(temp))
		}
		p.temp = temp
		return p, nil
	}
	boot := filepath.Join(root, "Boot")
	if _, err := os.Stat(boot); errors.Is(err, fs.ErrNotExist) {
		for path, content := range Project {
			path = filepath.Join(boot, filepath.FromSlash(path))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				return nil, err
			}
		}
	} else if err != nil {
		return nil, err
	}
	files, err := server.OpenFiles(root, server.FileOptions{Write: true, Delete: true, Boot: "Boot"})
	if err != nil {
		return nil, err
	}
	s, err := server.New(System,
		server.WithRoute(Local.NetID, netip.MustParseAddr("127.0.0.1")),
		server.WithInfo(adscodec.DeviceInfo{Name: "simplc", Major: 3, Minor: 1, Build: 4024}))
	if err != nil {
		return nil, errors.Join(err, files.Close())
	}
	// A device that counts its starts: a client sees from the index that TwinCAT
	// started again. This one never does.
	state := func(context.Context) (adscodec.SystemState, error) {
		return adscodec.SystemState{DeviceState: s.State(), RestartIndex: 1}, nil
	}
	if err := errors.Join(s.ServeFiles(files), s.ServeSystemState(state)); err != nil {
		return nil, errors.Join(err, files.Close())
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, errors.Join(err, files.Close())
	}
	p := &PLC{Server: s, served: make(chan error, 1), files: files}
	p.target = Target{Address: ln.Addr().String(), Device: System, Local: Local}
	go func() { p.served <- s.Serve(ln) }()
	return p, nil
}

func start(address string, m *memory, opts []server.Option) (*PLC, error) {
	s, err := New(opts...)
	if err != nil {
		return nil, err
	}
	types, err := adscodec.NewTypes(Types(), adscodec.TypeLimits{})
	if err != nil {
		return nil, err
	}
	p := &PLC{Server: s, served: make(chan error, 1), types: types, opts: opts, memory: m}
	var ln net.Listener
	if m != nil {
		mem := pipe.Listen(address)
		m.mu.Lock()
		m.ln = mem
		m.mu.Unlock()
		ln = mem
		p.target.dial = m.dial
	} else if ln, err = net.Listen("tcp", address); err != nil {
		return nil, err
	}
	p.target.Address, p.target.Device, p.target.Local = ln.Addr().String(), s.Addr(), Local
	go func() { p.served <- s.Serve(ln) }()
	return p, nil
}

// New returns the server of a PLC, with its program, that serves nothing yet: for an
// example that puts it behind a router.
func New(opts ...server.Option) (*server.Server, error) {
	opts = append([]server.Option{
		server.WithRoute(Local.NetID, netip.MustParseAddr("127.0.0.1")),
		server.WithInfo(adscodec.DeviceInfo{Name: "simplc", Major: 3, Minor: 1, Build: 4024}),
	}, opts...)
	s, err := server.New(Device, opts...)
	if err != nil {
		return nil, err
	}
	if err := s.AddTypes(Types()...); err != nil {
		return nil, err
	}
	types, err := adscodec.NewTypes(Types(), adscodec.TypeLimits{})
	if err != nil {
		return nil, err
	}
	err = s.HandleRead(GroupBatch, func(_ context.Context, r server.Request) ([]byte, error) {
		if r.Offset != 0 {
			return nil, adscodec.CodeInvalidIndexOffset
		}
		return binary.LittleEndian.AppendUint32(nil, 1001), nil
	})
	if err != nil {
		return nil, err
	}
	for _, v := range program {
		// The server keeps bytes, and has no call that takes a Go value: the type
		// table of the codec converts it.
		if v.Data, err = types.Encode(v.Type, v.value); err != nil {
			return nil, fmt.Errorf("%s: %w", v.Name, err)
		}
		if err := s.AddSymbol(v.Symbol); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Target returns where the PLC is, for a client with the address [Local].
func (p *PLC) Target() Target { return p.target }

// Set gives a symbol, or a part of one, a value as [adscodec.Types.Encode] takes it,
// whether clients can write it or not.
func (p *PLC) Set(name, typ string, value any) error {
	b, err := p.types.Encode(typ, value)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return p.Server.SetValue(name, b)
}

// Get returns the value of a symbol, or of a part of one, as [adscodec.Types.Decode]
// gives it.
func (p *PLC) Get(name, typ string) (any, error) {
	b, err := p.Server.Value(name)
	if err != nil {
		return nil, err
	}
	return p.types.Decode(typ, b)
}

// Close stops the PLC and waits until its goroutines ended. What clients wrote is
// gone with it, as the values of a PLC that are not persistent are after a restart:
// see [PLC.Restart]. The error says why the PLC stopped serving, if that was not Close.
func (p *PLC) Close() error {
	err := p.Server.Close()
	select {
	case e := <-p.served:
		if !errors.Is(e, server.ErrClosed) {
			err = errors.Join(err, e)
		}
	default: // a second Close
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = errors.Join(err, p.Server.Wait(ctx))
	if p.files != nil {
		err = errors.Join(err, p.files.Close())
	}
	if p.temp != "" {
		err = errors.Join(err, os.RemoveAll(p.temp))
	}
	return err
}
