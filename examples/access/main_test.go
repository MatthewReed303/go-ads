// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/internal/pipe"
)

const want = `connection 1 from 192.0.2.20: accepted
connection 1, request 11 of 192.0.2.20.1.1:33000: changed a symbol
connection 1, request 13 of 192.0.2.20.1.1:33000: changed the recipe
connection 1, request 14 of 192.0.2.20.1.1:33000: refused to change the recipe: ads: parameter size not correct (0x705)
connection 2 from 192.0.2.30: accepted
connection 2, request 12 of 192.0.2.30.1.1:33000: may not write: only the operator changes the device
connection 2, request 14 of 192.0.2.30.1.1:33000: may not write: only the operator changes the device
connection 2, request 15 of 192.0.2.30.1.1:33000: may not control: only the operator changes the device
connection 1, request 25 of 192.0.2.20.1.1:33000: refused to change a symbol: ads: reading or writing not permitted (0x704)
connection 3 from 192.0.2.30: accepted
connection 3 from 192.0.2.30: closed: no route for AMS NetID 192.0.2.20.1.1
connection from 192.0.2.99: refused: no route for this address
connection 1 from 192.0.2.20, 192.0.2.20.1.1:33000: 0 handles, 0 subscriptions
connection 2 from 192.0.2.30, 192.0.2.30.1.1:33000: 1 handles, 1 subscriptions
connection 2, 192.0.2.30.1.1:33000: released: ReleaseClient
connection 1 from 192.0.2.20, 192.0.2.20.1.1:33000: 0 handles, 0 subscriptions
release: connection 2 has nothing of 192.0.2.30.1.1:33000
commands: clients, release <connection> <client NetID:port>
connection 2 from 192.0.2.30: closed: EOF
connection 1 from 192.0.2.20: closed: EOF
audit: 15 entries, 0 lost by the server, 0 lost by this program
`

// Three machines on a network in memory: the operator, the viewer, and one without a
// route. The bubble makes the order of the entries the same each time.
func TestRun(t *testing.T) {
	leakcheck.Check(t)
	synctest.Test(t, func(t *testing.T) {
		cfg := config{
			Device:   ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851},
			Operator: party{ams.NetID{192, 0, 2, 20, 1, 1}, netip.MustParseAddr("192.0.2.20")},
			Viewer:   party{ams.NetID{192, 0, 2, 30, 1, 1}, netip.MustParseAddr("192.0.2.30")},
		}
		ln := pipe.Listen("192.0.2.10:48898")
		dial := func(from string, as ams.NetID) (*client.Client, *client.Device) {
			c, err := client.Dial(t.Context(), ln.Addr().String(),
				client.WithDialer(ln.Dialer(from+":50000")), client.WithLocalAddr(ams.Addr{NetID: as, Port: 33000}))
			if err != nil {
				t.Fatal(err)
			}
			return c, c.Device(cfg.Device)
		}
		closed := func(c *client.Client) {
			if err := c.Close(); err != nil {
				t.Error(err)
			}
			synctest.Wait()
		}
		refused := func(err error, code adscodec.ReturnCode) {
			t.Helper()
			if !errors.Is(err, code) {
				t.Errorf("%v, want %v", err, code)
			}
		}

		var out bytes.Buffer
		commands, type_ := io.Pipe()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- run(ctx, &out, commands, ln, cfg) }()
		command := func(line string) {
			if _, err := io.WriteString(type_, line+"\n"); err != nil {
				t.Error(err)
			}
			synctest.Wait()
		}

		// The operator changes a symbol and the recipe.
		oc, operator := dial("192.0.2.20", cfg.Operator.NetID)
		if err := client.Write[int16](t.Context(), operator, "Main.limit", 210); err != nil {
			t.Error(err)
		}
		if err := operator.Write(t.Context(), groupRecipe, 0, binary.LittleEndian.AppendUint32(nil, 8)); err != nil {
			t.Error(err)
		}
		refused(operator.Write(t.Context(), groupRecipe, 0, []byte{1}), adscodec.CodeInvalidSize)
		synctest.Wait()

		// The viewer has a route too: it reads everything. The application keeps it
		// from changing anything, writable or not.
		vc, viewer := dial("192.0.2.30", cfg.Viewer.NetID)
		if b, err := viewer.Read(t.Context(), groupRecipe, 0, 4); err != nil || binary.LittleEndian.Uint32(b) != 8 {
			t.Errorf("%v, %v", b, err)
		}
		refused(client.Write[int16](t.Context(), viewer, "Main.limit", 150), adscodec.CodeAccessDenied)
		refused(viewer.Write(t.Context(), groupRecipe, 0, binary.LittleEndian.AppendUint32(nil, 9)), adscodec.CodeAccessDenied)
		refused(viewer.WriteControl(t.Context(), adscodec.StateStop, 0, nil), adscodec.CodeAccessDenied)
		// Not writable is not writable for the operator either.
		refused(client.Write[int16](t.Context(), operator, "Main.pressure", 0), adscodec.CodeInvalidAccess)
		synctest.Wait()

		// What the rule does not stop: a program at the address of the viewer that
		// calls itself the operator is not let in, since the route of the operator
		// names another address. One at the address of the operator would be.
		ic, impostor := dial("192.0.2.30", cfg.Operator.NetID)
		if err := impostor.Write(t.Context(), groupRecipe, 0, binary.LittleEndian.AppendUint32(nil, 9)); !errors.Is(err, client.ErrConnectionLost) {
			t.Error(err)
		}
		synctest.Wait()
		closed(ic)

		// A machine without a route gets no answer to anything.
		sc, stranger := dial("192.0.2.99", ams.NetID{192, 0, 2, 99, 1, 1})
		if _, err := stranger.State(t.Context()); !errors.Is(err, client.ErrConnectionLost) {
			t.Error(err)
		}
		synctest.Wait()
		closed(sc)

		// The viewer holds a handle and a subscription. Releasing them does not
		// keep it out.
		level, err := client.Open[int16](t.Context(), viewer, "Main.limit")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := level.Subscribe(t.Context(), client.SubscribeRequest{}, func(client.TypedSample[int16]) {}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		command("clients")
		command("release 2 192.0.2.30.1.1:33000")
		command("clients")
		command("release 2 192.0.2.30.1.1:33000")
		command("help")
		if _, err := level.Read(t.Context()); err == nil {
			t.Error("the handle is still there")
		}
		if v, err := client.Read[int16](t.Context(), viewer, "Main.limit"); err != nil || v != 210 {
			t.Error(v, err)
		}
		synctest.Wait()
		closed(vc)
		closed(oc)

		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if err := type_.Close(); err != nil {
			t.Error(err)
		}
		extest.Equal(t, out.String(), want)
	})
}
