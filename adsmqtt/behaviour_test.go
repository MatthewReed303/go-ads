// SPDX-License-Identifier: MIT

package adsmqtt_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// This file is the same in the packages server, adsmqtt and adsserial, but for the name of
// the package: the modules cannot share test code. TestBehaviourIsACopy of adsmqtt and of
// adsserial compares them.

// carried is a client and the device that it reached over some transport.
type carried struct {
	client *client.Client
	device *server.Server
	// longest is how many bytes a write can carry at most: one more does not fit a frame.
	longest int
	// wait returns when ok says so, and fails the test when that takes too long. Where time
	// is not real, it first lets everything arrive that is on its way.
	wait func(what string, ok func() bool)
}

// behaviour checks what does not depend on the transport, and looks at both ends for it:
// the return codes of the device, what the device holds for the client, the values that
// it has afterwards, and that it never gets what the client did not send.
func behaviour(t *testing.T, c carried) {
	ctx, d := t.Context(), c.client.Device(c.device.Addr())
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	refused := func(what string, err error, want adscodec.ReturnCode) {
		t.Helper()
		if !errors.Is(err, want) || errors.Is(err, client.ErrOutcomeUnknown) || errors.Is(err, client.ErrConnectionLost) {
			t.Errorf("%s: %v, want %v", what, err, want)
		}
	}
	has := func(what, symbol string, want ...byte) {
		t.Helper()
		if got, err := c.device.Value(symbol); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: the device has %x in %s, want %x (%v)", what, got, symbol, want, err)
		}
	}
	// holds waits until the device has that for the client, and the client counts the same.
	holds := func(what string, handles, subscriptions int) {
		t.Helper()
		var at server.ClientInfo
		c.wait(what, func() bool {
			at = server.ClientInfo{}
			for _, info := range c.device.Clients() {
				if info.Client == c.client.LocalAddr() {
					at = info
				}
			}
			return at.Handles == handles && at.Subscriptions == subscriptions
		})
		if st := c.client.Stats(); st.Handles != handles || st.Subscriptions != subscriptions || at.Handles != handles || at.Subscriptions != subscriptions {
			t.Errorf("%s: the client has %d handles and %d subscriptions, the device %d and %d, want %d and %d",
				what, st.Handles, st.Subscriptions, at.Handles, at.Subscriptions, handles, subscriptions)
		}
	}
	var writes, size atomic.Int32
	must("a writable symbol", c.device.AddSymbol(server.Symbol{Name: "Table.rw", Type: "INT", Writable: true, Data: []byte{7, 0}}))
	must("a symbol to read", c.device.AddSymbol(server.Symbol{Name: "Table.ro", Type: "INT", Data: []byte{8, 0}}))
	must("a handler", c.device.HandleChange(0x9200, func(_ context.Context, r server.Request) ([]byte, error) {
		writes.Add(1)
		size.Store(int32(len(r.Data)))
		return nil, nil
	}))
	rw, err := d.Symbol(ctx, "Table.rw")
	must("the writable symbol", err)
	ro, err := d.Symbol(ctx, "Table.ro")
	must("the symbol to read", err)

	// What the device refuses has its code, and changes nothing.
	_, err = d.Read(ctx, 0x7777, 0, 1)
	refused("a read of a group that is not there", err, adscodec.CodeInvalidIndexGroup)
	_, err = d.Read(ctx, rw.Group, 1<<30, 2)
	refused("a read behind the symbols", err, adscodec.CodeInvalidIndexOffset)
	_, err = d.Symbol(ctx, "Table.nope")
	refused("a symbol that is not there", err, adscodec.CodeSymbolNotFound)
	refused("a write to a symbol that is only read", d.Write(ctx, ro.Group, ro.Offset, []byte{9, 9}), adscodec.CodeInvalidAccess)
	refused("a typed write to it", client.Write(ctx, d, "Table.ro", int16(9)), adscodec.CodeInvalidAccess)
	refused("a write of nothing", d.Write(ctx, rw.Group, rw.Offset, nil), adscodec.CodeInvalidSize)
	refused("a write to a group that is not there", d.Write(ctx, 0x9201, 0, []byte{1}), adscodec.CodeInvalidIndexGroup)
	refused("a command that the device does not have", d.WriteControl(ctx, adscodec.StateStop, 0, nil), adscodec.CodeServiceNotSupported)
	has("after the refused writes", "Table.ro", 8, 0)
	has("after the refused writes", "Table.rw", 7, 0)
	if n := writes.Load(); n != 0 {
		t.Errorf("the handler ran %d times for writes to other groups", n)
	}

	// A handle: opened, used, released, and unknown afterwards.
	holds("before the first handle", 0, 0)
	h, err := d.Open(ctx, "Table.rw")
	must("open", err)
	holds("an open handle", 1, 0)
	must("a write by handle", h.Write(ctx, []byte{9, 0}))
	has("after the write by handle", "Table.rw", 9, 0)
	if got, err := h.Read(ctx); err != nil || !bytes.Equal(got, []byte{9, 0}) {
		t.Errorf("a read by handle: %x, %v", got, err)
	}
	number, err := d.ReadWrite(ctx, adscodec.GroupHandleByName, 0, 4, []byte("Table.ro\x00"))
	must("a handle without the client's account", err)
	if got, err := d.Read(ctx, adscodec.GroupValueByHandle, binary.LittleEndian.Uint32(number), 2); err != nil || !bytes.Equal(got, []byte{8, 0}) {
		t.Errorf("a read by its number: %x, %v", got, err)
	}
	must("its release", d.Write(ctx, adscodec.GroupReleaseHandle, 0, number))
	_, err = d.Read(ctx, adscodec.GroupValueByHandle, binary.LittleEndian.Uint32(number), 2)
	refused("a read by a released handle", err, adscodec.CodeSymbolNotFound)
	refused("a second release", d.Write(ctx, adscodec.GroupReleaseHandle, 0, number), adscodec.CodeSymbolNotFound)
	must("close", h.Close(ctx))
	holds("a closed handle", 0, 0)

	// Sums: each item has its own code, and the others are carried out.
	read, err := d.SumRead(ctx, []adscodec.ReadRequest{{Group: rw.Group, Offset: rw.Offset, Length: 2}, {Group: 0x7777, Length: 1}, {Group: ro.Group, Offset: ro.Offset, Length: 2}})
	must("a sum of reads", err)
	if len(read) != 3 || read[0].Code != adscodec.CodeOK || !bytes.Equal(read[0].Data, []byte{9, 0}) || read[1].Code != adscodec.CodeInvalidIndexGroup ||
		read[2].Code != adscodec.CodeOK || !bytes.Equal(read[2].Data, []byte{8, 0}) {
		t.Errorf("a sum of reads: %+v", read)
	}
	wrote, err := d.SumWrite(ctx, []adscodec.WriteRequest{{Group: ro.Group, Offset: ro.Offset, Data: []byte{1, 1}}, {Group: rw.Group, Offset: rw.Offset, Data: []byte{11, 0}}, {Group: 0x9201, Data: []byte{1}}})
	must("a sum of writes", err)
	if len(wrote) != 3 || wrote[0].Code != adscodec.CodeInvalidAccess || wrote[1].Code != adscodec.CodeOK || wrote[2].Code != adscodec.CodeInvalidIndexGroup {
		t.Errorf("a sum of writes: %+v", wrote)
	}
	has("after the sum", "Table.rw", 11, 0)
	has("after the sum", "Table.ro", 8, 0)

	// Two subscriptions: after the end of one, a change reaches the other only.
	var first, second atomic.Int64 // the last value, and how many samples came
	note := func(to *atomic.Int64) func(client.Sample) {
		return func(s client.Sample) { to.Store(to.Load()&^0xFFFF + 1<<16 + int64(binary.LittleEndian.Uint16(s.Data))) }
	}
	request := client.SubscribeRequest{Group: rw.Group, Offset: rw.Offset, Length: 2, Cycle: time.Millisecond}
	one, err := d.Subscribe(ctx, request, note(&first))
	must("subscribe", err)
	two, err := d.Subscribe(ctx, request, note(&second))
	must("subscribe again", err)
	holds("two subscriptions", 0, 2)
	c.wait("the first samples", func() bool { return first.Load() == 1<<16+11 && second.Load() == 1<<16+11 })
	must("a change", client.Write(ctx, d, "Table.rw", int16(12)))
	c.wait("the samples of the change", func() bool { return first.Load() == 2<<16+12 && second.Load() == 2<<16+12 })
	must("unsubscribe", one.Unsubscribe(ctx))
	holds("one subscription", 0, 1)
	must("a change", client.Write(ctx, d, "Table.rw", int16(13)))
	c.wait("the sample of the second change", func() bool { return second.Load() == 3<<16+13 })
	if got := first.Load(); got != 2<<16+12 {
		t.Errorf("the subscription that ended got sample %d with the value %d", got>>16, got&0xFFFF)
	}
	_, err = d.Subscribe(ctx, client.SubscribeRequest{Group: 0x7777, Length: 1}, func(client.Sample) {})
	refused("a subscription to a group that is not there", err, adscodec.CodeInvalidIndexGroup)
	must("unsubscribe", two.Unsubscribe(ctx))
	holds("no subscription", 0, 0)
	must("a change that nobody watches", client.Write(ctx, d, "Table.rw", int16(14)))
	has("in the end", "Table.rw", 14, 0)

	// The longest frame arrives whole and once. One byte more is not sent at all.
	most := bytes.Repeat([]byte{0x5A}, c.longest)
	must("the longest write", d.Write(ctx, 0x9200, 0, most))
	if n, s := writes.Load(), size.Load(); n != 1 || int(s) != c.longest {
		t.Errorf("the device got %d writes, the last with %d bytes, want one with %d", n, s, c.longest)
	}
	err = d.Write(ctx, 0x9200, 0, append(most, 0))
	if !errors.Is(err, client.ErrNotSent) || errors.Is(err, client.ErrOutcomeUnknown) {
		t.Errorf("a write that is one byte too long: %v", err)
	}
	if st, err := d.State(ctx); err != nil || st.ADS != adscodec.StateRun { // also: what came before it has arrived
		t.Errorf("the connection after it: %v, %v", st, err)
	}
	if n := writes.Load(); n != 1 {
		t.Errorf("the device got %d writes, want only the one that fits", n)
	}
	if st := c.client.Stats(); st.Malformed != 0 || st.Unmatched != 0 || st.Pending != 0 || st.SamplesLost != 0 || c.client.Err() != nil {
		t.Errorf("the client: %+v, %v", st, c.client.Err())
	}
	if st := c.device.Stats(); st.Malformed != 0 || st.Handlers != 0 || st.HandlersLate != 0 {
		t.Errorf("the device: %+v", st)
	}
}
