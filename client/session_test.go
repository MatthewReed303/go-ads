// SPDX-License-Identifier: MIT

package client_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/internal/transport"
	"github.com/otfabric/go-ads/server"
)

var (
	gatewayID = ams.NetID{192, 0, 2, 20, 1, 1}
	plcAddr   = ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
)

// plant is a router with one PLC, and a network that a test can cut.
type plant struct {
	*server.Router
	plc *server.Server
	ln  *pipe.Listener

	mu       sync.Mutex
	conns    []*tracked
	both     bool // a connection was made before the one before it was closed
	dials    []time.Time
	refuse   error
	dialed   func()        // called in the dialer, when set
	delay    atomic.Int64  // of everything that the device sends
	released atomic.Int64  // handles, with single requests
	stall    time.Duration // of the first write on each new connection
	silent   bool          // accept, read, and answer nothing
	mute     bool          // accept and close, as a router without a route

	// When set, a peer that answers each request with what this makes of the right
	// answer.
	forge func(h ams.Header, body []byte) (ams.Header, []byte)
	split time.Duration // between the header of such an answer and its body
	cutIn bool          // the connection ends there
	first int           // bytes of the body that come before that
}

// answers is a peer for one connection that uses forge.
func (p *plant) answers(conn net.Conn, forge func(ams.Header, []byte) (ams.Header, []byte)) {
	in := transport.NewTCP(conn, 1<<16, time.Minute)
	for {
		h, err := in.Next()
		if err != nil {
			return
		}
		h.Target, h.Source, h.StateFlags = h.Source, h.Target, h.StateFlags|adscodec.FlagResponse
		h, body := forge(h, []byte{0, 0, 0, 0, 5, 0, 0, 0}) // the state: running
		h.Length = uint32(len(body))
		time.Sleep(time.Duration(p.delay.Load()))
		frame := binary.LittleEndian.AppendUint32([]byte{0, 0}, ams.HeaderLen+h.Length)
		_, _ = conn.Write(h.Append(frame))
		p.mu.Lock()
		split, cutIn, first := p.split, p.cutIn, p.first
		p.mu.Unlock()
		_, _ = conn.Write(body[:first])
		time.Sleep(split)
		if cutIn {
			_ = conn.Close()
		}
		_, _ = conn.Write(body[first:])
	}
}

func newPLC(t *testing.T, typ string, data []byte, types ...adscodec.DataType) *server.Server {
	t.Helper()
	s, err := server.New(plcAddr)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(s.AddTypes(types...), s.AddSymbol(server.Symbol{Name: "Main.x", Type: typ, Writable: true, Data: data})); err != nil {
		t.Fatal(err)
	}
	return s
}

func (p *plant) dial(ctx context.Context, network, address string) (net.Conn, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		p.both = p.both || !c.closed.Load()
	}
	p.dials = append(p.dials, time.Now())
	if p.dialed != nil {
		p.dialed()
		ctx = context.Background()
	}
	if p.refuse != nil {
		return nil, p.refuse
	}
	if p.forge != nil {
		a, b := pipe.Conns("192.0.2.20:50000", "192.0.2.10:48898")
		go p.answers(b, p.forge)
		p.conns = append(p.conns, &tracked{Conn: a, delay: new(atomic.Int64), released: &p.released})
		return p.conns[len(p.conns)-1], nil
	}
	if p.silent {
		a, b := pipe.Conns("192.0.2.20:50000", "192.0.2.10:48898")
		go func() { _, _ = io.Copy(io.Discard, b) }()
		p.conns = append(p.conns, &tracked{Conn: a, delay: &p.delay, released: &p.released})
		return p.conns[len(p.conns)-1], nil
	}
	if p.mute {
		a, b := pipe.Conns("192.0.2.20:50000", "192.0.2.10:48898")
		_ = b.Close()
		return a, nil
	}
	c, err := p.ln.Dialer("192.0.2.20:50000")(ctx, network, address)
	if err != nil {
		return nil, err
	}
	p.conns = append(p.conns, &tracked{Conn: c, delay: &p.delay, released: &p.released, stall: p.stall})
	return p.conns[len(p.conns)-1], nil
}

// tracked knows whether the client closed it.
type tracked struct {
	net.Conn
	closed   atomic.Bool
	delay    *atomic.Int64
	released *atomic.Int64
	stall    time.Duration
	once     sync.Once
}

func (c *tracked) Write(b []byte) (int, error) {
	c.once.Do(func() { time.Sleep(c.stall) })
	if len(b) >= 42 && b[22] == byte(adscodec.CmdWrite) && binary.LittleEndian.Uint32(b[38:]) == adscodec.GroupReleaseHandle {
		c.released.Add(1)
	}
	return c.Conn.Write(b)
}

func (c *tracked) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	time.Sleep(time.Duration(c.delay.Load()))
	return n, err
}

func (c *tracked) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

// cut ends the connection, and refuses new ones when err is not nil.
func (p *plant) cut(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refuse = err
	_ = p.conns[len(p.conns)-1].Conn.Close()
}

func (p *plant) set(refuse error, mute bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refuse, p.mute = refuse, mute
}

func (p *plant) attempts() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.dials)
}

// session gives the test a session with a plant in a bubble: time is not real, and
// a goroutine left at the end fails the test.
func session(t *testing.T, plc func(t *testing.T) *server.Server, test func(t *testing.T, p *plant, s *client.Session)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		p := &plant{ln: pipe.Listen("192.0.2.10:48898"), plc: plc(t)}
		var err error
		if p.Router, err = server.NewRouter(server.WithRoute(gatewayID, netip.MustParseAddr("192.0.2.20"))); err != nil {
			t.Fatal(err)
		}
		if err := p.Add(p.plc); err != nil {
			t.Fatal(err)
		}
		served := make(chan error, 1)
		go func() { served <- p.Serve(p.ln) }()
		s, err := client.DialSession(t.Context(), "192.0.2.10", client.Reconnect{}, client.WithDialer(p.dial))
		if err != nil {
			t.Fatal(err)
		}
		test(t, p, s)
		_ = s.Close()
		<-s.Done()
		if err := s.Wait(context.Background()); err != nil {
			t.Error(err)
		}
		if p.both {
			t.Error("two connections at a time")
		}
		if n := s.Stats().Subscriptions; n != 0 {
			t.Errorf("%d subscriptions left", n)
		}
		_ = p.Close()
		<-served
		<-p.Done()
	})
}

func counter(t *testing.T) *server.Server { return newPLC(t, "INT", []byte{1, 0}) }

// record writes down what a handler gets.
type record struct {
	mu   sync.Mutex
	list []string
	gaps []client.Gap
}

func (r *record) add(u client.Update) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if u.Gap != nil {
		r.gaps = append(r.gaps, *u.Gap)
		r.list = append(r.list, "gap")
		return
	}
	r.list = append(r.list, fmt.Sprint(u.Sample.Data[0]))
}

func (r *record) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.list, " ")
}

func (r *record) interrupted() []client.Gap {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.gaps)
}

