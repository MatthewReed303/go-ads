// SPDX-License-Identifier: MIT

package capture

import "encoding/binary"

// HeaderLen is the length of the AMS/TCP and AMS headers in front of the data.
const HeaderLen = 6 + 32

// Addr is an AMS address as it is in a message: the NetID and the port.
type Addr [8]byte

// Key is what a request and its answer have in common.
type Key struct {
	Stream int
	// Device is the address that the request is for, and Client the one it is from.
	Device, Client Addr
	Command        uint16
	Invoke         uint32
}

// Target returns the address that a message is for. Like the methods below, it
// needs a message with a whole AMS header.
func (m *Message) Target() Addr { return Addr(m.Data[6:]) }

// Source returns the address that a message is from.
func (m *Message) Source() Addr { return Addr(m.Data[14:]) }

// Response reports whether a message is an answer.
func (m *Message) Response() bool {
	const response = 1
	return binary.LittleEndian.Uint16(m.Data[24:])&response != 0
}

// Notification reports whether a message has samples. It has no answer.
func (m *Message) Notification() bool {
	const notification = 8
	return binary.LittleEndian.Uint16(m.Data[22:]) == notification
}

// Key returns the key of a request or an answer.
func (m *Message) Key() Key {
	k := Key{Stream: m.Stream, Device: m.Target(), Client: m.Source(), Command: binary.LittleEndian.Uint16(m.Data[22:]), Invoke: binary.LittleEndian.Uint32(m.Data[34:])}
	if m.Response() {
		k.Device, k.Client = k.Client, k.Device
	}
	return k
}

// Exchange is a request with its answer. One of them can be missing.
type Exchange struct {
	Request, Response *Message
}

// Exchanges pairs the requests and answers. Notifications, which have no answer,
// are not in it. An answer belongs to the first request that has none yet, and
// the same connection, command, addresses and invoke ID. The order matters:
// TwinCAT 2 uses an invoke ID again for each request, once the last one is
// answered.
//
// Messages without a whole AMS header are not in it; the second result counts
// them.
func (f *File) Exchanges() (all []Exchange, short int) {
	waiting := map[Key][]int{} // places in all
	for i := range f.Messages {
		m := &f.Messages[i]
		if m.UDP {
			continue
		}
		if len(m.Data) < HeaderLen {
			short++
			continue
		}
		if m.Notification() {
			continue
		}
		k := m.Key()
		if !m.Response() {
			waiting[k] = append(waiting[k], len(all))
			all = append(all, Exchange{Request: m})
			continue
		}
		if w := waiting[k]; len(w) > 0 {
			all[w[0]].Response = m
			waiting[k] = w[1:]
			continue
		}
		all = append(all, Exchange{Response: m})
	}
	return all, short
}
