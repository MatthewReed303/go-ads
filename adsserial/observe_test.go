// SPDX-License-Identifier: MIT

package adsserial

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/capture"
	"github.com/otfabric/go-ads/client"
)

// The counters and the two records of a connection say what the line did.
func TestLogAndMetrics(t *testing.T) {
	var log bytes.Buffer // written in the bubble, one record after the other
	m := new(Counters)
	cfg := Config{Repeats: 1, Counters: m, Logger: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))}
	short := []byte{0, 0, 1, 0, 0, 0, 'x'}
	play(t, cfg, func(p raw) {
		p.sends(data(200, "a secret value")...)
		p.wants(ack(200))
		p.arrives("a secret value")
		p.sends(data(200, "a secret value")...) // again
		p.wants(ack(200))
		p.sends(data(202, "one is missing")...)
		p.sends(frame{cookie: cookieData, to: 5, number: 201}.append(nil)...) // for somebody else
		p.wants()
		p.sends(frame{cookie: cookieReset}.append(nil)...)

		_, err := p.c.Write(short)
		works(t, "write", err)
		p.wants(frame{cookie: cookieData, number: 0, data: []byte("x")})
		p.sends(ack(0).append(nil)...)
		_, err = p.c.Write(short)
		works(t, "write", err)
		p.wants(frame{cookie: cookieData, number: 1, data: []byte("x")})
		time.Sleep(time.Second)
		p.wants(frame{cookie: cookieData, number: 1, data: []byte("x")})
		time.Sleep(time.Second)
		p.wants(frame{cookie: cookieReset})
		synctest.Wait()
		want := Stats{Connections: 1, Lost: 1, Sent: 1, Repeats: 1, Unconfirmed: 1, Received: 1, Duplicates: 1, Discarded: 2, Resets: 1}
		if got := m.Stats(); got != want {
			t.Errorf("%+v, want %+v", got, want)
		}
	})
	play(t, cfg, func(raw) {})
	synctest.Test(t, func(t *testing.T) { // a port that fails
		here, _ := newLine().side(0)(t.Context())
		cfg, _ := cfg.prepare()
		c := open(&broken{here, 0}, cfg, clientID, &numbers{})
		synctest.Wait()
		_ = c.Close()
	})
	want := `level=INFO msg="ads over a serial line: opened"
level=WARN msg="ads over a serial line: closed" cause="no acknowledgement"
level=INFO msg="ads over a serial line: opened"
level=INFO msg="ads over a serial line: closed" cause=closed
level=INFO msg="ads over a serial line: opened"
level=WARN msg="ads over a serial line: closed" cause=line
`
	if log.String() != want {
		t.Errorf("the log is\n%s", log.String())
	}
	if strings.Contains(log.String(), "secret") {
		t.Error("the log has data")
	}
	if got := m.Stats(); got.Connections != 3 || got.Lost != 2 {
		t.Errorf("%+v", got)
	}
	if (*Counters)(nil).Stats() != (Stats{}) {
		t.Error("no Counters has counted")
	}
}

// A frame that the client or the server gives that is too long ends the connection, and the
// log says which kind of end it was.
func TestLogOfAFrameTooLong(t *testing.T) {
	var log bytes.Buffer
	play(t, Config{Logger: slog.New(slog.NewTextHandler(&log, nil))}, func(p raw) {
		_, _ = p.c.Write(append([]byte{0, 0, 0, 1, 0, 0}, make([]byte, 256)...))
		synctest.Wait()
	})
	if !strings.Contains(log.String(), `cause="frame too long"`) {
		t.Error(log.String())
	}
}

// stuck is a log handler that does not return until it is released.
type stuck struct {
	slog.Handler
	entered, release chan struct{}
}

func (stuck) Enabled(context.Context, slog.Level) bool { return true }

func (h stuck) Handle(context.Context, slog.Record) error {
	h.entered <- struct{}{}
	<-h.release
	return nil
}

// A logger that does not return keeps neither the connection nor its Close: the records
// are written on a goroutine of their own.
func TestCloseWithLoggerThatDoesNotReturn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := stuck{slog.DiscardHandler, make(chan struct{}, 2), make(chan struct{})}
		m := new(Counters)
		cfg, err := Config{Counters: m, Logger: slog.New(h)}.prepare()
		works(t, "config", err)
		l := newLine()
		here, _ := l.side(0)(t.Context())
		there, _ := l.side(1)(t.Context())
		c := open(here, cfg, clientID, &numbers{})
		p := raw{there, t, c}
		p.wants(frame{cookie: cookieReset, to: cfg.Peer, from: cfg.Address})
		<-h.entered // the record of the opening
		p.sends(data(200, "a value")...)
		p.wants(ack(200))
		p.arrives("a value")
		works(t, "close", c.Close())
		if _, err := c.Write([]byte{0, 0, 1, 0, 0, 0, 'x'}); err == nil {
			t.Error("a closed connection can be written")
		}
		if st := m.Stats(); st.Connections != 1 || st.Received != 1 {
			t.Errorf("%+v", st)
		}
		close(h.release)
		<-h.entered // the record of the end comes when the logger is free
	})
}

// A recorder has the requests and the answers of a client on a serial line.
func TestRecorder(t *testing.T) {
	run(t, Config{Address: 1, Peer: 2}, func(t *testing.T, b *bench) {
		r := capture.NewRecorder(0)
		c, err := Dial(t.Context(), b.side(1), Config{Address: 2, Peer: 1}, local, client.WithRecorder(r))
		works(t, "dial", err)
		device := ams.Addr{NetID: deviceID, Port: 851}
		if v, err := client.Read[int16](t.Context(), c.Device(device), "Main.x"); err != nil || v != 7 {
			t.Errorf("%d, %v", v, err)
		}
		works(t, "shutdown", c.Shutdown(t.Context()))
		all := r.Recording()
		if len(all.Exchanges) == 0 || !all.Quality.Complete() || all.Exchanges[0].Device != device {
			t.Errorf("%d exchanges, %+v", len(all.Exchanges), all.Quality)
		}
	})
}