func (r *record) want(t *testing.T, want string) {
	t.Helper()
	if got := r.text(); got != want {
		t.Errorf("the handler got %q, want %q", got, want)
	}
}

func subscribe(t *testing.T, s *client.Session, h func(client.Update)) *client.SessionSubscription {
	t.Helper()
	u, err := s.Subscribe(t.Context(), plcAddr, "Main.x", client.SubscribeRequest{}, h)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	return u
}

func set(t *testing.T, s *server.Server, v byte) {
	t.Helper()
	if err := s.SetValue("Main.x", []byte{v, 0}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
}

var errRefused = errors.New("refused")

// The connection comes back, and with it the subscription, after exactly one gap.
func TestSession(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		var got record
		u := subscribe(t, s, got.add)
		set(t, p.plc, 2)
		before := time.Now()
		first, err := s.Client()
		if err != nil {
			t.Fatal(err)
		}
		p.cut(errRefused)
		time.Sleep(5 * time.Second)
		got.want(t, "1 2 gap") // at once, not when the connection is back
		if g := got.interrupted()[0]; !errors.Is(g.Reason, client.ErrConnectionLost) || g.Since.IsZero() || g.Since.After(before) {
			t.Errorf("%+v", g)
		}
		if _, err := s.Client(); !errors.Is(err, client.ErrNotSent) || !errors.Is(err, client.ErrConnectionLost) || !errors.Is(err, errRefused) {
			t.Error(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := s.WaitClient(ctx); !errors.Is(err, client.ErrTimeout) || !errors.Is(err, errRefused) {
			t.Error(err)
		}
		set(t, p.plc, 3)
		set(t, p.plc, 4) // nobody sees the 3
		p.set(nil, false)
		c, err := s.WaitClient(t.Context())
		if err != nil || c == first {
			t.Fatal(c, err)
		}
		time.Sleep(time.Second)
		set(t, p.plc, 5)
		got.want(t, "1 2 gap 4 5")
		if st := s.Stats(); st.Connections != 2 || st.FailedAttempts == 0 || st.Subscriptions != 1 {
			t.Errorf("%+v", st)
		}
		if err := u.Unsubscribe(t.Context()); err != nil {
			t.Error(err)
		}
		if err := u.Wait(t.Context()); err != nil || u.Err() != nil || u.Unsubscribe(t.Context()) != nil {
			t.Error(err, u.Err())
		}
		set(t, p.plc, 6)
		got.want(t, "1 2 gap 4 5")
	})
}

// Nothing is sent twice: neither a write nor a read that was in flight.
func TestSessionRepeatsNothing(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		var mu sync.Mutex
		calls := 0
		hang := func(ctx context.Context, _ server.Request) ([]byte, error) {
			mu.Lock()
			calls++
			mu.Unlock()
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if err := errors.Join(p.plc.HandleChange(0x1234, hang), p.plc.HandleRead(0x1234, hang)); err != nil {
			t.Fatal(err)
		}
		c, err := s.Client()
		if err != nil {
			t.Fatal(err)
		}
		h, err := c.Device(plcAddr).Open(t.Context(), "Main.x")
		if err != nil {
			t.Fatal(err)
		}
		failed := make(chan error, 2)
		go func() { failed <- c.Device(plcAddr).Write(t.Context(), 0x1234, 0, []byte{1}) }()
		go func() { _, err := c.Device(plcAddr).Read(t.Context(), 0x1234, 0, 1); failed <- err }()
		synctest.Wait()
		p.cut(nil)
		for range 2 {
			if err := <-failed; !errors.Is(err, client.ErrOutcomeUnknown) || !errors.Is(err, client.ErrConnectionLost) {
				t.Error(err)
			}
		}
		if _, err := s.WaitClient(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		mu.Lock()
		if calls != 2 {
			t.Errorf("the device got %d requests", calls)
		}
		mu.Unlock()
		if _, err := h.Read(t.Context()); !errors.Is(err, client.ErrNotSent) { // the handle was of the client before
			t.Error(err)
		}
	})
}

// The waits double, are never longer than the limit, and only an answer of the
// device makes them short again.
func TestSessionWaits(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		c, err := s.Client()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Device(plcAddr).State(t.Context()); err != nil {
			t.Fatal(err)
		}
		lost := time.Now()
		p.set(nil, true) // connections, but no answers
		p.cut(nil)
		time.Sleep(5 * time.Minute)
		dials := p.attempts()[1:]
		last, limit := lost, time.Second
		for i, d := range dials {
			if w := d.Sub(last); w < limit/2 || w > limit {
				t.Errorf("wait %d is %v, want at most %v and at least half of it", i, w, limit)
			}
			last, limit = d, min(2*limit, 30*time.Second)
		}
		if len(dials) < 12 {
			t.Errorf("%d attempts in five minutes", len(dials))
		}
		p.set(nil, false)
		if c, err = s.WaitClient(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Device(plcAddr).State(t.Context()); err != nil {
			t.Fatal(err)
		}
		lost = time.Now()
		p.cut(nil)
		synctest.Wait()
		if _, err := s.WaitClient(t.Context()); err != nil || time.Since(lost) > time.Second {
			t.Errorf("%v after %v", err, time.Since(lost))
		}
	})
}

