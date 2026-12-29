// SPDX-License-Identifier: MIT

package adsmqtt_test

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"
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
	"github.com/otfabric/go-ads/server"
)

var (
	plcID    = ams.NetID{192, 0, 2, 1, 1, 1}
	clientID = ams.NetID{192, 0, 2, 20, 1, 1}
	otherID  = ams.NetID{192, 0, 2, 21, 1, 1}
	plc      = ams.Addr{NetID: plcID, Port: 851}
)

func (b *broker) config(id ams.NetID) adsmqtt.Config {
	return adsmqtt.Config{Address: b.Ln.Addr().String(), Network: "Line1", NetID: id, InsecurePlain: true, Name: "a <name> & more"}
}

// events collects what is reported.
type events struct {
	mu  sync.Mutex
	all []adsmqtt.Event
}

func (e *events) add(ev adsmqtt.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.all = append(e.all, ev)
}

func (e *events) has(kind adsmqtt.EventKind, reason string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.ContainsFunc(e.all, func(ev adsmqtt.Event) bool { return ev.Kind == kind && strings.Contains(ev.Reason, reason) })
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("in vain: " + what)
		}
	}
}

// serve serves a device with Main.x until the test ends or stop is called.
func serve(t *testing.T, cfg adsmqtt.Config, opts ...server.Option) (s *server.Server, stop func()) {
	t.Helper()
	s, err := server.New(plc, append([]server.Option{server.WithPeer(clientID)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Writable: true, Data: []byte{7, 0}}); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	ready := make(chan struct{})
	var once sync.Once
	report := cfg.Events
	cfg.Events = func(e adsmqtt.Event) {
		if e.Kind == adsmqtt.Connected {
			once.Do(func() { close(ready) })
		}
		if report != nil {
			report(e)
		}
	}
	go func() { served <- adsmqtt.Serve(context.Background(), cfg, s) }()
	stop = sync.OnceFunc(func() {
		_ = s.Close()
		if err := <-served; !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
		<-s.Done()
	})
	t.Cleanup(stop)
	<-ready
	return s, stop
}

func dial(t *testing.T, cfg adsmqtt.Config, opts ...client.Option) *client.Client {
	t.Helper()
	c, err := adsmqtt.Dial(t.Context(), cfg, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func (b *broker) online(t *testing.T) {
	t.Helper()
	eventually(t, "the document of the device", func() bool { return len(b.All(plcID.String()+"/info")) > 0 })
}

func TestReadWriteNotify(t *testing.T) {
	b := startBroker(t)
	s, _ := serve(t, b.config(plcID))
	b.online(t)
	d := dial(t, b.config(clientID)).Device(plc)
	var sample atomic.Int32
	sub, err := d.Subscribe(t.Context(), client.SubscribeRequest{Group: server.SymbolGroup, Length: 2, Cycle: time.Millisecond}, func(s client.Sample) {
		sample.Store(int32(binary.LittleEndian.Uint16(s.Data)))
	})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first sample", func() bool { return sample.Load() == 7 })
	if err := client.Write(t.Context(), d, "Main.x", int16(1234)); err != nil {
		t.Fatal(err)
	}
	if v, err := client.Read[int16](t.Context(), d, "Main.x"); err != nil || v != 1234 {
		t.Error(v, err)
	}
	if got, err := s.Value("Main.x"); err != nil || binary.LittleEndian.Uint16(got) != 1234 {
		t.Errorf("the device has %x, %v", got, err)
	}
	eventually(t, "the sample of the write", func() bool { return sample.Load() == 1234 })
	if list := s.Clients(); len(list) != 1 || list[0].Subscriptions != 1 || list[0].Client.NetID != clientID {
		t.Errorf("%+v", list)
	}
	if err := sub.Unsubscribe(t.Context()); err != nil {
		t.Error(err)
	}
	if list := s.Clients(); len(list) != 1 || list[0].Subscriptions != 0 {
		t.Errorf("after Unsubscribe: %+v", list)
	}
	for _, p := range b.Seen {
		if p.Qos != 0 || p.Retain && !strings.HasSuffix(p.TopicName, "/info") {
			t.Errorf("%s: QoS %d, retained %v", p.TopicName, p.Qos, p.Retain)
		}
	}
	if len(b.All(clientID.String()+"/ams/res")) == 0 || len(b.All(clientID.String()+"/ams")) != 0 {
		t.Error("answers belong on ams/res")
	}
	for _, l := range b.Logins {
		if !l.CleanSession || l.ProtocolVersion != 4 {
			t.Errorf("%+v", l)
		}
	}
}

// Answers on ams, where the .NET package of Beckhoff sends them, are taken too.
func TestAnswersOnAMS(t *testing.T) {
	b := startBroker(t)
	b.Change = func(p *packets.PublishPacket) int { p.TopicName = strings.TrimSuffix(p.TopicName, "/res"); return 1 }
	serve(t, b.config(plcID))
	b.online(t)
	if v, err := client.Read[int16](t.Context(), dial(t, b.config(clientID)).Device(plc), "Main.x"); err != nil || v != 7 {
		t.Error(v, err)
	}
}

// A lost answer leaves the outcome open, and nothing is sent again.
func TestLostAnswer(t *testing.T) {
	b := startBroker(t)
	var lose atomic.Bool
	b.Change = func(p *packets.PublishPacket) int {
		if lose.Load() && strings.HasSuffix(p.TopicName, "/res") {
			return 0
		}
		return 1
	}
	serve(t, b.config(plcID))
	b.online(t)
	d := dial(t, b.config(clientID)).Device(plc)
	lose.Store(true)
	before := len(b.All(plcID.String() + "/ams"))
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	err := d.Write(ctx, 0x4020, 0, []byte{1})
	cancel()
	if !errors.Is(err, client.ErrOutcomeUnknown) || !errors.Is(err, client.ErrTimeout) || errors.Is(err, client.ErrNotSent) {
		t.Error(err)
	}
	// A request behind it: a repetition would have been published before that one.
	lose.Store(false)
	if _, err := d.State(t.Context()); err != nil {
		t.Fatal(err)
	}
	var commands []uint16
	for _, p := range b.All(plcID.String() + "/ams")[before:] {
		commands = append(commands, binary.LittleEndian.Uint16(p.Payload[16:]))
	}
	if !slices.Equal(commands, []uint16{adscodec.CmdWrite, adscodec.CmdReadState}) {
		t.Errorf("the requests %v were published, want the write once and then the state", commands)
	}
}

// The broker goes away and comes back: the request in flight has an unknown outcome, the
// device and the session connect again, and only the subscription comes back.
func TestRecovery(t *testing.T) {
	b := startBroker(t)
	seen := new(events)
	cfg := b.config(plcID)
	cfg.Events = seen.add
	device, _ := serve(t, cfg)
	b.online(t)
	s, err := adsmqtt.DialSession(t.Context(), b.config(clientID), client.Reconnect{MinWait: 50 * time.Millisecond}, client.WithRequestTimeout(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var samples, gaps atomic.Int32
	if _, err := s.Subscribe(t.Context(), plc, "Main.x", client.SubscribeRequest{Mode: adscodec.TransCyclic, Cycle: 20 * time.Millisecond}, func(u client.Update) {
		switch {
		case u.Gap != nil:
			gaps.Add(1)
		case len(u.Sample.Data) != 2 || u.Sample.Data[0] != 7:
			t.Errorf("a sample with %x", u.Sample.Data)
		default:
			samples.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "samples", func() bool { return samples.Load() > 2 })
	b.Cut()
	eventually(t, "the gap", func() bool { return gaps.Load() == 1 })
	before := samples.Load()
	eventually(t, "samples after the loss", func() bool { return samples.Load() > before+2 })
	eventually(t, "the loss", func() bool { return seen.has(adsmqtt.Lost, "lost") })
	eventually(t, "a value after the loss", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		c, err := s.Client()
		if err != nil {
			return false
		}
		v, err := client.Read[int16](ctx, c.Device(plc), "Main.x")
		return err == nil && v == 7
	})
	// The device has the subscription once, for the connection of now, and the handler heard
	// of one interruption.
	eventually(t, "one subscription at the device", func() bool {
		list := device.Clients()
		return len(list) == 1 && list[0].Subscriptions == 1 && list[0].Client.NetID == clientID
	})
	if st := s.Stats(); gaps.Load() != 1 || st.Subscriptions != 1 || st.Connections < 2 {
		t.Errorf("%d gaps, %+v", gaps.Load(), st)
	}
}

// When a device goes, the connection that was used for it ends.
func TestDeviceGone(t *testing.T) {
	b := startBroker(t)
	_, stop := serve(t, b.config(plcID))
	b.online(t)
	used, idle := dial(t, b.config(clientID)), dial(t, b.config(otherID))
	if _, err := used.Device(plc).State(t.Context()); err != nil {
		t.Fatal(err)
	}
	stop()
	select {
	case <-used.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("the client does not know")
	}
	select {
	case <-idle.Done():
		t.Error("it never talked to the device")
	case <-time.After(50 * time.Millisecond):
	}
}

// When a client goes, or the broker loses it, the device drops what it kept for it.
func TestClientGone(t *testing.T) {
	b := startBroker(t)
	seen := new(events)
	cfg := b.config(plcID)
	cfg.Events = seen.add
	var closed atomic.Int32
	serve(t, cfg, server.WithEvents(func(e server.Event) {
		if e.Kind == server.ConnectionClosed {
			closed.Add(1)
		}
	}))
	b.online(t)
	for i := range int32(2) {
		c := dial(t, b.config(clientID))
		if _, err := c.Device(plc).State(t.Context()); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			_ = c.Close()
		} else {
			b.Mu.Lock()
			for id, m := range b.Members {
				if m.Will != nil && strings.Contains(m.Will.TopicName, clientID.String()) {
					_ = b.Members[id].Conn.Close()
				}
			}
			b.Mu.Unlock()
		}
		eventually(t, "the end at the device", func() bool { return closed.Load() == i+1 })
	}
}

// A device says that it is connected when the broker has acknowledged its subscriptions.
func TestConnectedIsReady(t *testing.T) {
	b := startBroker(t)
	ready := false
	cfg := b.config(plcID)
	cfg.Events = func(e adsmqtt.Event) {
		if e.Kind == adsmqtt.Connected {
			b.Mu.Lock()
			defer b.Mu.Unlock()
			for _, m := range b.Members {
				ready = slices.ContainsFunc(m.Topics, func(topic string) bool { return strings.Contains(topic, plcID.String()+"/ams") })
			}
		}
	}
	ln, err := adsmqtt.Listen(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = ln.Close()
	if !ready {
		t.Error("it is connected before it has subscribed")
	}
}

// A client is a station too: it is found while it is there, and has a last word.
func TestClientIsFound(t *testing.T) {
	b := startBroker(t)
	find := func() []adsmqtt.Station {
		all, err := adsmqtt.Discover(t.Context(), b.config(otherID), 100*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	for _, online := range []bool{true, false} {
		c := dial(t, b.config(clientID))
		if !online {
			_ = c.Close()
			eventually(t, "the last word", func() bool { return len(b.All(clientID.String()+"/info")) == 4 })
		}
		if all := find(); len(all) != 1 || all[0].NetID != clientID || all[0].Online != online || all[0].Name != "a <name> & more" {
			t.Errorf("online %t: %+v", online, all)
		}
		_ = c.Close()
	}
	cfg := b.config(plcID)
	cfg.NoRetain = true
	dial(t, cfg)
	if all := find(); len(all) != 1 {
		t.Errorf("with NoRetain: %+v", all)
	}
}

// A device that leaves no document at the broker, and clients that come before and after it.
func TestNoRetain(t *testing.T) {
	for _, clientRetains := range []bool{true, false} {
		b := startBroker(t)
		seen := new(events)
		device, first, second := b.config(plcID), b.config(clientID), b.config(otherID)
		device.NoRetain, first.NoRetain, second.NoRetain = true, !clientRetains, !clientRetains
		device.Events = seen.add
		documents := func() int { return len(b.All(plcID.String() + "/info")) }
		works := func(what string, c *client.Client) {
			t.Helper()
			if v, err := client.Read[int16](t.Context(), c.Device(plc), "Main.x"); err != nil || v != 7 {
				t.Errorf("%s: %d, %v", what, v, err)
			}
		}
		before := dial(t, first)
		_, stop := serve(t, device, server.WithPeer(otherID))
		eventually(t, "the document of the device", func() bool { return documents() == 1 })
		works("a client that was there first", before)
		after := dial(t, second)
		eventually(t, "the document again, for the new client", func() bool { return documents() == 2 })
		works("a client that came later", after)
		works("the first one, whose connection goes on", before)
		if seen.has(adsmqtt.PeerGone, "") {
			t.Error("the device takes a client for gone")
		}
		stop()
		for _, c := range []*client.Client{before, after} {
			select {
			case <-c.Done():
			case <-time.After(30 * time.Second):
				t.Fatal("a client does not know that the device has gone")
			}
		}
	}
}

// A station without a last will says only that it is there, when it has started again. What the
// other side kept for it is of no use then. It says the same when another station starts.
func TestStartedAgain(t *testing.T) {
	b := startBroker(t)
	seen, ours := new(events), new(events)
	cfg, mine := b.config(plcID), b.config(clientID)
	cfg.Events, mine.Events = seen.add, ours.add
	serve(t, cfg)
	b.online(t)
	online := func(id ams.NetID) {
		b.Publish(testbroker.Packet("Line1/"+id.String()+"/info", []byte(`<info><online>true</online></info>`), false))
	}
	connect := func() *client.Client {
		c := dial(t, mine)
		if _, err := c.Device(plc).State(t.Context()); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := connect()
	online(otherID)
	online(plcID)
	online(otherID)
	online(clientID)
	if _, err := c.Device(plc).State(t.Context()); err != nil {
		t.Error("after another station started:", err)
	}
	online(plcID)
	online(plcID)
	select {
	case <-c.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("the client goes on")
	}
	eventually(t, "the event", func() bool { return ours.has(adsmqtt.PeerGone, "seems to have started again") })
	if seen.has(adsmqtt.PeerGone, "seems to have started again") {
		t.Error("the events are others")
	}
	_ = c.Close() // until the broker has its last word: the next one would hear it
	connect()
	online(clientID)
	online(clientID)
	eventually(t, "the device drops the client", func() bool { return seen.has(adsmqtt.PeerGone, "seems to have started again") })
}

// frame is a request to read the state.
func frame(from, to ams.Addr) []byte {
	b := make([]byte, ams.HeaderLen)
	copy(b, to.NetID[:])
	binary.LittleEndian.PutUint16(b[6:], to.Port)
	copy(b[8:], from.NetID[:])
	binary.LittleEndian.PutUint16(b[14:], from.Port)
	binary.LittleEndian.PutUint16(b[16:], uint16(adscodec.CmdReadState))
	binary.LittleEndian.PutUint16(b[18:], adscodec.FlagCommand)
	return b
}

func TestDropped(t *testing.T) {
	b := startBroker(t)
	seen := new(events)
	cfg := b.config(plcID)
	cfg.Events, cfg.Limits = seen.add, adsmqtt.Limits{FrameData: 100, Peers: 1}
	at := "Line1/" + plcID.String()
	from := ams.Addr{NetID: clientID, Port: 1}
	b.Publish(testbroker.Packet(at+"/ams", frame(from, plc), true)) // of another time
	serve(t, cfg)
	b.online(t)
	eventually(t, "the retained one", func() bool { return seen.has(adsmqtt.Dropped, "retained") })
	if len(b.All("/res")) != 0 {
		t.Fatal("a retained request was answered")
	}
	long := append(frame(from, plc), make([]byte, 101)...)
	binary.LittleEndian.PutUint32(long[20:], 101)
	for reason, p := range map[string]*packets.PublishPacket{
		"no AMS frame":          testbroker.Packet(at+"/ams", frame(from, plc)[:31], false),
		"over the limit":        testbroker.Packet(at+"/ams", long, false),
		"for another AMS NetID": testbroker.Packet(at+"/ams", frame(from, ams.Addr{NetID: otherID, Port: 851}), false),
		"document":              testbroker.Packet("Line1/"+otherID.String()+"/info", []byte("<x/>"), false),
	} {
		b.Publish(p)
		eventually(t, reason, func() bool { return seen.has(adsmqtt.Dropped, reason) })
	}
	b.Publish(testbroker.Packet("Line1/"+otherID.String()+"/info", nil, false)) // as when a retained one is removed
	b.Publish(testbroker.Packet(at+"/ams/else", frame(from, plc), false))
	b.Publish(testbroker.Packet(at+"/ams", frame(from, plc), false))
	eventually(t, "an answer", func() bool { return len(b.All("/res")) == 1 })
	b.Publish(testbroker.Packet(at+"/ams", frame(ams.Addr{NetID: otherID, Port: 1}, plc), false))
	eventually(t, "the limit of clients", func() bool { return seen.has(adsmqtt.Dropped, "too many clients") })
}

// A late will of the program before does not leave a device that is there as gone.
func TestLateWill(t *testing.T) {
	b := startBroker(t)
	serve(t, b.config(plcID))
	b.online(t)
	topic := "Line1/" + plcID.String() + "/info"
	b.Publish(testbroker.Packet(topic, []byte(`<info><online>false</online></info>`), true))
	eventually(t, "the document again", func() bool {
		b.Mu.Lock()
		defer b.Mu.Unlock()
		return strings.Contains(string(b.Retained[topic].Payload), "true")
	})
	// For a client it is the end: the devices may have dropped what they kept for it.
	c := dial(t, b.config(clientID))
	b.Publish(testbroker.Packet("Line1/"+clientID.String()+"/info", []byte(`<info><online>false</online></info>`), false))
	select {
	case <-c.Done():
	case <-time.After(30 * time.Second):
		t.Error("the client goes on")
	}
}

func TestDiscover(t *testing.T) {
	b := startBroker(t)
	_, stop := serve(t, b.config(plcID))
	b.online(t)
	cfg := b.config(otherID)
	cfg.NoRetain = true
	serveOther, err := adsmqtt.Listen(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = serveOther.Close() }()
	find := func() []adsmqtt.Station {
		all, err := adsmqtt.Discover(t.Context(), b.config(clientID), 100*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	if all := find(); len(all) != 1 || !all[0].Online || all[0].NetID != plcID || all[0].Name != "a <name> & more" {
		t.Errorf("%+v", all)
	}
	before := len(b.All(otherID.String() + "/info"))
	hello := testbroker.Packet("Line1/"+clientID.String()+"/info", []byte(`<info><online name='x'>true</online></info>`), false)
	b.Publish(hello)
	b.Publish(hello)
	eventually(t, "the document of the one that does not leave it", func() bool { return len(b.All(otherID.String()+"/info")) > before })
	// A station that is new gets an answer too. When that one is there, the second word of
	// the first station has been heard, and got none.
	b.Publish(testbroker.Packet("Line1/"+ams.NetID{192, 0, 2, 22, 1, 1}.String()+"/info", []byte(`<info><online>true</online></info>`), false))
	eventually(t, "the document for the next station", func() bool { return len(b.All(otherID.String()+"/info")) > before+1 })
	if n := len(b.All(otherID.String()+"/info")) - before; n != 2 {
		t.Errorf("%d answers to two stations, of which one spoke twice", n)
	}
	stop()
	b.Publish(testbroker.Packet("Line1/"+otherID.String()+"/info", []byte(`<info><online>true</online></info>`), true))
	if all := find(); len(all) != 2 || all[0].Online || !all[1].Online {
		t.Errorf("%+v", all)
	}
}

// After Close the broker has the last word of a client, so that the next one with the same AMS
// NetID does not take it for news. That holds also when the connection ended by itself.
func TestCloseWaits(t *testing.T) {
	b := startBroker(t)
	b.Change = func(p *packets.PublishPacket) int {
		if strings.Contains(string(p.Payload), "false") {
			time.Sleep(20 * time.Millisecond) // a slow broker
		}
		return 1
	}
	_, stop := serve(t, b.config(plcID))
	b.online(t)
	for i, end := range []func(){func() {}, stop} {
		c := dial(t, b.config(clientID))
		if _, err := c.Device(plc).State(t.Context()); err != nil {
			t.Fatal(i, err)
		}
		end()
		_ = c.Close()
		if n := len(b.All(clientID.String() + "/info")); n != 2*(i+1) {
			t.Errorf("%d: %d documents", i, n)
		}
	}
}

// A station hears its own last word before the broker has confirmed it. A device does not say
// that it is there again, and a client does not take itself for another station.
func TestOwnLastWord(t *testing.T) {
	b := startBroker(t)
	b.AckAfter = 50 * time.Millisecond
	ours := new(events)
	_, stop := serve(t, b.config(plcID))
	b.online(t)
	cfg := b.config(clientID)
	cfg.Events = ours.add
	c := dial(t, cfg)
	if _, err := c.Device(plc).State(t.Context()); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if ours.has(adsmqtt.PeerGone, "") {
		t.Error("the client is told that it is gone itself")
	}
	stop()
	eventually(t, "the last word of the device", func() bool { return len(b.All(plcID.String()+"/info")) > 1 })
	// The broker reads the messages of a connection in order: when it has seen the end of each,
	// nothing more can come.
	eventually(t, "the end of every connection", func() bool {
		b.Mu.Lock()
		defer b.Mu.Unlock()
		return len(b.Members) == 0
	})
	if all := b.All(plcID.String() + "/info"); len(all) != 2 || !strings.Contains(string(all[1].Payload), "false") {
		t.Errorf("%d documents of the device, the last one is %s", len(all), all[len(all)-1].Payload)
	}
}
