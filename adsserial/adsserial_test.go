// SPDX-License-Identifier: MIT

package adsserial

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

// The example of Beckhoff: https://infosys.beckhoff.com/content/1033/tcadscommon/12441294091.html
func TestExample(t *testing.T) {
	answer := unhex("C0A8649C0101 0180 C0A864AE0101 2103 0200 0500 0A000000 00000000 07000000 00000000 02000000 AF27")
	for _, v := range []struct {
		f    frame
		want []byte
	}{
		{frame{cookie: cookieAck, number: 6}, unhex("015A00000600 675A")},
		{frame{cookie: cookieData, number: 0xEC, data: answer}, append(append(unhex("01A50000EC2A"), answer...), 0x04, 0xA9)},
	} {
		if got := v.f.append(nil); !bytes.Equal(got, v.want) {
			t.Errorf("% X, want % X", got, v.want)
		}
		f, rest, ok := next(v.want)
		if !ok || len(rest) != 0 || f.cookie != v.f.cookie || f.number != v.f.number || !bytes.Equal(f.data, v.f.data) {
			t.Errorf("%+v, %d left, %v", f, len(rest), ok)
		}
	}
}

// A frame is found behind anything that is none.
func TestNext(t *testing.T) {
	whole := frame{cookie: cookieData, from: 1, to: 2, number: 3, data: []byte("data")}.append(nil)
	damaged := bytes.Clone(whole)
	damaged[7]++
	for name, before := range map[string][]byte{
		"noise": []byte("\x00\xff\x01\x03\x01"), "a damaged frame": damaged, "a confirmation with data": {1, 0x5A, 0, 0, 0, 4}, "nothing": nil,
	} {
		b := append(bytes.Clone(before), whole...)
		for cut := len(before); cut < len(b); cut++ {
			if f, rest, ok := next(b[:cut]); ok || len(rest) > cut {
				t.Errorf("%s: a frame in %d of %d bytes: %+v", name, cut, len(b), f)
			}
		}
		if f, rest, ok := next(append(b, 9)); !ok || !bytes.Equal(rest, []byte{9}) || f.from != 1 || f.to != 2 || f.number != 3 || string(f.data) != "data" {
			t.Errorf("%s: %+v, % x, %v", name, f, rest, ok)
		}
	}
}

func FuzzNext(f *testing.F) {
	f.Add(frame{cookie: cookieData, data: []byte("data")}.append(nil))
	f.Add(unhex("015A00000600675A"))
	f.Add([]byte{1, 0xA5, 0, 0, 0, 255})
	f.Fuzz(func(t *testing.T, b []byte) {
		for {
			got, rest, ok := next(b)
			if !ok {
				if len(rest) >= maxUser+overhead {
					t.Fatalf("%d bytes are no frame and are kept", len(rest))
				}
				return
			}
			again := got.append(nil)
			if !bytes.HasSuffix(b[:len(b)-len(rest)], again) {
				t.Fatalf("% x became % x", b, again)
			}
			b = rest
		}
	})
}

// line is a serial line in memory. Each side has a port at a time.
type line struct {
	mu     sync.Mutex
	change func(from int, b []byte) []byte // what arrives of b
	in     [2]chan []byte
	opened [2]int
}

func newLine() *line {
	return &line{in: [2]chan []byte{make(chan []byte, 1000), make(chan []byte, 1000)}}
}

func (l *line) set(change func(from int, b []byte) []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.change = change
}

func (l *line) side(n int) Open {
	return func(context.Context) (io.ReadWriteCloser, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.opened[n]++
		return &port{l: l, n: n, done: make(chan struct{})}, nil
	}
}

type port struct {
	l    *line
	n    int
	left []byte
	done chan struct{}
	once sync.Once
}