// A subscription does not come back as something else.
func TestSessionStale(t *testing.T) {
	object := func(size uint32, members ...adscodec.DataType) adscodec.DataType {
		return adscodec.DataType{Name: "ST_X", Size: size, DataType: 65, Members: members}
	}
	member := func(name, typ string, id, offset, size uint32) adscodec.DataType {
		return adscodec.DataType{Name: name, Type: typ, DataType: id, Offset: offset, Size: size}
	}
	structure := func(second string) func(t *testing.T) *server.Server {
		return func(t *testing.T) *server.Server {
			// Every variant has the same revision: nothing but the definition tells.
			return newPLC(t, "ST_X", nil, object(4, member("a", "INT", 2, 0, 2), member(second, "INT", 2, 2, 2)))
		}
	}
	nested := func(inner string, extra ...adscodec.DataType) func(t *testing.T) *server.Server {
		return func(t *testing.T) *server.Server {
			in := adscodec.DataType{Name: "ST_IN", Size: 4, DataType: 65, Members: []adscodec.DataType{member("v", inner, map[string]uint32{"DINT": 3, "REAL": 4}[inner], 0, 4)}}
			return newPLC(t, "ST_X", nil, append(extra, in, object(4, member("in", "ST_IN", 65, 0, 4)))...)
		}
	}
	hidden := func(t *testing.T) *server.Server {
		return newPLC(t, "ST_X", nil, object(4, member("state", "E_State", 3, 0, 4)))
	}
	unrelated := adscodec.DataType{Name: "T_Y", Type: "INT", DataType: 2, Size: 2}
	for name, c := range map[string]struct {
		before, after func(t *testing.T) *server.Server
		want          error // nil: it comes back
	}{
		"same":            {counter, counter, nil},
		"type":            {counter, func(t *testing.T) *server.Server { return newPLC(t, "UINT", nil) }, client.ErrStaleTypes},
		"size":            {counter, func(t *testing.T) *server.Server { return newPLC(t, "DINT", nil) }, client.ErrStaleTypes},
		"same structure":  {structure("b"), structure("b"), nil},
		"other structure": {structure("b"), structure("c"), client.ErrStaleTypes},
		"same, deeper":    {nested("DINT"), nested("DINT"), nil},
		"other, deeper":   {nested("DINT"), nested("REAL"), client.ErrStaleTypes},
		// Another program, with other revisions, and with the same structure.
		"other program": {nested("DINT"), nested("DINT", unrelated), nil},
		// The names of its values can have changed, and the device does not say so.
		"enumeration without an entry": {hidden, hidden, client.ErrStaleTypes},
		"gone": {counter, func(t *testing.T) *server.Server {
			s, err := server.New(plcAddr)
			if err != nil {
				t.Fatal(err)
			}
			return s
		}, adscodec.CodeSymbolNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			session(t, c.before, func(t *testing.T, p *plant, s *client.Session) {
				var got record
				u := subscribe(t, s, got.add)
				// A download: the device ends the subscription, the connection stays.
				if err := p.Remove(plcAddr); err != nil {
					t.Fatal(err)
				}
				time.Sleep(10 * time.Second) // 0x6 in the meantime: it tries again
				if err := p.Add(c.after(t)); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Minute)
				if g := got.interrupted(); len(g) != 1 || !errors.Is(g[0].Reason, client.ErrInvalidated) {
					t.Errorf("%+v", g)
				}
				if s.Stats().Connections != 1 {
					t.Error("the connection did not stay")
				}
				if c.want == nil {
					if u.Err() != nil || got.text() != "1 gap 1" && got.text() != "0 gap 0" {
						t.Error(u.Err(), got.text())
					}
					if n := p.released.Load(); n != 0 {
						t.Errorf("%d handles of the program before were released, whatever they stand for now", n)
					}
					if err := s.Shutdown(t.Context()); err != nil {
						t.Errorf("a subscription that the device ended is not one it kept: %v", err)
					}
					return
				}
				select {
				case <-u.Done():
				default:
					t.Errorf("it goes on: %s", got.text())
					return
				}
				if !errors.Is(u.Err(), c.want) || !strings.HasSuffix(got.text(), "gap") {
					t.Error(u.Err(), got.text())
				}
			})
		})
	}
}

// The end, in each state it can find a subscription in.
func TestSessionEnd(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, s *client.Session, u *client.SessionSubscription) error{
		"close": func(_ *testing.T, s *client.Session, _ *client.SessionSubscription) error { return s.Close() },
		"shutdown": func(t *testing.T, s *client.Session, _ *client.SessionSubscription) error {
			return s.Shutdown(t.Context())
		},
		"unsubscribe": func(t *testing.T, _ *client.Session, u *client.SessionSubscription) error {
			return u.Unsubscribe(t.Context())
		},
	} {
		for state, before := range map[string]func(p *plant){
			"running":   func(*plant) {},
			"no device": func(p *plant) { _ = p.Remove(plcAddr); time.Sleep(3 * time.Second) },
			"lost":      func(p *plant) { p.cut(errRefused); time.Sleep(3 * time.Second) },
			"breaking":  func(p *plant) { p.cut(nil) },
		} {
			t.Run(name+" "+state, func(t *testing.T) {
				session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
					var got record
					u := subscribe(t, s, got.add)
					before(p)
					err := end(t, s, u)
					if none := state == "lost" || state == "breaking"; name == "shutdown" && none != (err != nil) || name != "shutdown" && err != nil && (state != "breaking" || !errors.Is(err, client.ErrConnectionLost)) {
						t.Error(err)
					}
					<-u.Done()
					if name == "unsubscribe" != (u.Err() == nil) || u.Err() != nil && !errors.Is(u.Err(), client.ErrClosed) {
						t.Error(u.Err())
					}
					list := got.text()
					if state == "running" && list != "1" {
						t.Errorf("the end was reported as a gap: %s", list)
					}
					time.Sleep(time.Minute)
					got.want(t, list)
					if name == "unsubscribe" {
						return
					}
					if _, err := s.Client(); !errors.Is(err, client.ErrClosed) {
						t.Error(err)
					}
					if _, err := s.WaitClient(t.Context()); !errors.Is(err, client.ErrClosed) {
						t.Error(err)
					}
					if _, err := s.Subscribe(t.Context(), plcAddr, "Main.x", client.SubscribeRequest{}, got.add); !errors.Is(err, client.ErrClosed) {
						t.Error(err)
					}
				})
			})
		}
	}
}

// A handler may end what it belongs to, in a sample and in a gap, and it may fail.
func TestSessionHandler(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(s *client.Session, u *client.SessionSubscription)
		want error
	}{
		"unsubscribe": {func(_ *client.Session, u *client.SessionSubscription) { _ = u.Unsubscribe(context.Background()) }, nil},
		"close":       {func(s *client.Session, _ *client.SessionSubscription) { _ = s.Close() }, client.ErrClosed},
		"shutdown":    {func(s *client.Session, _ *client.SessionSubscription) { _ = s.Shutdown(context.Background()) }, client.ErrClosed},
		"panic":       {func(*client.Session, *client.SessionSubscription) { panic("x") }, client.ErrHandler},
		"goexit":      {func(*client.Session, *client.SessionSubscription) { runtime.Goexit() }, client.ErrHandler},
	} {
		for _, inGap := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s gap=%v", name, inGap), func(t *testing.T) {
				session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
					ready := make(chan *client.SessionSubscription, 1)
					u := subscribe(t, s, func(got client.Update) {
						if (got.Gap != nil) == inGap && (inGap || got.Sample.Data[0] == 2) {
							c.do(s, <-ready)
						}
					})
					ready <- u
					if inGap {
						p.cut(nil)
					} else {
						set(t, p.plc, 2)
					}
					<-u.Done()
					if !errors.Is(u.Err(), c.want) {
						t.Error(u.Err())
					}
				})
			})
		}
	}
}

// A router can accept a connection and answer nothing on it, as the .NET server does
// now and then after a lost connection. The session does not stay with it.
func TestSessionSilent(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		var got record
		u := subscribe(t, s, got.add)
		p.mu.Lock()
		p.silent = true
		p.mu.Unlock()
		p.cut(nil)
		time.Sleep(time.Second) // it has the silent connection now
		c, err := s.WaitClient(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(4 * time.Second) // of the 5 s that a request has
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if err := c.Device(plcAddr).Write(ctx, server.SymbolGroup, 0, []byte{9, 0}); !errors.Is(err, client.ErrTimeout) || c.Err() != nil {
			t.Errorf("a short limit of the caller says nothing: %v, %v", err, c.Err())
		}
		p.mu.Lock()
		p.silent = false
		p.mu.Unlock()
		time.Sleep(5 * time.Second)
		if !errors.Is(c.Err(), client.ErrConnectionLost) {
			t.Error(c.Err())
		}
		got.want(t, "1 gap 1") // and the write was not sent again
		if u.Err() != nil || s.Stats().Connections != 3 {
			t.Errorf("%v, %+v", u.Err(), s.Stats())
		}
		// A connection that has answered before is kept when a request times out.
		if c, err = s.Client(); err != nil {
			t.Fatal(err)
		}
		if err := p.plc.HandleRead(0x1234, func(ctx context.Context, _ server.Request) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Device(plcAddr).Read(t.Context(), 0x1234, 0, 1); err == nil || c.Err() != nil {
			t.Error(err, c.Err())
		}
	})
}

