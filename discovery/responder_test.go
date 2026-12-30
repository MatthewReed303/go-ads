// SPDX-License-Identifier: MIT

package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/leakcheck"
)

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// has reports whether there is a record with the message and the attributes.
func (l *logBuffer) has(msg string, want map[string]any) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(l.b.String()) {
		var r map[string]any
		if json.Unmarshal([]byte(line), &r) != nil || r["msg"] != msg {
			continue
		}
		ok := true
		for k, v := range want {
			ok = ok && r[k] == v
		}
		if ok {
			return true
		}
	}
	return false
}

func (l *logBuffer) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// ask sends a request for a route until the test ends, to a handler that shows that it came.
// Nobody waits for the answer.
func ask(t *testing.T, address string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = AddRoute(ctx, address, route, InsecureSendPasswordInClear(), WithTimeout(time.Minute))
	}()
	t.Cleanup(func() { cancel(); <-done })
}

// serve starts a responder, and returns its address and what Serve returned.
func serve(t *testing.T, h RouteHandler, opts ...ResponderOption) (*Responder, string, chan error) {
	t.Helper()
	r, err := NewResponder(info, h, opts...)
	if err != nil {
		t.Fatal(err)
	}
	conn, done := listen(t), make(chan error, 1)
	go func() { done <- r.Serve(conn) }()
	t.Cleanup(func() { _ = r.Close() })
	return r, conn.LocalAddr().String(), done
}

// named is a route with a name that nothing else has.
var named = Route{Name: "chosen-by-the-peer", NetID: route.NetID, Address: route.Address, UserName: route.UserName, Password: route.Password}

func add(t *testing.T, address string) error {
	t.Helper()
	return AddRoute(t.Context(), address, named, InsecureSendPasswordInClear(), WithTimeout(30*time.Second))
}

// A responder logs what it does with fixed messages, and never what a route request has
// beside its NetID.
func TestResponderLog(t *testing.T) {
	leakcheck.Check(t)
	var log logBuffer
	var mode atomic.Int32
	var clock atomic.Int64 // what has passed for the log
	r, address, done := serve(t, func(context.Context, RouteRequest) error {
		switch mode.Load() {
		case 1:
			return adscodec.CodeInvalidAccess
		case 2:
			panic("the password is " + route.Password)
		case 3:
			runtime.Goexit()
		}
		return nil
	}, WithLogger(slog.New(slog.NewJSONHandler(&log, nil))))
	begin := time.Now()
	r.mu.Lock()
	r.now = func() time.Time { return begin.Add(time.Duration(clock.Load())) }
	r.mu.Unlock()
	if _, err := Identify(t.Context(), address); err != nil {
		t.Fatal(err)
	}
	if err := add(t, address); err != nil {
		t.Fatal(err)
	}
	mode.Store(1)
	if err := add(t, address); !errors.Is(err, adscodec.CodeInvalidAccess) {
		t.Error(err)
	}
	if err := add(t, address); !errors.Is(err, adscodec.CodeInvalidAccess) { // within the second: no record
		t.Error(err)
	}
	clock.Store(int64(time.Second)) // the next record says how many it stands for
	if err := add(t, address); !errors.Is(err, adscodec.CodeInvalidAccess) {
		t.Error(err)
	}
	mode.Store(2)
	if err := add(t, address); !errors.Is(err, adscodec.CodeDeviceError) {
		t.Error(err)
	}
	mode.Store(3)
	if err := add(t, address); !errors.Is(err, adscodec.CodeDeviceError) {
		t.Error(err)
	}
	want := ResponderStats{Requests: 7, Answers: 7, RouteRequests: 6, RoutesRefused: 5, Panics: 1}
	if got := r.Stats(); got != want {
		t.Errorf("%+v, want %+v", got, want)
	}
	_ = r.Close()
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Error(err)
	}
	for _, x := range []struct {
		level, msg string
		attrs      map[string]any
	}{
		{"INFO", "ads discovery: listening", map[string]any{"address": address}},
		{"INFO", "ads discovery: route request", map[string]any{"result": "added", "netid": route.NetID.String()}},
		{"WARN", "ads discovery: route request", map[string]any{"result": "refused", "netid": route.NetID.String()}},
		{"WARN", "ads discovery: route request", map[string]any{"result": "refused", "suppressed": float64(1)}},
		{"ERROR", "ads discovery: callback panicked", map[string]any{"callback": "route handler"}},
		{"INFO", "ads discovery: closed", nil},
	} {
		if x.attrs == nil {
			x.attrs = map[string]any{}
		}
		x.attrs["level"] = x.level
		waitFor(t, func() bool { return log.has(x.msg, x.attrs) }, x.msg)
	}
	text := log.text()
	for _, secret := range []string{named.Password, named.UserName, named.Name, named.Address + `"`, "the password is"} {
		if secret != "" && strings.Contains(text, secret) {
			t.Errorf("the log has %q: %s", secret, text)
		}
	}
	if n := strings.Count(text, `"result":"refused"`); n != 2 {
		t.Errorf("%d records of refusals in a second: %s", n, text)
	}
}