func (p *port) Read(b []byte) (int, error) {
	if len(p.left) == 0 {
		select {
		case p.left = <-p.l.in[p.n]:
		case <-p.done:
			return 0, errors.New("the port is closed")
		}
	}
	n := copy(b, p.left)
	p.left = p.left[n:]
	return n, nil
}

func (p *port) Write(b []byte) (int, error) {
	p.l.mu.Lock()
	defer p.l.mu.Unlock()
	arrives := bytes.Clone(b)
	if p.l.change != nil {
		arrives = p.l.change(p.n, arrives)
	}
	if len(arrives) > 0 {
		p.l.in[1-p.n] <- arrives
	}
	return len(b), nil
}

func (p *port) Close() error { p.once.Do(func() { close(p.done) }); return nil }

var (
	deviceID = ams.NetID{192, 0, 2, 1, 1, 1}
	clientID = ams.NetID{192, 0, 2, 2, 1, 1}
	local    = client.WithLocalAddr(ams.Addr{NetID: clientID, Port: 33000})
)

func works(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

type bench struct {
	*line
	s      *server.Server
	writes int
}

// run gives the test a device at one end of a line, in a bubble.
func run(t *testing.T, cfg Config, test func(t *testing.T, b *bench)) {
	synctest.Test(t, func(t *testing.T) {
		b := &bench{line: newLine()}
		s, err := server.New(ams.Addr{NetID: deviceID, Port: 851}, server.WithPeer(clientID))
		works(t, "server", err)
		b.s = s
		works(t, "symbol", s.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Data: []byte{7, 0}, Writable: true}))
		works(t, "symbol", s.AddSymbol(server.Symbol{Name: "Main.y", Type: "INT", Data: []byte{8, 0}}))
		works(t, "handler", s.HandleChange(0x100, func(context.Context, server.Request) ([]byte, error) { b.writes++; return nil, nil }))
		ln, err := Listen(t.Context(), b.side(0), cfg, clientID)
		works(t, "listen", err)
		served := make(chan error, 1)
		go func() { served <- s.Serve(ln) }()
		synctest.Wait()
		test(t, b)
		_ = s.Close()
		if err := <-served; !errors.Is(err, server.ErrClosed) {
			t.Error("serve:", err)
		}
	})
}

func (b *bench) dial(t *testing.T, cfg Config) (*client.Client, *client.Device) {
	t.Helper()
	c, err := Dial(t.Context(), b.side(1), cfg, local)
	works(t, "dial", err)
	t.Cleanup(func() { _ = c.Close() })
	return c, c.Device(ams.Addr{NetID: deviceID, Port: 851})
}

