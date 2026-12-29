// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

// reached is a client, the device it talks to, and who counts the handlers that run.
type reached struct {
	client *client.Client
	device *server.Server
	symbol string // an INT that clients can write
	stats  func() server.Stats
}

// paths are the ways from a client to a device of this module: directly, as a program at
// the router of the device, and through a router that forwards to another machine.
var paths = map[string]func(t *testing.T, test func(t *testing.T, r reached)){
	"client and server": func(t *testing.T, test func(t *testing.T, r reached)) {
		run(t, nil, func(t *testing.T, b *bench) {
			c, err := secured(t, b, client.WithRequestTimeout(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			test(t, reached{c, b.Server, "Main.rw", b.Stats})
		})
	},
	"client and server with TLS": func(t *testing.T, test func(t *testing.T, r reached)) {
		withTLS(t, false, nil, func(t *testing.T, b *bench, s secure.Client) {
			c, err := secured(t, b, client.WithTLS(s), client.WithRequestTimeout(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			test(t, reached{c, b.Server, "Main.rw", b.Stats})
		})
	},
	"program at a router": func(t *testing.T, test func(t *testing.T, r reached)) {
		withSite(t, nil, func(t *testing.T, s site) {
			c := s.register(t, 0)
			defer shut(t, c)
			test(t, reached{c, s.devices[0], "Main.x", s.Stats})
		})
	},
	"forwarding router": func(t *testing.T, test func(t *testing.T, r reached)) {
		atDevice(t, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, nil, func(t *testing.T, g gateway, d *server.Server) {
			c := g.dial(t, source)
			defer shut(t, c)
			test(t, reached{c, d, "Main.x", d.Stats})
		})
	},
}

// A caller that gives up while the device works on its request is told that the outcome
// is unknown. The device finishes the request once, its answer is dropped, and the
// connection goes on: on each way to a device.
func TestCancelledWhileTheDeviceWorks(t *testing.T) {
	const group = 0x9100
	for name, with := range paths {
		t.Run(name, func(t *testing.T) {
			with(t, func(t *testing.T, r reached) {
				var (
					mu      sync.Mutex
					changes [][]byte
				)
				entered, gate := make(chan uint16, 1), make(chan struct{})
				work := func(_ context.Context, q server.Request) ([]byte, error) {
					if q.Offset == 0 { // does not wait
						return []byte{0xAA}, nil
					}
					entered <- q.Command
					<-gate // goes on without its context: the caller is on another machine
					if q.Command == adscodec.CmdRead {
						return []byte{0xBB}, nil
					}
					mu.Lock()
					defer mu.Unlock()
					changes = append(changes, q.Data)
					return []byte{0xCC}, r.device.SetValue(r.symbol, q.Data)
				}
				if err := errors.Join(r.device.HandleRead(group, work), r.device.HandleChange(group, work)); err != nil {
					t.Fatal(err)
				}
				d := r.client.Device(r.device.Addr())
				first := r.value(t)
				done := 0
				for what, request := range map[string]func(ctx context.Context) error{
					"Read":      func(ctx context.Context) error { _, err := d.Read(ctx, group, 1, 1); return err },
					"Write":     func(ctx context.Context) error { return d.Write(ctx, group, 1, []byte{0x51, 0}) },
					"ReadWrite": func(ctx context.Context) error { _, err := d.ReadWrite(ctx, group, 1, 1, []byte{0x52, 0}); return err },
					// The same when the time of the caller runs out, a second later.
					"Write with a time limit": func(ctx context.Context) error {
						ctx, cancel := context.WithTimeout(ctx, time.Second)
						defer cancel()
						err := d.Write(ctx, group, 1, []byte{0x51, 0})
						if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, client.ErrTimeout) || !errors.Is(err, client.ErrOutcomeUnknown) || errors.Is(err, client.ErrNotSent) {
							t.Errorf("a write that takes too long: %v", err)
						}
						return fmt.Errorf("%w: %w", client.ErrOutcomeUnknown, context.Canceled) // checked here
					},
				} {
					limited := strings.Contains(what, "limit")
					ctx, cancel := context.WithCancel(t.Context())
					result := make(chan error, 1)
					go func() { result <- request(ctx) }()
					command := <-entered // the device has the request
					synctest.Wait()
					before := r.client.Stats()
					if n := r.stats().Handlers; n != 1 || before.Pending != 1 {
						t.Errorf("%s: %d handlers run, %d requests wait", what, n, before.Pending)
					}
					if !limited {
						cancel()
					}
					err := <-result
					cancel()
					if !errors.Is(err, context.Canceled) || !errors.Is(err, client.ErrOutcomeUnknown) || errors.Is(err, client.ErrNotSent) || errors.Is(err, client.ErrTimeout) {
						t.Errorf("%s: %v", what, err)
					}
					// The connection is free for the next request while the handler still runs.
					if got, err := d.Read(t.Context(), group, 0, 1); err != nil || !bytes.Equal(got, []byte{0xAA}) {
						t.Errorf("%s: the next request: %x, %v", what, got, err)
					}
					if n, v := r.stats().Handlers, r.value(t); n != 1 || command != adscodec.CmdRead && !bytes.Equal(v, first) {
						t.Errorf("%s: %d handlers run, and the value is %x before the handler went on", what, n, v)
					}
					gate <- struct{}{}
					synctest.Wait()
					after := r.client.Stats()
					if after.Unmatched != before.Unmatched+1 || after.Pending != 0 || after.Memory != 0 || r.stats().Handlers != 0 {
						t.Errorf("%s: client %+v, device %+v", what, after, r.stats())
					}
					if command != adscodec.CmdRead {
						done++
						first = r.value(t)
						mu.Lock()
						if len(changes) != done || !bytes.Equal(changes[done-1], first) || first[0] != map[uint16]byte{adscodec.CmdWrite: 0x51, adscodec.CmdReadWrite: 0x52}[command] {
							t.Errorf("%s: the device carried out %x, and has %x", what, changes, first)
						}
						mu.Unlock()
					}
				}
				// One that is given up before it is sent never reaches the device.
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				err := d.Write(ctx, group, 1, []byte{0x53, 0})
				synctest.Wait()
				if !errors.Is(err, context.Canceled) || !errors.Is(err, client.ErrNotSent) || errors.Is(err, client.ErrOutcomeUnknown) || len(entered) != 0 || !bytes.Equal(r.value(t), first) {
					t.Errorf("%v, and the device has %x", err, r.value(t))
				}
				if st := r.stats(); st.HandlersLate != 0 || st.HandlersBusy != 0 || st.Malformed != 0 {
					t.Errorf("%+v", st)
				}
			})
		})
	}
}

func (r reached) value(t *testing.T) []byte {
	t.Helper()
	b, err := r.device.Value(r.symbol)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// link is the way from a forwarding router to its device, which a test can hold up and
// cut.
type link struct {
	mu     sync.Mutex
	hold   chan struct{} // when set, connecting waits for it
	refuse error
	conns  []net.Conn // as the router has them
	dials  atomic.Int32
}

func (l *link) set(hold chan struct{}, refuse error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hold, l.refuse = hold, refuse
}

// cut ends the connection that the router has now.
func (l *link) cut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.conns[len(l.conns)-1].Close()
}

// behindLink is atDevice with a link that the test controls.
func behindLink(t *testing.T, f server.Forwarding, opts []server.Option, test func(t *testing.T, g gateway, d *server.Server, l *link)) {
	t.Helper()
	l := new(link)
	atDevice(t, f, opts, func(t *testing.T, g gateway, d *server.Server) { test(t, g, d, l) }, func(ctx context.Context, dial func(context.Context) (net.Conn, error)) (net.Conn, error) {
		l.dials.Add(1)
		l.mu.Lock()
		hold, refuse := l.hold, l.refuse
		l.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if refuse != nil {
			return nil, refuse
		}
		c, err := dial(ctx)
		if err == nil {
			l.mu.Lock()
			l.conns = append(l.conns, c)
			l.mu.Unlock()
		}
		return c, err
	})
}

// A request that waits for the connection to the device longer than the router allows is
// not sent later, whether its caller still waits or not.
func TestCancelledBeforeTheRouterSends(t *testing.T) {
	behindLink(t, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, nil, func(t *testing.T, g gateway, d *server.Server, l *link) {
		var writes atomic.Int32
		if err := d.HandleChange(0x9100, func(context.Context, server.Request) ([]byte, error) { writes.Add(1); return nil, nil }); err != nil {
			t.Fatal(err)
		}
		c := g.dial(t, source)
		defer shut(t, c)
		dev := c.Device(far)
		hold := make(chan struct{})
		l.set(hold, nil)
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() { result <- dev.Write(ctx, 0x9100, 0, []byte{1}) }()
		synctest.Wait() // the router has it, and connects
		if n := l.dials.Load(); n != 1 {
			t.Fatal(n, "attempts to connect")
		}
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) || !errors.Is(err, client.ErrOutcomeUnknown) {
			t.Error(err)
		}
		time.Sleep(3 * time.Second) // longer than the router waits
		close(hold)
		l.set(nil, nil)
		synctest.Wait()
		if st := c.Stats(); st.Unmatched != 1 || st.Pending != 0 {
			t.Errorf("the router did not say that it gave up: %+v", st)
		}
		// The device is reached now, and has only what is sent from here on.
		if st, err := dev.State(t.Context()); err != nil || st.ADS != adscodec.StateRun {
			t.Error(st, err)
		}
		if n := writes.Load(); n != 0 {
			t.Errorf("the device got a write %d times after its caller and the router had given up", n)
		}
		if err := dev.Write(t.Context(), 0x9100, 0, []byte{1}); err != nil || writes.Load() != 1 {
			t.Error(err, writes.Load())
		}
		if g.count(server.ChangeUnknown) != 0 || d.Stats().Accepted != 1 {
			t.Error(g.all(), d.Stats())
		}
	})
}
