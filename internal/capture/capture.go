// SPDX-License-Identifier: MIT

// Package capture reads recorded ADS traffic for tests: pcap, pcapng and Network
// Monitor files with Ethernet or loopback frames. It takes the AMS/TCP frames
// out of the TCP connections, the datagrams of the discovery protocol out of
// UDP, and AMS messages out of the frames that the ADS Monitor of TwinCAT writes.
//
// It is test infrastructure for testdata/captures and no part of the API. It
// does not use the codecs of go-ads, which are what the tests check with it. A
// file is not trusted: every length is checked, and what is kept in memory is
// never more than a small multiple of [MaxFile].
package capture

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"slices"
	"time"
)

// Ports of the traffic that is read.
const (
	PortTCP uint16 = 48898
	PortUDP uint16 = 48899
)

// MaxFile is the largest file that is read, in bytes.
const MaxFile = 64 << 20

// ErrFormat reports a file that is no capture, or is damaged.
var ErrFormat = errors.New("capture: not a pcap, pcapng or Network Monitor file, or a damaged one")

// Message is an AMS/TCP frame, with its header of six bytes, or the content of
// a UDP datagram.
type Message struct {
	Frame    int // number of the packet that completed it, from 1
	Time     time.Time
	UDP      bool
	Stream   int // number of the TCP connection in the file, from 0
	Src, Dst netip.AddrPort
	// Monitor marks a message without TCP: recorded inside of TwinCAT, or in the
	// mailbox of an EtherCAT device.
	// Data has the header of AMS/TCP in front all the same. Stream is -1, and
	// there are no IP addresses.
	Monitor bool
	Data    []byte
}

// File is what a capture has of ADS.
type File struct {
	Packets  int
	Messages []Message // in the order in which they were complete

	// Segments and Bytes are the TCP segments with data of the ADS port, and
	// their bytes. A message can need more than one segment, and a segment can
	// have more than one message.
	Segments, Bytes int
	// Repeated are bytes that were sent again with the same content.
	Repeated int
	// Incomplete are directions of a connection that end in the middle of a
	// message, and Rest the bytes there.
	Incomplete, Rest int
	// Gaps are directions in which bytes are missing. Nothing is read after a gap.
	Gaps int
	// Conflicts are directions in which bytes were sent again with other
	// content, or do not start with a header. Nothing is read after that.
	Conflicts int
	// Other counts the packets that have no ADS, by the reason.
	Other map[string]int
}

// Packet is one captured Ethernet frame.
type Packet struct {
	Time time.Time
	Data []byte
}

// Open reads a file.
func Open(name string) (*File, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return Read(f)
}

// Read reads a capture.
func Read(r io.Reader) (*File, error) {
	packets, err := Packets(r)
	if err != nil {
		return nil, err
	}
	a := &assembler{f: &File{Packets: len(packets), Other: map[string]int{}}, open: map[flow]*direction{}}
	for i, p := range packets {
		a.packet(i+1, p)
	}
	for _, d := range a.all {
		a.messages(d)
	}
	slices.SortStableFunc(a.f.Messages, func(x, y Message) int { return cmp.Compare(x.Frame, y.Frame) })
	return a.f, nil
}

// Packets returns the frames of a capture. Those of a loopback interface have an
// Ethernet header with zeros as the addresses.
func Packets(r io.Reader) ([]Packet, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxFile+1))
	switch {
	case err != nil:
		return nil, err
	case len(b) > MaxFile:
		return nil, fmt.Errorf("%w: more than %d bytes", ErrFormat, MaxFile)
	case len(b) < 4:
		return nil, ErrFormat
	}
	switch binary.LittleEndian.Uint32(b) {
	case 0xA1B2C3D4:
		return pcap(b, binary.LittleEndian, time.Microsecond)
	case 0xA1B23C4D:
		return pcap(b, binary.LittleEndian, time.Nanosecond)
	case 0xD4C3B2A1:
		return pcap(b, binary.BigEndian, time.Microsecond)
	case 0x4D3CB2A1:
		return pcap(b, binary.BigEndian, time.Nanosecond)
	case blockSection:
		return pcapng(b)
	case 0x55424D47: // GMBU
		return netmon(b)
	}
	return nil, ErrFormat
}

