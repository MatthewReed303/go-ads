// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/handshake"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
)

// first calls back when there is something to read.
type first struct {
	net.Conn
	once sync.Once
	fn   func()
}

func (f *first) Read(p []byte) (int, error) {
	n, err := f.Conn.Read(p)
	f.once.Do(f.fn)
	return n, err
}

// A server that is closed between the end of a handshake and the start of the
// connection closes it.
func TestClosedAfterHandshake(t *testing.T) {
	ours, theirs := testcert.New(t, nil), testcert.New(t, nil)
	id := ams.NetID{192, 0, 2, 2, 1, 1}
	s := newTest(t, InsecureAllowAnyClient(), WithTLS(secure.Server{Certificate: ours.Certificate, NetID: ams.NetID{192, 0, 2, 1, 1, 1},
		Peers: []secure.Peer{{NetID: id, Fingerprints: []secure.Fingerprint{theirs.Fingerprint()}}}}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	c, err := handshake.NewClient(secure.Client{Certificate: theirs.Certificate, Fingerprints: []secure.Fingerprint{ours.Fingerprint()}}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	nc, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	// The server handles this connection from here on, and cannot use it before the
	// lock is free.
	conn, _, err := c.Connect(context.Background(), &first{Conn: nc, fn: s.mu.Lock}, 10*time.Second, id)
	if err != nil {
		t.Fatal(err)
	}
	s.closed = true
	s.mu.Unlock()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if n, err := conn.Read(make([]byte, 1)); err == nil {
		t.Errorf("read %d bytes", n)
	}
	s.cancel()
	_ = ln.Close()
	<-served
	if st := s.Stats(); st.Refused != 1 || st.Accepted != 0 {
		t.Errorf("%+v", st)
	}
}
