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
	"container/heap"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"os"
	"slices"
	"sync/atomic"
	"time"
)

// Ports of the traffic that is read.
const (
	PortTCP uint16 = 48898
	PortUDP uint16 = 48899
)

// MaxFile is the largest file that is read, in bytes.
const MaxFile = 64 << 20

// maxMessages is how many messages of TCP connections are kept: as many as a file of
// MaxFile can have with an AMS header each. A stream of frames that are shorter, which no
// device sends, is so not kept as many more messages than that: what follows the last one
// counts as the rest of an incomplete direction.
var maxMessages = MaxFile / (6 + 32)

// ErrFormat reports a file that is no capture, or is damaged.
var ErrFormat = errors.New("capture: not a pcap, pcapng or Network Monitor file, or a damaged one")

// Message is an AMS/TCP frame, with its header of six bytes, or the content of
// a UDP datagram.
type Message struct {
	// Frame is the number of the packet, from 1, with which the message was there:
	// with all its bytes, and all that TCP gives to a program before them.
	Frame    int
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
	// Parts are the places of Data in the packets, for all copies of a byte that
	// was sent more than once. The header that a Monitor message gets is in none.
	Parts []Part
}

// Part is a place of bytes of a message in [Packet].Data.
type Part struct {
	Frame  int // number of the packet, from 1
	Offset int // in the packet
	At     int // in Message.Data
	Len    int
}

// File is what a capture has of ADS.
type File struct {
	Packets int
	// Reconstructed tells that a recorder of go-ads made the file.
	Reconstructed bool
	Messages      []Message // in the order in which they were complete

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
	// Short are frames of TCP connections that are too short for an AMS header. They
	// are not among the messages.
	Short int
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

// steps counts the work of reading captures, for the tests that bound it: one for each
// packet, for each segment of TCP when it is put in its place in the stream, for each
// message when it is counted and when it is made, for each part of a message in a
// segment, and for each message when requests and answers are paired.
var steps atomic.Int64

// Steps is how many steps reading captures has taken so far.
func Steps() int64 { return steps.Load() }

// Read reads a capture.
func Read(r io.Reader) (*File, error) {
	packets, application, err := packets(r)
	if err != nil {
		return nil, err
	}
	steps.Add(int64(len(packets)))
	a := &assembler{f: &File{Packets: len(packets), Reconstructed: application == Application, Other: map[string]int{}}, open: map[flow]*direction{}}
	a.segments = make([]segment, 0, len(packets))
	for i, p := range packets {
		a.packet(i+1, p)
	}
	a.made = a.early.n // those without TCP
	for _, d := range a.all {
		a.messages(d)
	}
	a.segments = nil
	// All of them in one list of their number, in the order in which they were made.
	if a.made > 0 {
		a.f.Messages = make([]Message, 0, a.made)
		for _, piece := range a.early.pieces {
			a.f.Messages = append(a.f.Messages, piece...)
		}
		for _, d := range a.all {
			a.f.Messages = append(a.f.Messages, d.messages...)
			d.messages = nil
		}
	}
	slices.SortStableFunc(a.f.Messages, func(x, y Message) int { return cmp.Compare(x.Frame, y.Frame) })
	return a.f, nil
}

// Packets returns the frames of a capture. Those of a loopback interface have an
// Ethernet header with zeros as the addresses.
func Packets(r io.Reader) ([]Packet, error) {
	packets, _, err := packets(r)
	return packets, err
}

// packets also returns the application that a pcapng file names.
func packets(r io.Reader) (all []Packet, application string, err error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxFile+1))
	switch {
	case err != nil:
		return nil, "", err
	case len(b) > MaxFile:
		return nil, "", fmt.Errorf("%w: more than %d bytes", ErrFormat, MaxFile)
	case len(b) < 4:
		return nil, "", ErrFormat
	}
	switch binary.LittleEndian.Uint32(b) {
	case 0xA1B2C3D4:
		all, err = pcap(b, binary.LittleEndian, time.Microsecond)
	case 0xA1B23C4D:
		all, err = pcap(b, binary.LittleEndian, time.Nanosecond)
	case 0xD4C3B2A1:
		all, err = pcap(b, binary.BigEndian, time.Microsecond)
	case 0x4D3CB2A1:
		all, err = pcap(b, binary.BigEndian, time.Nanosecond)
	case blockSection:
		return pcapng(b)
	case 0x55424D47: // GMBU
		all, err = netmon(b)
	default:
		err = ErrFormat
	}
	return all, application, err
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
	all := make([]Packet, 0, size/4) // as many as the table names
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
	// Counted first, by their lengths: the list has its size from the start.
	count := 0
	for rest := b[24:]; len(rest) >= 16 && uint64(order.Uint32(rest[8:])) <= uint64(len(rest)-16); count++ {
		rest = rest[16+order.Uint32(rest[8:]):]
	}
	all := make([]Packet, 0, count)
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

