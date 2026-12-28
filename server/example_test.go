// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// The addresses of the examples: a device, and the one client that it lets in.
var (
	exampleDevice = ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	exampleClient = ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}
)

// A device with two symbols, and a client that uses it.
func Example() {
	// A route is the NetID of a client and the IP address that it connects from.
	// That is all that plain ADS checks, and a client with a route has full access.
	s, err := server.New(exampleDevice, server.WithRoute(exampleClient.NetID, netip.MustParseAddr("127.0.0.1")))
	if err != nil {
		fmt.Println(err)
		return
	}
	// A server keeps the bytes of a value: an INT is two, little-endian.
	for _, sym := range []server.Symbol{
		{Name: "Main.level", Type: "INT", Data: binary.LittleEndian.AppendUint16(nil, 40)},
		{Name: "Main.setpoint", Type: "INT", Writable: true, Data: binary.LittleEndian.AppendUint16(nil, 50)},
	} {
		if err := s.AddSymbol(sym); err != nil {
			fmt.Println(err)
			return
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println(err)
		return
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, ln.Addr().String(), client.WithLocalAddr(exampleClient))
	if err != nil {
		fmt.Println(err)
		return
	}
	device := c.Device(exampleDevice)
	fmt.Println(client.Write[int16](ctx, device, "Main.setpoint", 65))
	fmt.Println(errors.Is(client.Write[int16](ctx, device, "Main.level", 0), adscodec.CodeInvalidAccess))
	fmt.Println(c.Close())

	// The application reads what a client wrote.
	b, err := s.Value("Main.setpoint")
	fmt.Println(binary.LittleEndian.Uint16(b), err)

	// Close ends Serve with ErrClosed. Wait returns when no goroutine of the
	// server runs any more.
	fmt.Println(s.Close())
	fmt.Println(errors.Is(<-served, server.ErrClosed))
	fmt.Println(s.Wait(ctx))
	// Output:
	// <nil>
	// true
	// <nil>
	// 65 <nil>
	// <nil>
	// true
	// <nil>
}

// A method of a function block that clients can call.
func ExampleServer_HandleMethod() {
	s, err := server.New(exampleDevice, server.WithRoute(exampleClient.NetID, netip.MustParseAddr("127.0.0.1")))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = s.Close() }()
	// The type lists the method, as the type table of a PLC does: Start takes a
	// speed and returns whether the pump runs.
	err = s.AddTypes(adscodec.DataType{Name: "FB_Pump", DataType: 65, Size: 2, Flags: adscodec.TypeFlagMethods,
		Members: []adscodec.DataType{{Name: "speed", Type: "INT", DataType: 2, Size: 2}},
		Methods: []adscodec.Method{{Name: "Start", ReturnType: "BOOL", ReturnSize: 1, ReturnDataType: 33,
			Parameters: []adscodec.Parameter{{Name: "speed", Type: "INT", DataType: 2, Size: 2, Flags: adscodec.ParameterFlagIn}}}}})
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := s.AddSymbol(server.Symbol{Name: "Main.pump", Type: "FB_Pump"}); err != nil {
		fmt.Println(err)
		return
	}
	// The server has checked the size of the inputs. What they may be is for the
	// handler to check: the code that it returns is the answer to the client.
	err = s.HandleMethod("Main.pump", "Start", func(_ context.Context, call server.Call) (server.Result, error) {
		speed := call.Inputs["speed"].(int64)
		if speed < 0 || speed > 3000 {
			return server.Result{}, adscodec.CodeInvalidData
		}
		return server.Result{Return: true}, s.SetValue("Main.pump.speed", binary.LittleEndian.AppendUint16(nil, uint16(speed)))
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println(err)
		return
	}
	go func() { _ = s.Serve(ln) }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, ln.Addr().String(), client.WithLocalAddr(exampleClient))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close() }()
	device := c.Device(exampleDevice)
	types, err := device.Types(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	// This server does not say when its program changes, as a PLC does. A client
	// has to accept that to call a method.
	r, err := device.CallMethod(ctx, types, "Main.pump", "Start", map[string]any{"speed": 1200}, client.AllowUndetectedOnlineChange())
	fmt.Println(r.Return, err)
	_, err = device.CallMethod(ctx, types, "Main.pump", "Start", map[string]any{"speed": 9000}, client.AllowUndetectedOnlineChange())
	fmt.Println(errors.Is(err, adscodec.CodeInvalidData))
	// Output:
	// true <nil>
	// true
}

// What a server tells about connections and changes, for an audit trail.
func ExampleWithEvents() {
	// The function is called for one event at a time, in order, on a goroutine of
	// the server. When it is slow, events are dropped and counted in Stats.
	events := make(chan server.Event, 16)
	s, err := server.New(exampleDevice,
		server.WithRoute(exampleClient.NetID, netip.MustParseAddr("127.0.0.1")),
		server.WithEvents(func(e server.Event) { events <- e }))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = s.Close() }()
	if err := s.AddSymbol(server.Symbol{Name: "Main.level", Type: "INT"}); err != nil {
		fmt.Println(err)
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println(err)
		return
	}
	go func() { _ = s.Serve(ln) }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, ln.Addr().String(), client.WithLocalAddr(exampleClient))
	if err != nil {
		fmt.Println(err)
		return
	}
	// The symbol is not writable.
	_ = client.Write[int16](ctx, c.Device(exampleDevice), "Main.level", 1)
	_ = c.Close()

	for range 3 {
		switch e := <-events; e.Kind {
		case server.ConnectionAccepted:
			fmt.Println("accepted from", e.Remote.Addr())
		case server.ChangeRefused:
			// Source is the address that the client claims.
			fmt.Println("refused a change of", e.Source.NetID, "with", e.Code)
		case server.ConnectionClosed:
			fmt.Println("closed")
		}
	}
	// Output:
	// accepted from 127.0.0.1
	// refused a change of 192.0.2.20.1.1 with ads: reading or writing not permitted (0x704)
	// closed
}