func TestClientAndServer(t *testing.T) {
	run(t, Config{Address: 1, Peer: 2}, func(t *testing.T, b *bench) {
		// Pieces and noise change nothing.
		b.set(func(_ int, d []byte) []byte { return append([]byte{0, 0xFF}, d...) })
		c, d := b.dial(t, Config{Address: 2, Peer: 1})
		if a := c.LocalAddr(); a.NetID != clientID {
			t.Error(a)
		}
		works(t, "write", client.Write(t.Context(), d, "Main.x", int16(300)))
		if v, err := client.Read[int16](t.Context(), d, "Main.x"); err != nil || v != 300 {
			t.Error(v, err)
		}
		if v, err := client.ReadMany[int16](t.Context(), d, []string{"Main.x", "Main.y"}); err != nil || v[0] != 300 || v[1] != 8 {
			t.Error(v, err)
		}
		all, err := d.Symbols(t.Context())
		if err != nil || len(all) != 2 {
			t.Error(all, err)
		}
		got := make(chan byte, 10)
		_, err = d.Subscribe(t.Context(), client.SubscribeRequest{Group: all[0].Group, Offset: all[0].Offset, Length: 2, Cycle: 10 * time.Millisecond, Mode: adscodec.TransOnChange}, func(s client.Sample) { got <- s.Data[0] })
		works(t, "subscribe", err)
		<-got
		works(t, "set", b.s.SetValue("Main.x", []byte{9, 0}))
		if v := <-got; v != 9 {
			t.Error("sample", v)
		}
		// More than 256 frames: the number begins again.
		for range 300 {
			if _, err := d.State(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		most := make([]byte, MaxData-12)
		works(t, "the longest", d.Write(t.Context(), 0x100, 0, most))
		if err := d.Write(t.Context(), 0x100, 0, append(most, 0)); !errors.Is(err, client.ErrNotSent) {
			t.Error("a longer one:", err)
		}
		if b.writes != 1 {
			t.Error(b.writes, "writes")
		}
	})
}

// drop loses the first n frames of a kind that one side sends.
func drop(side int, cookie uint16, n int) func(int, []byte) []byte {
	return func(from int, d []byte) []byte {
		if f, _, _ := next(d); from == side && f.cookie == cookie && n > 0 {
			n--
			return nil
		}
		return d
	}
}

// A lost confirmation leaves the outcome open, and nothing is sent again unless Repeats says
// so. Then the other end throws away what it has.
func TestLostConfirmation(t *testing.T) {
	run(t, Config{}, func(t *testing.T, b *bench) {
		c, d := b.dial(t, Config{})
		synctest.Wait()
		b.set(drop(0, cookieAck, 1))
		// The answer comes, and the connection ends as its frame was not confirmed.
		works(t, "write", d.Write(t.Context(), 0x100, 0, nil))
		time.Sleep(time.Second)
		synctest.Wait()
		if _, err := d.State(t.Context()); !errors.Is(err, ErrNoAcknowledge) || !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		_ = c.Close()
		if b.writes != 1 {
			t.Error(b.writes, "writes")
		}

		_, d = b.dial(t, Config{Repeats: 2, Idle: 10 * time.Second})
		synctest.Wait()
		b.set(drop(0, cookieAck, 2))
		works(t, "write", d.Write(t.Context(), 0x100, 0, nil))
		time.Sleep(3 * time.Second)
		if _, err := d.State(t.Context()); err != nil {
			t.Error(err)
		}
		if b.writes != 2 {
			t.Error(b.writes, "writes")
		}

		// The request is lost each time.
		b.set(drop(1, cookieData, 3))
		if err := d.Write(t.Context(), 0x100, 0, nil); !errors.Is(err, ErrNoAcknowledge) || errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		if b.writes != 2 {
			t.Error(b.writes, "writes")
		}
	})
}

// Nothing confirms the reset with which a connection begins. When it is lost, the other end
// goes on with the numbers of the connection before: it does not take the first request, or
// takes it for the last one of that connection, confirms it and throws it away. The request
// fails and is not carried out, and the next connection works. The client does not send the
// reset again with the request, which could have been carried out by then.
func TestLostReset(t *testing.T) {
	for before, want := range map[int]error{1: client.ErrTimeout, 2: ErrNoAcknowledge} {
		run(t, Config{}, func(t *testing.T, b *bench) {
			c, d := b.dial(t, Config{})
			for range before {
				works(t, "write", d.Write(t.Context(), 0x100, 0, nil))
			}
			works(t, "close", c.Close())

			b.set(drop(1, cookieReset, 1))
			c, d = b.dial(t, Config{Repeats: 3})
			if err := d.Write(t.Context(), 0x100, 0, nil); !errors.Is(err, want) || errors.Is(err, client.ErrNotSent) {
				t.Errorf("after %d requests: %v, want %v", before, err, want)
			}
			_ = c.Close()
			if b.writes != before {
				t.Errorf("%d writes, want %d", b.writes, before)
			}
			_, d = b.dial(t, Config{Repeats: 3})
			works(t, "write", d.Write(t.Context(), 0x100, 0, nil))
			if b.writes != before+1 {
				t.Errorf("%d writes, want %d", b.writes, before+1)
			}
		})
	}
}

// loses loses the first confirmation that each side sends.
func loses() func(int, []byte) []byte {
	left := [2]int{1, 1}
	return func(from int, d []byte) []byte {
		if f, _, ok := next(d); ok && f.cookie == cookieAck && left[from] > 0 {
			left[from]--
			return nil
		}
		return d
	}
}

// A frame that is sent again is thrown away also when the connection of the device began
// again in between: the request is carried out once.
func TestRepeatAfterNewConnection(t *testing.T) {
	for name, cfg := range map[string][2]Config{
		"the device gives up first": {{AckTimeout: 200 * time.Millisecond}, {Repeats: 1, Idle: 10 * time.Second}},
		"the same times":            {{}, {Repeats: 1, Idle: 10 * time.Second}},
		"the client waits longer":   {{}, {Repeats: 1, AckTimeout: 2 * time.Second, Idle: 10 * time.Second}},
	} {
		t.Run(name, func(t *testing.T) {
			run(t, cfg[0], func(t *testing.T, b *bench) {
				_, d := b.dial(t, cfg[1])
				synctest.Wait()
				b.set(loses())
				_ = d.Write(t.Context(), 0x100, 0, []byte{1}) // the outcome is open
				time.Sleep(5 * time.Second)
				synctest.Wait()
				if b.writes != 1 {
					t.Error(b.writes, "writes")
				}
				b.mu.Lock()
				opened := b.opened[0]
				b.mu.Unlock()
				if opened < 2 {
					t.Error("the device kept its connection")
				}
			})
		})
	}
}

// What a connection knows of the frames that came is that of the line: the next connection
// of a listener or of a session has it, until a reset or a time without frames.
func TestNumbersOfTheLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLine()
		ln, err := Listen(t.Context(), l.side(0), Config{}, clientID)
		works(t, "listen", err)
		defer func() { _ = ln.Close() }()
		there, _ := l.side(1)(t.Context())
		reset := frame{cookie: cookieReset}
		for _, step := range []struct {
			sends   []byte
			arrives string
		}{
			{data(7, "a request"), "a request"},
			{data(7, "a request"), ""}, // again: thrown away
			{append(reset.append(nil), data(7, "after a reset")...), "after a reset"},
		} {
			c, err := ln.Accept()
			works(t, "accept", err)
			p := raw{there, t, c.(*conn)}
			p.wants(reset)
			p.sends(step.sends...)
			p.wants(ack(7))
			if step.arrives != "" {
				p.arrives(step.arrives)
			} else if err := c.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				t.Error(err)
			} else if _, err := c.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Error("a frame that came twice was given on:", err)
			}
			_ = c.Close()
			if _, err := c.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
				t.Error("after the end:", err)
			}
		}
	})
}