// netmon reads version 2.0 of the files of Microsoft Network Monitor, which the
// ADS Monitor of TwinCAT writes.
func netmon(b []byte) ([]Packet, error) {
	le := binary.LittleEndian
	if len(b) < 32 || le.Uint16(b[4:]) != 0x0200 || le.Uint16(b[6:]) != linkEthernet {
		return nil, ErrFormat
	}
	start, size := uint64(le.Uint32(b[24:])), uint64(le.Uint32(b[28:]))
	if size%4 != 0 || start+size > uint64(len(b)) {
		return nil, ErrFormat
	}
	var all []Packet
	end := uint64(32)
	for table := b[start : start+size]; len(table) > 0; table = table[4:] {
		at := uint64(le.Uint32(table))
		// The frames follow each other, so a file cannot give a frame twice.
		if at < end || at+16 > uint64(len(b)) {
			return nil, ErrFormat
		}
		n := uint64(le.Uint32(b[at+12:]))
		end = at + 16 + n
		if end > uint64(len(b)) {
			return nil, ErrFormat
		}
		// 100 ns since 1601, as in the samples of ADS.
		const epoch = 11644473600
		ticks := le.Uint64(b[at:])
		all = append(all, Packet{time.Unix(int64(ticks/1e7)-epoch, int64(ticks%1e7)*100).UTC(), b[at+16 : end : end]})
	}
	return all, nil
}

// Link types of pcap.
const (
	linkLoopback = 0
	linkEthernet = 1
)

// ethernet returns a frame of a link type as one of Ethernet.
func ethernet(link uint16, b []byte) []byte {
	if link != linkLoopback {
		return b
	}
	head := make([]byte, 14, 14+len(b))
	if len(b) < 4 {
		return nil
	}
	if binary.LittleEndian.Uint32(b) == 2 { // AF_INET, in the order of the machine
		binary.BigEndian.PutUint16(head[12:], ipv4)
	}
	return append(head, b[4:]...)
}

func pcap(b []byte, order binary.ByteOrder, unit time.Duration) ([]Packet, error) {
	if len(b) < 24 {
		return nil, ErrFormat
	}
	link := order.Uint16(b[20:])
	if order == binary.BigEndian {
		link = order.Uint16(b[22:])
	}
	if link != linkEthernet && link != linkLoopback {
		return nil, fmt.Errorf("%w: link type %d, want Ethernet or loopback", ErrFormat, link)
	}
	var all []Packet
	for b = b[24:]; len(b) > 0; {
		if len(b) < 16 {
			return nil, ErrFormat
		}
		at := time.Unix(int64(order.Uint32(b)), int64(order.Uint32(b[4:]))*int64(unit)).UTC()
		n := order.Uint32(b[8:])
		b = b[16:]
		if uint64(n) > uint64(len(b)) {
			return nil, ErrFormat
		}
		all = append(all, Packet{at, ethernet(link, b[:n:n])})
		b = b[n:]
	}
	return all, nil
}

// Blocks of pcapng.
const (
	blockSection   = 0x0A0D0D0A
	blockInterface = 1
	blockPacket    = 6
)

func pcapng(b []byte) ([]Packet, error) {
	var (
		order binary.ByteOrder = binary.LittleEndian
		units []uint64         // of a second, for each interface
		links []uint16         // of each interface
		all   []Packet
	)
	for len(b) > 0 {
		if len(b) < 12 {
			return nil, ErrFormat
		}
		kind := order.Uint32(b)
		if kind == blockSection {
			switch binary.LittleEndian.Uint32(b[8:]) {
			case 0x1A2B3C4D:
				order = binary.LittleEndian
			case 0x4D3C2B1A:
				order = binary.BigEndian
			default:
				return nil, ErrFormat
			}
			units, links = nil, nil
		}
		n := order.Uint32(b[4:])
		if n < 12 || n%4 != 0 || uint64(n) > uint64(len(b)) || order.Uint32(b[n-4:]) != n {
			return nil, ErrFormat
		}
		body := b[8 : n-4]
		b = b[n:]
		switch kind {
		case blockInterface:
			if len(body) < 8 {
				return nil, ErrFormat
			}
			link := order.Uint16(body)
			if link != linkEthernet && link != linkLoopback {
				return nil, fmt.Errorf("%w: link type %d, want Ethernet or loopback", ErrFormat, link)
			}
			unit, err := resolution(body[8:], order)
			if err != nil {
				return nil, err
			}
			units, links = append(units, unit), append(links, link)
		case blockPacket:
			if len(body) < 20 {
				return nil, ErrFormat
			}
			i, size := order.Uint32(body), order.Uint32(body[12:])
			if uint64(i) >= uint64(len(units)) || uint64(size) > uint64(len(body)-20) {
				return nil, ErrFormat
			}
			ticks := uint64(order.Uint32(body[4:]))<<32 | uint64(order.Uint32(body[8:]))
			at := time.Unix(int64(ticks/units[i]), int64(ticks%units[i]*(uint64(time.Second)/units[i]))).UTC()
			all = append(all, Packet{at, ethernet(links[i], body[20:20+size:20+size])})
		}
	}
	return all, nil
}

