// SPDX-License-Identifier: MIT

package adsserial

import (
	"encoding/binary"

	"github.com/otfabric/go-ads/ams"
)

// The three kinds of frames. The first byte on the line is the low one.
const (
	cookieData  = 0xA501
	cookieAck   = 0x5A01
	cookieReset = 0xA503
)

const (
	frameHead = 6 // cookie, two addresses, fragment number, length
	overhead  = frameHead + 2
	maxUser   = 255
)

// MaxData is how many bytes of ADS data a frame can have after its AMS header. Beckhoff has
// not published how longer ones are divided, so there are none.
const MaxData = maxUser - ams.HeaderLen

type frame struct {
	cookie   uint16
	from, to byte
	number   byte
	data     []byte // the AMS header and its data
}

func (f frame) append(b []byte) []byte {
	start := len(b)
	b = binary.LittleEndian.AppendUint16(b, f.cookie)
	n := min(len(f.data), maxUser) // what the byte for the length can say
	b = append(b, f.from, f.to, f.number, byte(n))
	b = append(b, f.data[:n]...)
	return binary.BigEndian.AppendUint16(b, checksum(b[start:]))
}

// checksum is the CRC-16 with the polynomial 0x8005, reflected, that begins with 0xFFFF.
// Beckhoff says CRC16 only. This one gives both checksums of its example, with the high
// byte first, and no other usual one does.
func checksum(b []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, v := range b {
		crc ^= uint16(v)
		for range 8 {
			low := crc & 1
			crc >>= 1
			if low != 0 {
				crc ^= 0xA001
			}
		}
	}
	return crc
}

// next takes the first whole frame out of b, and returns what is behind it. It skips bytes
// that are no frame. Without a whole frame, ok is false and rest is what one can begin with.
func next(b []byte) (f frame, rest []byte, ok bool) {
	for ; len(b) > 0; b = b[1:] {
		if b[0] != cookieData&0xFF && b[0] != cookieReset&0xFF {
			continue
		}
		if len(b) == 1 {
			break
		}
		f = frame{cookie: binary.LittleEndian.Uint16(b)}
		if f.cookie != cookieData && f.cookie != cookieAck && f.cookie != cookieReset {
			continue
		}
		if len(b) < frameHead {
			break
		}
		n := int(b[5])
		if n != 0 && f.cookie != cookieData {
			continue
		}
		if len(b) < n+overhead {
			break
		}
		if checksum(b[:frameHead+n]) != binary.BigEndian.Uint16(b[frameHead+n:]) {
			continue
		}
		f.from, f.to, f.number, f.data = b[2], b[3], b[4], b[frameHead:frameHead+n]
		return f, b[n+overhead:], true
	}
	return frame{}, b, false
}