// A reset of the other end says that it does not know any more what it has: a frame is not
// sent again then, and the outcome is open.
func TestNoRepeatAfterReset(t *testing.T) {
	short := append([]byte{0, 0, 1, 0, 0, 0}, 'x')
	play(t, Config{Repeats: 3, Idle: time.Minute}, func(p raw) {
		_, err := p.c.Write(short)
		works(t, "write", err)
		sent := frame{cookie: cookieData, data: []byte("x")}
		p.wants(sent)
		time.Sleep(time.Second)
		p.wants(sent) // nothing was heard
		p.sends(frame{cookie: cookieReset}.append(nil)...)
		time.Sleep(time.Second)
		p.wants(frame{cookie: cookieReset})
		if _, err := p.c.Read(make([]byte, 1)); !errors.Is(err, ErrNoAcknowledge) || !strings.Contains(err.Error(), "sent 2 times") {
			t.Error(err)
		}
	})
}

// raw is a port that the test plays, against a connection of the package.
type raw struct {
	io.ReadWriteCloser
	t *testing.T
	c *conn
}

func play(t *testing.T, cfg Config, test func(p raw)) {
	synctest.Test(t, func(t *testing.T) {
		cfg, err := cfg.prepare()
		works(t, "config", err)
		l := newLine()
		here, _ := l.side(0)(t.Context())
		there, _ := l.side(1)(t.Context())
		c := open(here, cfg, clientID, &numbers{})
		p := raw{there, t, c}
		p.wants(frame{cookie: cookieReset, to: cfg.Peer, from: cfg.Address})
		test(p)
		_ = c.Close()
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Error("a closed connection can be read")
		}
	})
}

