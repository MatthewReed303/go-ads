// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"encoding/binary"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// answers gives one answer to each request, nil for none. The function it returns waits
// until all of them came, and returns their commands. It fails the test for a sum command.
func (d *device) answers(t *testing.T, list ...[]byte) (commands func() []uint16) {
	var got []uint16
	done := make(chan struct{})
	before := d.answering
	d.answering = done
	go func() {
		defer close(done)
		if before != nil {
			<-before
		}
		for _, b := range list {
			h, data := d.next()
			got = append(got, h.Command)
			if len(data) >= 4 {
				if group := binary.LittleEndian.Uint32(data); group >= adscodec.GroupSumRead && group <= adscodec.GroupSumDeleteNotification {
					t.Errorf("sum command %#x", group)
				}
			}
			if b != nil {
				d.send(answerTo(h), b)
			}
		}
	}()
	return func() []uint16 { <-done; return got }
}

var refusal = []byte{2, 7, 0, 0} // CodeInvalidIndexGroup

func single(limit int) []Option {
	return []Option{WithSingleRequests(), WithLimits(Limits{SumItems: limit})}
}

func TestSingleRequests(t *testing.T) {
	run(t, single(3), func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		reads := []adscodec.ReadRequest{{Group: 1, Length: 1}, {Group: 2, Length: 2}, {Group: 3, Length: 1}}
		for name, read := range map[string]func(context.Context, []adscodec.ReadRequest) ([]adscodec.SumResult, error){"SumRead": dev.SumRead, "SumReadEx": dev.SumReadEx, "SumReadEx2": dev.SumReadEx2, "SumReadAll": dev.SumReadAll} {
			commands := d.answers(t, counted(7), refusal, counted(9))
			got, err := read(ctx, reads)
			if want := []adscodec.SumResult{{Data: []byte{7}}, {Code: adscodec.CodeInvalidIndexGroup}, {Data: []byte{9}}}; err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s: %v, %v", name, got, err)
			}
			if !reflect.DeepEqual(commands(), []uint16{2, 2, 2}) {
				t.Errorf("%s: commands %v", name, commands())
			}
			if got, err := read(ctx, nil); len(got) != 0 || err != nil {
				t.Errorf("%s of nothing: %v, %v", name, got, err)
			}
		}
		d.answers(t, ok(), refusal)
		got, err := dev.SumWrite(ctx, []adscodec.WriteRequest{{Group: 1, Data: []byte{1}}, {Group: 2, Data: []byte{2}}})
		if want := []adscodec.SumResult{{}, {Code: adscodec.CodeInvalidIndexGroup}}; err != nil || !reflect.DeepEqual(got, want) {
			t.Error(got, err)
		}
		d.answers(t, counted(1, 2))
		got, err = dev.SumReadWrite(ctx, []adscodec.ReadWriteRequest{{Group: 1, ReadLength: 2, Data: []byte{1}}})
		if want := []adscodec.SumResult{{Data: []byte{1, 2}}}; err != nil || !reflect.DeepEqual(got, want) {
			t.Error(got, err)
		}
		for name, call := range sumCalls(ctx, dev, 4) {
			if _, err := call(); !errors.Is(err, ErrNotSent) || !errors.Is(err, ErrLimit) {
				t.Errorf("%s of too many: %v", name, err)
			}
		}
	})
}

