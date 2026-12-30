// SPDX-License-Identifier: MIT

package e2e

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/internal/soak"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

// must ends the test. It is for the goroutine of the test only.
func must(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// One device for the whole run, and in every round clients that come, work and go: some
// close, some lose their connection with requests on the way and handles and
// subscriptions open. A session stays over all rounds and loses its connection in each.
// Every value that is read is compared, and after each round the device has nothing left
// of those who went. `make soak` repeats it for hours.
func TestSoak(t *testing.T) {
	leakcheck.Check(t)
	const guests, cells = 6, 40
	lasting := testcert.Valid(-time.Hour, 24*time.Hour) // longer than a soak test may take
	mine, its := testcert.New(t, nil, lasting), testcert.New(t, nil, lasting)
	tls := secure.Client{Certificate: mine.Certificate, Fingerprints: []secure.Fingerprint{its.Fingerprint()}}
	var asked, events atomic.Uint64
	opts := []server.Option{
		server.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		server.WithEvents(func(server.Event) { events.Add(1) }),
		server.WithAuthorizer(func(context.Context, server.AccessRequest) error { asked.Add(1); return nil }),
	}
	for i := range guests + 1 {
		opts = append(opts, server.WithRoute(local(i).NetID, loopback))
	}
	s, r1, address := computer(t, opts...)
	secured, r2, secureAddress := computer(t, server.WithRoute(local(0).NetID, loopback), server.WithTLS(secure.Server{Certificate: its.Certificate, NetID: plc.NetID,
		Peers: []secure.Peer{{NetID: local(0).NetID, Fingerprints: []secure.Fingerprint{mine.Fingerprint()}}}}))
	names := make([][]string, guests)
	for g := range guests {
		for c := range cells {
			names[g] = append(names[g], fmt.Sprintf("Cells.g%dc%d", g, c))
		}
	}
	for _, d := range []*server.Server{s, secured} {
		must(t, "types", d.AddTypes(adscodec.DataType{Name: "FB_Twice", DataType: 65, Size: 2, Flags: adscodec.TypeFlagMethods,
			Members: []adscodec.DataType{{Name: "last", Type: "INT", DataType: 2, Size: 2}},
			Methods: []adscodec.Method{{Name: "Twice", ReturnType: "DINT", ReturnSize: 4, ReturnDataType: 3,
				Parameters: []adscodec.Parameter{{Name: "x", Type: "INT", DataType: 2, Size: 2, Flags: adscodec.ParameterFlagIn}}}}}))
		must(t, "symbol", d.AddSymbol(server.Symbol{Name: "Main.twice", Type: "FB_Twice"}))
		must(t, "method", d.HandleMethod("Main.twice", "Twice", func(_ context.Context, c server.Call) (server.Result, error) {
			return server.Result{Return: int32(2 * c.Inputs["x"].(int64))}, nil
		}))
		must(t, "symbol", d.AddSymbol(server.Symbol{Name: "Main.big", Type: "BLOB", Size: guests * 20_000, Writable: true}))
		for g := range guests {
			for _, name := range names[g] {
				must(t, "symbol", d.AddSymbol(server.Symbol{Name: name, Type: "DINT", Writable: true}))
			}
		}
	}

	// The session that stays. Its handler gets the numbers that the device counts up, with
	// a gap for each connection that was lost, and never an older number after a newer one.
	r := startRelay(t, address)
	long, err := client.DialSession(t.Context(), r.ln.Addr().String(), client.Reconnect{MinWait: time.Millisecond, MaxWait: 20 * time.Millisecond}, client.WithLocalAddr(local(guests)))
	must(t, "session", err)
	t.Cleanup(func() { _ = long.Close(); <-long.Done() })
	must(t, "symbol", s.AddSymbol(server.Symbol{Name: "Main.count", Type: "UDINT"}))
	var heard, gaps atomic.Uint64
	_, err = long.Subscribe(t.Context(), plc, "Main.count", client.SubscribeRequest{Cycle: time.Millisecond}, func(u client.Update) {
		if u.Gap != nil {
			gaps.Add(1)
			return
		}
		now := uint64(binary.LittleEndian.Uint32(u.Sample.Data))
		if before := heard.Swap(now); now < before {
			t.Errorf("the session heard %d after %d", now, before)
		}
	})
	must(t, "subscribe", err)

	count := uint32(0)
	next := func() {
		t.Helper()
		count++
		must(t, "count", s.SetValue("Main.count", binary.LittleEndian.AppendUint32(nil, count)))
		eventually(t, "the number at the session", func() bool { return heard.Load() == uint64(count) })
	}
	soak.Run(t, func(t *testing.T, seed uint64) uint64 {
		var done atomic.Uint64
		var wg sync.WaitGroup
		for g := range guests {
			random := rand.New(rand.NewPCG(seed, uint64(g)))
			wg.Go(func() {
				v := visit{t: t, random: random, names: names[g], guest: g, done: &done}
				if g == 0 {
					v.run(secureAddress, client.WithTLS(tls), client.WithLocalAddr(local(0)))
				} else {
					v.run(address, client.WithLocalAddr(local(g)))
				}
			})
		}
		before := gaps.Load()
		next()
		r.reset()
		eventually(t, "the gap at the session", func() bool { return gaps.Load() == before+1 })
		next()
		wg.Wait()
		// What the guests left is gone, also of those who did not say goodbye.
		eventually(t, "the device without the guests", func() bool {
			a, b := r1.Stats(), r2.Stats()
			list := r1.Clients()
			return a.Connections == 1 && a.Handlers == 0 && a.Authorizers == 0 && b.Connections == 0 && b.Handlers == 0 && b.Memory == 0 &&
				len(list) == 1 && list[0].Client == local(guests) && list[0].Subscriptions == 1
		})
		for _, r := range []*server.Router{r1, r2} {
			if st := r.Stats(); st.Malformed != 0 || st.Panics != 0 || st.Faults != 0 || st.HandlersLate != 0 {
				t.Errorf("the device: %+v", st)
			}
		}
		return done.Load() + 2
	})
	if asked.Load() == 0 || events.Load() == 0 {
		t.Errorf("the authorizer was asked %d times, and there were %d events", asked.Load(), events.Load())
	}
}

// computer is a router with a device and its files.
func computer(t *testing.T, opts ...server.Option) (*server.Server, *server.Router, string) {
	t.Helper()
	r, err := server.NewRouter(opts...)
	must(t, "router", err)
	d, err := server.New(plc)
	must(t, "device", err)
	system, err := server.New(ams.Addr{NetID: plc.NetID, Port: adscodec.PortSystemService})
	must(t, "system service", err)
	files, err := server.OpenFiles(t.TempDir(), server.FileOptions{Write: true, Delete: true})
	must(t, "files", err)
	must(t, "files", system.ServeFiles(files))
	must(t, "device", r.Add(d))
	must(t, "system service", r.Add(system))
	ln := listen(t)
	done := make(chan error, 1)
	go func() { done <- r.Serve(ln) }()
	t.Cleanup(func() {
		_ = r.Close()
		if err := <-done; !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
		<-r.Done()
		if st := r.Stats(); st.Connections != 0 || st.Memory != 0 || st.Handlers != 0 {
			t.Errorf("the router did not release: %+v", st)
		}
		if err := files.Close(); err != nil {
			t.Error(err)
		}
	})
	return d, r, ln.Addr().String()
}

// visit is a client that comes, works on cells that nobody else has, and goes.
type visit struct {
	t      *testing.T
	random *rand.Rand
	names  []string
	guest  int
	done   *atomic.Uint64
}

func (v *visit) run(address string, opts ...client.Option) {
	r := startLine(v.t, address)
	defer r.end()
	ctx := v.t.Context()
	c, err := client.Dial(ctx, r.ln.Addr().String(), opts...)
	if err != nil {
		v.t.Error("dial: ", err)
		return
	}
	defer func() { _ = c.Close(); <-c.Done() }()
	d := c.Device(plc)
	types, err := d.Types(ctx)
	if err != nil {
		v.t.Error("types: ", err)
		return
	}
	work := []func(context.Context, *client.Device, *client.Types) error{v.many, v.one, v.handle, v.big, v.subscribe, v.cancelled, v.unknown, v.method}
	for range 30 {
		if err := work[v.random.IntN(len(work))](ctx, d, types); err != nil {
			v.t.Errorf("guest %d: %v", v.guest, err)
			return
		}
		v.done.Add(1)
	}
	if err := v.file(ctx, c); err != nil {
		v.t.Errorf("guest %d: %v", v.guest, err)
		return
	}
	v.done.Add(1)
	if st := c.Stats(); st.Malformed != 0 || st.Pending != 0 || st.SamplesLost != 0 {
		v.t.Errorf("guest %d: %+v", v.guest, st)
	}
	// Half of them lose the connection, with everything open and requests on the way.
	if v.random.IntN(2) == 0 {
		return
	}
	if _, err := d.Open(ctx, v.names[0]); err != nil {
		v.t.Error(err)
	}
	if _, err := d.Subscribe(ctx, v.place(ctx, d, v.names[0]), func(client.Sample) {}); err != nil {
		v.t.Error(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				if _, err := client.Read[int32](ctx, d, v.names[0]); err != nil {
					if !errors.Is(err, client.ErrConnectionLost) {
						v.t.Errorf("guest %d, a read on a lost connection: %v", v.guest, err)
					}
					return
				}
				v.done.Add(1)
			}
		})
	}
	r.reset()
	wg.Wait()
}