// Only a valid answer to a request shows that the router works: a frame that is just
// marked as an answer does not keep a connection. It makes no difference whether
// somebody still waits for it.
func TestSessionForgedAnswers(t *testing.T) {
	type forge = func(ams.Header, []byte) (ams.Header, []byte)
	type answer struct {
		forge forge
		kept  bool
		ask   func(context.Context, *client.Device) // State when nil
	}
	answers := map[string]answer{
		"right":              {func(h ams.Header, b []byte) (ams.Header, []byte) { return h, b }, true, nil},
		"an error":           {func(h ams.Header, b []byte) (ams.Header, []byte) { return h, []byte{4, 7, 0, 0} }, true, nil},
		"an error, header":   {func(h ams.Header, b []byte) (ams.Header, []byte) { h.ErrorCode = 6; return h, nil }, true, nil},
		"another invoke ID":  {func(h ams.Header, b []byte) (ams.Header, []byte) { h.InvokeID += 1000; return h, b }, false, nil},
		"another command":    {func(h ams.Header, b []byte) (ams.Header, []byte) { h.Command = adscodec.CmdRead; return h, b }, false, nil},
		"another source":     {func(h ams.Header, b []byte) (ams.Header, []byte) { h.Source.Port++; return h, b }, false, nil},
		"another, header":    {func(h ams.Header, b []byte) (ams.Header, []byte) { h.Source.Port++; h.ErrorCode = 6; return h, nil }, false, nil},
		"no return code":     {func(h ams.Header, b []byte) (ams.Header, []byte) { return h, b[:3] }, false, nil},
		"more than asked":    {func(h ams.Header, b []byte) (ams.Header, []byte) { return h, append(b, 0) }, false, nil},
		"for another client": {func(h ams.Header, b []byte) (ams.Header, []byte) { h.Target.Port++; return h, b }, false, nil},
	}
	// Each command with what comes after the return code of a success, as Beckhoff
	// specifies it, and with less or something else.
	for name, c := range map[string]struct {
		ask   func(context.Context, *client.Device)
		right []byte
		wrong [][]byte
	}{
		"state": {nil, []byte{5, 0, 0, 0}, [][]byte{{}, {5, 0}, {5, 0, 0}}},
		"info":  {func(ctx context.Context, d *client.Device) { _, _ = d.Info(ctx) }, make([]byte, 20), [][]byte{{}, make([]byte, 4), make([]byte, 19)}},
		"read": {func(ctx context.Context, d *client.Device) { _, _ = d.Read(ctx, 1, 0, 4) }, []byte{2, 0, 0, 0, 7, 0},
			[][]byte{{}, {0, 0, 0}, {2, 0, 0, 0}, {2, 0, 0, 0, 7}, {1, 0, 0, 0, 7, 0}, {255, 255, 255, 255, 7, 0}}},
		"read nothing": {func(ctx context.Context, d *client.Device) { _, _ = d.Read(ctx, 1, 0, 4) }, []byte{0, 0, 0, 0}, nil},
		"read-write":   {func(ctx context.Context, d *client.Device) { _, _ = d.ReadWrite(ctx, 1, 0, 2, nil) }, []byte{2, 0, 0, 0, 7, 0}, [][]byte{{}, {2, 0, 0, 0}, {3, 0, 0, 0, 7, 0}}},
		"subscribe": {func(ctx context.Context, d *client.Device) {
			_, _ = d.Subscribe(ctx, client.SubscribeRequest{Group: 1, Length: 2}, func(client.Sample) {})
		}, []byte{9, 0, 0, 0}, [][]byte{{}, {9, 0}}},
		"write":   {func(ctx context.Context, d *client.Device) { _ = d.Write(ctx, 1, 0, []byte{1}) }, nil, [][]byte{{0}, {0, 0, 0, 0}}},
		"control": {func(ctx context.Context, d *client.Device) { _ = d.WriteControl(ctx, adscodec.StateRun, 0, nil) }, nil, [][]byte{{0, 0, 0, 0}}},
	} {
		with := func(code byte, b []byte) forge {
			return func(h ams.Header, _ []byte) (ams.Header, []byte) { return h, append([]byte{code, 0, 0, 0}, b...) }
		}
		answers[name] = answer{with(0, c.right), true, c.ask}
		answers[name+", an error"] = answer{with(1, nil), true, c.ask}
		for i, b := range c.wrong {
			answers[fmt.Sprintf("%s, wrong %d", name, i)] = answer{with(0, b), false, c.ask}
		}
	}
	for name, c := range answers {
		if c.ask == nil {
			c.ask = func(ctx context.Context, d *client.Device) { _, _ = d.State(ctx) }
		}
		for _, when := range []string{"on time", "late", "body late"} {
			t.Run(name+", "+when, func(t *testing.T) {
				session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
					p.mu.Lock()
					p.forge = c.forge
					p.mu.Unlock()
					p.cut(nil)
					time.Sleep(time.Second)
					now, err := s.WaitClient(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					limit := 4 * time.Second
					switch when {
					case "late":
						p.delay.Store(int64(2 * time.Second))
						limit = time.Second
					case "body late": // the request ends while its answer is read
						p.mu.Lock()
						p.split = 2 * time.Second
						p.mu.Unlock()
						limit = time.Second
					}
					for range 2 { // the second one finds the reader at the right place
						ctx, cancel := context.WithTimeout(t.Context(), limit/2)
						c.ask(ctx, now.Device(plcAddr))
						cancel()
					}
					p.mu.Lock()
					p.forge = nil
					p.mu.Unlock()
					time.Sleep(time.Minute)
					p.delay.Store(0)
					if kept := now.Err() == nil; kept != c.kept || !kept && !strings.HasSuffix(now.Err().Error(), "no valid answer to any request") {
						t.Errorf("%v, %+v", now.Err(), s.Stats())
					}
				})
			})
		}
	}
}

// A late answer that breaks off says nothing, and ends the connection as any other.
func TestSessionLateAnswerCut(t *testing.T) {
	for _, first := range []int{0, 5, 12} { // of the 24 bytes
		session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
			p.mu.Lock()
			p.forge = func(h ams.Header, b []byte) (ams.Header, []byte) { return h, make([]byte, 24) }
			p.split, p.cutIn, p.first = time.Second, true, first // the client has read the header by then
			p.mu.Unlock()
			p.cut(nil)
			time.Sleep(time.Second)
			c, err := s.WaitClient(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			p.delay.Store(int64(2 * time.Second))
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if _, err := c.Device(plcAddr).Info(ctx); !errors.Is(err, client.ErrTimeout) {
				t.Error(err)
			}
			p.set(errRefused, false)
			time.Sleep(2500 * time.Millisecond)
			if !errors.Is(c.Err(), io.ErrUnexpectedEOF) {
				t.Errorf("after %d bytes: %v", first, c.Err())
			}
			p.delay.Store(0)
		})
	}
}

