// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"context"
	"fmt"
	"net"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
)

// clientPort is the AMS port of a client that sets no other with [client.WithLocalAddr].
const clientPort = 33000

// Dial connects to the broker and returns a client for all devices on the network.
//
// The connection ends when that to the broker does, and also when a device that it was used
// for says that it is gone or has started again, or the broker lost it: its subscriptions and
// handles are gone then.
func Dial(ctx context.Context, cfg Config, opts ...client.Option) (*client.Client, error) {
	address, opts, err := cfg.client(opts)
	if err != nil {
		return nil, err
	}
	return client.Dial(ctx, address, opts...)
}

// DialSession is [Dial] for a [client.Session], which connects again. It sends no request
// again.
func DialSession(ctx context.Context, cfg Config, r client.Reconnect, opts ...client.Option) (*client.Session, error) {
	address, opts, err := cfg.client(opts)
	if err != nil {
		return nil, err
	}
	return client.DialSession(ctx, address, r, opts...)
}

func (c Config) client(opts []client.Option) (string, []client.Option, error) {
	c, err := c.prepare()
	if err != nil {
		return "", nil, err
	}
	all := []client.Option{client.WithLocalAddr(ams.Addr{NetID: c.NetID, Port: clientPort})}
	all = append(all, opts...)
	return c.Address, append(all, client.WithDialer(func(ctx context.Context, _, _ string) (net.Conn, error) {
		return c.dial(ctx)
	})), nil
}

func (c Config) dial(ctx context.Context) (net.Conn, error) {
	farewell := message{topic: c.Network + "/" + c.NetID.String() + "/" + topicInfo, data: document(c.Name, false)}
	s, err := join(ctx, c, &farewell)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	conn := newConn(s, ams.NetID{}, func() { s.leave(&farewell) })
	if err := s.receive(ctx, func(h ams.Header, frame []byte) {
		conn.heard(h.Source.NetID)
		if !conn.put(frame) {
			s.drop(h.Source, "the queue is full")
		}
	}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := s.watch(ctx, func(about Station, retained, restarted bool) {
		if retained || about.Online && !restarted {
			return
		}
		own := about.NetID == c.NetID && !about.Online
		// Who has not answered yet has given us nothing. It can be a device that has just
		// started, and got a request before its document arrived here.
		spoke, answered := conn.spokeTo(about.NetID)
		if !own && (!spoke || about.Online && !answered) {
			return
		}
		c.Events(peerGone(about))
		reason := fmt.Errorf("ads over mqtt: the station %s is gone", about.NetID)
		if about.Online {
			reason = fmt.Errorf("ads over mqtt: the station %s has started again", about.NetID)
		}
		if own { // a late will of the program before, or another one: the devices forget us
			reason = fmt.Errorf("ads over mqtt: somebody with the own AMS NetID %s is gone", about.NetID)
		}
		go conn.end(reason) // it waits for the library, which waits for this function
	}); err != nil {
		s.limited(err)
	}
	go func() {
		<-s.done
		conn.end(s.err)
	}()
	return conn, nil
}

func (c *conn) spokeTo(id ams.NetID) (spoke, answered bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	answered, spoke = c.spoken[id]
	return spoke, answered
}

func (c *conn) heard(id ams.NetID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, spoke := c.spoken[id]; spoke {
		c.spoken[id] = true
	}
}
