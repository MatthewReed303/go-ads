// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/server"
)

// side is the network side, which a server and a router both have.
type side interface {
	ListenAndServe(address string) error
	Serve(ln net.Listener) error
	Close() error
	Shutdown(ctx context.Context) error
	Done() <-chan struct{}
	Wait(ctx context.Context) error
	Stats() server.Stats
	Clients() []server.ClientInfo
	ReleaseClient(connID uint64, client ams.Addr) bool
}

// A server and a router have the same methods for the network, each its own.
func TestNetworkSideOfBoth(t *testing.T) {
	device := ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	client := ams.Addr{NetID: ams.NetID{127, 0, 0, 1, 1, 1}, Port: 33000}
	route := server.WithRoute(client.NetID, netip.MustParseAddr("127.0.0.1"))
	kinds := map[string]func() (side, error){
		"server": func() (side, error) { return server.New(device, route) },
		"router": func() (side, error) { return server.NewRouter(route) },
	}
	for name, start := range kinds {
		for _, end := range []string{"close", "shutdown"} {
			t.Run(name+" "+end, func(t *testing.T) {
				s, err := start()
				if err != nil {
					t.Fatal(err)
				}
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				served := running(func() error { return s.Serve(ln) })
				listened := running(func() error { return s.ListenAndServe("127.0.0.1:0") })
				conn, err := net.Dial("tcp", ln.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				for end := time.Now().Add(30 * time.Second); s.Stats().Accepted != 1; time.Sleep(time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("the connection is not counted")
					}
				}
				if got := s.Clients(); len(got) != 0 {
					t.Error(got)
				}
				if s.ReleaseClient(1, client) {
					t.Error("released what nobody holds")
				}
				select {
				case <-s.Done():
					t.Fatal("done while it serves")
				default:
				}
				if end == "close" {
					err = s.Close()
				} else {
					err = s.Shutdown(t.Context())
				}
				if err != nil {
					t.Error(err)
				}
				for _, ended := range []<-chan error{served, listened} {
					if err := <-ended; !errors.Is(err, server.ErrClosed) {
						t.Error(err)
					}
				}
				if err := s.Wait(t.Context()); err != nil {
					t.Error(err)
				}
				<-s.Done()
			})
		}
	}
}

// running runs fn and returns where its error comes.
func running(fn func() error) <-chan error {
	c := make(chan error, 1)
	go func() { c <- fn() }()
	return c
}
