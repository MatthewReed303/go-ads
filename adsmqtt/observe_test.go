// SPDX-License-Identifier: MIT

package adsmqtt_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adsmqtt"
	"github.com/otfabric/go-ads/adsmqtt/internal/testbroker"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/secure"
)

// logBuffer is a log that tests read while it is written.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// records returns the attributes of the records with a message.
func (l *logBuffer) records(t *testing.T, msg string) (all []map[string]any) {
	t.Helper()
	for line := range strings.Lines(l.String()) {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err, line)
		}
		if r["msg"] == msg {
			all = append(all, r)
		}
	}
	return all
}

// Close returns after the function of Events has returned for the last event, also when the
// function takes longer than the broker is waited for.
func TestEventsEndBeforeClose(t *testing.T) {
	b := startBroker(t)
	var busy, late, lost atomic.Int32
	slow := func(e adsmqtt.Event) {
		busy.Add(1)
		defer busy.Add(-1)
		if e.Kind == adsmqtt.Lost {
			time.Sleep(400 * time.Millisecond) // as a logger that writes far away
			lost.Add(1)
		}
	}
	check := func(what string, want int32) {
		t.Helper()
		if busy.Load() != 0 {
			late.Add(1)
			t.Errorf("%s: Close has returned while the function of Events runs", what)
		}
		if lost.Load() != want {
			t.Errorf("%s: Close has returned before the function was told of the end", what)
		}
	}
	cfg := b.config(clientID)
	cfg.Events = slow
	c, err := adsmqtt.Dial(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	check("a client", 1)

	cfg = b.config(plcID)
	cfg.Events = slow
	ln, err := adsmqtt.Listen(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = ln.Close()
	check("a listener", 2)
	_ = ln.Close() // again, after its end
	check("a listener that had ended", 2)

	if _, err := adsmqtt.Discover(t.Context(), cfg, time.Millisecond); err != nil {
		t.Error(err)
	}
	check("a search", 3)

	// The broker ends the connection: the next Close still waits.
	ln, err = adsmqtt.Listen(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	b.Cut()
	if _, err := ln.Accept(); err == nil {
		t.Error("a listener without a broker accepts")
	}
	_ = ln.Close()
	check("a listener that the broker left", 4)
}

// A function of Events that panics or does not return costs events, and nothing else.
func TestEventsAreIsolated(t *testing.T) {
	b := startBroker(t)
	serve(t, b.config(plcID))
	b.online(t)
	log, m := new(logBuffer), new(adsmqtt.Counters)
	release := make(chan struct{})
	var told atomic.Int32
	cfg := b.config(clientID)
	cfg.Counters, cfg.Logger = m, slog.New(slog.NewJSONHandler(log, nil))
	cfg.Events = func(e adsmqtt.Event) {
		switch told.Add(1) {
		case 1:
			panic("the password is hunter2")
		case 2:
			<-release
		}
	}
	c, err := adsmqtt.Dial(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the panic", func() bool { return m.Stats().Panics == 1 })
	if _, err := c.Device(plc).State(t.Context()); err != nil {
		t.Fatal("after a panic in Events:", err)
	}
	// What nobody can use is dropped, one event each, while the function does not return.
	at := "Line1/" + clientID.String() + "/ams"
	for range 200 {
		b.Publish(testbroker.Packet(at, []byte("no frame"), false))
	}
	eventually(t, "the messages", func() bool { return m.Stats().Dropped == 200 })
	if _, err := c.Device(plc).State(t.Context()); err != nil {
		t.Fatal("while Events does not return:", err)
	}
	st := m.Stats()
	if st.EventsDropped != 200-65 || st.Connections != 1 || st.Lost != 0 || st.Sent != 2 || st.Received != 2 {
		t.Errorf("%+v", st)
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = c.Close()
	}()
	select {
	case <-closed:
		t.Fatal("Close has returned while the function of Events runs")
	case <-time.After(400 * time.Millisecond):
	}
	close(release)
	<-closed
	// The end had room although the queue was full: one that panicked, one that waited, 64
	// that waited for it, and the end.
	if n := told.Load(); n != 67 {
		t.Errorf("the function was called %d times", n)
	}
	if st := m.Stats(); st.Lost != 0 || st.EventsDropped != 200-65 {
		t.Errorf("%+v", st)
	}
	if got := log.records(t, "ads over mqtt: callback panicked"); len(got) != 1 || got[0]["callback"] != "events" || got[0]["level"] != "ERROR" {
		t.Error(got)
	}
	if strings.Contains(log.String(), "hunter2") {
		t.Error("the log has what the panic said")
	}
}

// The log and the counters say what happened, without what a peer or a login said.
func TestLogAndMetrics(t *testing.T) {
	b := startBroker(t)
	log, m := new(logBuffer), new(adsmqtt.Counters)
	var passed atomic.Int64 // the time for the log, which moves only here
	begin := time.Now()
	with := func(id ams.NetID) adsmqtt.Config {
		cfg := b.config(id).WithLogClock(func() time.Time { return begin.Add(time.Duration(passed.Load())) })
		cfg.Counters, cfg.Logger = m, slog.New(slog.NewJSONHandler(log, nil))
		cfg.Login = secure.NewLogin("operator", "hunter2")
		cfg.Limits.Peers = 1
		return cfg
	}
	_, stop := serve(t, with(plcID))
	b.online(t)
	c := dial(t, with(clientID))
	if _, err := client.Read[int16](t.Context(), c.Device(plc), "Main.x"); err != nil {
		t.Fatal(err)
	}
	at := "Line1/" + plcID.String() + "/ams"
	from := ams.Addr{NetID: otherID, Port: 1}
	for range 3 {
		b.Publish(testbroker.Packet(at, []byte("a text of a peer"), false))
	}
	b.Publish(testbroker.Packet(at, frame(from, ams.Addr{NetID: clientID, Port: 851}), false))
	b.Publish(testbroker.Packet(at, frame(from, plc), false)) // one client at a time
	eventually(t, "the messages", func() bool { return m.Stats().Dropped == 5 })
	passed.Store(int64(time.Second))
	b.Publish(testbroker.Packet(at, []byte("a text of a peer"), false))
	eventually(t, "the last message", func() bool { return m.Stats().Dropped == 6 })
	b.Publish(testbroker.Packet("Line1/"+plcID.String()+"/info", []byte(`<info><online>false</online></info>`), false))
	select {
	case <-c.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("the client stays")
	}
	_ = c.Close()
	b.Cut()
	eventually(t, "the device again", func() bool { return m.Stats().Connections == 3 })
	stop()

	st := m.Stats()
	if st.Connections != 3 || st.Lost != 1 || st.Dropped != 6 || st.QueueFull != 1 || st.PeersGone != 2 || st.Limited != 0 || st.EventsDropped != 0 || st.Panics != 0 {
		t.Errorf("%+v", st)
	}
	if st.Sent == 0 || st.Sent != st.Received {
		t.Errorf("%d frames left and %d arrived", st.Sent, st.Received)
	}
	for _, want := range []struct {
		msg   string
		n     int
		attrs map[string]any
	}{
		{"ads over mqtt: connected", 3, map[string]any{"level": "INFO", "network": "Line1"}},
		{"ads over mqtt: message dropped", 4, map[string]any{"level": "WARN", "cause": "no frame", "local": plcID.String()}},
		{"ads over mqtt: peer gone", 2, map[string]any{"level": "INFO", "netid": plcID.String(), "local": clientID.String()}},
		{"ads over mqtt: disconnected", 3, map[string]any{"level": "INFO", "cause": "closed"}},
	} {
		got := log.records(t, want.msg)
		if len(got) != want.n {
			t.Errorf("%d records %q, want %d", len(got), want.msg, want.n)
			continue
		}
		for k, v := range want.attrs {
			if got[0][k] != v {
				t.Errorf("%q has %s %v, want %v", want.msg, k, got[0][k], v)
			}
		}
	}
	dropped := log.records(t, "ads over mqtt: message dropped")
	causes := map[any]any{}
	for _, r := range dropped {
		causes[r["cause"]] = r["suppressed"]
	}
	if len(dropped) == 4 && (dropped[3]["suppressed"] != float64(2) || causes["another target"] != nil || len(causes) != 3) {
		t.Error(dropped)
	}
	if got := log.records(t, "ads over mqtt: disconnected"); len(got) == 3 && (got[1]["cause"] != "lost" || got[1]["level"] != "WARN") {
		t.Error(got)
	}
	for _, secret := range []string{"hunter2", "operator", "a text of a peer", "a <name>"} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("the log has %q", secret)
		}
	}
	if (*adsmqtt.Counters)(nil).Stats() != (adsmqtt.Stats{}) {
		t.Error("no Counters has counted")
	}
}

// A function of Events that never returns does not keep Close for ever: after its time
// Close returns with ErrEventsRunning, and the function is not called again.
func TestCloseWithEventsThatDoNotReturn(t *testing.T) {
	b := startBroker(t)
	release := make(chan struct{})
	var told atomic.Int32
	m := new(adsmqtt.Counters)
	stuck := func(adsmqtt.Event) {
		told.Add(1)
		<-release
	}
	const patience = 100 * time.Millisecond
	cfg := b.config(plcID).WithEventsPatience(patience)
	cfg.Events, cfg.Counters = stuck, m
	ln, err := adsmqtt.Listen(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first event", func() bool { return told.Load() == 1 })
	begin := time.Now()
	if err := ln.Close(); !errors.Is(err, adsmqtt.ErrEventsRunning) {
		t.Error("a listener:", err)
	}
	if took := time.Since(begin); took < patience {
		t.Errorf("Close gave the function %v, and not %v", took, patience)
	}
	if err := ln.Close(); !errors.Is(err, adsmqtt.ErrEventsRunning) { // again, after its end
		t.Error("a listener that had ended:", err)
	}

	cfg = b.config(clientID).WithEventsPatience(patience)
	cfg.Events, cfg.Counters = stuck, m
	c, err := adsmqtt.Dial(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first event of the client", func() bool { return told.Load() == 2 })
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = c.Close()
	}()
	select {
	case <-closed:
	case <-time.After(30 * time.Second):
		t.Fatal("Close of a client waits for the function of Events")
	}
	// A search waits no longer either.
	found := make(chan error, 1)
	go func() {
		_, err := adsmqtt.Discover(t.Context(), cfg, time.Millisecond)
		found <- err
	}()
	select {
	case err := <-found:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("a search waits for the function of Events")
	}
	// Each of the three was told that it is connected, and nothing after its Close, also
	// when the function returns at last: the ends are not delivered, and are counted.
	close(release)
	eventually(t, "the ends that were not delivered", func() bool { return m.Stats().EventsDropped == 3 })
	if n, st := told.Load(), m.Stats(); n != 3 || st.Connections != 3 {
		t.Errorf("the function was called %d times: %+v", n, st)
	}
}

// The function of Events can close what it belongs to: that Close does not wait for the
// function, and the function is not called again.
func TestCloseFromEvents(t *testing.T) {
	b := startBroker(t)
	serve(t, b.config(plcID))
	b.online(t)
	t.Run("a client", func(t *testing.T) {
		var c atomic.Pointer[client.Client]
		var told, after atomic.Int32
		returned := make(chan error, 1)
		cfg := b.config(clientID)
		cfg.Events = func(e adsmqtt.Event) {
			if told.Add(1); e.Kind != adsmqtt.Dropped {
				return
			}
			if after.Add(1) == 1 {
				returned <- c.Load().Close()
			}
		}
		dialed, err := adsmqtt.Dial(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		c.Store(dialed)
		b.Publish(testbroker.Packet("Line1/"+clientID.String()+"/ams", []byte("no frame"), false))
		select {
		case err := <-returned:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("Close from the function of Events does not return")
		}
		<-dialed.Done()
		if err := dialed.Close(); err != nil { // from outside, afterwards
			t.Error(err)
		}
		if n := told.Load(); n != 2 { // connected, and the message; not the end
			t.Errorf("the function was called %d times", n)
		}
	})
	t.Run("a listener", func(t *testing.T) {
		var ln atomic.Pointer[net.Listener]
		var told atomic.Int32
		returned := make(chan error, 1)
		other := ams.NetID{192, 0, 2, 40, 1, 1}
		cfg := b.config(other)
		cfg.Events = func(e adsmqtt.Event) {
			if told.Add(1); e.Kind == adsmqtt.Dropped {
				returned <- (*ln.Load()).Close()
			}
		}
		listening, err := adsmqtt.Listen(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		ln.Store(&listening)
		b.Publish(testbroker.Packet("Line1/"+other.String()+"/ams", []byte("no frame"), false))
		select {
		case err := <-returned:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("Close from the function of Events does not return")
		}
		if _, err := listening.Accept(); err == nil {
			t.Error("a closed listener accepts")
		}
		if err := listening.Close(); err != nil {
			t.Error(err)
		}
		if n := told.Load(); n != 2 {
			t.Errorf("the function was called %d times", n)
		}
	})
}