// An answer in the very moment in which the request ends is its result or is late,
// and the caller gets one or the other.
func TestAnswerAtDeadline(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		p.mu.Lock()
		p.forge = func(h ams.Header, b []byte) (ams.Header, []byte) { return h, b }
		p.mu.Unlock()
		p.cut(nil)
		time.Sleep(time.Second)
		c, err := s.WaitClient(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		p.delay.Store(int64(time.Second))
		var answers, late int
		for range 1000 {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			state, err := c.Device(plcAddr).State(ctx)
			cancel()
			switch {
			case err == nil && state.ADS == adscodec.StateRun:
				answers++
			case errors.Is(err, client.ErrTimeout) && errors.Is(err, client.ErrOutcomeUnknown):
				late++
			default:
				t.Fatal(state, err)
			}
			synctest.Wait()
		}
		if st := c.Stats(); st.Answers != uint64(answers) || st.Unmatched != uint64(late) || st.Pending != 0 || st.Memory != 0 {
			t.Errorf("%d answers, %d late, %+v", answers, late, st)
		}
		p.delay.Store(0)
	})
}

// The statistics have every connection, also one that ended before anybody looked.
func TestSessionStats(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		var got record
		hold := make(chan struct{})
		var u *client.SessionSubscription
		var inHandler client.SessionSubscriptionStats
		u, err := s.Subscribe(t.Context(), plcAddr, "Main.x", client.SubscribeRequest{QueueSamples: 1}, func(up client.Update) {
			got.add(up)
			if up.Gap == nil && up.Sample.Data[0] == 2 {
				<-hold
				inHandler = u.Stats()
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		var requests uint64
		for range 3 { // each connection has some traffic
			c, err := s.WaitClient(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Device(plcAddr).State(t.Context()); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second) // the subscription is back too
			requests += c.Stats().Requests
			p.cut(nil)
			time.Sleep(5 * time.Second)
		}
		c, err := s.Client()
		if err != nil {
			t.Fatal(err)
		}
		if total := s.Stats().Total; total.Requests != requests+c.Stats().Requests || total.Handles != 1 || total.Subscriptions != 1 || total.Pending != 0 || total.Memory != c.Stats().Memory {
			t.Errorf("%+v, the connections before had %d requests, the last one %+v", total, requests, c.Stats())
		}
		for v := range byte(4) { // 2 is with the handler, 3 and 4 are lost, 5 waits
			set(t, p.plc, 2+v)
		}
		if n := u.Stats().Lost; n != 2 {
			t.Errorf("%d lost", n)
		}
		p.cut(nil)
		time.Sleep(5 * time.Second) // the connection ended, its handler did not
		if s := s.Stats(); s.Total.SamplesLost != 2 || s.Total.Handles != 0 || s.Connections != 5 {
			t.Errorf("%+v", s)
		}
		close(hold)
		time.Sleep(5 * time.Second)
		got.want(t, "1 gap 1 gap 1 gap 1 2 gap 5")
		if want := (client.SessionSubscriptionStats{Subscribed: 5, Samples: 6, Gaps: 4, Lost: 2}); u.Stats() != want {
			t.Errorf("%+v", u.Stats())
		}
		if want := (client.SessionSubscriptionStats{Subscribed: 4, Samples: 5, Gaps: 3, Lost: 2}); inHandler != want {
			t.Errorf("in the handler: %+v", inHandler)
		}
		_ = s.Close()
		<-s.Done()
		if total := s.Stats().Total; total.SamplesLost != 2 || total.Pending+total.Subscriptions+total.Handles != 0 || total.Memory != 0 || total.Answers <= requests {
			t.Errorf("at the end: %+v", total)
		}
	})
}

// What was not sent, or was sent a moment ago, says nothing about the router: the
// time counts from the end of the first write, not from the call of the application.
func TestSessionCongested(t *testing.T) {
	for name, c := range map[string]struct {
		stall, answer time.Duration
		callers       int           // concurrent requests of the application
		limit         time.Duration // of each; 0 is that of the client, 5 s
	}{
		"sent late, answered late":           {4 * time.Second, 2 * time.Second, 0, 0},
		"sent late, concurrent requests":     {4 * time.Second, 2 * time.Second, 10, 0},
		"nothing sent within the timeout":    {6 * time.Second, 0, 0, 0},
		"none of many sent in time":          {6 * time.Second, 0, 10, 0},
		"answers come when nobody waits now": {0, 3 * time.Second, 10, time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
				var got record
				if c.limit == 0 { // else only the application asks
					subscribe(t, s, got.add)
				}
				p.mu.Lock()
				p.stall = c.stall
				p.mu.Unlock()
				p.cut(nil)
				time.Sleep(time.Second)
				p.delay.Store(int64(c.answer)) // not before: it would delay the end of the first connection
				now, err := s.WaitClient(t.Context())
				if err != nil {
					t.Error(err)
					return
				}
				var g sync.WaitGroup
				for range c.callers {
					g.Go(func() {
						ctx := t.Context()
						if c.limit > 0 {
							var cancel context.CancelFunc
							ctx, cancel = context.WithTimeout(ctx, c.limit)
							defer cancel()
						}
						_, _ = now.Device(plcAddr).State(ctx)
					})
				}
				g.Wait()
				p.delay.Store(0)
				time.Sleep(time.Minute)
				if now.Err() != nil || s.Stats().Connections != 2 {
					t.Errorf("the connection was given up: %v, %+v", now.Err(), s.Stats())
				}
				if c.limit == 0 && !strings.HasSuffix(got.text(), "gap 1") {
					t.Error(got.text())
				}
			})
		})
	}
}

// An application that closes the client gets another one.
func TestSessionClientClosed(t *testing.T) {
	session(t, counter, func(t *testing.T, _ *plant, s *client.Session) {
		var got record
		subscribe(t, s, got.add)
		c, err := s.Client()
		if err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
		time.Sleep(5 * time.Second)
		got.want(t, "1 gap 1")
		if g := got.interrupted()[0]; !errors.Is(g.Reason, client.ErrConnectionLost) || !errors.Is(g.Reason, client.ErrClosed) {
			t.Error(g.Reason)
		}
	})
}

// A connection that is made while the session closes is closed too.
func TestSessionCloseInDial(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		p.mu.Lock()
		p.dialed = func() {
			go func() { _ = s.Close() }()
			time.Sleep(time.Millisecond)
		}
		p.mu.Unlock()
		p.cut(nil)
		<-s.Done()
		p.mu.Lock()
		defer p.mu.Unlock()
		if len(p.conns) != 2 || !p.conns[1].closed.Load() {
			t.Error(len(p.conns))
		}
	})
}

