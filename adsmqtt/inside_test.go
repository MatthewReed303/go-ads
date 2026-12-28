// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/otfabric/go-ads/ams"
)

func testStation() *station {
	return &station{cfg: Config{Network: "Line1", NetID: ams.NetID{1}, Limits: Limits{FrameData: 100, Queue: 100}, Events: func(Event) {}}, done: make(chan struct{})}
}

// A frame that comes when the connection has just ended is forgotten, and not counted.
func TestPutAfterEnd(t *testing.T) {
	s := testStation()
	ends := 0
	c := newConn(s, ams.NetID{2}, func() { ends++ })
	if !c.put(make([]byte, 40)) || s.queued.Load() != 40 {
		t.Error(s.queued.Load())
	}
	c.gone()
	c.gone()
	if !c.put(make([]byte, 40)) || s.queued.Load() != 0 || ends != 1 {
		t.Error(s.queued.Load(), ends)
	}
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Error(err)
	}
}

// A frame whose time is over is not given to the broker any more.
func TestWriteTooLate(t *testing.T) {
	s := testStation() // it has no connection: to publish would be a panic
	c := newConn(s, ams.NetID{2}, func() {})
	if err := c.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	h := ams.Header{Source: ams.Addr{NetID: s.cfg.NetID}, Target: ams.Addr{NetID: ams.NetID{2}}}
	if _, err := c.Write(tcpFrame(h.Append(nil))); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
}

// Connections that ended before the server took them fill the queue of new ones.
func TestNotAccepted(t *testing.T) {
	s := testStation()
	s.cfg.Limits.Peers = 1
	l := &listener{s: s, accept: make(chan *conn, 1), conns: map[ams.NetID]*conn{}}
	h := ams.Header{Source: ams.Addr{NetID: ams.NetID{2}}}
	l.frame(h, make([]byte, 38))
	l.conns[h.Source.NetID].gone()
	l.frame(h, make([]byte, 38))
	if len(l.conns) != 0 || s.dropped.Load() != 1 {
		t.Error(len(l.conns), s.dropped.Load())
	}
}

func TestNetIDOf(t *testing.T) {
	s := testStation()
	for topic, ok := range map[string]bool{
		"Line1/1.2.3.4.1.1/info": true, "Line2/1.2.3.4.1.1/info": false, "Line1/1.2.3.4.1.1/ams": false, "Line1/x/info": false,
	} {
		if id, got := s.netIDOf(topic, topicInfo); got != ok || ok && id != (ams.NetID{1, 2, 3, 4, 1, 1}) {
			t.Error(topic, id, got)
		}
	}
}

func TestMessageFor(t *testing.T) {
	if _, _, err := testStation().messageFor(make([]byte, 10)); err == nil {
		t.Error("a frame without a header")
	}
}
