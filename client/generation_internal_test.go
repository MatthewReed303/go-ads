// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

// What is released while the device restarts is released: that is no error.
func TestReleaseDuringRestart(t *testing.T) {
	for name, release := range map[string]func(ctx context.Context, d *Device) error{
		"handle": func(ctx context.Context, d *Device) error { d.c.takeHandles(1); return testHandle(d, 7).Close(ctx) },
		"handles": func(ctx context.Context, d *Device) error {
			d.c.takeHandles(2)
			results, err := d.SumClose(ctx, []*Handle{testHandle(d, 7), nil, testHandle(d, 8)})
			if len(results) != 3 {
				return errors.New("results missing")
			}
			return err
		},
		"file": func(ctx context.Context, d *Device) error { return (&Files{d: d}).close(ctx, 7) },
		"subscription": func(ctx context.Context, d *Device) error {
			return (&Subscription{c: d.c, key: subKey{d.addr, 7}, of: generation{d.c, d.addr.NetID, 0}}).delete(ctx)
		},
	} {
		run(t, nil, func(t *testing.T, c *Client, d *device) {
			done := make(chan error, 1)
			go func() { done <- release(t.Context(), c.Device(plcAddr)) }()
			h, _ := d.next()
			c.restarted(plcAddr.NetID)
			if err := <-done; err != nil {
				t.Errorf("%s: %v", name, err)
			}
			d.send(answerTo(h), ok()) // late
			if n := c.Stats().Handles; n != 0 {
				t.Errorf("%s: %d handles", name, n)
			}
		})
	}
}

// The restart comes between the check of a handle and its request.
func TestRequestOfEarlierGeneration(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		dev := c.Device(plcAddr)
		ctx, g := dev.hold(t.Context())
		if again, same := dev.hold(ctx); again != ctx || same != g {
			t.Error("an operation in an operation has another generation")
		}
		c.restarted(plcAddr.NetID)
		_, err := dev.Read(ctx, 1, 2, 4)
		want(t, err, ErrRestarted, ErrNotSent)
		// A file that was being opened is not open.
		opened := make(chan error, 1)
		go func() {
			_, err := (&Files{d: dev}).open(t.Context(), "a", adscodec.FileModeRead)
			opened <- err
		}()
		d.next()
		c.restarted(plcAddr.NetID)
		err = <-opened
		want(t, err, ErrRestarted, ErrOutcomeUnknown)
		wantNot(t, err, ErrFileOpen)
		if results, err := dev.SumReadHandles(t.Context(), nil); err != nil || len(results) != 0 {
			t.Error(results, err)
		}
	})
}

func TestLookEnds(t *testing.T) {
	s := &Session{}
	s.startsOf(plcAddr.NetID).busy <- struct{}{} // somebody else looks
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := s.look(ctx, nil, plcAddr.NetID)
	want(t, err, ErrNotSent, context.Canceled)
}

// A session that ends during the first look has no watch.
func TestWatchRestartsAtTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, err := server.New(ams.Addr{NetID: plcAddr.NetID, Port: adscodec.PortSystemService}, server.InsecureAllowAnyClient())
		if err != nil {
			t.Fatal(err)
		}
		ln := pipe.Listen("192.0.2.10:48898")
		go func() { _ = service.Serve(ln) }()
		s, err := DialSession(t.Context(), "192.0.2.10", Reconnect{}, WithDialer(ln.Dialer("192.0.2.20:50000")))
		if err != nil {
			t.Fatal(err)
		}
		if err := service.HandleRead(adscodec.GroupSystemState, func(context.Context, server.Request) ([]byte, error) {
			s.end()
			return adscodec.SystemState{RestartIndex: 1}.Append(nil), nil
		}); err != nil {
			t.Fatal(err)
		}
		_, err = s.WatchRestarts(t.Context(), plcAddr.NetID, 0, nil)
		want(t, err, ErrClosed, ErrNotSent)
		_ = s.Close()
		<-s.Done()
		_ = service.Close()
		<-service.Done()
	})
}
