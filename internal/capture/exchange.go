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
	// The places of the two in the messages of the file, each for the one that is there.
	RequestAt, ResponseAt int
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
	// The lists have their size from the start, and a key has the first and the last of
	// its requests that wait, each of which knows the next: nothing grows with a copy,
	// and no request has memory of its own.
	requests := 0
	steps.Add(int64(len(f.Messages)))
	for i := range f.Messages {
		if m := &f.Messages[i]; !m.UDP && len(m.Data) >= HeaderLen && !m.Notification() {
			requests++
		}
	}
	type queue struct{ first, last int32 } // places in all
	waiting, next := map[Key]queue{}, make([]int32, 0, requests)
	all = make([]Exchange, 0, requests)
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
		w, some := waiting[k]
		if !m.Response() {
			at := int32(len(all))
			if some {
				next[w.last] = at
			} else {
				w.first = at
			}
			w.last = at
			waiting[k] = w
			all, next = append(all, Exchange{Request: m, RequestAt: i}), append(next, -1)
			continue
		}
		if some {
			all[w.first].Response, all[w.first].ResponseAt = m, i
			if w.first = next[w.first]; w.first < 0 {
				delete(waiting, k)
			} else {
				waiting[k] = w
			}
			continue
		}
		all, next = append(all, Exchange{Response: m, ResponseAt: i}), append(next, -1)
	}
	return all, short
}