// OptionApplication is the option of a pcapng section with the program that wrote it, and
// Application what a recorder of go-ads writes there.
const (
	OptionApplication = 4
	Application       = "go-ads capture.Recorder"
)

func pcapng(b []byte) (all []Packet, application string, err error) {
	var (
		order binary.ByteOrder = binary.LittleEndian
		units []uint64         // of a second, for each interface
		links []uint16         // of each interface
	)
	// The blocks with packets are counted first, by their lengths, so that the list has
	// its size from the start. A file that is not as it has to be ends the count, and is
	// refused below.
	count := 0
	for rest, order := b, order; len(rest) >= 12; {
		kind := order.Uint32(rest)
		if kind == blockSection {
			order = binary.LittleEndian
			if binary.LittleEndian.Uint32(rest[8:]) == 0x4D3C2B1A {
				order = binary.BigEndian
			}
		}
		n := order.Uint32(rest[4:])
		if n < 12 || uint64(n) > uint64(len(rest)) {
			break
		}
		if rest = rest[n:]; kind == blockPacket {
			count++
		}
	}
	all = make([]Packet, 0, count)
	for len(b) > 0 {
		if len(b) < 12 {
			return nil, "", ErrFormat
		}
		kind := order.Uint32(b)
		if kind == blockSection {
			switch binary.LittleEndian.Uint32(b[8:]) {
			case 0x1A2B3C4D:
				order = binary.LittleEndian
			case 0x4D3C2B1A:
				order = binary.BigEndian
			default:
				return nil, "", ErrFormat
			}
			units, links = nil, nil
		}
		n := order.Uint32(b[4:])
		if n < 12 || n%4 != 0 || uint64(n) > uint64(len(b)) || order.Uint32(b[n-4:]) != n {
			return nil, "", ErrFormat
		}
		body := b[8 : n-4]
		b = b[n:]
		switch kind {
		case blockSection:
			if len(body) > 16 {
				if name, _ := option(body[16:], OptionApplication, order); name != nil {
					application = string(name)
				}
			}
		case blockInterface:
			if len(body) < 8 {
				return nil, "", ErrFormat
			}
			link := order.Uint16(body)
			if link != linkEthernet && link != linkLoopback {
				return nil, "", fmt.Errorf("%w: link type %d, want Ethernet or loopback", ErrFormat, link)
			}
			unit, err := resolution(body[8:], order)
			if err != nil {
				return nil, "", err
			}
			units, links = append(units, unit), append(links, link)
		case blockPacket:
			if len(body) < 20 {
				return nil, "", ErrFormat
			}
			i, size := order.Uint32(body), order.Uint32(body[12:])
			if uint64(i) >= uint64(len(units)) || uint64(size)+20 > uint64(len(body)) {
				return nil, "", ErrFormat
			}
			ticks := uint64(order.Uint32(body[4:]))<<32 | uint64(order.Uint32(body[8:]))
			if ticks/units[i] > math.MaxInt64 {
				return nil, "", fmt.Errorf("%w: a time of %d s", ErrFormat, ticks/units[i])
			}
			at := time.Unix(int64(ticks/units[i]), int64(ticks%units[i]*(uint64(time.Second)/units[i]))).UTC()
			all = append(all, Packet{at, ethernet(links[i], body[20:20+size:20+size])})
		}
	}
	return all, application, nil
}

