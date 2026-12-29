// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

// Unsubscribe can come between the answer to a new subscription and the moment it
// is known. Then the subscription is removed, also when the device refuses that.
func TestUnsubscribeInBetween(t *testing.T) {
	for _, gone := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			router, err := server.NewRouter(server.WithRoute(ams.NetID{192, 0, 2, 20, 1, 1}, netip.MustParseAddr("192.0.2.20")))
			if err != nil {
				t.Fatal(err)
			}
			plc, err := server.New(plcAddr)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(plc.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT"}), router.Add(plc)); err != nil {
				t.Fatal(err)
			}
			ln := pipe.Listen("192.0.2.10:48898")
			go func() { _ = router.Serve(ln) }()
			s, err := DialSession(t.Context(), "192.0.2.10", Reconnect{}, WithDialer(ln.Dialer("192.0.2.20:50000")))
			if err != nil {
				t.Fatal(err)
			}
			u := &SessionSubscription{s: s, addr: plcAddr, name: "Main.x", handler: func(Update) {}, ctx: context.Background(), closed: !gone}
			in, err := u.again()
			c, _ := s.Client()
			if gone {
				if err != nil {
					t.Fatal(err)
				}
				if err := router.Remove(plcAddr); err != nil {
					t.Fatal(err)
				}
				in.release()
			} else if !errors.Is(err, ErrClosed) {
				t.Error(err)
			}
			if st := c.Stats(); st.Subscriptions != 0 || st.Handles != 0 {
				t.Errorf("%+v", st)
			}
			_ = s.Close()
			<-s.Done()
			_ = router.Close()
			<-router.Done()
		})
	}
}

// A request can hold memory before the connection knows of it, and outlive the
// connection. The statistics of the session do not keep that, and they have how the
// request ended.
func TestSessionStatsAfterRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var peers []net.Conn
		s, err := DialSession(t.Context(), "192.0.2.10", Reconnect{}, WithDialer(func(context.Context, string, string) (net.Conn, error) {
			a, b := pipe.Conns("192.0.2.20:50000", "192.0.2.10:48898")
			peers = append(peers, b)
			return a, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		c, err := s.Client()
		if err != nil {
			t.Fatal(err)
		}
		preparing, goOn, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			_, err := c.request(t.Context(), plcAddr, adscodec.CmdWrite, payload{1000, func(b []byte) ([]byte, error) {
				close(preparing)
				<-goOn
				return append(b, make([]byte, 1000)...), nil
			}}, 0, nil)
			ended <- err
		}()
		<-preparing
		if n := s.Stats().Total.Memory; n < 1000 {
			t.Errorf("%d bytes in use", n)
		}
		_ = peers[0].Close()
		<-c.Done()
		time.Sleep(5 * time.Second) // the next connection is there
		if c.Stats().Memory < 1000 {
			t.Error("the request has no memory any more")
		}
		if st := s.Stats(); st.Connections != 2 || st.Total != (Stats{}) {
			t.Errorf("after the connection: %+v", st)
		}
		close(goOn)
		if err := <-ended; !errors.Is(err, ErrNotSent) || !errors.Is(err, ErrConnectionLost) {
			t.Error(err)
		}
		_ = s.Close()
		<-s.Done()
		// The request ended after its connection, and the session has how it ended.
		if st := s.Stats(); st.Total != (Stats{ConnectionLost: 1}) || c.Stats().Memory != 0 || c.Stats().ConnectionLost != 1 {
			t.Errorf("at the end: %+v, %+v", st, c.Stats())
		}
	})
}
