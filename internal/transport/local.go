// SPDX-License-Identifier: MIT

package transport

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/otfabric/go-ads/ams"
)

// What the first two bytes of the AMS/TCP header say on the connection of a program
// to the router of its machine. Beckhoff's package Beckhoff.TwinCAT.Ads.Abstractions
// names the first four, as AmsTcpHeaderFlags; the numbers of the last two, and what is
// in each frame, were measured. See docs/adr/0012.
const (
	KindPortClose   uint16 = 0x0001
	KindPortConnect uint16 = 0x1000
	KindRouterNote  uint16 = 0x1001
	KindNetID       uint16 = 0x1002
	KindRuntime     uint16 = 0x1003
)

// What a router note says. Only NoteStopped was measured.
const (
	NoteStopped uint32 = 0
	NoteStarted uint32 = 1
	NoteRemoved uint32 = 2
)

// GiveBack is how long the end of a connection waits for the router to confirm that
// it has the port again.
const GiveBack = time.Second

// maxControl is more than any of these frames has.
const maxControl = 64

// ErrPortRefused reports that the router did not give the port.
var ErrPortRefused = errors.New("ads: the router refused the port")

// ErrRouterStopped reports the note of a router that it stops.
var ErrRouterStopped = errors.New("ads: the router stopped")

// OnControl lets frames through that are not AMS commands: Next gives each to fn and
// goes on. An error of fn ends Next. Without it they are framing errors.
func (t *TCP) OnControl(fn func(kind uint16, data []byte) error) { t.control = fn }

// controlFrame reads the rest of a frame that is not an AMS command.
func (t *TCP) controlFrame() error {
	var head [tcpHeaderLen]byte
	if _, err := readFull(t.r, head[:]); err != nil {
		return err
	}
	kind, n := binary.LittleEndian.Uint16(head[:]), binary.LittleEndian.Uint32(head[2:])
	if n > maxControl {
		return fmt.Errorf("%w: frame %#x of the router with %d bytes", ErrFraming, kind, n)
	}
	b := make([]byte, n)
	if _, err := readFull(t.r, b); err != nil {
		return err
	}
	return t.control(kind, b)
}

// WriteControl sends a frame that is not an AMS command. The rule for Write holds
// for both together: one goroutine.
func (t *TCP) WriteControl(kind uint16, data []byte) error {
	b := binary.LittleEndian.AppendUint16(nil, kind)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(data)))
	if err := t.conn.SetWriteDeadline(time.Now().Add(t.timeout)); err != nil {
		return err
	}
	_, err := t.conn.Write(append(b, data...))
	return err
}

// Port returns the bytes of a port.
func Port(p uint16) []byte { return binary.LittleEndian.AppendUint16(nil, p) }

// ParseNote returns [ErrRouterStopped] for a note that says so. Any other one says
// nothing about this connection.
func ParseNote(data []byte) error {
	if len(data) != 4 {
		return fmt.Errorf("%w: router note of %d bytes, want 4", ErrFraming, len(data))
	}
	switch binary.LittleEndian.Uint32(data) {
	case NoteStopped, NoteRemoved:
		return ErrRouterStopped
	}
	return nil
}

// Register asks the router at the other end of c for a port, 0 for any, before
// anything else is sent. It takes timeout at most. After an error c is closed.
func Register(ctx context.Context, c net.Conn, port uint16, maxData uint32, timeout time.Duration) (*TCP, ams.Addr, error) {
	t := NewTCP(c, maxData, timeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	addr, err := t.register(port)
	if !stop() && err == nil {
		err = net.ErrClosed
	}
	if err != nil {
		_ = c.Close()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, addr, fmt.Errorf("register AMS port %d: %w", port, err)
	}
	return t, addr, nil
}

// errAnswered ends Next when the answer to the registration is there.
var errAnswered = errors.New("answered")

func (t *TCP) register(port uint16) (ams.Addr, error) {
	var addr ams.Addr
	t.OnControl(func(kind uint16, data []byte) error {
		switch kind {
		case KindRouterNote:
			return ParseNote(data)
		case KindPortConnect:
		default:
			return fmt.Errorf("%w: frame %#x, want the answer for a port", ErrFraming, kind)
		}
		if len(data) != 8 {
			return fmt.Errorf("%w: answer for a port of %d bytes, want 8", ErrFraming, len(data))
		}
		addr = ams.Addr{NetID: ams.NetID(data[:6]), Port: binary.LittleEndian.Uint16(data[6:])}
		return errAnswered
	})
	defer t.OnControl(nil)
	if err := t.WriteControl(KindPortConnect, Port(port)); err != nil {
		return addr, err
	}
	_, err := t.Next()
	switch {
	case err == nil:
		return addr, fmt.Errorf("%w: an AMS command before the answer for a port", ErrFraming)
	case !errors.Is(err, errAnswered):
		return addr, err
	case addr == ams.Addr{}:
		return addr, ErrPortRefused
	case addr.NetID == ams.NetID{} || addr.Port == 0 || port != 0 && addr.Port != port:
		return addr, fmt.Errorf("%w: the router gave the address %s", ErrFraming, addr)
	}
	return addr, nil
}