func waitFor(t *testing.T, ok func() bool, what string) {
	t.Helper()
	for range 30_000 {
		if ok() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Errorf("no %s", what)
}

// A handler that does not return in its time refuses its request, and every other one
// until it has returned. What it returns then is not an answer.
func TestResponderHandlerIsLate(t *testing.T) {
	leakcheck.Check(t)
	var log logBuffer
	release, entered := make(chan struct{}), make(chan struct{}, 10)
	var returned atomic.Int32
	r, address, _ := serve(t, func(ctx context.Context, _ RouteRequest) error {
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			<-release // it does not care
		}
		returned.Add(1)
		return nil
	}, WithHandlerTimeout(50*time.Millisecond), WithLogger(slog.New(slog.NewJSONHandler(&log, nil))))
	if err := add(t, address); !errors.Is(err, adscodec.CodeDeviceError) {
		t.Errorf("a handler that is late: %v", err)
	}
	if err := add(t, address); !errors.Is(err, adscodec.CodeBusy) {
		t.Errorf("while it still runs: %v", err)
	}
	if _, err := Identify(t.Context(), address); err != nil { // what needs no handler is answered
		t.Error(err)
	}
	if got, want := r.Stats(), (ResponderStats{Requests: 3, Answers: 3, RouteRequests: 2, RoutesRefused: 2, HandlerBusy: 1, HandlerLate: 1}); got != want || len(entered) != 1 {
		t.Errorf("%+v, want %+v, %d calls", got, want, len(entered))
	}
	close(release)
	waitFor(t, func() bool { return returned.Load() == 1 }, "return of the handler")
	waitFor(t, func() bool { return add(t, address) == nil }, "route after the handler returned")
	waitFor(t, func() bool {
		return log.has("ads discovery: route handler failed", map[string]any{"cause": "late", "level": "WARN"}) && log.has("ads discovery: route handler failed", map[string]any{"cause": "busy"})
	}, "records")
	if _, err := NewResponder(info, nil, WithHandlerTimeout(0)); !errors.Is(err, adscodec.ErrValue) {
		t.Error(err)
	}
}