func (v *visit) many(ctx context.Context, _ *client.Device, types *client.Types) error {
	values := make([]int32, len(v.names))
	for i := range values {
		values[i] = int32(v.random.Uint32())
	}
	if err := client.WriteMany(ctx, types, v.names, values); err != nil {
		return err
	}
	got, err := client.ReadMany[int32](ctx, types, v.names)
	for i := range got {
		if got[i] != values[i] {
			return fmt.Errorf("%s is %d and not %d", v.names[i], got[i], values[i])
		}
	}
	return err
}

func (v *visit) one(ctx context.Context, d *client.Device, _ *client.Types) error {
	name, want := v.names[v.random.IntN(len(v.names))], int32(v.random.Uint32())
	if err := client.Write(ctx, d, name, want); err != nil {
		return err
	}
	if got, err := client.Read[int32](ctx, d, name); err != nil || got != want {
		return fmt.Errorf("%s is %d and not %d, %w", name, got, want, err)
	}
	return nil
}

// handle leaves one of two handles open: they end with the connection.
func (v *visit) handle(ctx context.Context, d *client.Device, _ *client.Types) error {
	h, err := d.Open(ctx, v.names[v.random.IntN(len(v.names))])
	if err != nil {
		return err
	}
	want := binary.LittleEndian.AppendUint32(nil, v.random.Uint32())
	if err := h.Write(ctx, want); err != nil {
		return err
	}
	if got, err := h.Read(ctx); err != nil || !bytes.Equal(got, want) {
		return fmt.Errorf("a handle reads %x and not %x, %w", got, want, err)
	}
	if v.random.IntN(2) == 0 {
		return nil
	}
	return h.Close(ctx)
}