func (p raw) sends(b ...byte) {
	p.t.Helper()
	_, err := p.Write(b)
	works(p.t, "send", err)
	synctest.Wait()
}

func (p raw) wants(want ...frame) {
	p.t.Helper()
	synctest.Wait()
	for _, w := range want {
		b := make([]byte, 300)
		n, err := p.Read(b)
		if works(p.t, "read", err); !bytes.Equal(b[:n], w.append(nil)) {
			p.t.Errorf("% X, want % X", b[:n], w.append(nil))
		}
	}
	if left := p.ReadWriteCloser.(*port); len(left.l.in[left.n]) != 0 {
		p.t.Errorf("more came: % X", <-left.l.in[left.n])
	}
}

func (p raw) arrives(want string) {
	p.t.Helper()
	b := make([]byte, tcpHead+len(want))
	_, err := io.ReadFull(p.c, b)
	if works(p.t, "arrive", err); string(b[tcpHead:]) != want || int(b[2]) != len(want) {
		p.t.Errorf("% X, want %q", b, want)
	}
}

func data(number byte, s string) []byte {
	return frame{cookie: cookieData, number: number, data: []byte(s)}.append(nil)
}

func ack(number byte) frame { return frame{cookie: cookieAck, number: number} }

func TestNumbers(t *testing.T) {
	play(t, Config{}, func(p raw) {
		p.sends(data(200, "any at first")...)
		p.wants(ack(200))
		p.arrives("any at first")
		p.sends(data(200, "any at first")...) // it was sent again
		p.wants(ack(200))
		p.sends(data(202, "one is missing")...)
		p.wants()
		p.sends(data(201, "the next")...)
		p.wants(ack(201))
		p.arrives("the next")
		p.sends(frame{cookie: cookieReset}.append(nil)...)
		p.sends(data(9, "any after a reset")...)
		p.wants(ack(9))
		p.arrives("any after a reset")
		time.Sleep(10 * time.Second)
		p.sends(data(50, "any after a while")...)
		p.wants(ack(50))
		p.arrives("any after a while")
		p.sends(frame{cookie: cookieData, to: 5, number: 51}.append(nil)...) // for somebody else
		p.wants()
	})
}

// The rest of a frame that was cut does not hide the next one.
func TestCutFrame(t *testing.T) {
	play(t, Config{}, func(p raw) {
		whole := data(0, "in two parts")
		p.sends(whole[:9]...)
		p.sends(whole[9:]...)
		p.wants(ack(0))
		p.arrives("in two parts")
		p.sends(data(1, "cut")[:7]...)
		time.Sleep(time.Second)
		p.sends(data(1, "whole")...)
		p.wants(ack(1))
		p.arrives("whole")
	})
}

// What nobody reads is confirmed as long as there is room.
func TestNobodyReads(t *testing.T) {
	play(t, Config{}, func(p raw) {
		p.sends(data(0, "waits in hand")...)
		p.wants(ack(0))
		for i := range queued {
			p.sends(data(byte(i+1), "waits")...)
			p.wants(ack(byte(i + 1)))
		}
		p.sends(data(1, "no room")...)
		p.wants()
		p.arrives("waits in hand")
		synctest.Wait()
		p.sends(data(1, "again")...)
		p.wants(ack(1))
	})
}