// resolution returns the units of a second of the times of an interface.
func resolution(options []byte, order binary.ByteOrder) (uint64, error) {
	const end, tsresol = 0, 9
	for len(options) >= 4 {
		code, n := order.Uint16(options), int(order.Uint16(options[2:]))
		if code == end {
			break
		}
		padded := (n + 3) &^ 3
		if len(options) < 4+padded {
			return 0, ErrFormat
		}
		if code == tsresol {
			if n != 1 || options[4] > 9 { // a power of ten
				return 0, fmt.Errorf("%w: an unknown resolution of time", ErrFormat)
			}
			unit := uint64(1)
			for range options[4] {
				unit *= 10
			}
			return unit, nil
		}
		options = options[4+padded:]
	}
	return 1e6, nil
}

// flow is one direction of a TCP connection.
type flow struct{ src, dst netip.AddrPort }

type segment struct {
	seq   uint32
	frame int
	time  time.Time
	data  []byte
}

type direction struct {
	flow
	stream   int
	first    uint32 // sequence number of the first byte
	segments []segment
}

type assembler struct {
	f       *File
	open    map[flow]*direction
	all     []*direction
	streams int
}

func (a *assembler) other(reason string) { a.f.Other[reason]++ }

func (a *assembler) packet(n int, p Packet) {
	d := p.Data
	if len(d) < 14 {
		a.other("damaged")
		return
	}
	kind := binary.BigEndian.Uint16(d[12:])
	d = d[14:]
	switch kind {
	case ipv4:
	case typeEtherCAT:
		a.etherCAT(n, p.Time, d)
		return
	default:
		a.other(fmt.Sprintf("ethertype %#04x", kind))
		return
	}
	if len(d) < 20 || d[0]>>4 != 4 {
		a.other("damaged")
		return
	}
	head, total := int(d[0]&0xF)*4, int(binary.BigEndian.Uint16(d[2:]))
	switch {
	case head < 20 || total < head || total > len(d):
		a.other("damaged")
		return
	case binary.BigEndian.Uint16(d[6:])&0x3FFF != 0:
		a.other("IP fragment")
		return
	}
	src, dst := netip.AddrFrom4([4]byte(d[12:16])), netip.AddrFrom4([4]byte(d[16:20]))
	const tcp, udp = 6, 17
	switch protocol := d[9]; protocol {
	case tcp:
		a.tcp(n, p.Time, src, dst, d[head:total])
	case udp:
		a.udp(n, p.Time, src, dst, d[head:total])
	default:
		a.other(fmt.Sprintf("IP protocol %d", protocol))
	}
}

// EtherTypes.
const (
	ipv4         = 0x0800
	typeEtherCAT = 0x88A4
)

// etherCAT reads a frame with that EtherType. The ADS Monitor of TwinCAT writes
// the type for AMS and one message, a network has the type for datagrams.
func (a *assembler) etherCAT(n int, at time.Time, d []byte) {
	const head, typeDatagrams, typeAMS = 2, 1, 2
	switch {
	case len(d) >= head && d[1]>>4 == typeAMS:
		if !a.ams(n, at, d[head:]) {
			a.other("damaged")
		}
	case len(d) >= head && d[1]>>4 == typeDatagrams && a.mailboxes(n, at, d[head:]):
	default:
		a.other("EtherCAT without AMS")
	}
}

// mailboxes reads the AMS messages (AoE) in the datagrams of an EtherCAT frame,
// and reports whether there are any. A frame passes the recorder twice, on its
// way to the devices and back. A write is taken from the first and a read from
// the second: the working counter, behind the data, is 0 until a device has
// done what the datagram says.
func (a *assembler) mailboxes(n int, at time.Time, d []byte) (found bool) {
	const head, counter, mailbox, typeAoE = 10, 2, 6, 1
	for more := true; more && len(d) >= head+counter; {
		size := int(binary.LittleEndian.Uint16(d[6:]) & 0x7FF)
		if size > len(d)-head-counter {
			break
		}
		more = d[7]&0x80 != 0
		data, done := d[head:head+size], binary.LittleEndian.Uint16(d[head+size:]) != 0
		var taken bool
		switch d[0] {
		case 1, 4: // read by position, by address
			taken = done
		case 2, 5: // write
			taken = !done
		}
		d = d[head+size+counter:]
		if !taken || len(data) < mailbox || data[5]&0xF != typeAoE {
			continue
		}
		if size := int(binary.LittleEndian.Uint16(data)); size <= len(data)-mailbox && a.ams(n, at, data[mailbox:mailbox+size]) {
			found = true
		}
	}
	return found
}

