// SPDX-License-Identifier: MIT

// Package testbroker is as much of an MQTT broker as the tests and the example of
// adsmqtt need, in this process. It is no broker for anything else: it has no rights,
// no sessions and no quality of service 2. The interoperability tests use a real one.
package testbroker

import (
	"crypto/tls"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"
)

// Broker is a running broker. Set the functions before the first client connects, or
// with Mu held.
type Broker struct {
	Ln       net.Listener
	AckAfter time.Duration                              // how long it takes to confirm a message with QoS 1
	Refuse   func(topic string) bool                    // to subscribe
	Mute     func(topic string) bool                    // no answer to that
	Login    func(p *packets.ConnectPacket) byte        // the return code
	Change   func(p *packets.PublishPacket) (times int) // nil: every message once

	wg       sync.WaitGroup
	Mu       sync.Mutex // for what follows
	Members  map[string]*Member
	Retained map[string]*packets.PublishPacket
	Seen     []packets.PublishPacket
	Logins   []packets.ConnectPacket
}

// Member is a client that is connected.
type Member struct {
	Conn   net.Conn
	mu     sync.Mutex
	Topics []string
	Will   *packets.PublishPacket
	over   chan struct{}
}

// Start starts a broker at a free port of this computer, with TLS when cfg is not nil.
func Start(cfg *tls.Config) (*Broker, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	if cfg != nil {
		ln = tls.NewListener(ln, cfg)
	}
	b := &Broker{Ln: ln, Members: map[string]*Member{}, Retained: map[string]*packets.PublishPacket{}}
	b.wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			b.wg.Go(func() { b.serve(c) })
		}
	})
	return b, nil
}

// Addr is where the broker listens.
func (b *Broker) Addr() string { return b.Ln.Addr().String() }

// Close ends the broker and all connections, and waits for its goroutines.
func (b *Broker) Close() {
	_ = b.Ln.Close()
	b.Cut()
	b.wg.Wait()
}

// Cut ends all connections.
func (b *Broker) Cut() {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	for _, m := range b.Members {
		_ = m.Conn.Close()
	}
}

func (b *Broker) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	first, err := packets.ReadPacket(c)
	if err != nil {
		return
	}
	hello, ok := first.(*packets.ConnectPacket)
	if !ok {
		return
	}
	if b.Login != nil {
		if code := b.Login(hello); code != 0 {
			no := packets.NewControlPacket(packets.Connack).(*packets.ConnackPacket)
			no.ReturnCode = code
			_ = no.Write(c)
			return
		}
	}
	m := &Member{Conn: c, over: make(chan struct{})}
	defer close(m.over)
	if hello.WillFlag {
		m.Will = Packet(hello.WillTopic, hello.WillMessage, hello.WillRetain)
	}
	b.Mu.Lock()
	old := b.Members[hello.ClientIdentifier]
	b.Members[hello.ClientIdentifier] = m
	b.Logins = append(b.Logins, *hello)
	b.Mu.Unlock()
	if old != nil { // its will goes out before the new one hears anything
		_ = old.Conn.Close()
		<-old.over
	}
	defer func() {
		b.Mu.Lock()
		if b.Members[hello.ClientIdentifier] == m {
			delete(b.Members, hello.ClientIdentifier)
		}
		b.Mu.Unlock()
		if m.Will != nil {
			b.Publish(m.Will)
		}
	}()
	m.send(packets.NewControlPacket(packets.Connack))
	for {
		p, err := packets.ReadPacket(c)
		if err != nil {
			return
		}
		switch p := p.(type) {
		case *packets.SubscribePacket:
			b.subscribe(m, p)
		case *packets.PublishPacket:
			b.Publish(p)
			if p.Qos == 1 {
				time.Sleep(b.AckAfter)
				ack := packets.NewControlPacket(packets.Puback).(*packets.PubackPacket)
				ack.MessageID = p.MessageID
				m.send(ack)
			}
		case *packets.PingreqPacket:
			m.send(packets.NewControlPacket(packets.Pingresp))
		case *packets.DisconnectPacket:
			m.Will = nil
			return
		}
	}
}

func (b *Broker) subscribe(m *Member, p *packets.SubscribePacket) {
	ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
	ack.MessageID = p.MessageID
	if b.Refuse != nil && b.Refuse(p.Topics[0]) {
		ack.ReturnCodes = []byte{0x80}
		m.send(ack)
		return
	}
	if b.Mute != nil && b.Mute(p.Topics[0]) {
		return
	}
	ack.ReturnCodes = []byte{0}
	b.Mu.Lock()
	defer b.Mu.Unlock()
	m.Topics = append(m.Topics, p.Topics[0])
	m.send(ack)
	for topic, r := range b.Retained {
		if matches(p.Topics[0], topic) {
			q := Packet(topic, r.Payload, true)
			m.send(q)
		}
	}
}

// Publish gives a message to everybody who subscribed to its topic.
func (b *Broker) Publish(p *packets.PublishPacket) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	b.Seen = append(b.Seen, *p)
	if p.Retain {
		b.Retained[p.TopicName] = p
	}
	times := 1
	if b.Change != nil {
		times = b.Change(p)
	}
	for _, m := range b.Members {
		for _, topic := range m.Topics {
			for range times {
				if matches(topic, p.TopicName) {
					m.send(Packet(p.TopicName, p.Payload, false))
				}
			}
		}
	}
}

// All returns the messages so far whose topic ends so.
func (b *Broker) All(suffix string) (all []packets.PublishPacket) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	for _, p := range b.Seen {
		if strings.HasSuffix(p.TopicName, suffix) {
			all = append(all, p)
		}
	}
	return all
}

func (m *Member) send(p packets.ControlPacket) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = p.Write(m.Conn) // when it fails, its reader ends
}

// Packet returns a message.
func Packet(topic string, data []byte, retain bool) *packets.PublishPacket {
	p := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
	p.TopicName, p.Payload, p.Retain = topic, data, retain
	return p
}

func matches(filter, topic string) bool {
	f, t := strings.Split(filter, "/"), strings.Split(topic, "/")
	for i, part := range f {
		if part == "#" {
			return true
		}
		if i >= len(t) || part != "+" && part != t[i] {
			return false
		}
	}
	return len(f) == len(t)
}
