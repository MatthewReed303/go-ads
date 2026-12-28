// SPDX-License-Identifier: MIT

package server_test

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

var played = ams.Addr{NetID: routerID, Port: 851}

// vouching is a listener that says which NetID is at the other end, as that of a transport
// without IP addresses does.
type vouching struct {
	*pipe.Listener
	id ams.NetID
}

type vouched struct {
	net.Conn
	id ams.NetID
}

func (v vouched) PeerNetID() ams.NetID { return v.id }

func (l vouching) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return vouched{c, l.id}, nil
}

// A connection that says who is there is taken for the NetIDs of WithPeer only, and a TCP
// connection never for that.
func TestPeers(t *testing.T) {
	cert := testcert.New(t, nil, bubble)
	tls := server.WithTLS(secure.Server{Certificate: cert.Certificate, NetID: played.NetID, Peers: []secure.Peer{{NetID: clientID, Fingerprints: []secure.Fingerprint{cert.Fingerprint()}}}})
	from := server.WithRoute(clientID, netip.MustParseAddr("192.0.2.20"))
	for name, x := range map[string]struct {
		opts   []server.Option
		tcp    bool
		as     ams.Addr
		reason string // of the refusal, or empty
	}{
		"permitted":                {[]server.Option{server.WithPeer(clientID)}, false, source, ""},
		"any client":               {[]server.Option{server.InsecureAllowAnyClient()}, false, source, ""},
		"another NetID in a frame": {[]server.Option{server.WithPeer(clientID), server.WithPeer(otherID)}, false, other, "AMS NetID " + otherID.String() + " on the connection of " + clientID.String()},
		"another peer":             {[]server.Option{server.WithPeer(otherID)}, false, source, "no permission for this peer"},
		"a route":                  {[]server.Option{from}, false, source, "no permission for this peer"},
		"Secure ADS":               {[]server.Option{from, server.WithPeer(clientID), tls}, false, source, "not with Secure ADS"},
		"over TCP":                 {[]server.Option{server.WithPeer(clientID)}, true, source, "no route for this address"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var events []server.Event // of one goroutine, and read after the server has ended
				s, err := server.New(played, append(x.opts, server.WithEvents(func(e server.Event) { events = append(events, e) }))...)
				if err != nil {
					t.Fatal(err)
				}
				ln := pipe.Listen("192.0.2.10:48898")
				served := make(chan error, 1)
				go func() {
					if x.tcp {
						served <- s.Serve(ln)
					} else {
						served <- s.Serve(vouching{ln, clientID})
					}
				}()
				c, err := client.Dial(t.Context(), "192.0.2.10", client.WithLocalAddr(x.as), client.WithDialer(ln.Dialer("192.0.2.20:50000")))
				if err != nil {
					t.Fatal(err)
				}
				if _, err = c.Device(played).State(t.Context()); (err == nil) != (x.reason == "") {
					t.Error(err)
				}
				_ = c.Close()
				_ = s.Close()
				if err := <-served; !errors.Is(err, server.ErrClosed) {
					t.Error(err)
				}
				<-s.Done()
				found := false
				for _, e := range events {
					found = found || e.Reason == x.reason && x.reason != ""
					if !x.tcp && e.Kind != server.ConnectionClosed && (e.Source.NetID != clientID || e.Remote.IsValid()) {
						t.Errorf("who it was: %+v", e)
					}
				}
				if found != (x.reason != "") {
					t.Error(events)
				}
			})
		})
	}
}

// ending closes the server when a connection of its listener is closed.
type ending struct {
	net.Listener
	end func()
}

type endingConn struct {
	net.Conn
	end func()
}

func (l ending) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return endingConn{c, l.end}, nil
}

func (c endingConn) Close() error {
	defer c.end()
	return c.Conn.Close()
}

