// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/transport"
)

// subscribeAll makes n subscriptions, with the handles 1 to n.
func subscribeAll(t *testing.T, c *Client, d *device, n int) []*Subscription {
	t.Helper()
	subs := make([]*Subscription, n)
	for i := range subs {
		go func() {
			h, _ := d.next()
			d.send(answerTo(h), append(number(0), number(uint32(i+1))...))
		}()
		s, err := c.Device(plcAddr).Subscribe(t.Context(), SubscribeRequest{Length: 1}, func(Sample) {})
		if err != nil {
			t.Fatal(err)
		}
		subs[i] = s
	}
	return subs
}

// shutdown calls Shutdown and returns when it waits for the device.
func shutdown(ctx context.Context, c *Client) <-chan error {
	done := make(chan error, 1)
	go func() { done <- c.Shutdown(ctx) }()
	synctest.Wait()
	return done
}

func TestShutdown(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		const n = 2*removals + 3
		subs := subscribeAll(t, c, d, n)
		done := shutdown(t.Context(), c)
		if _, err := c.Device(plcAddr).Subscribe(t.Context(), SubscribeRequest{Length: 1}, func(Sample) {}); !errors.Is(err, ErrClosed) || !errors.Is(err, ErrNotSent) {
			t.Error("a new subscription:", err)
		}
		removed := map[uint32]bool{}
		for range n {
			h, data := d.next()
			handle, err := adscodec.ParseHandle(data)
			if h.Command != adscodec.CmdDeleteNotification || err != nil || removed[handle] || c.Err() != nil {
				t.Fatal(h.Command, handle, err, c.Err())
			}
			removed[handle] = true
			d.send(answerTo(h), number(0))
		}
		if err := <-done; err != nil || !errors.Is(c.Err(), ErrClosed) {
			t.Error(err, c.Err())
		}
		for _, s := range subs {
			<-s.Done()
			if !errors.Is(s.Err(), ErrClosed) || s.Unsubscribe(t.Context()) != nil {
				t.Error(s.Err())
			}
		}
		if err := c.Shutdown(t.Context()); err != nil {
			t.Error("again:", err)
		}
	})
}

// A handler, and several goroutines, may call Shutdown.
func TestShutdownFromHandler(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		done := make(chan error, 1)
		running := make(chan struct{})
		subscribe(t, c, d, SubscribeRequest{}, func(Sample) {
			close(running)
			done <- c.Shutdown(context.Background())
		})
		var others sync.WaitGroup
		d.notify(1)
		<-running // the others could end the subscription before it has the sample
		for range 3 {
			others.Go(func() { _ = c.Shutdown(context.Background()) })
		}
		h, _ := d.next()
		d.send(answerTo(h), number(0))
		if err := <-done; err != nil {
			t.Error(err)
		}
		others.Wait()
	})
}