// Some codes say that no answer came. A router sends them for a device that it could not
// ask, so they end a series of writes like a timeout here. For reads they are the result of
// that item.
func TestSingleRequestsTimeoutOfRouter(t *testing.T) {
	for code, name := range map[uint16]string{0x719: "device", 0x745: "client", 10053: "aborted", 10054: "reset", 10060: "connection"} {
		t.Run(name, func(t *testing.T) {
			run(t, single(9), func(t *testing.T, c *Client, d *device) {
				dev, ctx := c.Device(plcAddr), t.Context()
				silent := binary.LittleEndian.AppendUint32(nil, uint32(code))
				check := func(call string, done int, err error, commands func() []uint16) {
					t.Helper()
					items, ok := errors.AsType[*ItemsError](err)
					if !ok || len(items.Errors) != 3 || done != 1 || items.Errors[0] != nil {
						t.Fatalf("%s: %d done, %v", call, done, err)
					}
					want(t, items.Errors[1], ErrOutcomeUnknown, adscodec.ReturnCode(code))
					want(t, items.Errors[2], ErrSkipped, adscodec.ReturnCode(code))
					if n := len(commands()); n != 2 {
						t.Errorf("%s: %d requests, want 2", call, n)
					}
				}
				commands := d.answers(t, ok(), silent)
				got, err := dev.SumWrite(ctx, make([]adscodec.WriteRequest, 3))
				check("SumWrite", len(got), err, commands)
				commands = d.answers(t, counted(), silent)
				got, err = dev.SumReadWrite(ctx, make([]adscodec.ReadWriteRequest, 3))
				check("SumReadWrite", len(got), err, commands)

				d.answers(t, silent)
				if _, err := dev.SumWrite(ctx, make([]adscodec.WriteRequest, 1)); !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, adscodec.ReturnCode(code)) {
					t.Errorf("a single write: %v", err)
				}
				d.answers(t, silent, counted(7))
				read, err := dev.SumRead(ctx, []adscodec.ReadRequest{{Length: 1}, {Length: 1}})
				if err != nil || read[0].Code != adscodec.ReturnCode(code) || !reflect.DeepEqual(read[1].Data, []byte{7}) {
					t.Errorf("reads: %v, %v", read, err)
				}
			})
		})
	}
}

// A request without an answer ends the rest, and each item tells what is known of it.
func TestSingleRequestsStop(t *testing.T) {
	run(t, single(9), func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		writes := make([]adscodec.WriteRequest, 4)
		commands := d.answers(t, ok(), refusal, nil)
		got, err := dev.SumWrite(ctx, writes)
		items, isItems := errors.AsType[*ItemsError](err)
		if len(got) != 2 || !isItems || len(items.Errors) != 4 {
			t.Fatal(got, err)
		}
		if items.Errors[0] != nil || !errors.Is(items.Errors[1], adscodec.CodeInvalidIndexGroup) {
			t.Error(items.Errors)
		}
		want(t, items.Errors[2], ErrOutcomeUnknown, ErrTimeout)
		want(t, items.Errors[3], ErrSkipped, ErrTimeout, context.DeadlineExceeded)
		if e := items.Errors[3]; errors.Is(e, ErrNotSent) || errors.Is(e, ErrOutcomeUnknown) || !strings.Contains(e.Error(), "skipped") {
			t.Error(e)
		}
		if errors.Is(err, ErrNotSent) {
			t.Error("some were sent:", err)
		}
		if len(commands()) != 3 {
			t.Error(commands())
		}

		// The first item has no answer: with others behind it, they are named too.
		d.answers(t, nil)
		_, err = dev.SumWrite(ctx, writes[:1])
		want(t, err, ErrOutcomeUnknown)
		if _, isItems := errors.AsType[*ItemsError](err); isItems {
			t.Error(err)
		}
		d.answers(t, nil)
		_, err = dev.SumWrite(ctx, writes[:2])
		if items, isItems := errors.AsType[*ItemsError](err); !isItems || !errors.Is(items.Errors[0], ErrOutcomeUnknown) || !errors.Is(items.Errors[1], ErrSkipped) {
			t.Error(err)
		}
		d.answers(t, counted(1), nil)
		if got, err := dev.SumRead(ctx, []adscodec.ReadRequest{{Length: 1}, {Length: 1}, {Length: 1}}); got != nil || !errors.Is(err, ErrOutcomeUnknown) {
			t.Error(got, err)
		}

		// It ends before an item is sent.
		ended, cancel := context.WithCancel(ctx)
		cancel()
		_, err = dev.SumWrite(ended, writes)
		want(t, err, ErrNotSent, context.Canceled)
		if _, isItems := errors.AsType[*ItemsError](err); isItems {
			t.Error(err)
		}
		between, cancel := context.WithCancel(ctx)
		d.answers(t)()
		go func() { h, _ := d.next(); cancel(); synctest.Wait(); d.send(answerTo(h), ok()) }()
		_, err = dev.SumWrite(between, writes[:2])
		if items, isItems := errors.AsType[*ItemsError](err); !isItems || !errors.Is(items.Errors[0], ErrOutcomeUnknown) || !errors.Is(items.Errors[1], ErrSkipped) {
			t.Error(err)
		}
	})
}

