// SPDX-License-Identifier: MIT

package adsmqtt_test

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/adsmqtt"
	"github.com/otfabric/go-ads/adsmqtt/internal/testbroker"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

func TestConfig(t *testing.T) {
	good := adsmqtt.Config{Address: "broker", Network: "Line1", NetID: clientID, InsecurePlain: true}
	for name, change := range map[string]func(*adsmqtt.Config){
		"address":     func(c *adsmqtt.Config) { c.Address = "" },
		"no network":  func(c *adsmqtt.Config) { c.Network = "" },
		"wildcard":    func(c *adsmqtt.Config) { c.Network = "a/+" },
		"dollar":      func(c *adsmqtt.Config) { c.Network = "$SYS" },
		"NetID":       func(c *adsmqtt.Config) { c.NetID = ams.NetID{} },
		"plain":       func(c *adsmqtt.Config) { c.InsecurePlain = false },
		"both":        func(c *adsmqtt.Config) { c.TLS = &adsmqtt.TLS{} },
		"roots":       func(c *adsmqtt.Config) { c.InsecurePlain, c.TLS = false, &adsmqtt.TLS{} },
		"negative":    func(c *adsmqtt.Config) { c.Limits.Peers = -1 },
		"keep-alive":  func(c *adsmqtt.Config) { c.KeepAlive = time.Millisecond },
		"frame limit": func(c *adsmqtt.Config) { c.Limits.FrameData = 1 << 28 },
	} {
		cfg := good
		change(&cfg)
		_, dial := adsmqtt.Dial(t.Context(), cfg)
		_, session := adsmqtt.DialSession(t.Context(), cfg, client.Reconnect{})
		_, listen := adsmqtt.Listen(t.Context(), cfg)
		_, discover := adsmqtt.Discover(t.Context(), cfg, 0)
		for _, err := range []error{dial, session, listen, discover, adsmqtt.Serve(t.Context(), cfg, nil)} {
			if !errors.Is(err, adsmqtt.ErrConfig) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}

// The default ports, and an error of the network that does not have the login.
func TestAddress(t *testing.T) {
	failed := errors.New("no network")
	cert := testcert.New(t, nil)
	for address, want := range map[string][2]string{
		"broker":        {"broker:1883", "broker:8883"},
		"broker:1":      {"broker:1", "broker:1"},
		"[2001:db8::1]": {"[2001:db8::1]:1883", "[2001:db8::1]:8883"},
	} {
		for i, secured := range []bool{false, true} {
			var got string
			cfg := adsmqtt.Config{Address: address, Network: "Line1", NetID: clientID, InsecurePlain: !secured, Login: secure.NewLogin("user", "hunter2"),
				Dial: func(_ context.Context, _, a string) (net.Conn, error) { got = a; return nil, failed }}
			if secured {
				cfg.TLS = &adsmqtt.TLS{Roots: cert.Pool()}
			}
			_, err := adsmqtt.Dial(t.Context(), cfg)
			if err == nil || got != want[i] || strings.Contains(fmt.Sprintf("%v %+v", err, cfg), "hunter2") {
				t.Error(got, err)
			}
			if _, err := adsmqtt.Discover(t.Context(), cfg, 0); err == nil {
				t.Error("found something")
			}
			if err := adsmqtt.Serve(t.Context(), cfg, nil); err == nil {
				t.Error("served")
			}
		}
	}
}

func TestTLSAndLogin(t *testing.T) {
	ca := testcert.New(t, nil, testcert.Authority())
	broker := testcert.New(t, ca, testcert.IP("127.0.0.1"))
	mine := testcert.New(t, ca)
	b := startBrokerTLS(t, &tls.Config{Certificates: []tls.Certificate{broker.Certificate}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.Pool()})
	b.Login = func(p *packets.ConnectPacket) byte {
		if p.Username == "user" && string(p.Password) == "hunter2" {
			return packets.Accepted
		}
		return packets.ErrRefusedBadUsernameOrPassword
	}
	cfg := b.config(clientID)
	cfg.InsecurePlain, cfg.Login = false, secure.NewLogin("user", "hunter2")
	cfg.TLS = &adsmqtt.TLS{Roots: ca.Pool(), Certificate: &mine.Certificate}
	if _, err := adsmqtt.Discover(t.Context(), cfg, 0); err != nil {
		t.Error(err)
	}
	for name, change := range map[string]func(*adsmqtt.Config){
		"another name": func(c *adsmqtt.Config) {
			c.TLS = &adsmqtt.TLS{Roots: ca.Pool(), Certificate: &mine.Certificate, ServerName: "elsewhere"}
		},
		"another authority": func(c *adsmqtt.Config) {
			c.TLS = &adsmqtt.TLS{Roots: testcert.New(t, nil).Pool(), Certificate: &mine.Certificate}
		},
		"another password": func(c *adsmqtt.Config) { c.Login = secure.NewLogin("user", "swordfish") },
	} {
		bad := cfg
		change(&bad)
		if _, err := adsmqtt.Discover(t.Context(), bad, 0); err == nil || strings.Contains(err.Error(), "swordfish") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// What the broker refuses to let us read: our own frames are needed, the documents are not.
func TestRefusedTopics(t *testing.T) {
	b := startBroker(t)
	b.Refuse = func(topic string) bool { return strings.Contains(topic, "/info") }
	seen := new(events)
	cfg := b.config(plcID)
	cfg.Events = seen.add
	serve(t, cfg)
	b.online(t)
	at := b.config(clientID)
	log := new(logBuffer)
	at.Events, at.Logger = seen.add, slog.New(slog.NewJSONHandler(log, nil))
	c := dial(t, at)
	if _, err := c.Device(plc).State(t.Context()); err != nil {
		t.Error(err)
	}
	eventually(t, "the event", func() bool { return seen.has(adsmqtt.Limited, "+/info") })
	eventually(t, "the record", func() bool { return len(log.records(t, "ads over mqtt: limited by the broker")) == 1 })
	if _, err := adsmqtt.Discover(t.Context(), at, 0); err == nil {
		t.Error("a search without the documents")
	}
	b = startBroker(t)
	b.Refuse = func(topic string) bool { return strings.Contains(topic, "/ams") }
	at = b.config(clientID)
	if _, err := adsmqtt.Dial(t.Context(), at); err == nil {
		t.Error("a client without answers")
	}
	if _, err := adsmqtt.Listen(t.Context(), at); err == nil {
		t.Error("a device without requests")
	}
}

// A search ends with its context, and with the connection.
func TestDiscoverEnds(t *testing.T) {
	b := startBroker(t)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := adsmqtt.Discover(ctx, b.config(clientID), time.Minute); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	time.AfterFunc(100*time.Millisecond, b.Cut)
	if _, err := adsmqtt.Discover(t.Context(), b.config(clientID), time.Minute); err == nil || !strings.Contains(err.Error(), "lost") {
		t.Error(err)
	}
}

// Serve ends with its context, also while it waits for the broker to come back.
func TestServeEnds(t *testing.T) {
	for _, away := range []bool{false, true} {
		b := startBroker(t)
		seen := new(events)
		cfg := b.config(plcID)
		cfg.Events = seen.add
		s, err := server.New(plc)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		served := make(chan error, 1)
		go func() { served <- adsmqtt.Serve(ctx, cfg, s) }()
		b.online(t)
		if away {
			_ = b.Ln.Close()
			b.Cut()
			eventually(t, "a try in vain", func() bool { return seen.has(adsmqtt.Lost, "connect to the broker") })
		}
		cancel()
		if err := <-served; !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
		_ = s.Close()
	}
}

// A program that does not read cannot make the process keep everything.
func TestQueueLimit(t *testing.T) {
	b := startBroker(t)
	seen := new(events)
	cfg := b.config(plcID)
	cfg.Events, cfg.Limits.Queue, cfg.Limits.Peers = seen.add, 100, 2
	ln, err := adsmqtt.Listen(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if ln.Addr().Network() != "mqtt" || ln.Addr().String() != "Line1/"+plcID.String() {
		t.Error(ln.Addr())
	}
	send := func(id ams.NetID) {
		b.Publish(testbroker.Packet("Line1/"+plcID.String()+"/ams", frame(ams.Addr{NetID: id, Port: 1}, plc), false))
	}
	for range 3 {
		send(clientID)
	}
	eventually(t, "the limit", func() bool { return seen.has(adsmqtt.Dropped, "the queue is full") })
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if c.(server.PeerConn).PeerNetID() != clientID || c.LocalAddr().String() != ln.Addr().String() || c.RemoteAddr().String() != "Line1/"+clientID.String() {
		t.Error(c.LocalAddr(), c.RemoteAddr())
	}
	// Deadlines, for a reader that waits and for a writer.
	if n, err := c.Read(make([]byte, 100)); n != 38 || err != nil {
		t.Error(n, err)
	}
	if n, err := c.Read(make([]byte, 100)); n != 38 || err != nil {
		t.Error(n, err)
	}
	if err := c.SetDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Error(err)
	}
	var late net.Error
	if _, err := c.Read(make([]byte, 1)); !errors.As(err, &late) || !late.Timeout() {
		t.Error(err)
	}
	// Frames that are none, or in the name of somebody else, do not leave.
	for _, bad := range [][]byte{{1, 0, 32, 0, 0, 0}, {0, 0, 31, 0, 0, 0}, append([]byte{0, 0, 32, 0, 0, 0}, frame(ams.Addr{NetID: otherID}, plc)...)} {
		if n, err := c.Write(bad); n != 0 || err == nil {
			t.Error(n, err)
		}
	}
	// What waits for a connection that ends is forgotten, and the next frame makes a new one.
	send(clientID)
	time.Sleep(50 * time.Millisecond)
	_ = c.Close()
	if _, err := c.Write(append([]byte{0, 0, 32, 0, 0, 0}, frame(plc, ams.Addr{NetID: clientID})...)); err == nil {
		t.Error("written after the end")
	}
	send(clientID)
	if _, err := ln.Accept(); err != nil {
		t.Error(err)
	}
	_ = ln.Close()
	_ = ln.Close()
	if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Error(err)
	}
}

// A broker that does not answer: connecting ends in time.
func TestSilentBroker(t *testing.T) {
	for silent, try := range map[string]func(cfg adsmqtt.Config) error{
		"/info": func(cfg adsmqtt.Config) error { _, err := adsmqtt.Listen(t.Context(), cfg); return err },
		"/ams":  func(cfg adsmqtt.Config) error { _, err := adsmqtt.Dial(t.Context(), cfg); return err },
	} {
		b := startBroker(t)
		b.Mute = func(topic string) bool { return strings.Contains(topic, silent) }
		cfg := b.config(plcID)
		cfg.Timeout = 100 * time.Millisecond
		if err := try(cfg); !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
	}
}

// A client that cannot publish its document has no connection.
func TestDocumentNotSent(t *testing.T) {
	b := startBroker(t)
	cfg := b.config(clientID)
	cfg.Timeout = 200 * time.Millisecond
	var on atomic.Bool
	cfg.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := new(net.Dialer).DialContext(ctx, network, address)
		return stuck{c, &on, make(chan struct{}), new(sync.Once)}, err
	}
	// The broker has the last thing before the document: from then on nothing leaves.
	b.Refuse = func(topic string) bool {
		on.Store(strings.HasSuffix(topic, "/info"))
		return false
	}
	if _, err := adsmqtt.Dial(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "publish the document") {
		t.Error(err)
	}
}

// stuck is a connection on which nothing leaves any more once it is set.
type stuck struct {
	net.Conn
	on   *atomic.Bool
	over chan struct{}
	once *sync.Once
}

func (s stuck) Write(p []byte) (int, error) {
	if s.on.Load() {
		<-s.over
		return 0, net.ErrClosed
	}
	return s.Conn.Write(p)
}

func (s stuck) Close() error {
	s.once.Do(func() { close(s.over) })
	return s.Conn.Close()
}

// Close does not wait for a broker that takes nothing.
func TestCloseStuck(t *testing.T) {
	b := startBroker(t)
	cfg := b.config(clientID)
	var on atomic.Bool
	cfg.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := new(net.Dialer).DialContext(ctx, network, address)
		return stuck{c, &on, make(chan struct{}), new(sync.Once)}, err
	}
	c := dial(t, cfg)
	on.Store(true)
	closed := make(chan struct{})
	go func() { _ = c.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(30 * time.Second): // the broker never takes anything
		t.Fatal("Close waits for the broker")
	}
}

func TestClientQueueLimit(t *testing.T) {
	b := startBroker(t)
	serve(t, b.config(plcID))
	b.online(t)
	seen := new(events)
	cfg := b.config(clientID)
	cfg.Events, cfg.Limits.Queue = seen.add, 10
	c := dial(t, cfg, client.WithRequestTimeout(time.Second))
	if _, err := c.Device(plc).State(t.Context()); !errors.Is(err, client.ErrTimeout) {
		t.Error(err)
	}
	eventually(t, "the event", func() bool { return seen.has(adsmqtt.Dropped, "queue") })
}

// answer is a response to a read of two bytes, as anybody on the network can publish it.
func answer(from, to ams.Addr, invokeID uint32, value byte) []byte {
	b := append(frame(from, to), 0, 0, 0, 0, 2, 0, 0, 0, value, 0)
	binary.LittleEndian.PutUint16(b[16:], uint16(adscodec.CmdRead))
	binary.LittleEndian.PutUint16(b[18:], adscodec.FlagCommand|adscodec.FlagResponse)
	binary.LittleEndian.PutUint32(b[20:], 10)
	binary.LittleEndian.PutUint32(b[28:], invokeID)
	return b
}

// Answers that do not belong to a request are not taken for one, and a second one is ignored.
func TestForeignAnswers(t *testing.T) {
	b := startBroker(t)
	c := dial(t, b.config(clientID))
	d := c.Device(plc)
	at := "Line1/" + clientID.String() + "/ams/res"
	b.Mu.Lock()
	b.Change = func(p *packets.PublishPacket) int {
		if !strings.HasSuffix(p.TopicName, plcID.String()+"/ams") {
			return 1
		}
		id := binary.LittleEndian.Uint32(p.Payload[28:])
		stranger := ams.Addr{NetID: otherID, Port: plc.Port}
		go func() {
			for _, a := range [][]byte{answer(stranger, c.LocalAddr(), id, 1), answer(plc, c.LocalAddr(), id+100, 2), answer(plc, c.LocalAddr(), id, 7), answer(plc, c.LocalAddr(), id, 3)} {
				b.Publish(testbroker.Packet(at, a, false))
			}
		}()
		return 1
	}
	b.Mu.Unlock()
	for range 20 {
		got, err := d.Read(t.Context(), 0x4020, 0, 2)
		if err != nil || len(got) != 2 || got[0] != 7 {
			t.Fatal(got, err)
		}
	}
}

// A broker that delivers twice makes the device execute twice: nobody can tell. This holds
// what the documentation says about it. From us, a request is sent once.
func TestDeliveredTwice(t *testing.T) {
	b := startBroker(t)
	b.Change = func(*packets.PublishPacket) int { return 2 }
	var writes atomic.Int32
	serve(t, b.config(plcID), server.WithEvents(func(e server.Event) {
		if e.Kind == server.ChangeDone {
			writes.Add(1)
		}
	}))
	b.online(t)
	c := dial(t, b.config(clientID))
	before := len(b.All(plcID.String() + "/ams"))
	if err := c.Device(plc).Write(t.Context(), 0x4020, 0, nil); err == nil {
		t.Error("no such memory, and no error")
	}
	if n := len(b.All(plcID.String()+"/ams")) - before; n != 1 {
		t.Errorf("%d requests", n)
	}
	if err := client.Write(t.Context(), c.Device(plc), "Main.x", int16(5)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "both executions", func() bool { return writes.Load() == 2 })
}

// A device that has to say again that it is there does so once for all the documents that
// came meanwhile: they start nothing that waits for the broker.
func TestDocumentsStartNoGoroutines(t *testing.T) {
	for name, noRetain := range map[string]bool{"its own last word": false, "stations that come and go": true} {
		t.Run(name, func(t *testing.T) {
			b := startBroker(t)
			cfg := b.config(plcID)
			cfg.NoRetain = noRetain
			var on atomic.Bool
			cfg.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
				c, err := new(net.Dialer).DialContext(ctx, network, address)
				return stuck{c, &on, make(chan struct{}), new(sync.Once)}, err
			}
			serve(t, cfg)
			b.online(t)
			time.Sleep(200 * time.Millisecond)
			before := runtime.NumGoroutine()
			on.Store(true) // from now on the broker takes nothing from the device
			for range 1000 {
				if noRetain {
					topic := "Line1/" + otherID.String() + "/info"
					b.Publish(testbroker.Packet(topic, []byte(`<info><online>false</online></info>`), false))
					b.Publish(testbroker.Packet(topic, []byte(`<info><online>true</online></info>`), false))
				} else {
					b.Publish(testbroker.Packet("Line1/"+plcID.String()+"/info", []byte(`<info><online>false</online></info>`), false))
				}
			}
			time.Sleep(500 * time.Millisecond)
			if more := runtime.NumGoroutine() - before; more > 10 {
				t.Errorf("%d goroutines more after 1000 documents", more)
			}
		})
	}
}
