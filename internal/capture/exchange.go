// SPDX-License-Identifier: MIT

package capture

import "encoding/binary"

// HeaderLen is the length of the AMS/TCP and AMS headers in front of the data.
const HeaderLen = 6 + 32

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
	type key struct {
		stream  int
		addrs   [16]byte // of the device, then of the client
		command uint16
		invoke  uint32
	}
	waiting := map[key][]int{} // places in all
	for i := range f.Messages {
		m := &f.Messages[i]
		if m.UDP {
			continue
		}
		if len(m.Data) < HeaderLen {
			short++
			continue
		}
		h := m.Data[6:]
		k := key{stream: m.Stream, command: binary.LittleEndian.Uint16(h[16:]), invoke: binary.LittleEndian.Uint32(h[28:])}
		const response, notification = 1, 8
		if k.command == notification {
			continue
		}
		if binary.LittleEndian.Uint16(h[18:])&response == 0 {
			copy(k.addrs[:], h[:16])
			waiting[k] = append(waiting[k], len(all))
			all = append(all, Exchange{Request: m})
			continue
		}
		copy(k.addrs[:8], h[8:16])
		copy(k.addrs[8:], h[:8])
		if w := waiting[k]; len(w) > 0 {
			all[w[0]].Response = m
			waiting[k] = w[1:]
			continue
		}
		all = append(all, Exchange{Response: m})
	}
	return all, short
}