// option returns the value of the first option with a code, or nil without one.
func option(options []byte, wanted uint16, order binary.ByteOrder) ([]byte, error) {
	const end = 0
	for len(options) >= 4 {
		code, n := order.Uint16(options), int(order.Uint16(options[2:]))
		if code == end {
			break
		}
		padded := (n + 3) &^ 3
		if len(options) < 4+padded {
			return nil, ErrFormat
		}
		if code == wanted {
			return options[4 : 4+n], nil
		}
		options = options[4+padded:]
	}
	return nil, nil
}

// resolution returns the units of a second of the times of an interface.
func resolution(options []byte, order binary.ByteOrder) (uint64, error) {
	const tsresol = 9
	v, err := option(options, tsresol, order)
	switch {
	case err != nil:
		return 0, err
	case v == nil:
		return 1e6, nil
	case len(v) != 1 || v[0] > 9: // a power of ten
		return 0, fmt.Errorf("%w: an unknown resolution of time", ErrFormat)
	}
	unit := uint64(1)
	for range v[0] {
		unit *= 10
	}
	return unit, nil
}

// flow is one direction of a TCP connection.
type flow struct{ src, dst netip.AddrPort }

type segment struct {
	seq   uint32
	next  int32 // the place of the next one of its direction among all segments
	frame int
	time  time.Time
	data  []byte
	// offset is the place of data in the packet.
	offset int
}

type direction struct {
	flow
	stream   int
	first    uint32    // sequence number of the first byte
	messages []Message // what messages made of it
	// Its segments, in the list of all of them: the first and the last, how many, and
	// their bytes.
	head, tail int32
	segments   int
	bytes      int
}

// pile is a list that grows without a copy: in pieces, each as long as all before it.
type pile[T any] struct {
	pieces [][]T
	n      int
}

func (p *pile[T]) add(v T) {
	if last := len(p.pieces) - 1; last < 0 || len(p.pieces[last]) == cap(p.pieces[last]) {
		p.pieces = append(p.pieces, make([]T, 0, max(16, p.n)))
	}
	last := len(p.pieces) - 1
	p.pieces[last] = append(p.pieces[last], v)
	p.n++
}

type assembler struct {
	f       *File
	open    map[flow]*direction
	all     []*direction
	streams int
	made    int           // messages of the directions
	early   pile[Message] // those without TCP, which are made as their packets come
	// segments has those of all directions, in the order of the file: no more than
	// there are packets, so it has its size from the start.
	segments []segment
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
		a.tcp(n, p.Time, src, dst, d[head:total], 14+head)
	case udp:
		a.udp(n, p.Time, src, dst, d[head:total], 14+head)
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
		if !a.ams(n, at, d[head:], 14+head) {
			a.other("damaged")
		}
	case len(d) >= head && d[1]>>4 == typeDatagrams && a.mailboxes(n, at, d[head:], 14+head):
	default:
		a.other("EtherCAT without AMS")
	}
}

// mailboxes reads the AMS messages (AoE) in the datagrams of an EtherCAT frame,
// and reports whether there are any. A frame passes the recorder twice, on its
// way to the devices and back. A write is taken from the first and a read from
// the second: the working counter, behind the data, is 0 until a device has
// done what the datagram says.
func (a *assembler) mailboxes(n int, at time.Time, d []byte, offset int) (found bool) {
	end := offset + len(d)
	const head, counter, mailbox, typeAoE = 10, 2, 6, 1
	for more := true; more && len(d) >= head+counter; {
		size := int(binary.LittleEndian.Uint16(d[6:]) & 0x7FF)
		if size > len(d)-head-counter {
			break
		}
		more = d[7]&0x80 != 0
		place := end - len(d) + head + mailbox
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
		if size := int(binary.LittleEndian.Uint16(data)); size <= len(data)-mailbox && a.ams(n, at, data[mailbox:mailbox+size], place) {
			found = true
		}
	}
	return found
}