// A subscription that the device confirms while the session shuts down is removed.
func TestSessionShutdownInSubscribe(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		p.delay.Store(int64(100 * time.Millisecond))
		subscribed := make(chan error, 1)
		go func() {
			_, err := s.Subscribe(t.Context(), plcAddr, "Main.x", client.SubscribeRequest{}, func(client.Update) {})
			subscribed <- err
		}()
		c, err := s.Client()
		if err != nil {
			t.Fatal(err)
		}
		for c.Stats().Requests < 3 { // the handle, the symbol, the subscription
			time.Sleep(time.Millisecond)
		}
		if err := s.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
		if err := <-subscribed; !errors.Is(err, client.ErrClosed) {
			t.Error(err)
		}
	})
}

// Without its revision, nothing tells whether a structure is the same later.
func TestSessionNoRevision(t *testing.T) {
	session(t, func(t *testing.T) *server.Server {
		s := newPLC(t, "ST_X", nil, adscodec.DataType{Name: "ST_X", Size: 2, DataType: 65, Members: []adscodec.DataType{{Name: "a", Type: "INT", DataType: 2, Size: 2}}})
		if err := s.AddSymbol(server.Symbol{Name: "TwinCAT_SystemInfoVarList._AppInfo.OnlineChangeCnt", Type: "INT"}); err != nil {
			t.Fatal(err)
		}
		return s
	}, func(t *testing.T, _ *plant, s *client.Session) {
		if _, err := s.Subscribe(t.Context(), plcAddr, "Main.x", client.SubscribeRequest{}, func(client.Update) {}); !errors.Is(err, client.ErrInvalidAnswer) {
			t.Error(err)
		}
	})
}

// Subscribe tries once, and says why it did not work.
func TestSessionRefuses(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		h := func(client.Update) {}
		try := func(name string, r client.SubscribeRequest, h func(client.Update)) error {
			_, err := s.Subscribe(t.Context(), plcAddr, name, r, h)
			return err
		}
		for name, err := range map[string]error{"handler": try("Main.x", client.SubscribeRequest{}, nil), "group": try("Main.x", client.SubscribeRequest{Group: 1}, h),
			"offset": try("Main.x", client.SubscribeRequest{Offset: 1}, h), "length": try("Main.x", client.SubscribeRequest{Length: 1}, h), "queue": try("Main.x", client.SubscribeRequest{QueueBytes: 1}, h)} {
			if !errors.Is(err, client.ErrNotSent) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if err := try("Main.none", client.SubscribeRequest{}, h); !errors.Is(err, adscodec.CodeSymbolNotFound) {
			t.Error(err)
		}
		p.cut(errRefused)
		synctest.Wait() // a request that is being written when the cut comes has an unknown outcome
		if err := try("Main.x", client.SubscribeRequest{}, h); !errors.Is(err, client.ErrNotSent) || !errors.Is(err, client.ErrConnectionLost) {
			t.Error(err)
		}
	})
	for _, r := range []client.Reconnect{{MinWait: -1}, {MinWait: 2, MaxWait: 1}} {
		if _, err := client.DialSession(t.Context(), "192.0.2.10", r); err == nil {
			t.Errorf("%+v", r)
		}
	}
	calls := 0
	if _, err := client.DialSession(t.Context(), "192.0.2.10", client.Reconnect{}, client.WithDialer(func(context.Context, string, string) (net.Conn, error) {
		calls++
		return nil, errRefused
	})); !errors.Is(err, errRefused) || calls != 1 {
		t.Error(err, calls)
	}
}

// Close ends a wait for a connection, also between two attempts to make one.
func TestSessionWaitClientClose(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		p.cut(errors.New("no route"))
		time.Sleep(10 * time.Second)
		waited := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			defer cancel()
			_, err := s.WaitClient(ctx)
			waited <- err
		}()
		synctest.Wait()
		_ = s.Close()
		synctest.Wait()
		select {
		case err := <-waited:
			if !errors.Is(err, client.ErrClosed) || !errors.Is(err, client.ErrNotSent) {
				t.Error(err)
			}
		default:
			t.Error("Close did not end the wait")
		}
	})
}

// A subscription that is made again repeats no request while nobody knows what the device did
// with the one before: it waits for a late answer, and for the next connection when a router
// says that there is none.
func TestSessionSubscribesOnceOnAConnection(t *testing.T) {
	held := func(p *plant) (n int) {
		for _, c := range p.Clients() {
			n += c.Handles + c.Subscriptions
		}
		return n
	}
	t.Run("answers that are late", func(t *testing.T) {
		session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
			var got record
			u := subscribe(t, s, got.add)
			// A download: the device ends the subscription, and the connection stays. From
			// now on each answer is later than the time of a request.
			p.delay.Store(int64(7 * time.Second))
			if err := errors.Join(p.Remove(plcAddr), p.Add(p.plc)); err != nil {
				t.Fatal(err)
			}
			time.Sleep(40 * time.Second)
			if st := u.Stats(); u.State() != client.SubscriptionUnanswered || st.Unanswered == 0 {
				t.Errorf("while the answers are late: %v, %+v", u.State(), st)
			}
			p.delay.Store(0)
			time.Sleep(time.Minute)
			if u.State() != client.SubscriptionActive {
				t.Error(u.State())
			}
			if st := u.Stats(); u.Err() != nil || st.Unknown != 0 || st.Subscribed != 2 || s.Stats().Connections != 1 || got.text() != "1 gap 1" {
				t.Errorf("%v, %+v, %d connections, %q", u.Err(), st, s.Stats().Connections, got.text())
			}
			if n := held(p); n != 2 {
				t.Errorf("the device has %d handles and notifications, and the subscription has one of each", n)
			}
		})
	})
	t.Run("a router without an answer of the device", func(t *testing.T) {
		session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
			var got record
			u := subscribe(t, s, got.add)
			var asked atomic.Int64
			p.mu.Lock()
			p.forge = func(h ams.Header, _ []byte) (ams.Header, []byte) {
				asked.Add(1)
				h.ErrorCode = uint32(adscodec.CodeDeviceTimeout)
				return h, binary.LittleEndian.AppendUint32(nil, h.ErrorCode)
			}
			p.mu.Unlock()
			p.cut(nil)
			time.Sleep(5 * time.Minute)
			if u.State() != client.SubscriptionUnknown {
				t.Error(u.State())
			}
			if st := u.Stats(); u.Err() != nil || st.Unknown != 1 || st.Subscribed != 1 || asked.Load() != 1 || s.Stats().Connections != 2 {
				t.Errorf("%v, %+v, %d requests on %d connections", u.Err(), st, asked.Load(), s.Stats().Connections)
			}
			// The application decides: with another connection it comes back.
			p.mu.Lock()
			p.forge = nil
			p.mu.Unlock()
			p.cut(nil)
			time.Sleep(time.Minute)
			if st := u.Stats(); u.Err() != nil || st.Unknown != 1 || st.Subscribed != 2 || got.text() != "1 gap 1" || held(p) != 2 {
				t.Errorf("%v, %+v, %q, %d", u.Err(), st, got.text(), held(p))
			}
		})
	})
	t.Run("an answer that does not come", func(t *testing.T) {
		session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
			var got record
			u := subscribe(t, s, got.add)
			if u.State() != client.SubscriptionActive {
				t.Error(u.State())
			}
			// A download, and then a device that takes a day for an answer.
			p.delay.Store(int64(2 * time.Second))
			if err := errors.Join(p.Remove(plcAddr), p.Add(p.plc)); err != nil {
				t.Fatal(err)
			}
			time.Sleep(5 * time.Second)
			if u.State() != client.SubscriptionInterrupted {
				t.Error("before the time of a request is over:", u.State())
			}
			p.delay.Store(int64(24 * time.Hour))
			time.Sleep(time.Hour)
			sent := s.Stats().Total.Requests
			time.Sleep(12 * time.Hour)
			// One request waits for its answer, and none was sent after it.
			if st := u.Stats(); u.State() != client.SubscriptionUnanswered || st.Unanswered != 1 || st.Unknown != 0 || st.Subscribed != 1 ||
				s.Stats().Connections != 1 || s.Stats().Total.Requests != sent || u.Err() != nil || got.text() != "1 gap" {
				t.Errorf("%v, %+v, %+v, %q", u.State(), st, s.Stats(), got.text())
			}
			// The answer comes after all, and says what the device did.
			p.delay.Store(0)
			time.Sleep(12 * time.Hour)
			if st := u.Stats(); u.State() != client.SubscriptionActive || st.Subscribed != 2 || st.Unanswered != 1 || s.Stats().Connections != 1 {
				t.Errorf("%v, %+v, %+v", u.State(), st, s.Stats())
			}
			_ = u.Unsubscribe(t.Context())
			if u.State() != client.SubscriptionEnded {
				t.Error(u.State())
			}
			<-u.Done()
			if u.State() != client.SubscriptionEnded || client.SubscriptionState(9).String() != "SubscriptionState(9)" || client.SubscriptionUnknown.String() != "unknown" {
				t.Error(u.State())
			}
		})
	})
	t.Run("it ends while it waits", func(t *testing.T) {
		session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
			u := subscribe(t, s, func(client.Update) {})
			p.mu.Lock()
			p.forge = func(h ams.Header, _ []byte) (ams.Header, []byte) {
				return h, binary.LittleEndian.AppendUint32(nil, uint32(adscodec.CodeDeviceTimeout))
			}
			p.mu.Unlock()
			p.cut(nil)
			time.Sleep(time.Minute)
			_ = u.Unsubscribe(t.Context())
			select {
			case <-u.Done():
			case <-time.After(time.Minute):
				t.Error("it does not end")
			}
			if st := u.Stats(); st.Unknown != 1 {
				t.Errorf("%+v", st)
			}
		})
	})
}