// big is more than one TCP segment.
func (v *visit) big(ctx context.Context, d *client.Device, _ *client.Types) error {
	place := v.place(ctx, d, "Main.big")
	want := bytes.Repeat([]byte{byte(v.random.Uint32())}, 20_000)
	offset := place.Offset + uint32(v.guest)*20_000
	if err := d.Write(ctx, place.Group, offset, want); err != nil {
		return err
	}
	if got, err := d.Read(ctx, place.Group, offset, len(want)); err != nil || !bytes.Equal(got, want) {
		return fmt.Errorf("the large value differs, %w", err)
	}
	return nil
}

// place is where the symbol of a name is, as a request for a subscription.
func (v *visit) place(ctx context.Context, d *client.Device, name string) client.SubscribeRequest {
	s, err := d.Symbol(ctx, name)
	if err != nil {
		v.t.Error(err)
	}
	return client.SubscribeRequest{Group: s.Group, Offset: s.Offset, Length: int(s.Size), Cycle: time.Millisecond}
}

func (v *visit) subscribe(ctx context.Context, d *client.Device, _ *client.Types) error {
	name, want := v.names[0], int32(v.random.Uint32()|1)
	if err := client.Write(ctx, d, name, 0); err != nil {
		return err
	}
	heard, once := make(chan struct{}), sync.Once{}
	sub, err := d.Subscribe(ctx, v.place(ctx, d, name), func(s client.Sample) {
		if int32(binary.LittleEndian.Uint32(s.Data)) == want {
			once.Do(func() { close(heard) })
		}
	})
	if err != nil {
		return err
	}
	if err := client.Write(ctx, d, name, want); err != nil {
		return err
	}
	select {
	case <-heard:
	case <-sub.Done():
		return fmt.Errorf("the subscription ended: %w", sub.Err())
	}
	return sub.Unsubscribe(ctx)
}

func (v *visit) cancelled(ctx context.Context, d *client.Device, _ *client.Types) error {
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { _, err := client.Read[int32](ctx, d, v.names[1]); ended <- err }()
	cancel()
	if err := <-ended; err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func (v *visit) unknown(ctx context.Context, d *client.Device, _ *client.Types) error {
	if _, err := d.Open(ctx, "Main.nobody"); !errors.Is(err, adscodec.CodeSymbolNotFound) {
		return fmt.Errorf("a name that is not there: %w", err)
	}
	return nil
}

func (v *visit) method(ctx context.Context, d *client.Device, types *client.Types) error {
	x := int16(v.random.Uint32())
	got, err := d.CallMethod(ctx, types, "Main.twice", "Twice", map[string]any{"x": x}, client.AllowUndetectedOnlineChange())
	if err != nil || got.Return != 2*int64(x) {
		return fmt.Errorf("twice %d is %v, %w", x, got.Return, err)
	}
	return nil
}

func (v *visit) file(ctx context.Context, c *client.Client) error {
	f := c.SystemService(plc.NetID).Files()
	path, want := fmt.Sprintf("guest%d.bin", v.guest), bytes.Repeat([]byte{byte(v.random.Uint32())}, 5000)
	if _, err := f.WriteFile(ctx, path, bytes.NewReader(want), client.WriteOptions{Overwrite: true}); err != nil {
		return err
	}
	var got bytes.Buffer
	if _, err := f.ReadFile(ctx, path, &got, client.ReadOptions{}); err != nil || !bytes.Equal(got.Bytes(), want) {
		return fmt.Errorf("%s has %d bytes that differ, %w", path, got.Len(), err)
	}
	return f.DeleteFile(ctx, path)
}