// An item that does not fit is not sent, and those before it were.
func TestSingleRequestsNotSent(t *testing.T) {
	run(t, append(single(9), WithLimits(Limits{FrameData: 1000})), func(t *testing.T, c *Client, d *device) {
		d.answers(t, ok())
		_, err := c.Device(plcAddr).SumWrite(t.Context(), []adscodec.WriteRequest{{}, {Data: make([]byte, 2000)}, {}})
		items, isItems := errors.AsType[*ItemsError](err)
		if !isItems || errors.Is(err, ErrNotSent) || items.Errors[0] != nil {
			t.Fatal(err)
		}
		want(t, items.Errors[1], ErrSkipped, ErrLimit)
		want(t, items.Errors[2], ErrSkipped, ErrLimit)
	})
}

func TestSingleHandles(t *testing.T) {
	run(t, single(9), func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		names := []string{"Main.a", "Main.b", "Main.c"}
		entry := func(name string) []byte {
			b, err := adscodec.Symbol{Name: name, Type: "BYTE", Size: 1}.Append(nil)
			if err != nil {
				t.Fatal(err)
			}
			return counted(b...)
		}
		d.answers(t, counted(1, 0, 0, 0), []byte{0x10, 7, 0, 0}, counted(3, 0, 0, 0), entry("Main.a"), entry("Main.c"))
		opened, err := dev.SumOpen(ctx, names)
		if err != nil || opened[0].Err != nil || opened[2].Err != nil {
			t.Fatal(opened, err)
		}
		want(t, opened[1].Err, ErrNoHandle, adscodec.CodeSymbolNotFound)
		// The second release has no answer.
		handles := []*Handle{nil, opened[0].Handle, nil, opened[2].Handle}
		d.answers(t, ok(), nil)
		_, err = dev.SumClose(ctx, handles)
		items, isItems := errors.AsType[*ItemsError](err)
		if !isItems || len(items.Errors) != 4 || items.Errors[1] != nil || !errors.Is(items.Errors[3], ErrOutcomeUnknown) {
			t.Error(err)
		}

		// When SumOpen fails in the middle, what it got is released, and the error is for all.
		commands := d.answers(t, counted(1, 0, 0, 0), nil, ok())
		_, err = dev.SumOpen(ctx, names)
		want(t, err, ErrOutcomeUnknown)
		if _, isItems := errors.AsType[*ItemsError](err); isItems || !reflect.DeepEqual(commands(), []uint16{9, 9, 3}) {
			t.Error(err, commands())
		}
		d.answers(t, counted(1, 0, 0, 0), nil, nil) // nor has the release
		_, err = dev.SumOpen(ctx, names[:2])
		want(t, err, ErrOutcomeUnknown)
		d.answers(t, counted(1, 0, 0, 0), counted(2, 0, 0, 0), entry("Main.a"), nil, ok(), ok())
		_, err = dev.SumOpen(ctx, names[:2])
		want(t, err, ErrOutcomeUnknown)
		if _, isItems := errors.AsType[*ItemsError](err); isItems {
			t.Error(err)
		}
		// Variables too have an error each.
		d.answers(t, counted(1, 0, 0, 0), counted(2, 0, 0, 0), entry("Main.a"), entry("Main.b"), ok(), nil)
		opened, err = dev.SumOpen(ctx, names[:2])
		if err != nil {
			t.Fatal(err)
		}
		failed := map[int]error{}
		closeAll(ctx, []*bound{{h: opened[0].Handle, types: &Types{}}, nil, {h: opened[1].Handle, types: &Types{}}}, func(i int, err error) { failed[i] = err })
		if len(failed) != 1 || !errors.Is(failed[2], ErrOutcomeUnknown) {
			t.Error(failed)
		}
		if n := c.Stats().Handles; n != 0 {
			t.Error(n, "handles")
		}
	})
}