// ams takes a message without the header of AMS/TCP, and its place in the packet.
// It returns false when d is not one.
func (a *assembler) ams(n int, at time.Time, d []byte, offset int) bool {
	const ams = HeaderLen - 6
	if len(d) < ams || uint64(binary.LittleEndian.Uint32(d[20:]))+ams != uint64(len(d)) {
		return false
	}
	frame := binary.LittleEndian.AppendUint32(make([]byte, 2, 6+len(d)), uint32(len(d)))
	a.early.add(Message{Frame: n, Time: at, Stream: -1, Data: append(frame, d...), Monitor: true, Parts: []Part{{n, offset, 6, len(d)}}})
	return true
}

// udp and tcp get the place of d in the packet.
func (a *assembler) udp(n int, at time.Time, src, dst netip.Addr, d []byte, offset int) {
	if len(d) < 8 || int(binary.BigEndian.Uint16(d[4:])) != len(d) {
		a.other("damaged")
		return
	}
	m := Message{Frame: n, Time: at, UDP: true, Src: netip.AddrPortFrom(src, binary.BigEndian.Uint16(d)), Dst: netip.AddrPortFrom(dst, binary.BigEndian.Uint16(d[2:])), Data: d[8:], Parts: []Part{{n, offset + 8, 0, len(d) - 8}}}
	if m.Src.Port() != PortUDP && m.Dst.Port() != PortUDP {
		a.other("other UDP port")
		return
	}
	a.early.add(m)
}

func (a *assembler) tcp(n int, at time.Time, src, dst netip.Addr, d []byte, offset int) {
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
	place := int32(len(a.segments))
	a.segments = append(a.segments, segment{seq, -1, n, at, data, offset + len(d) - len(data)})
	if dir.segments == 0 {
		dir.head = place
	} else {
		a.segments[dir.tail].next = place
	}
	dir.tail = place
	dir.segments++
	dir.bytes += len(data)
}

// span is a range of a stream.
type span struct {
	start, end int64
	segment    segment
}

// early is a heap of the spans that arrived before what is in front of them.
type early []span

func (e early) Len() int           { return len(e) }
func (e early) Less(i, j int) bool { return e[i].start < e[j].start }
func (e early) Swap(i, j int)      { e[i], e[j] = e[j], e[i] }
func (e *early) Push(x any)        { *e = append(*e, x.(span)) }
func (e *early) Pop() any {
	last := (*e)[len(*e)-1]
	*e = (*e)[:len(*e)-1]
	return last
}

// arrivals returns the segments, in the order of the file, that made the stream
// longer without a gap, each with the end of the stream then. That can be behind
// its own end, when what follows it was there before. A segment that only has bytes
// that were there is not in it.
func arrivals(spans []span) (all []span) {
	all = make([]span, 0, len(spans)) // no more than these
	var waiting early
	end := int64(0)
	for _, s := range spans {
		before := end
		if len(waiting) == 0 && s.start <= end { // in its order: it waits for nothing
			end = max(end, s.end)
		} else {
			heap.Push(&waiting, s)
		}
		for len(waiting) > 0 && waiting[0].start <= end {
			end = max(end, heap.Pop(&waiting).(span).end)
		}
		if end > before {
			all = append(all, span{before, end, s.segment})
		}
	}
	return all
}

