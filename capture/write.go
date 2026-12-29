// SPDX-License-Identifier: MIT

package capture

import (
	"encoding/binary"
	"math"

	"github.com/otfabric/go-ads/internal/capture"
)

// writer makes a pcapng file with a TCP connection for each connection of a [Recorder], and an
// interface for each transport. It says in the file that this is no recording of a network.
type writer struct {
	b          []byte
	interfaces map[string]uint32
	next       map[request]uint32 // the sequence number of a direction: id is 1 for the device
}

const about = "Reconstructed from the AMS frames that a go-ads client sent and received. This is not a recording of a network: " +
	"the Ethernet, IP and TCP headers are made up, and the times were taken in the program. " +
	"The traffic may have been encrypted, or on another transport than TCP: see the interfaces."

const (
	blockSection   = 0x0A0D0D0A
	blockInterface = 1
	blockPacket    = 6

	optionComment     = 1
	optionName        = 2 // of an interface
	optionDescription = 3 // of an interface
	optionResolution  = 9 // of the times of an interface: a power of ten

	ethernet    = 1 // the link type
	ipv4        = 0x0800
	protocolTCP = 6
	pushAck     = 0x18
	firstPort   = 49152
	maxSegment  = 60000 // an IP packet has at most 65535
)

var le, be = binary.LittleEndian, binary.BigEndian

func newWriter() *writer {
	w := &writer{interfaces: map[string]uint32{}, next: map[request]uint32{}}
	body := le.AppendUint32(nil, 0x1A2B3C4D)
	body = le.AppendUint16(le.AppendUint16(body, 1), 0)
	body = le.AppendUint64(body, 1<<64-1) // the length of the section is not given
	body = option(body, optionComment, about)
	body = option(body, capture.OptionApplication, capture.Application)
	w.block(blockSection, endOptions(body))
	return w
}

func option(b []byte, code uint16, value string) []byte {
	n := min(len(value), math.MaxUint16) // the most that an option can have
	b = le.AppendUint16(le.AppendUint16(b, code), uint16(n))
	return pad(append(b, value[:n]...))
}

func endOptions(b []byte) []byte { return append(b, 0, 0, 0, 0) }

func pad(b []byte) []byte { return append(b, make([]byte, -len(b)&3)...) }

func (w *writer) block(kind uint32, body []byte) {
	n := uint32(len(body) + 12)
	w.b = le.AppendUint32(le.AppendUint32(w.b, kind), n)
	w.b = le.AppendUint32(append(w.b, body...), n)
}

// on returns the number of the interface of a transport.
func (w *writer) on(transport string) uint32 {
	n, ok := w.interfaces[transport]
	if !ok {
		n = uint32(min(uint64(len(w.interfaces)), math.MaxUint32))
		w.interfaces[transport] = n
		body := le.AppendUint32([]byte{ethernet, 0, 0, 0}, 0) // no limit for the length of a packet
		body = option(body, optionName, "go-ads "+transport)
		body = option(body, optionDescription, "AMS frames of a client over "+transport+", reconstructed")
		body = option(body, optionResolution, "\x09")
		w.block(blockInterface, endOptions(body))
	}
	return n
}

// frame adds an AMS frame, in as many packets as it needs.
func (w *writer) frame(x *frame) {
	all := le.AppendUint32(make([]byte, 2, 6+len(x.data)), uint32(len(x.data)))
	all = append(all, x.data...)
	for len(all) > 0 {
		n := min(len(all), maxSegment)
		w.segment(x, all[:n])
		all = all[n:]
	}
}

func (w *writer) segment(x *frame, data []byte) {
	src, dst := request{x.of.connection, 0}, request{x.of.connection, 1}
	srcIP, dstIP := [4]byte{127, 0, 0, 1}, [4]byte{127, 0, 0, 2}
	srcPort, dstPort := uint16(firstPort+x.of.connection%(1<<14)), capture.PortTCP
	if !x.sent {
		src, dst, srcIP, dstIP, srcPort, dstPort = dst, src, dstIP, srcIP, dstPort, srcPort
	}
	const heads = 14 + 20 + 20
	size := min(len(data), maxSegment) // frame cuts it so
	data = data[:size]
	at := uint64(x.at.UnixNano())
	b := le.AppendUint32(make([]byte, 0, 20+heads+size+3), w.on(x.transport))
	b = le.AppendUint32(le.AppendUint32(b, uint32(at>>32)), uint32(at&math.MaxUint32))
	b = le.AppendUint32(le.AppendUint32(b, uint32(heads+size)), uint32(heads+size))
	b = be.AppendUint16(append(b, make([]byte, 12)...), ipv4)
	// The checksums stay zero, as in a recording on the machine that sends.
	b = be.AppendUint16(append(b, 0x45, 0), uint16(20+20+size))
	b = append(b, 0, 0, 0, 0, 64, protocolTCP, 0, 0)
	b = append(append(b, srcIP[:]...), dstIP[:]...)
	b = be.AppendUint16(be.AppendUint16(b, srcPort), dstPort)
	b = be.AppendUint32(be.AppendUint32(b, 1+w.next[src]), 1+w.next[dst])
	b = append(b, 5<<4, pushAck, 0xFF, 0xFF, 0, 0, 0, 0)
	w.block(blockPacket, pad(append(b, data...)))
	w.next[src] += uint32(size)
}
