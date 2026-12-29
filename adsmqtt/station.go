// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

const (
	tcpHeaderLen = 6
	// How long the others may take to publish their document after that of a new station.
	newcomer = 5 * time.Second
	// The greatest length of an MQTT packet, without that of its topic.
	maxFrameData = 268_435_455 - 2 - maxNetwork - 64 - ams.HeaderLen
)

// station is one connection to the broker. It ends for good when that is lost.
type station struct {
	cfg    Config
	mqtt   mqtt.Client
	queued atomic.Int64 // bytes that wait in all queues

	dropped, retained atomic.Uint64

	leaving atomic.Bool   // set before the last word
	saying  chan struct{} // capacity 1: held while a document leaves, so that none follows the last word

	once  sync.Once
	done  chan struct{} // the connection has ended
	err   error         // why; for those who have seen done
	notes *notes        // to the application
}

// errStopped is the end of a connection that somebody closed here.
var errStopped = errors.New("ads over mqtt: closed")

// join connects to the broker. will is published for this station when it is cut off.
func join(ctx context.Context, cfg Config, will *message) (*station, error) {
	s := &station{cfg: cfg, done: make(chan struct{}), saying: make(chan struct{}, 1), notes: newNotes(cfg)}
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	o := mqtt.NewClientOptions().
		SetClientID(cfg.ClientID).SetUsername(cfg.Login.User()).SetPassword(cfg.Login.Password()).
		SetProtocolVersion(4).SetCleanSession(true).
		// A library that connects again would also deliver again.
		SetAutoReconnect(false).SetConnectRetry(false).SetResumeSubs(false).
		SetOrderMatters(true). // one message after the other, and none before it was handled
		SetKeepAlive(cfg.KeepAlive).SetPingTimeout(cfg.Timeout).
		SetConnectTimeout(cfg.Timeout).SetWriteTimeout(cfg.Timeout).
		SetMaxIncomingPacketSize(uint32(min(max(cfg.Limits.FrameData, 0), maxFrameData) + ams.HeaderLen + maxNetwork + 64)). // the range of the limit
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			s.end(fmt.Errorf("ads over mqtt: the connection to the broker is lost: %w", err))
		}).
		SetCustomOpenConnectionFn(func(*url.URL, mqtt.ClientOptions) (net.Conn, error) { return cfg.open(ctx) }).
		AddBroker("tcp://" + cfg.Address) // it wants one, and open connects
	if will != nil {
		o.SetBinaryWill(will.topic, will.data, 0, will.retain)
	}
	s.mqtt = mqtt.NewClient(o)
	if err := s.wait(ctx, s.mqtt.Connect()); err != nil {
		_ = s.leave(nil, nil)
		return nil, fmt.Errorf("ads over mqtt: connect to the broker: %w", err)
	}
	return s, nil
}

// open connects to the broker, below MQTT.
func (c Config) open(ctx context.Context) (net.Conn, error) {
	nc, err := c.Dial(ctx, "tcp", c.Address)
	if err != nil || c.TLS == nil {
		return nc, err
	}
	t := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: c.TLS.Roots, ServerName: c.TLS.ServerName}
	if c.TLS.Certificate != nil {
		t.Certificates = []tls.Certificate{*c.TLS.Certificate}
	}
	conn := tls.Client(nc, t)
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = nc.Close()
		return nil, err
	}
	return conn, nil
}

type message struct {
	topic  string
	data   []byte
	retain bool
	// acked is for one that the broker has to confirm: QoS 1. Without it, publish returns when
	// the message has left.
	acked bool
}

// wait for a token. Without an answer in time, the connection is of no use: what is under way
// would arrive after its caller has given up.
func (s *station) wait(ctx context.Context, t mqtt.Token) error {
	select {
	case <-t.Done():
		return t.Error()
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return s.err
	}
}

// publish sends a message, and returns when it has left, or is confirmed, or the connection has ended.
func (s *station) publish(ctx context.Context, m message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var qos byte
	if m.acked {
		qos = 1
	}
	return s.wait(ctx, s.mqtt.Publish(m.topic, qos, m.retain, m.data))
}

// say publishes a document of this station, one after the other. After the last word there is
// no other one: the station hears that itself, and it is no reason to say that it is there.
func (s *station) say(ctx context.Context, m message) error {
	return s.sayThen(ctx, m, func() {})
}

// sayThen is say that calls turn when it is the turn of this document, before it leaves.
func (s *station) sayThen(ctx context.Context, m message, turn func()) error {
	select {
	case s.saying <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.saying }()
	turn()
	if s.leaving.Load() && !m.acked {
		return errStopped
	}
	return s.publish(ctx, m)
}

// subscribe asks for the messages of a topic, for which fn is called one after the other.
func (s *station) subscribe(ctx context.Context, topic string, fn func(m mqtt.Message)) error {
	t := s.mqtt.Subscribe(topic, 0, func(_ mqtt.Client, m mqtt.Message) { fn(m) }).(*mqtt.SubscribeToken)
	if err := s.wait(ctx, t); err != nil {
		return fmt.Errorf("ads over mqtt: subscribe to %q: %w", topic, err)
	}
	if t.Result()[topic] != 0 {
		return fmt.Errorf("ads over mqtt: the broker refuses the topic %q", topic)
	}
	return nil
}

// end ends the connection for a reason. The application is told last of all, and after
// that nothing: who waits for s.notes.done knows that its function has returned.
func (s *station) end(err error) {
	s.once.Do(func() {
		s.err = err
		close(s.done)
		s.notes.put(note{Event: Event{Kind: Lost, Reason: err.Error()}, closed: errors.Is(err, errStopped)})
		s.notes.stop()
	})
}