// A handler that does not return keeps its connection. The session does not make one
// after the other beside them without end.
func TestSessionUnfinishedConnections(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		release := make(chan struct{})
		var running atomic.Int32
		for range client.MaxUnfinished {
			c, err := s.WaitClient(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			before := running.Load()
			if _, err := c.Device(plcAddr).Subscribe(t.Context(), client.SubscribeRequest{Group: server.SymbolGroup, Length: 2}, func(client.Sample) {
				running.Add(1)
				<-release
			}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			if running.Load() != before+1 {
				t.Fatal("the handler does not run")
			}
			p.cut(nil)
			time.Sleep(time.Second)
		}
		time.Sleep(10 * time.Minute)
		made := len(p.attempts())
		if made != client.MaxUnfinished {
			t.Errorf("%d connections, while %d of them wait for a handler", made, client.MaxUnfinished)
		}
		if st := s.Stats(); st.Unfinished != client.MaxUnfinished || st.Connections != client.MaxUnfinished {
			t.Errorf("%+v", st)
		}
		if _, err := s.Client(); !errors.Is(err, client.ErrConnectionLost) || !errors.Is(err, client.ErrNotSent) || !strings.Contains(err.Error(), "have not ended") {
			t.Error(err)
		}
		close(release)
		c, err := s.WaitClient(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Device(plcAddr).State(t.Context()); err != nil {
			t.Error(err)
		}
		if st := s.Stats(); st.Unfinished != 0 || st.Connections != client.MaxUnfinished+1 {
			t.Errorf("%+v", st)
		}
	})
}

// The state of a session can be read and waited for.
func TestSessionStatus(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		first := s.Status()
		if first.State != client.SessionConnected || first.Err != nil || first.Connections != 1 || first.State.String() != "connected" {
			t.Errorf("%+v", first)
		}
		p.cut(errRefused)
		select {
		case <-first.Changed:
		case <-time.After(time.Minute):
			t.Fatal("nothing changed when the connection was lost")
		}
		time.Sleep(5 * time.Second)
		lost := s.Status()
		if lost.State != client.SessionReconnecting || !errors.Is(lost.Err, client.ErrConnectionLost) || !errors.Is(lost.Err, errRefused) || lost.Connections != 1 || lost.State.String() != "reconnecting" {
			t.Errorf("%+v", lost)
		}
		p.set(nil, false)
		for st := lost; st.State != client.SessionConnected; st = s.Status() {
			select {
			case <-st.Changed:
			case <-time.After(10 * time.Minute):
				t.Fatal("nothing changed when the connection was made again")
			}
		}
		if again := s.Status(); again.Err != nil || again.Connections != 2 {
			t.Errorf("%+v", again)
		}
		again := s.Status()
		_ = s.Close()
		<-again.Changed
		if closed := s.Status(); closed.State != client.SessionClosed || !errors.Is(closed.Err, client.ErrClosed) || closed.State.String() != "closed" {
			t.Errorf("%+v", closed)
		}
		if client.SessionState(9).String() != "SessionState(9)" {
			t.Error(client.SessionState(9))
		}
	})
}

// A subscription that was ended says so at once, also in its handler, which still runs.
func TestSessionSubscriptionStateInHandler(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		ready := make(chan *client.SessionSubscription, 1)
		var inHandler atomic.Int32
		u := subscribe(t, s, func(got client.Update) {
			if got.Gap == nil && got.Sample.Data[0] == 2 {
				u := <-ready
				_ = u.Unsubscribe(context.Background())
				inHandler.Store(int32(u.State()))
			}
		})
		ready <- u
		set(t, p.plc, 2)
		<-u.Done()
		if got := client.SubscriptionState(inHandler.Load()); got != client.SubscriptionEnded || u.State() != client.SubscriptionEnded {
			t.Error(got, u.State())
		}
	})
}