func TestSingleSubscriptions(t *testing.T) {
	run(t, single(4), func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		if _, err := dev.SumSubscribe(ctx, ignored(5)); !errors.Is(err, ErrLimit) || !errors.Is(err, ErrNotSent) {
			t.Error(err)
		}
		bad := ignored(2)
		bad[1].Handler = nil
		if _, err := dev.SumSubscribe(ctx, bad); !errors.Is(err, ErrNotSent) {
			t.Error(err)
		}
		d.answers(t, ok(7, 0, 0, 0), refusal, ok(8, 0, 0, 0), nil)
		got, err := dev.SumSubscribe(ctx, ignored(4))
		if err != nil || got[0].Err != nil || got[2].Err != nil || !errors.Is(got[1].Err, adscodec.CodeInvalidIndexGroup) || !errors.Is(got[3].Err, ErrOutcomeUnknown) {
			t.Fatal(got, err)
		}
		d.answers(t, ok(9, 0, 0, 0), nil)
		more, err := dev.SumSubscribe(ctx, ignored(3))
		if err != nil || more[0].Err != nil || !errors.Is(more[2].Err, ErrSkipped) {
			t.Fatal(more, err)
		}
		subs := []*Subscription{got[0].Subscription, nil, got[2].Subscription, more[0].Subscription}
		d.answers(t, ok(), nil)
		_, err = dev.SumUnsubscribe(ctx, subs)
		items, isItems := errors.AsType[*ItemsError](err)
		if !isItems || len(items.Errors) != 4 || items.Errors[0] != nil || items.Errors[1] != nil || !errors.Is(items.Errors[2], ErrOutcomeUnknown) || !errors.Is(items.Errors[3], ErrSkipped) {
			t.Error(err)
		}
		synctest.Wait()
		if n := c.Stats().Subscriptions; n != 0 {
			t.Error(n, "subscriptions")
		}
	})
}

// A device that restarts between two of them has released everything.
func TestSingleRestart(t *testing.T) {
	run(t, single(4), func(t *testing.T, c *Client, d *device) {
		dev := c.Device(plcAddr)
		d.answers(t, ok(7, 0, 0, 0), ok(8, 0, 0, 0))
		got, err := dev.SumSubscribe(t.Context(), ignored(2))
		if err != nil {
			t.Fatal(err)
		}
		d.answers(t)()
		go func() { d.next(); c.restarted(ams.NetID(plcAddr.NetID)) }()
		if _, err := dev.SumUnsubscribe(t.Context(), []*Subscription{got[0].Subscription, got[1].Subscription}); err != nil {
			t.Error(err)
		}
	})
}

