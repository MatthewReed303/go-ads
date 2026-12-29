// SPDX-License-Identifier: MIT

package server_test

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/server"
)

// requestAllocs is what the server allocated for one request and its answer when nothing
// observed it. It was measured with go1.27.5 on darwin/arm64: 5 without the race detector
// and 6 with it, which is how the tests run. The server of before the options WithEvents
// with causes, WithLogger and WithAuthorizer were added allocated 5 in the same test.
// Another Go version can change the number; measure again then, and do not raise it for a
// change of the request path without knowing why.
const requestAllocs = 6

// With no events, no logger and no authorizer, a request allocates no more in the server
// than it did when the limit was measured.
func TestRequestAllocations(t *testing.T) {
	device := ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	source := ams.Addr{NetID: ams.NetID{127, 0, 0, 1, 1, 1}, Port: 33000}
	s, err := server.New(device, server.WithRoute(source.NetID, netip.MustParseAddr("127.0.0.1")))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	request := make([]byte, 6, 6+ams.HeaderLen)
	binary.LittleEndian.PutUint32(request[2:], ams.HeaderLen)
	request = ams.Header{Target: device, Source: source, Command: adscodec.CmdReadState, StateFlags: adscodec.FlagCommand, InvokeID: 1}.Append(request)
	answer := make([]byte, 6+ams.HeaderLen+8)
	got := testing.AllocsPerRun(200, func() {
		if _, err := conn.Write(request); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(conn, answer); err != nil {
			t.Fatal(err)
		}
	})
	if h, err := ams.ParseHeader(answer[6:]); err != nil || h.ErrorCode != 0 || h.Command != adscodec.CmdReadState || binary.LittleEndian.Uint32(answer[6+ams.HeaderLen:]) != 0 {
		t.Errorf("%+v, %v, % x", h, err, answer)
	}
	if got > requestAllocs {
		t.Errorf("a request allocates %v times, and the limit is %d", got, requestAllocs)
	}
	_ = conn.Close()
	_ = s.Close()
	if err := <-served; !errors.Is(err, server.ErrClosed) {
		t.Error(err)
	}
	<-s.Done()
}