// messages cuts one direction into messages. The frame and the time of a message
// are those of the segment with which its bytes, and all in front of them in the
// stream, were there: only then TCP gives them to a program. Segments that were
// sent again later do not change that.
func (a *assembler) messages(d *direction) {
	// Differences as signed numbers: a sequence number can wrap around.
	offset := func(s segment) int64 { return int64(int32(s.seq - d.first)) }
	// A direction can have been recorded out of order, also at its start.
	low := int64(0)
	spans := make([]span, d.segments)
	for i, at := 0, d.head; i < len(spans); i, at = i+1, a.segments[at].next {
		spans[i].segment = a.segments[at]
		low = min(low, offset(spans[i].segment))
	}
	for i := range spans {
		at := offset(spans[i].segment) - low
		spans[i].start, spans[i].end = at, at+int64(len(spans[i].segment.data))
	}
	arrived := arrivals(spans)
	steps.Add(int64(len(spans)))
	slices.SortStableFunc(spans, func(x, y span) int { return cmp.Compare(x.start, y.start) })
	stream := make([]byte, 0, d.bytes) // no more than its segments have
	for i, s := range spans {
		data := s.segment.data
		if s.start > int64(len(stream)) {
			a.f.Gaps++
			spans = spans[:i]
			break
		}
		old := min(int64(len(stream))-s.start, int64(len(data)))
		if string(stream[s.start:s.start+old]) != string(data[:old]) {
			a.f.Conflicts++
			spans = spans[:i]
			break
		}
		a.f.Repeated += int(old)
		stream = append(stream, data[old:]...)
	}
	// The messages of a direction are counted before they are made: their list has its
	// size from the start, and is not copied as it grows.
	const header, max = 6, 16 << 20
	count := 0
	for done := 0; len(stream)-done >= header && stream[done] == 0 && stream[done+1] == 0; {
		n := uint64(binary.LittleEndian.Uint32(stream[done+2:]))
		if n > max || header+n > uint64(len(stream)-done) {
			break
		}
		if done += header + int(n); header+int(n) >= HeaderLen {
			count++
		}
	}
	steps.Add(int64(count))
	if room := maxMessages - a.made; count > room {
		count = room // no more are made, and the room can be gone: see ams
	}
	if count > 0 {
		d.messages = make([]Message, 0, count)
	}
	defer func() {
		a.made += len(d.messages)
		steps.Add(int64(len(d.messages)))
		locate(d.messages, spans)
	}()
	for done := 0; done < len(stream); {
		rest := stream[done:]
		if a.made+len(d.messages) >= maxMessages { // what follows is not read
			a.f.Incomplete++
			a.f.Rest += len(rest)
			return
		}
		if len(rest) >= 2 && (rest[0] != 0 || rest[1] != 0) || len(rest) >= header && binary.LittleEndian.Uint32(rest[2:]) > max {
			a.f.Conflicts++
			return
		}
		if len(rest) < header || uint64(len(rest)) < header+uint64(binary.LittleEndian.Uint32(rest[2:])) {
			a.f.Incomplete++
			a.f.Rest += len(rest)
			return
		}
		n := header + int(binary.LittleEndian.Uint32(rest[2:]))
		done += n
		if n < HeaderLen { // no AMS header: nothing can be made of it, and it takes no room
			a.f.Short++
			continue
		}
		for arrived[0].end < int64(done) {
			arrived = arrived[1:]
		}
		last := arrived[0].segment
		d.messages = append(d.messages, Message{Frame: last.frame, Time: last.time, Stream: d.stream, Src: d.src, Dst: d.dst, Data: rest[:n:n]})
	}
}

// locate fills the Parts of the messages of one direction, which follow each
// other from the start of the stream.
func locate(messages []Message, spans []span) {
	ends, end := make([]int64, len(messages)), int64(0)
	for i, m := range messages {
		end += int64(len(m.Data))
		ends[i] = end
	}
	parts := 0
	defer func() { steps.Add(int64(parts)) }()
	for _, s := range spans {
		i, _ := slices.BinarySearch(ends, s.start+1)
		for ; i < len(messages) && ends[i]-int64(len(messages[i].Data)) < s.end; i++ {
			parts++
			start := ends[i] - int64(len(messages[i].Data))
			from, to := max(start, s.start), min(ends[i], s.end)
			messages[i].Parts = append(messages[i].Parts, Part{Frame: s.segment.frame, Offset: s.segment.offset + int(from-s.start), At: int(from - start), Len: int(to - from)})
		}
	}
}