// Values for the layout of an earlier program are not written.
func TestSingleRequestsAfterChange(t *testing.T) {
	run(t, single(4), func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		changed := []byte{0x11, 7, 0, 0} // CodeSymbolVersionInvalid
		handles := []adscodec.WriteRequest{{Group: adscodec.GroupValueByHandle, Offset: 1, Data: []byte{1}}, {Group: adscodec.GroupValueByHandle, Offset: 2, Data: []byte{1}}, {Group: adscodec.GroupValueByHandle, Offset: 3, Data: []byte{1}}}
		commands := d.answers(t, ok(), changed)
		_, err := dev.SumWrite(ctx, handles)
		items, isItems := errors.AsType[*ItemsError](err)
		if !isItems || items.Errors[0] != nil || !errors.Is(items.Errors[1], adscodec.CodeSymbolVersionInvalid) || !errors.Is(items.Errors[2], ErrSkipped) || errors.Is(items.Errors[2], adscodec.CodeSymbolVersionInvalid) {
			t.Error(err)
		}
		if len(commands()) != 2 {
			t.Error(commands())
		}
		d.answers(t, changed)
		_, err = dev.SumReadWrite(ctx, make([]adscodec.ReadWriteRequest, 2))
		if items, isItems := errors.AsType[*ItemsError](err); !isItems || !errors.Is(items.Errors[1], ErrSkipped) {
			t.Error(err)
		}
		// The last one is an answer like any other, and handles are released in any case.
		d.answers(t, changed)
		if got, err := dev.SumWrite(ctx, handles[:1]); err != nil || got[0].Code != adscodec.CodeSymbolVersionInvalid {
			t.Error(got, err)
		}
		release := adscodec.WriteRequest{Group: adscodec.GroupReleaseHandle, Data: []byte{1, 0, 0, 0}}
		d.answers(t, changed, ok())
		if got, err := dev.SumWrite(ctx, []adscodec.WriteRequest{release, release}); err != nil || got[1].Code != adscodec.CodeOK {
			t.Error(got, err)
		}
		// What is unknown is not that there is no handle.
		d.answers(t, noSuchSymbol, nil)
		_, err = dev.SumOpen(ctx, []string{"a", "b"})
		if want(t, err, ErrOutcomeUnknown); errors.Is(err, ErrNoHandle) {
			t.Error(err)
		}
	})
}

// Where the releases of handles stand among the writes makes no difference.
func TestSingleWritesOfTwoKinds(t *testing.T) {
	run(t, single(4), func(t *testing.T, c *Client, d *device) {
		changed := []byte{0x11, 7, 0, 0} // CodeSymbolVersionInvalid
		release := adscodec.WriteRequest{Group: adscodec.GroupReleaseHandle, Data: []byte{1, 0, 0, 0}}
		write := adscodec.WriteRequest{Group: adscodec.GroupValueByHandle, Offset: 1, Data: []byte{1}}
		for name, items := range map[string][]adscodec.WriteRequest{
			"release first":  {release, write, write},
			"release second": {write, release, write},
			"release last":   {write, write, release},
			"two releases":   {release, release, write},
		} {
			for at := range 2 { // the item that tells of the change
				answers := [][]byte{changed}
				if at == 1 {
					answers = [][]byte{ok(), changed}
				}
				commands := d.answers(t, answers...)
				_, err := c.Device(plcAddr).SumWrite(t.Context(), items)
				got, isItems := errors.AsType[*ItemsError](err)
				if !isItems {
					t.Fatalf("%s, change at %d: %v", name, at, err)
				}
				for i, err := range got.Errors {
					if want := []error{nil, adscodec.CodeSymbolVersionInvalid, ErrSkipped}[1+max(-1, min(1, i-at))]; !errors.Is(err, want) {
						t.Errorf("%s, change at %d, item %d: %v, want %v", name, at, i, err, want)
					}
				}
				if n := len(commands()); n != at+1 {
					t.Errorf("%s, change at %d: %d requests", name, at, n)
				}
			}
		}
	})
}