// Shutdown waits for a subscription that is being made and removes it, and for
// one that is being removed.
func TestShutdownWaits(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		s := subscribeAll(t, c, d, 1)[0]
		go func() { _ = s.Unsubscribe(context.Background()) }()
		remove, _ := d.next()
		go func() {
			_, _ = c.Device(plcAddr).Subscribe(context.Background(), SubscribeRequest{Length: 1}, func(Sample) {})
		}()
		add, _ := d.next()
		done := shutdown(t.Context(), c)
		d.send(answerTo(remove), number(0))
		d.send(answerTo(add), append(number(0), number(2)...))
		h, data := d.next()
		if handle, err := adscodec.ParseHandle(data); h.Command != adscodec.CmdDeleteNotification || handle != 2 || err != nil {
			t.Fatal(h.Command, handle, err)
		}
		select {
		case err := <-done:
			t.Fatal("too early:", err)
		default:
		}
		d.send(answerTo(h), number(0))
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

func TestShutdownErrors(t *testing.T) {
	for name, test := range map[string]struct {
		want error
		do   func(t *testing.T, c *Client, d *device) error
	}{
		"refused": {adscodec.CodeInvalidNotifyHandle, func(t *testing.T, c *Client, d *device) error {
			subscribeAll(t, c, d, 2)
			done := shutdown(t.Context(), c)
			for _, code := range []adscodec.ReturnCode{adscodec.CodeInvalidNotifyHandle, 0} {
				h, _ := d.next()
				d.send(answerTo(h), number(uint32(code)))
			}
			return <-done
		}},
		"no answer": {context.DeadlineExceeded, func(t *testing.T, c *Client, d *device) error {
			subscribeAll(t, c, d, 1)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			done := shutdown(ctx, c)
			d.next()
			return <-done
		}},
		"while one is being made": {context.DeadlineExceeded, func(t *testing.T, c *Client, d *device) error {
			go func() {
				_, _ = c.Device(plcAddr).Subscribe(context.Background(), SubscribeRequest{Length: 1}, func(Sample) {})
			}()
			d.next()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			return <-shutdown(ctx, c)
		}},
		"closed while one is being made": {ErrClosed, func(t *testing.T, c *Client, d *device) error {
			go func() {
				_, _ = c.Device(plcAddr).Subscribe(context.Background(), SubscribeRequest{Length: 1}, func(Sample) {})
			}()
			d.next()
			done := shutdown(t.Context(), c)
			_ = c.Close()
			return <-done
		}},
		"one that is being made fails": {ErrOutcomeUnknown, func(t *testing.T, c *Client, d *device) error {
			ctx, cancel := context.WithCancel(t.Context())
			go func() {
				_, _ = c.Device(plcAddr).Subscribe(ctx, SubscribeRequest{Length: 1}, func(Sample) {})
			}()
			d.next()
			done := shutdown(t.Context(), c)
			cancel()
			return <-done
		}},
		"one that is being removed fails": {adscodec.CodeBusy, func(t *testing.T, c *Client, d *device) error {
			s := subscribeAll(t, c, d, 1)[0]
			go func() { _ = s.Unsubscribe(context.Background()) }()
			h, _ := d.next()
			done := shutdown(t.Context(), c)
			d.send(answerTo(h), number(uint32(adscodec.CodeBusy)))
			return <-done
		}},
		"one failed before": {adscodec.CodeBusy, func(t *testing.T, c *Client, d *device) error {
			s := subscribeAll(t, c, d, 1)[0]
			done := make(chan error, 1)
			go func() { done <- s.Unsubscribe(context.Background()) }()
			h, _ := d.next()
			d.send(answerTo(h), number(uint32(adscodec.CodeBusy)))
			<-done
			return errors.Join(c.Shutdown(t.Context()), c.Shutdown(t.Context()))
		}},
		"refused one, that is none": {nil, func(t *testing.T, c *Client, d *device) error {
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = c.Device(plcAddr).Subscribe(context.Background(), SubscribeRequest{Length: 1}, func(Sample) {})
			}()
			h, _ := d.next()
			d.send(answerTo(h), append(number(uint32(adscodec.CodeBusy)), number(0)...))
			<-done
			return c.Shutdown(t.Context())
		}},
		"one is refused and another gets no answer": {adscodec.CodeBusy, func(t *testing.T, c *Client, d *device) error {
			s := subscribeAll(t, c, d, 1)[0]
			go func() { _ = s.Unsubscribe(context.Background()) }()
			h, _ := d.next()
			go func() {
				_, _ = c.Device(plcAddr).Subscribe(context.Background(), SubscribeRequest{Length: 1}, func(Sample) {})
			}()
			d.next()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			done := shutdown(ctx, c)
			d.send(answerTo(h), number(uint32(adscodec.CodeBusy)))
			return <-done
		}},
		"closed before": {ErrClosed, func(t *testing.T, c *Client, d *device) error {
			subscribeAll(t, c, d, 1)
			_ = c.Close()
			return c.Shutdown(t.Context())
		}},
		"lost": {ErrConnectionLost, func(t *testing.T, c *Client, d *device) error {
			subscribeAll(t, c, d, 1)
			_ = d.Close()
			<-c.Disconnected()
			return c.Shutdown(t.Context())
		}},
	} {
		t.Run(name, func(t *testing.T) {
			run(t, nil, func(t *testing.T, c *Client, d *device) {
				if err := test.do(t, c, d); !errors.Is(err, test.want) || (err == nil) != (test.want == nil) {
					t.Errorf("%v, want %v", err, test.want)
				}
				if c.Err() == nil {
					t.Error("the connection is open")
				}
			})
		})
	}
}