func TestEnds(t *testing.T) {
	long := append([]byte{0, 0, 0, 1, 0, 0}, make([]byte, 256)...)
	short := append([]byte{0, 0, 1, 0, 0, 0}, 'x')
	ends := func(p raw, want error) {
		p.t.Helper()
		if _, err := p.c.Read(make([]byte, 1)); !errors.Is(err, want) {
			p.t.Errorf("read: %v, want %v", err, want)
		}
		if _, err := p.c.Write(short); !errors.Is(err, want) {
			p.t.Errorf("write: %v, want %v", err, want)
		}
		if err := errors.Join(p.c.SetReadDeadline(time.Now()), p.c.SetWriteDeadline(time.Now())); !errors.Is(err, want) {
			p.t.Errorf("deadline: %v, want %v", err, want)
		}
	}
	play(t, Config{}, func(p raw) {
		_, _ = p.c.Write(long)
		ends(p, ErrTooLong)
	})
	play(t, Config{Repeats: 1}, func(p raw) {
		_, err := p.c.Write(short)
		works(t, "write", err)
		sent := frame{cookie: cookieData, data: []byte("x")}
		p.wants(sent)
		p.sends(ack(7).append(nil)...) // another number
		time.Sleep(time.Second)
		p.wants(sent)
		time.Sleep(time.Second)
		p.wants(frame{cookie: cookieReset})
		ends(p, ErrNoAcknowledge)
	})
	play(t, Config{}, func(p raw) { // while it waits for a confirmation
		_, err := p.c.Write(short)
		works(t, "write", err)
		p.wants(frame{cookie: cookieData, data: []byte("x")})
	})
	play(t, Config{}, func(p raw) { // more confirmations than anybody waits for
		p.sends(ack(1).append(ack(2).append(nil))...)
		p.wants()
	})
	play(t, Config{}, func(p raw) { // in the middle of a frame
		_, err := p.c.Write(short[:tcpHead])
		works(t, "write", err)
	})
	play(t, Config{}, func(p raw) {
		p.sends(data(0, "nobody reads it")...)
		p.wants(ack(0))
	})
}

// broken is a port that fails.
type broken struct {
	io.ReadWriteCloser
	good int // writes that succeed
}

var errBroken = errors.New("broken")

func (b *broken) Write(d []byte) (int, error) {
	if b.good--; b.good < 0 {
		return 0, errBroken
	}
	if b.good == 0 {
		return len(d) - 1, nil
	}
	return b.ReadWriteCloser.Write(d)
}

func TestBrokenPort(t *testing.T) {
	for good, want := range []error{errBroken, io.ErrShortWrite, io.ErrShortWrite, io.ErrShortWrite} {
		synctest.Test(t, func(t *testing.T) {
			l := newLine()
			here, _ := l.side(0)(t.Context())
			cfg, _ := Config{}.prepare()
			c := open(&broken{here, good}, cfg, clientID, &numbers{})
			synctest.Wait()
			switch good {
			case 3: // the confirmation fails
				l.in[0] <- data(0, "x")
				synctest.Wait()
				l.in[0] <- data(1, "y")
				synctest.Wait()
			case 2:
				_, _ = c.Write(append([]byte{0, 0, 1, 0, 0, 0}, 'x'))
			}
			var err error
			for b := make([]byte, 7); err == nil; {
				_, err = c.Read(b)
			}
			if !errors.Is(err, want) {
				t.Errorf("%d good writes: %v, want %v", good, err, want)
			}
			_ = c.Close()
		})
	}
}

func TestSession(t *testing.T) {
	run(t, Config{}, func(t *testing.T, b *bench) {
		s, err := DialSession(t.Context(), b.side(1), Config{}, client.Reconnect{}, local)
		works(t, "session", err)
		defer func() { _ = s.Close() }()
		write := func() error {
			c, err := s.WaitClient(t.Context())
			works(t, "client", err)
			return c.Device(ams.Addr{NetID: deviceID, Port: 851}).Write(t.Context(), 0x100, 0, nil)
		}
		b.set(drop(1, cookieData, 1))
		if err := write(); !errors.Is(err, ErrNoAcknowledge) {
			t.Error("a lost request:", err)
		}
		time.Sleep(time.Minute)
		works(t, "write", write())
		if b.writes != 1 {
			t.Error(b.writes, "writes")
		}
	})
}