// leave ends the connection, after a last message if there is one. The broker confirms that,
// so that a connection made afterwards does not hear it as news. It waits a short time only
// for the broker: one that does not hear the end publishes the will, which says the same. It
// returns when the application has been told, and its function has returned: see
// notes.wait for a function that does not return, and for one that called this.
func (s *station) leave(last *message, hurry <-chan struct{}) error {
	const patience = 250 * time.Millisecond
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		if last != nil {
			ctx, cancel := context.WithTimeout(context.Background(), patience)
			defer cancel()
			m := *last
			m.acked = true
			s.leaving.Store(true)
			_ = s.say(ctx, m)
		}
		s.end(errStopped)
		s.mqtt.Disconnect(uint(patience / time.Millisecond))
	}()
	t := time.NewTimer(patience)
	defer t.Stop()
	select {
	case <-gone:
	case <-t.C:
		s.end(errStopped) // the broker takes its time: nothing more is heard from it here
	case <-hurry:
		s.end(errStopped) // and the caller has none
	}
	return s.notes.wait(s.cfg.patience(), hurry)
}

// watch calls fn for the documents of all stations. A broker may forbid to read them: then
// nobody is told that a station has gone.
//
// restarted says that the station started, maybe after it was here before. A station says that
// it is online when it starts. Without retained messages it also does so when another one
// starts, so what comes soon after another station proves nothing. Beckhoff's .NET package has
// no last will: its document is all that tells that it started again.
func (s *station) watch(ctx context.Context, fn func(about Station, retained, restarted bool)) error {
	var last ams.NetID // who came online
	var at time.Time
	return s.subscribe(ctx, s.cfg.Network+"/+/"+topicInfo, func(m mqtt.Message) {
		id, ok := s.netIDOf(m.Topic(), topicInfo)
		if !ok || len(m.Payload()) == 0 { // empty: somebody removed a retained one
			return
		}
		about, err := parseInfo(id, m.Payload())
		if err != nil {
			s.drop(ams.Addr{NetID: id}, becauseDocument, err.Error())
			return
		}
		restarted := false
		if about.Online && !m.Retained() {
			restarted = last == id || time.Since(at) > newcomer
			last, at = id, time.Now()
		}
		fn(about, m.Retained(), restarted)
	})
}

func (s *station) limited(err error) {
	s.notes.put(note{Event: Event{Kind: Limited, Reason: err.Error()}})
}

// drop reports a message that goes nowhere: because is for the log, and reason for people.
func (s *station) drop(source ams.Addr, because, reason string) {
	s.dropped.Add(1)
	s.notes.put(note{Event: Event{Kind: Dropped, Source: source, Reason: reason}, because: because})
}

func (s *station) topic(id ams.NetID, name string) string {
	return s.cfg.Network + "/" + id.String() + "/" + name
}

const (
	topicInfo      = "info"
	topicRequests  = "ams"
	topicResponses = "ams/res"
)

// receive subscribes to the frames for this station. fn gets those that are whole, with the
// header of AMS/TCP in front. The topic does not say what a frame is: Beckhoff's manual has
// answers on ams/res, and its .NET package sends them to ams.
func (s *station) receive(ctx context.Context, fn func(h ams.Header, frame []byte)) error {
	own := s.topic(s.cfg.NetID, topicRequests)
	return s.subscribe(ctx, own+"/#", func(m mqtt.Message) {
		if m.Topic() != own && m.Topic() != s.topic(s.cfg.NetID, topicResponses) {
			return // something else that may come there one day
		}
		b := m.Payload()
		h, err := ams.ParseHeader(b)
		switch {
		case m.Retained(): // the broker has kept it from another time
			s.retained.Add(1)
			s.drop(h.Source, becauseRetained, "a retained message")
		case err != nil || uint64(len(b)) != ams.HeaderLen+uint64(h.Length):
			s.drop(h.Source, becauseNoFrame, "no AMS frame")
		case h.Target.NetID != s.cfg.NetID:
			s.drop(h.Source, becauseOther, "for another AMS NetID")
		case int(h.Length) > s.cfg.Limits.FrameData:
			s.drop(h.Source, becauseTooLong, "a frame over the limit")
		default:
			fn(h, tcpFrame(b))
		}
	})
}

// messageFor turns a frame of this station into a message.
func (s *station) messageFor(frame []byte) (m message, to ams.NetID, err error) {
	h, err := ams.ParseHeader(frame)
	if err != nil {
		return m, to, err
	}
	if h.Source.NetID != s.cfg.NetID {
		return m, to, fmt.Errorf("ads over mqtt: a frame of the AMS NetID %s, and the station is %s", h.Source.NetID, s.cfg.NetID)
	}
	name := topicRequests
	// The manual does not say where notifications go. All routers of Beckhoff read both topics,
	// and aioads only the one for responses.
	if h.StateFlags&adscodec.FlagResponse != 0 || h.Command == adscodec.CmdNotification {
		name = topicResponses
	}
	return message{topic: s.topic(h.Target.NetID, name), data: frame}, h.Target.NetID, nil
}

// netIDOf returns whose topic it is.
func (s *station) netIDOf(topic, name string) (ams.NetID, bool) {
	text, ok := strings.CutPrefix(topic, s.cfg.Network+"/")
	if ok {
		text, ok = strings.CutSuffix(text, "/"+name)
	}
	if !ok {
		return ams.NetID{}, false
	}
	id, err := ams.ParseNetID(text)
	return id, err == nil
}
