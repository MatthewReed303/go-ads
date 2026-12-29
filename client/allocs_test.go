// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// requestAllocs is what one request with its answer allocated when nothing observed the
// client: no logger, no recorder. It was measured with go1.27.5 on darwin/arm64, with and
// without the race detector, and it was the same before the counters of how requests end
// and the histogram of [Stats] were added: they allocate nothing. The device of the test
// allocates nothing either. Another Go version can change the number; measure again then,
// and do not raise it for a change of the request path without knowing why.
const requestAllocs = 19

// answerStates answers every request on conn as a device that runs, and allocates nothing
// for it.
func answerStates(conn net.Conn) {
	frame := make([]byte, 6+ams.HeaderLen+8)
	for {
		if _, err := io.ReadFull(conn, frame[:6+ams.HeaderLen]); err != nil {
			return
		}
		h, _ := ams.ParseHeader(frame[6:])
		h.Target, h.Source = h.Source, h.Target
		h.StateFlags |= adscodec.FlagResponse
		h.Length = 8
		binary.LittleEndian.PutUint32(frame[2:], ams.HeaderLen+8)
		h.Append(frame[6:6])
		clear(frame[6+ams.HeaderLen:])
		frame[6+ams.HeaderLen+4] = byte(adscodec.StateRun)
		if _, err := conn.Write(frame); err != nil {
			return
		}
	}
}

// With nothing configured that observes the client, a request allocates no more than it
// did when the limit was measured.
func TestRequestAllocations(t *testing.T) {
	near, far := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		answerStates(far)
	}()
	c, err := Dial(t.Context(), "192.0.2.10", WithLocalAddr(localAddr), WithDialer(func(context.Context, string, string) (net.Conn, error) { return near, nil }))
	if err != nil {
		t.Fatal(err)
	}
	d := c.Device(plcAddr)
	ctx := t.Context()
	got := testing.AllocsPerRun(200, func() {
		if s, err := d.State(ctx); err != nil || s.ADS != adscodec.StateRun {
			t.Fatal(s, err)
		}
	})
	if got > requestAllocs {
		t.Errorf("a request allocates %v times, and the limit is %d", got, requestAllocs)
	}
	_ = c.Close()
	<-c.Done()
	<-done
	if s := c.Stats(); s.Requests != 201 || s.AnswerTime.Count != 201 {
		t.Errorf("%+v", s)
	}
}