func TestListener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLine()
		fails := false
		opens := func(ctx context.Context) (io.ReadWriteCloser, error) {
			if fails {
				return nil, errBroken
			}
			return l.side(0)(ctx)
		}
		ln, err := Listen(t.Context(), opens, Config{}, clientID)
		works(t, "listen", err)
		if ln.Addr().Network() != "serial" || ln.Addr().String() != "serial" {
			t.Error(ln.Addr())
		}
		c, err := ln.Accept()
		works(t, "accept", err)
		if c.(server.PeerConn).PeerNetID() != clientID || c.LocalAddr() != c.RemoteAddr() {
			t.Error("the peer is", c.(server.PeerConn).PeerNetID())
		}
		_ = c.Close()
		fails = true
		if _, err := ln.Accept(); !errors.Is(err, errBroken) || errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
		fails = false
		c, err = ln.Accept()
		works(t, "accept again", err)
		last := make(chan error)
		go func() { _, err := ln.Accept(); last <- err }()
		synctest.Wait() // the port is in use
		_ = ln.Close()
		if err := <-last; !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
		_ = c.Close()

		ln, err = Listen(t.Context(), opens, Config{}, clientID)
		works(t, "listen", err)
		if err := errors.Join(ln.Close(), ln.Close()); err != nil {
			t.Error(err)
		}
	})
}

func TestRefused(t *testing.T) {
	ctx := context.Background()
	fails := func(context.Context) (io.ReadWriteCloser, error) { return nil, errBroken }
	if _, err := Dial(ctx, fails, Config{}, local); !errors.Is(err, errBroken) {
		t.Error(err)
	}
	if _, err := Listen(ctx, fails, Config{}, clientID); !errors.Is(err, errBroken) {
		t.Error(err)
	}
	if _, err := Dial(ctx, nil, Config{}, local); !errors.Is(err, errNoOpen) {
		t.Error(err)
	}
	if _, err := Listen(ctx, nil, Config{}, clientID); !errors.Is(err, errNoOpen) {
		t.Error(err)
	}
	for _, cfg := range []Config{{AckTimeout: -1}, {Repeats: -1}, {Repeats: 101}, {Idle: -1}, {Repeats: 9}, {Idle: time.Second}} {
		if _, err := DialSession(ctx, fails, cfg, client.Reconnect{}, local); err == nil {
			t.Errorf("%+v was taken", cfg)
		}
		if _, err := Listen(ctx, fails, cfg, clientID); err == nil || errors.Is(err, errBroken) {
			t.Errorf("%+v: %v", cfg, err)
		}
	}
}

// slowPort is a port that takes five seconds to close.
type slowPort struct{ io.ReadWriteCloser }

func (p slowPort) Close() error {
	time.Sleep(5 * time.Second)
	return errors.Join(p.ReadWriteCloser.Close(), errBroken)
}

// Every Close of a listener returns when the port is closed, and says how that went.
func TestListenerClosedTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLine()
		ln, err := Listen(t.Context(), func(ctx context.Context) (io.ReadWriteCloser, error) {
			p, err := l.side(0)(ctx)
			return slowPort{p}, err
		}, Config{}, clientID)
		works(t, "listen", err)
		start := time.Now()
		var all sync.WaitGroup
		for range 3 {
			all.Go(func() {
				if err := ln.Close(); !errors.Is(err, errBroken) || time.Since(start) != 5*time.Second {
					t.Errorf("%v after %v", err, time.Since(start))
				}
			})
		}
		all.Wait()
	})
}
