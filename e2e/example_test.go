// SPDX-License-Identifier: MIT

package e2e

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// A server with one symbol, and a client that writes, reads and watches it.
func Example() {
	device := ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	me := ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}

	s, err := server.New(device, server.WithRoute(me.NetID, netip.MustParseAddr("127.0.0.1")))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer s.Close()
	if err := s.AddSymbol(server.Symbol{Name: "Main.level", Type: "INT", Writable: true}); err != nil {
		fmt.Println(err)
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println(err)
		return
	}
	go func() {
		if err := s.Serve(ln); !errors.Is(err, server.ErrClosed) {
			fmt.Println(err)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, ln.Addr().String(), client.WithLocalAddr(me))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer c.Close()
	plc := c.Device(device)
	if err := client.Write(ctx, plc, "Main.level", 42); err != nil {
		fmt.Println(err)
		return
	}
	types, err := plc.ElementaryTypes(ctx) // plc.Types for structures, arrays and enumerations
	if err != nil {
		fmt.Println(err)
		return
	}
	level, err := client.Open[int16](ctx, types, "Main.level")
	if err != nil {
		fmt.Println(err)
		return
	}
	v, err := level.Read(ctx)
	fmt.Println(v, err)

	samples := make(chan client.TypedSample[int16], 1)
	sub, err := level.Subscribe(ctx, client.SubscribeRequest{}, func(s client.TypedSample[int16]) { samples <- s })
	if err != nil {
		fmt.Println(err)
		return
	}
	s1 := <-samples
	fmt.Println(s1.Value, s1.Err)
	fmt.Println(sub.Unsubscribe(ctx))
	// Output:
	// 42 <nil>
	// 42 <nil>
	// <nil>
}