// Who sees that a connection was refused, and then ends the server, still gets the event.
func TestRefusedBeforeTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var events []server.Event // read after the server has ended
		s, err := server.New(played, server.WithEvents(func(e server.Event) { events = append(events, e) }))
		if err != nil {
			t.Fatal(err)
		}
		ln := pipe.Listen("192.0.2.10:48898")
		served := make(chan error, 1)
		go func() {
			served <- s.Serve(ending{ln, func() {
				_ = s.Close()
				<-s.Done()
			}})
		}()
		if _, err = ln.Dialer("192.0.2.20:50000")(t.Context(), "", ""); err != nil {
			t.Fatal(err)
		}
		if err := <-served; !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
		if len(events) != 1 || events[0].Kind != server.ConnectionRefused || events[0].Reason != "no route for this address" || s.Stats().Refused != 1 {
			t.Errorf("%+v", events)
		}
	})
}

// Such a client may use a device on another machine by the rules, but not by one that asks
// for Secure ADS.
func TestPeerForwarded(t *testing.T) {
	r := rule(server.Full)
	r.SecureOnly = true
	scripted(t, []server.Option{server.WithPeer(clientID)}, server.Forwarding{Rules: []server.ForwardRule{r}}, func(t *testing.T, g gateway, _ chan rawProgram) {
		ln := pipe.Listen("192.0.2.10:1")
		served := make(chan error, 1)
		go func() { served <- g.Serve(vouching{ln, clientID}) }()
		c, err := ln.Dialer("192.0.2.20:50000")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		a := play(t, c)
		a.send(to(4, 1, source), nil)
		if f := a.next(); codeOf(t, f) != 0x723 {
			t.Errorf("%+v", f)
		}
		_ = g.Close()
		<-served
	})
}

type short struct{ vouched }

func (short) MaxData() int { return 223 }

type shortListener struct{ vouching }

func (l shortListener) Accept() (net.Conn, error) {
	c, err := l.vouching.Accept()
	if err != nil {
		return nil, err
	}
	return short{c.(vouched)}, nil
}

// A connection with short frames has the whole device, as long as each answer fits.
func TestShortFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := server.New(played, server.WithPeer(clientID))
		works(t, "server", err)
		names := make([]string, 50)
		want := make([]int16, len(names))
		for i := range names {
			names[i], want[i] = fmt.Sprintf("Main.x%d", i), int16(i)
			works(t, "symbol", s.AddSymbol(server.Symbol{Name: names[i], Type: "INT", Data: []byte{byte(i), 0}}))
		}
		works(t, "symbol", s.AddSymbol(server.Symbol{Name: "Main.long", Type: "ARRAY [0..299] OF BYTE", Size: 300}))
		ln := pipe.Listen("192.0.2.10:48898")
		served := make(chan error, 1)
		go func() { served <- s.Serve(shortListener{vouching{ln, clientID}}) }()
		c, err := client.Dial(t.Context(), "192.0.2.10", client.WithLocalAddr(source), client.WithDialer(ln.Dialer("192.0.2.20:50000")))
		works(t, "dial", err)
		d := c.Device(played)
		_, err = d.Symbols(t.Context())
		code(t, "the whole table", err, adscodec.CodeInvalidSize)
		_, err = d.ReadByName(t.Context(), "Main.long", 300)
		code(t, "a long value", err, adscodec.CodeInvalidSize)
		at, err := d.Symbol(t.Context(), "Main.long")
		works(t, "a symbol", err)
		_, err = d.Subscribe(t.Context(), client.SubscribeRequest{Group: server.SymbolGroup, Offset: at.Offset, Length: 300}, func(client.Sample) {})
		code(t, "long samples", err, adscodec.CodeInvalidSize)
		_ = c.Close()

		c, err = client.Dial(t.Context(), "192.0.2.10", client.WithLocalAddr(source), client.WithDialer(ln.Dialer("192.0.2.20:50001")), client.WithLimits(client.Limits{FrameData: 223}))
		works(t, "dial", err)
		if got, err := client.ReadMany[int16](t.Context(), c.Device(played), names); err != nil || !slices.Equal(got, want) {
			t.Error(got, err)
		}
		_ = c.Close()
		_ = s.Close()
		<-served
		<-s.Done()
	})
}