// When every request is in use, Shutdown waits for a free one, until its context or
// the connection ends.
func TestShutdownWithoutFreeRequests(t *testing.T) {
	for name, end := range map[string]func(c *Client, cancel func(), free func()) error{
		"one gets free": func(_ *Client, _, free func()) error { free(); return nil },
		"context":       func(_ *Client, cancel, _ func()) error { cancel(); return context.Canceled },
		"connection":    func(c *Client, _, _ func()) error { _ = c.Close(); return ErrClosed },
	} {
		t.Run(name, func(t *testing.T) {
			run(t, []Option{WithLimits(Limits{Requests: 2})}, func(t *testing.T, c *Client, d *device) {
				subscribeAll(t, c, d, 1)
				var reads sync.WaitGroup
				var first ams.Header
				for range 2 {
					reads.Go(func() { _, _ = c.Device(plcAddr).Read(context.Background(), 1, 1, 1) })
					first, _ = d.next()
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := shutdown(ctx, c)
				time.Sleep(time.Second + time.Millisecond) // while it waits
				want := end(c, cancel, func() {
					d.send(answerTo(first), append(number(0), number(0)...))
					h, _ := d.next()
					if h.Command != adscodec.CmdDeleteNotification {
						t.Error(h.Command)
					}
					d.send(answerTo(h), number(0))
				})
				if err := <-done; !errors.Is(err, want) || (err == nil) != (want == nil) {
					t.Errorf("%v, want %v", err, want)
				}
				reads.Wait()
			})
		})
	}
}

// The samples of subscriptions that wait for their turn do not keep the memory that
// the removal of others needs.
func TestShutdownWithoutMemory(t *testing.T) {
	run(t, []Option{WithLimits(Limits{Memory: 1 << 20, FrameData: 1024})}, func(t *testing.T, c *Client, d *device) {
		const idle = 40
		subscribeAll(t, c, d, idle)
		release := make(chan struct{})
		go func() {
			h, _ := d.next()
			d.send(answerTo(h), append(number(0), number(99)...))
		}()
		full, err := c.Device(plcAddr).Subscribe(t.Context(), SubscribeRequest{Length: 2, QueueBytes: 1 << 20, QueueSamples: 1 << 20}, func(Sample) { <-release })
		if err != nil {
			t.Fatal(err)
		}
		full.push(adscodec.Sample{Data: []byte{1, 2}})
		synctest.Wait() // the handler has it
		for range 17000 {
			full.push(adscodec.Sample{Data: []byte{1, 2}})
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		go func() {
			for range idle + 1 {
				h, _ := d.next()
				d.send(answerTo(h), number(0))
			}
		}()
		if err := c.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		close(release)
	})
}

// A sample for which the client has no memory left is counted as lost when the queue has
// nothing to drop for it, and one for a subscription that has ended is not taken at all.
func TestSampleWithoutRoom(t *testing.T) {
	c := &Client{}
	c.cfg.limits.Memory = 64
	s := c.newSubscription(SubscribeRequest{Length: 2, QueueBytes: 1 << 20, QueueSamples: 8}, func(Sample) {})
	c.memory.Store(64) // others have all of it
	s.push(adscodec.Sample{Data: []byte{1, 2}})
	if s.lost != 1 || len(s.queue) != 0 || c.Stats().SamplesLost != 1 {
		t.Errorf("%d lost, %d in the queue", s.lost, len(s.queue))
	}
	c.memory.Store(0)
	s.end(ErrClosed)
	s.push(adscodec.Sample{Data: []byte{1, 2}})
	if s.lost != 1 || len(s.queue) != 0 || c.memory.Load() != 0 {
		t.Errorf("after its end: %d lost, %d in the queue, %d bytes", s.lost, len(s.queue), c.memory.Load())
	}
}

// slowEnd is a connection that takes long to close the first time, as crypto/tls does
// with a peer that reads nothing, and as a serial line can.
type slowEnd struct {
	net.Conn
	closed *atomic.Bool
}

func (c slowEnd) Close() error {
	if c.closed.Swap(true) {
		return net.ErrClosed
	}
	time.Sleep(5 * time.Second)
	return c.Conn.Close()
}

// A connection that takes longer to close than the context has goes on by itself, and
// the error says so.
func TestShutdownWithASlowConnection(t *testing.T) {
	for _, within := range []time.Duration{0, 300 * time.Millisecond, 10 * time.Second} {
		for _, session := range []bool{false, true} {
			t.Run(fmt.Sprint(within, " session ", session), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					near, far := net.Pipe()
					go answerAll(far, silence)
					dial := WithDialer(func(context.Context, string, string) (net.Conn, error) { return slowEnd{near, new(atomic.Bool)}, nil })
					var c interface {
						Shutdown(context.Context) error
						Done() <-chan struct{}
					}
					var err error
					if session {
						c, err = DialSession(t.Context(), "192.0.2.10", Reconnect{MinWait: time.Hour, MaxWait: time.Hour}, dial, WithLocalAddr(localAddr))
					} else {
						c, err = Dial(t.Context(), "192.0.2.10", dial, WithLocalAddr(localAddr))
					}
					if err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithTimeout(t.Context(), within)
					defer cancel()
					start := time.Now()
					err = c.Shutdown(ctx)
					took := time.Since(start)
					if within > 5*time.Second {
						if err != nil || took != 5*time.Second {
							t.Errorf("%v after %v", err, took)
						}
					} else if !errors.Is(err, transport.ErrClosing) || !errors.Is(err, context.DeadlineExceeded) || took > within+500*time.Millisecond {
						t.Errorf("%v after %v", err, took)
					}
					<-c.Done()
					// Again, when that is over: nothing is closing.
					time.Sleep(5 * time.Second)
					if err := c.Shutdown(t.Context()); errors.Is(err, transport.ErrClosing) || errors.Is(err, context.DeadlineExceeded) {
						t.Error("again:", err)
					}
				})
			})
		}
	}
}