// The total of a session is the sum of what its connections count, also of what they
// count after they have ended: the requests that were on their way when a connection was
// cut, and one that is asked of a connection that is gone. Nothing is counted twice.
func TestSessionTotalIsThatOfItsConnections(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		const waiting = 16
		var all []*client.Client
		for range 4 {
			c, err := s.WaitClient(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, c)
			d := c.Device(plcAddr)
			if _, err := d.State(t.Context()); err != nil {
				t.Fatal(err)
			}
			p.delay.Store(int64(time.Second)) // the answers come late
			var wg sync.WaitGroup
			for range waiting {
				wg.Go(func() { _, _ = d.State(t.Context()) })
			}
			synctest.Wait() // they are on their way
			p.cut(nil)
			total := s.Stats().Total
			wg.Wait()
			if _, err := d.State(t.Context()); !errors.Is(err, client.ErrConnectionLost) && !errors.Is(err, client.ErrClosed) { // of a connection that is gone
				t.Error(err)
			}
			p.delay.Store(0)
			if after := s.Stats().Total; after.ConnectionLost < total.ConnectionLost {
				t.Errorf("%d requests lost, and %d before", after.ConnectionLost, total.ConnectionLost)
			}
			time.Sleep(5 * time.Second)
		}
		if c, err := s.WaitClient(t.Context()); err != nil {
			t.Fatal(err)
		} else if !slices.Contains(all, c) {
			all = append(all, c)
		}
		var sum client.Stats
		for _, c := range all {
			st := c.Stats()
			sum.Requests, sum.Answers = sum.Requests+st.Requests, sum.Answers+st.Answers
			sum.DeviceErrors, sum.Timeouts, sum.Cancelled = sum.DeviceErrors+st.DeviceErrors, sum.Timeouts+st.Timeouts, sum.Cancelled+st.Cancelled
			sum.ConnectionLost, sum.NotSent, sum.Invalid = sum.ConnectionLost+st.ConnectionLost, sum.NotSent+st.NotSent, sum.Invalid+st.Invalid
			sum.AnswerTime.Count += st.AnswerTime.Count
		}
		total := s.Stats().Total
		got := client.Stats{Requests: total.Requests, Answers: total.Answers, DeviceErrors: total.DeviceErrors, Timeouts: total.Timeouts, Cancelled: total.Cancelled,
			ConnectionLost: total.ConnectionLost, NotSent: total.NotSent, Invalid: total.Invalid}
		got.AnswerTime.Count = total.AnswerTime.Count
		if got != sum || sum.ConnectionLost < 4*(waiting+1) {
			t.Errorf("the session counts %+v, and its connections %+v", got, sum)
		}
	})
}

// Shutdown of a session returns when its context ends at the latest, in every state of
// the session: with a handler that does not return, with a device that does not answer,
// and without a connection while the next one is made.
func TestSessionShutdownTakesNoLongerThanItsContext(t *testing.T) {
	for name, state := range map[string]func(t *testing.T, p *plant, s *client.Session, hold chan struct{}){
		"idle": func(*testing.T, *plant, *client.Session, chan struct{}) {},
		"a handler that does not return": func(t *testing.T, p *plant, s *client.Session, hold chan struct{}) {
			if _, err := s.Subscribe(t.Context(), plcAddr, "Main.x", client.SubscribeRequest{}, func(client.Update) { <-hold }); err != nil {
				t.Fatal(err)
			}
			set(t, p.plc, 7)
		},
		"a device that does not answer": func(_ *testing.T, p *plant, _ *client.Session, _ chan struct{}) {
			p.delay.Store(int64(time.Hour))
		},
		"a request on its way": func(t *testing.T, p *plant, s *client.Session, _ chan struct{}) {
			c, err := s.Client()
			if err != nil {
				t.Fatal(err)
			}
			p.delay.Store(int64(time.Hour))
			go func() { _, _ = c.Device(plcAddr).State(t.Context()) }()
		},
		"no connection": func(_ *testing.T, p *plant, _ *client.Session, _ chan struct{}) {
			p.cut(errors.New("no route"))
		},
		"the connection has just ended": func(_ *testing.T, p *plant, _ *client.Session, _ chan struct{}) {
			p.cut(nil)
		},
		"a new connection that is not made yet": func(_ *testing.T, p *plant, _ *client.Session, hold chan struct{}) {
			p.mu.Lock()
			p.dialed = func() { <-hold }
			p.mu.Unlock()
			p.cut(nil)
		},
	} {
		for _, within := range []time.Duration{0, 300 * time.Millisecond} {
			session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
				hold := make(chan struct{})
				defer close(hold)
				state(t, p, s, hold)
				if name != "the connection has just ended" {
					time.Sleep(1500 * time.Millisecond)
				}
				ctx, cancel := context.WithTimeout(t.Context(), within)
				defer cancel()
				start := time.Now()
				_ = s.Shutdown(ctx)
				if took := time.Since(start); took > within {
					t.Errorf("%s: Shutdown with %v took %v", name, within, took)
				}
				if _, err := s.Client(); !errors.Is(err, client.ErrClosed) {
					t.Errorf("%s: after Shutdown: %v", name, err)
				}
				p.delay.Store(0)
			})
		}
	}
}

// Shutdown of the connection of a session, too, takes no longer than its context while a
// handler of a subscription does not return.
func TestClientShutdownWithAHandlerThatDoesNotReturn(t *testing.T) {
	for _, within := range []time.Duration{0, 300 * time.Millisecond} {
		session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
			hold := make(chan struct{})
			defer close(hold)
			if _, err := s.Subscribe(t.Context(), plcAddr, "Main.x", client.SubscribeRequest{}, func(client.Update) { <-hold }); err != nil {
				t.Fatal(err)
			}
			set(t, p.plc, 7)
			time.Sleep(1500 * time.Millisecond) // the handler has it
			c, err := s.Client()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), within)
			defer cancel()
			start := time.Now()
			_ = c.Shutdown(ctx)
			if took := time.Since(start); took > within || c.Err() == nil {
				t.Errorf("Shutdown with %v took %v, and the connection: %v", within, took, c.Err())
			}
			p.cut(errors.New("no route")) // the session makes no other one
		})
	}
}

// A Shutdown during another one takes part in it: the device confirms the removal of the
// subscriptions, and both say so. One with less time ends both.
func TestSessionShutdownTogether(t *testing.T) {
	for _, within := range []time.Duration{time.Minute, time.Second} {
		session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
			if _, err := s.Subscribe(t.Context(), plcAddr, "Main.x", client.SubscribeRequest{}, func(client.Update) {}); err != nil {
				t.Fatal(err)
			}
			p.delay.Store(int64(2 * time.Second))
			first := make(chan error, 1)
			start := time.Now()
			go func() { first <- s.Shutdown(context.Background()) }()
			synctest.Wait()
			ctx, cancel := context.WithTimeout(t.Context(), within)
			defer cancel()
			second := s.Shutdown(ctx)
			cut := within == time.Second
			// Two seconds at least for the answer of the device.
			if took := time.Since(start); (took >= 2*time.Second) == cut || took > within {
				t.Errorf("with %v: after %v", within, took)
			}
			for _, err := range []error{second, <-first} {
				if (err != nil) != cut || errors.Is(err, client.ErrNotSent) {
					t.Errorf("with %v: %v", within, err)
				}
			}
			if err := s.Shutdown(t.Context()); !errors.Is(err, client.ErrNotSent) || !errors.Is(err, client.ErrClosed) {
				t.Error("again:", err)
			}
			p.delay.Store(0)
		})
	}
}