// ams takes a message without the header of AMS/TCP. It returns false when d is
// not one.
func (a *assembler) ams(n int, at time.Time, d []byte) bool {
	const ams = HeaderLen - 6
	if len(d) < ams || uint64(binary.LittleEndian.Uint32(d[20:])) != uint64(len(d)-ams) {
		return false
	}
	frame := binary.LittleEndian.AppendUint32(make([]byte, 2, 6+len(d)), uint32(len(d)))
	a.f.Messages = append(a.f.Messages, Message{Frame: n, Time: at, Stream: -1, Data: append(frame, d...), Monitor: true})
	return true
}

func (a *assembler) udp(n int, at time.Time, src, dst netip.Addr, d []byte) {
	if len(d) < 8 || int(binary.BigEndian.Uint16(d[4:])) != len(d) {
		a.other("damaged")
		return
	}
	m := Message{Frame: n, Time: at, UDP: true, Src: netip.AddrPortFrom(src, binary.BigEndian.Uint16(d)), Dst: netip.AddrPortFrom(dst, binary.BigEndian.Uint16(d[2:])), Data: d[8:]}
	if m.Src.Port() != PortUDP && m.Dst.Port() != PortUDP {
		a.other("other UDP port")
		return
	}
	a.f.Messages = append(a.f.Messages, m)
}

func (a *assembler) tcp(n int, at time.Time, src, dst netip.Addr, d []byte) {
	if len(d) < 20 || int(d[12]>>4)*4 < 20 || int(d[12]>>4)*4 > len(d) {
		a.other("damaged")
		return
	}
	f := flow{netip.AddrPortFrom(src, binary.BigEndian.Uint16(d)), netip.AddrPortFrom(dst, binary.BigEndian.Uint16(d[2:]))}
	if f.src.Port() != PortTCP && f.dst.Port() != PortTCP {
		a.other("other TCP port")
		return
	}
	const syn = 2
	seq, start, data := binary.BigEndian.Uint32(d[4:]), d[13]&syn != 0, d[int(d[12]>>4)*4:]
	if start {
		seq++
	}
	dir := a.open[f]
	if dir == nil || start && dir.first != seq {
		dir = &direction{flow: f, first: seq, stream: a.streams}
		// The other direction, when it is there and has no other partner.
		if back := a.open[flow{f.dst, f.src}]; back != nil && (a.open[f] == nil || back.stream != a.open[f].stream) {
			dir.stream = back.stream
		} else {
			a.streams++
		}
		a.open[f] = dir
		a.all = append(a.all, dir)
	}
	if len(data) == 0 {
		return
	}
	a.f.Segments++
	a.f.Bytes += len(data)
	dir.segments = append(dir.segments, segment{seq, n, at, data})
}

// messages cuts one direction into messages.
func (a *assembler) messages(d *direction) {
	// Differences as signed numbers: a sequence number can wrap around.
	offset := func(s segment) int64 { return int64(int32(s.seq - d.first)) }
	// A direction can have been recorded out of order, also at its start.
	low := int64(0)
	for _, s := range d.segments {
		low = min(low, offset(s))
	}
	slices.SortStableFunc(d.segments, func(x, y segment) int { return cmp.Compare(offset(x), offset(y)) })
	var (
		stream []byte
		last   []segment // of what is in stream, with the seq as the end
	)
	for _, s := range d.segments {
		at := offset(s) - low
		if at > int64(len(stream)) {
			a.f.Gaps++
			break
		}
		old := min(int64(len(stream))-at, int64(len(s.data)))
		if string(stream[at:at+old]) != string(s.data[:old]) {
			a.f.Conflicts++
			break
		}
		a.f.Repeated += int(old)
		stream = append(stream, s.data[old:]...)
		last = append(last, segment{frame: s.frame, time: s.time, seq: uint32(len(stream))})
	}
	const header, max = 6, 16 << 20
	done := 0
	for done < len(stream) {
		rest := stream[done:]
		if len(rest) >= 2 && (rest[0] != 0 || rest[1] != 0) || len(rest) >= header && binary.LittleEndian.Uint32(rest[2:]) > max {
			a.f.Conflicts++
			return
		}
		if len(rest) < header || uint64(len(rest)-header) < uint64(binary.LittleEndian.Uint32(rest[2:])) {
			a.f.Incomplete++
			a.f.Rest += len(rest)
			return
		}
		n := header + int(binary.LittleEndian.Uint32(rest[2:]))
		done += n
		for int(last[0].seq) < done {
			last = last[1:]
		}
		a.f.Messages = append(a.f.Messages, Message{Frame: last[0].frame, Time: last[0].time, Stream: d.stream, Src: d.src, Dst: d.dst, Data: rest[:n:n]})
	}
}