// Shutdown reads nothing new and lets the request that is being answered have its answer.
func TestResponderShutdown(t *testing.T) {
	leakcheck.Check(t)
	entered, release := make(chan struct{}), make(chan struct{})
	r, address, done := serve(t, func(context.Context, RouteRequest) error {
		close(entered)
		<-release
		return nil
	})
	added, down := make(chan error, 1), make(chan error, 2)
	go func() { added <- add(t, address) }()
	<-entered
	for range 2 {
		go func() { down <- r.Shutdown(context.Background()) }()
	}
	select {
	case err := <-down:
		t.Fatal("it did not wait for the handler:", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := r.Serve(listen(t)); !errors.Is(err, ErrClosed) {
		t.Error("a new Serve during the shutdown:", err)
	}
	close(release)
	if err := <-added; err != nil {
		t.Error("the request that ran:", err)
	}
	for range 2 {
		if err := <-down; err != nil {
			t.Error(err)
		}
	}
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Error(err)
	}
	if err := errors.Join(r.Shutdown(t.Context()), r.Close()); err != nil {
		t.Error(err)
	}
	if got := r.Stats(); got.Answers != 1 || got.RouteRequests != 1 {
		t.Errorf("%+v", got)
	}
}

// When its context ends first, Shutdown closes and says so. A responder that waits for a
// datagram is shut down at once.
func TestResponderShutdownCutShort(t *testing.T) {
	leakcheck.Check(t)
	entered, release := make(chan struct{}), make(chan struct{})
	r, address, done := serve(t, func(context.Context, RouteRequest) error {
		close(entered)
		<-release
		return nil
	})
	ask(t, address)
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err := r.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Error(err)
	}
	idle, _, served := serve(t, nil)
	time.Sleep(10 * time.Millisecond) // it reads
	if err := idle.Shutdown(t.Context()); err != nil {
		t.Error(err)
	}
	if err := <-served; !errors.Is(err, ErrClosed) {
		t.Error(err)
	}
	never, err := NewResponder(info, nil)
	if err != nil || never.Shutdown(t.Context()) != nil {
		t.Error(err)
	}
}

// stubborn is a connection whose read does not end when it is closed or gets a deadline:
// it ends when the test lets it.
type stubborn struct {
	net.PacketConn
	reading, release chan struct{}
}

func (c stubborn) ReadFrom([]byte) (int, net.Addr, error) {
	close(c.reading)
	<-c.release
	return 0, nil, net.ErrClosed
}

// Shutdown takes no longer than its context, whatever the responder does then: with a
// handler that does not return, and with a connection whose read does not end.
func TestResponderShutdownTakesNoLongerThanItsContext(t *testing.T) {
	leakcheck.Check(t)
	const patience = 50 * time.Millisecond
	within := func(r *Responder) {
		t.Helper()
		start, ended := time.Now(), make(chan error, 1) // before the context, whose time runs from here at the earliest
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		defer cancel()
		go func() { ended <- r.Shutdown(ctx) }()
		select {
		case err := <-ended:
			if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took < patience {
				t.Errorf("%v after %v", err, took)
			}
		case <-time.After(30 * time.Second):
			t.Errorf("Shutdown with a context of %v did not return in 30 s", patience)
		}
	}
	entered, release := make(chan struct{}), make(chan struct{})
	r, address, done := serve(t, func(context.Context, RouteRequest) error {
		close(entered)
		<-release
		return nil
	}, WithHandlerTimeout(time.Hour))
	ask(t, address)
	<-entered
	within(r)
	close(release)
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Error(err)
	}

	r, err := NewResponder(info, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn := stubborn{listen(t), make(chan struct{}), make(chan struct{})}
	served := make(chan error, 1)
	go func() { served <- r.Serve(conn) }()
	<-conn.reading
	within(r)
	close(conn.release)
	if err := <-served; !errors.Is(err, ErrClosed) {
		t.Error(err)
	}
}

// A route handler can end its responder: Close does not wait for the handler, and
// Shutdown waits for it no longer than the handler has.
func TestResponderEndedByItsHandler(t *testing.T) {
	leakcheck.Check(t)
	for name, end := range map[string]func(r *Responder) error{
		"close":    func(r *Responder) error { return r.Close() },
		"shutdown": func(r *Responder) error { return r.Shutdown(context.Background()) },
	} {
		var r *Responder
		ready, returned := make(chan struct{}), make(chan error, 1)
		r, address, done := serve(t, func(context.Context, RouteRequest) error {
			<-ready
			returned <- end(r)
			return nil
		}, WithHandlerTimeout(50*time.Millisecond))
		close(ready)
		ask(t, address)
		select {
		case err := <-returned:
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s from the handler does not return", name)
		}
		if err := <-done; !errors.Is(err, ErrClosed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