// A Shutdown says it too when a Close was there before it.
func TestShutdownAfterASlowClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		near, far := net.Pipe()
		go answerAll(far, silence)
		c, err := Dial(t.Context(), "192.0.2.10", WithLocalAddr(localAddr),
			WithDialer(func(context.Context, string, string) (net.Conn, error) { return slowEnd{near, new(atomic.Bool)}, nil }))
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = c.Close() }()
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := c.Shutdown(ctx); !errors.Is(err, transport.ErrClosing) || !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
		<-c.Done()
	})
}

// lingers is a connection that ends at once when it is closed, while the first Close
// takes five seconds to return and the ones after it no time, as with crypto/tls.
type lingers struct {
	net.Conn
	closed *atomic.Bool
}

func (c lingers) Close() error {
	if c.closed.Swap(true) {
		return net.ErrClosed
	}
	_ = c.Conn.Close()
	time.Sleep(5 * time.Second)
	return nil
}

// Close and Shutdown return when the connection has been closed, whoever closes it: Close
// waits for that, and Shutdown until its context ends.
func TestEveryEndWaitsForTheConnection(t *testing.T) {
	const long, short = time.Minute, time.Second
	shutdown := func(within time.Duration) func(*Client) error {
		return func(c *Client) error {
			ctx, cancel := context.WithTimeout(context.Background(), within)
			defer cancel()
			return c.Shutdown(ctx)
		}
	}
	for _, tt := range []struct {
		name          string
		first, second func(*Client) error
		took          time.Duration // of the second
		want          error
	}{
		{"Close and Close", (*Client).Close, (*Client).Close, 5 * time.Second, nil},
		{"Close and Shutdown", (*Client).Close, shutdown(long), 5 * time.Second, nil},
		{"Close and a short Shutdown", (*Client).Close, shutdown(short), short + 200*time.Millisecond, transport.ErrClosing},
		{"Shutdown and Close", shutdown(long), (*Client).Close, 5 * time.Second, nil},
		{"Shutdown and Shutdown", shutdown(long), shutdown(long), 5 * time.Second, nil},
		{"a short Shutdown and Shutdown", shutdown(short), shutdown(long), 5 * time.Second, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				near, far := net.Pipe()
				go answerAll(far, silence)
				c, err := Dial(t.Context(), "192.0.2.10", WithLocalAddr(localAddr),
					WithDialer(func(context.Context, string, string) (net.Conn, error) { return lingers{near, new(atomic.Bool)}, nil }))
				if err != nil {
					t.Fatal(err)
				}
				go func() { _ = tt.first(c) }()
				synctest.Wait()
				start := time.Now()
				if err := tt.second(c); !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) || time.Since(start) != tt.took {
					t.Errorf("%v after %v, want %v after %v", err, time.Since(start), tt.want, tt.took)
				}
				<-c.Done()
				if took := time.Since(start); took != 5*time.Second {
					t.Error("Done after", took)
				}
			})
		})
	}
}

// waits is a connection that closes in the time that a context leaves it.
type waits struct{ net.Conn }

func (c waits) CloseContext(ctx context.Context) error {
	_ = c.Close()
	<-ctx.Done()
	return nil
}

// The Shutdown that ends the connection closes it with its own context, also when there is
// another one with more time.
func TestShutdownClosesWithNoOtherContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		near, far := net.Pipe()
		go answerAll(far, silence)
		c, err := Dial(t.Context(), "192.0.2.10", WithLocalAddr(localAddr),
			WithDialer(func(context.Context, string, string) (net.Conn, error) { return waits{near}, nil }))
		if err != nil {
			t.Fatal(err)
		}
		var all sync.WaitGroup
		start := time.Now()
		for _, within := range []time.Duration{time.Minute, time.Second, time.Hour} {
			all.Go(func() {
				ctx, cancel := context.WithTimeout(context.Background(), within)
				defer cancel()
				if _ = c.Shutdown(ctx); time.Since(start) > within {
					t.Errorf("Shutdown with %v took %v", within, time.Since(start))
				}
			})
		}
		all.Wait()
		<-c.Done()
	})
}