// One by one or together: there is room for all of them, or nothing is sent.
func TestSubscriptionsTakenTogether(t *testing.T) {
	for name, opts := range map[string][]Option{"single": {WithSingleRequests()}, "sum": nil} {
		t.Run(name, func(t *testing.T) {
			run(t, append(opts, WithLimits(Limits{Subscriptions: 2})), func(t *testing.T, c *Client, d *device) {
				dev, ctx := c.Device(plcAddr), t.Context()
				late := ignored(2)
				late[1].Cycle = 1 << 62
				for name, items := range map[string][]SubscribeItem{"too many": ignored(3), "the last is wrong": late} {
					got, err := dev.SumSubscribe(ctx, items)
					want(t, err, ErrNotSent)
					if got != nil || errors.Is(err, ErrLimit) != (name == "too many") {
						t.Errorf("%s: %v, %v", name, got, err)
					}
				}
				if s := c.Stats(); s.Subscriptions != 0 || s.Requests != 0 {
					t.Errorf("%+v", s)
				}
			})
		})
	}
	// While two are being added one by one, nobody else gets the place of the second.
	run(t, append(single(4), WithLimits(Limits{Subscriptions: 2})), func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		type result struct {
			got []SubscribeResult
			err error
		}
		done := make(chan result)
		go func() { got, err := dev.SumSubscribe(ctx, ignored(2)); done <- result{got, err} }()
		h, _ := d.next()
		if n := c.taken(); n != 2 {
			t.Error(n, "subscriptions taken")
		}
		_, err := dev.Subscribe(ctx, SubscribeRequest{Length: 1}, func(Sample) {})
		want(t, err, ErrLimit, ErrNotSent)
		_, err = dev.SumSubscribe(ctx, ignored(1))
		want(t, err, ErrLimit, ErrNotSent)
		d.send(answerTo(h), refusal)
		h, _ = d.next() // the place of the first is free again
		if n := c.taken(); n != 1 {
			t.Error(n, "subscriptions after a refusal")
		}
		d.send(answerTo(h), ok(8, 0, 0, 0))
		if r := <-done; r.err != nil || !errors.Is(r.got[0].Err, adscodec.CodeInvalidIndexGroup) || r.got[1].Err != nil {
			t.Error(r)
		}

		// What was not used is free after the end of the context too.
		d.answers(t, ok())
		if err := c.unsubscribeOne(t); err != nil {
			t.Error(err)
		}
		synctest.Wait() // for the end of the subscription, which gives its place back
		ended, cancel := context.WithCancel(ctx)
		cancel()
		got, err := dev.SumSubscribe(ended, ignored(2))
		if err != nil || !errors.Is(got[0].Err, context.Canceled) || !errors.Is(got[1].Err, ErrSkipped) {
			t.Error(got, err)
		}
		synctest.Wait()
		if n := c.taken(); n != 0 {
			t.Error(n, "subscriptions at the end")
		}
	})
}

func (c *Client) taken() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.subCount
}

// unsubscribeOne ends one subscription of the client.
func (c *Client) unsubscribeOne(t *testing.T) error {
	c.mu.Lock()
	var one *Subscription
	for _, one = range c.subs {
	}
	c.mu.Unlock()
	return one.Unsubscribe(t.Context())
}

// Shutdown waits for the subscription that is being added, and no other one follows.
func TestShutdownBetweenSubscriptions(t *testing.T) {
	run(t, single(4), func(t *testing.T, c *Client, d *device) {
		done := make(chan []SubscribeResult, 1)
		go func() {
			got, err := c.Device(plcAddr).SumSubscribe(context.Background(), ignored(3))
			if err != nil {
				t.Error(err)
			}
			done <- got
		}()
		add, _ := d.next()
		ended := shutdown(t.Context(), c)
		synctest.Wait()
		d.send(answerTo(add), ok(7, 0, 0, 0))
		h, _ := d.next()
		if h.Command != adscodec.CmdDeleteNotification {
			t.Fatal("command", h.Command)
		}
		d.send(answerTo(h), ok())
		if err := <-ended; err != nil {
			t.Error(err)
		}
		got := <-done
		if got[0].Err != nil {
			t.Error(got[0].Err)
		}
		want(t, got[1].Err, ErrClosed, ErrNotSent)
		want(t, got[2].Err, ErrClosed, ErrSkipped)
	})
}

// The caller of the parts sends a request for each of them, so it can look at the device
// between any two.
func TestSingleParts(t *testing.T) {
	c := &Client{cfg: config{limits: Limits{SumItems: 10, FrameData: 1000}}}
	for _, single := range []bool{false, true} {
		c.cfg.single = single
		want := []int{3}
		if single {
			want = []int{1, 1, 1}
		}
		r, err := c.Device(plcAddr).SumReadParts(make([]adscodec.ReadRequest, 3))
		w, err2 := c.Device(plcAddr).SumWriteParts(make([]adscodec.WriteRequest, 3))
		if !slices.Equal(r, want) || !slices.Equal(w, want) || err != nil || err2 != nil {
			t.Errorf("single %t: %v, %v, %v, %v", single, r, w, err, err2)
		}
	}
}
