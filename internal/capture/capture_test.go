// SPDX-License-Identifier: MIT

package capture_test

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/otfabric/go-ads/internal/capture"
)

var (
	le = binary.LittleEndian
	be = binary.BigEndian
)

// ip makes an Ethernet frame with an IPv4 packet from 10.0.0.a to 10.0.0.b.
func ip(protocol byte, a, b byte, data []byte) []byte {
	f := append(make([]byte, 12), 8, 0)
	f = be.AppendUint16(append(f, 0x45, 0), uint16(20+len(data)))
	f = append(f, 0, 0, 0, 0, 64, protocol, 0, 0, 10, 0, 0, a, 10, 0, 0, b)
	return append(append(f, data...), 0xEE, 0xEE) // with padding
}

const syn = 2

func tcp(from, to uint16, seq uint32, flags byte, data string) []byte {
	b := be.AppendUint32(be.AppendUint16(be.AppendUint16(nil, from), to), seq)
	return append(append(b, 0, 0, 0, 0, 0x50, flags, 0, 0, 0, 0, 0, 0), data...)
}

func udp(from, to uint16, data string) []byte {
	b := be.AppendUint16(be.AppendUint16(be.AppendUint16(nil, from), to), uint16(8+len(data)))
	return append(append(b, 0, 0), data...)
}

// up is a segment from the client, down one from the device.
func up(seq uint32, flags byte, data string) []byte {
	return ip(6, 1, 2, tcp(50000, capture.PortTCP, seq, flags, data))
}

func down(seq uint32, flags byte, data string) []byte {
	return ip(6, 2, 1, tcp(capture.PortTCP, 50000, seq, flags, data))
}

func pcap(order binary.AppendByteOrder, magic uint32, packets ...[]byte) []byte {
	b := order.AppendUint32(nil, magic)
	b = append(b, make([]byte, 16)...)
	b = order.AppendUint32(b, 1)
	for i, p := range packets {
		for _, v := range []int{1000, i + 1, len(p), len(p)} {
			b = order.AppendUint32(b, uint32(v))
		}
		b = append(b, p...)
	}
	return b
}

func file(packets ...[]byte) []byte { return pcap(le, 0xA1B2C3D4, packets...) }

func block(order binary.AppendByteOrder, kind uint32, body []byte) []byte {
	for len(body)%4 != 0 {
		body = append(body, 0)
	}
	b := order.AppendUint32(order.AppendUint32(nil, kind), uint32(12+len(body)))
	return order.AppendUint32(append(b, body...), uint32(12+len(body)))
}

func section(order binary.AppendByteOrder) []byte {
	return block(order, 0x0A0D0D0A, append(order.AppendUint32(nil, 0x1A2B3C4D), make([]byte, 12)...))
}

func iface(order binary.AppendByteOrder, link uint16, options ...byte) []byte {
	return block(order, 1, append(append(order.AppendUint16(nil, link), 0, 0, 0, 0, 0, 0), options...))
}

func enhanced(order binary.AppendByteOrder, n uint32, ticks uint64, data []byte) []byte {
	b := order.AppendUint32(order.AppendUint32(order.AppendUint32(nil, n), uint32(ticks>>32)), uint32(ticks))
	return block(order, 6, append(order.AppendUint32(order.AppendUint32(b, uint32(len(data))), uint32(len(data))), data...))
}

// loopback makes a frame of an Ethernet frame as a loopback interface has it.
func loopback(family uint32, frame []byte) []byte {
	return append(le.AppendUint32(nil, family), frame[14:]...)
}

// monitored is a file of the ADS Monitor of TwinCAT.
func monitored(ticks uint64, frames ...[]byte) []byte {
	b := append([]byte("GMBU\x00\x02\x01\x00"), make([]byte, 24)...)
	var table []byte
	for _, f := range frames {
		table = le.AppendUint32(table, uint32(len(b)))
		b = le.AppendUint32(le.AppendUint32(le.AppendUint64(b, ticks), uint32(len(f))), uint32(len(f)))
		b = append(b, f...)
	}
	le.PutUint32(b[24:], uint32(len(b)))
	le.PutUint32(b[28:], uint32(len(table)))
	return append(b, table...)
}

// inside is a frame of the ADS Monitor with an AMS message.
func inside(command, flags byte, data string) []byte {
	b := append(make([]byte, 12), 0x88, 0xA4, 0, 0x20)
	b = append(b, "device\x10\x27client\x01\x80"...)
	b = le.AppendUint32(append(b, command, 0, flags, 0), uint32(len(data)))
	return append(append(b, make([]byte, 8)...), data...)
}

func read(t *testing.T, b []byte) *capture.File {
	t.Helper()
	f, err := capture.Read(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func texts(f *capture.File) string {
	var all []string
	for _, m := range f.Messages {
		s := string(m.Data)
		if !m.UDP {
			s = s[capture.HeaderLen:]
		}
		all = append(all, s)
	}
	return strings.Join(all, ",")
}

// message is an AMS/TCP frame around what follows its six bytes.
func message(s string) string { return "\x00\x00" + string(le.AppendUint32(nil, uint32(len(s)))) + s }

// amsHeader is an AMS header of 32 bytes, with nothing in it.
var amsHeader = strings.Repeat("\x00", 32)

// with is an AMS/TCP frame with an AMS header and a text as its data: 38 bytes and
// the text.
func with(text string) string { return message(amsHeader + text) }

func TestFormats(t *testing.T) {
	p := ip(17, 1, 2, udp(1, capture.PortUDP, "hello"))
	at := func(ns int) time.Time { return time.Unix(1000, int64(ns)).UTC() }
	other := func(b []byte) []byte { b[20] = 0; return b }
	for name, c := range map[string]struct {
		b  []byte
		at time.Time
	}{
		"microseconds":             {file(p), at(1000)},
		"nanoseconds":              {pcap(le, 0xA1B23C4D, p), at(1)},
		"big-endian":               {pcap(be, 0xA1B2C3D4, p), at(1000)},
		"big-endian, nanoseconds":  {pcap(be, 0xA1B23C4D, p), at(1)},
		"pcapng":                   {bytes.Join([][]byte{section(le), iface(le, 1), block(le, 5, nil), enhanced(le, 0, 1000*1e6+7, p)}, nil), at(7000)},
		"pcapng, big-endian":       {bytes.Join([][]byte{section(be), iface(be, 1), enhanced(be, 0, 1000*1e6+7, p)}, nil), at(7000)},
		"pcapng, nanoseconds":      {bytes.Join([][]byte{section(le), iface(le, 1, 2, 0, 1, 0, 'x', 0, 0, 0, 9, 0, 1, 0, 9, 0, 0, 0), enhanced(le, 0, 1000*1e9+7, p)}, nil), at(7)},
		"pcapng, end of options":   {bytes.Join([][]byte{section(le), iface(le, 1, 0, 0, 0, 0), enhanced(le, 0, 1000*1e6, p)}, nil), at(0)},
		"pcapng, other interfaces": {bytes.Join([][]byte{section(le), iface(le, 1), section(le), iface(le, 1), iface(le, 1, 9, 0, 1, 0, 0, 0, 0, 0), enhanced(le, 1, 1000, p)}, nil), at(0)},
		"loopback":                 {other(file(loopback(2, p))), at(1000)},
		"pcapng, loopback":         {bytes.Join([][]byte{section(le), iface(le, 1), iface(le, 0), enhanced(le, 1, 1000*1e6, loopback(2, p))}, nil), at(0)},
		"ADS Monitor":              {monitored((11644473600+1000)*1e7+3, p), at(300)},
	} {
		f := read(t, c.b)
		if f.Packets != 1 || texts(f) != "hello" || !f.Messages[0].Time.Equal(c.at) || f.Messages[0].Frame != 1 || f.Messages[0].Dst.String() != "10.0.0.2:48899" {
			t.Errorf("%s: %+v", name, f)
		}
	}
	damaged := file(p)
	le.PutUint32(damaged[24+8:], 1<<31)
	link := file()
	link[20] = 101
	change := func(at int, v byte) []byte { b := monitored(1, p); b[at] = v; return b }
	again := monitored(1, p)
	le.PutUint32(again[28:], 8)
	again = append(again, again[len(again)-4:]...)
	long := section(le)
	le.PutUint32(long[4:], 1<<30)
	end := section(le)
	end[len(end)-1]++
	order := section(le)
	order[8] = 0
	toolong := enhanced(le, 0, 0, p)
	le.PutUint32(toolong[8+12:], 1<<30)
	for name, b := range map[string][]byte{
		"empty": nil, "short": {1, 2, 3}, "text": []byte("no capture"), "header": file()[:23], "record": file(p)[:30], "data": file(p)[:50],
		"length": damaged, "link type": link, "block": section(le)[:10], "block length": long, "block end": end, "byte order": order,
		"interface": append(section(le), block(le, 1, nil)...), "interface link": append(section(le), iface(le, 101)...),
		"option": append(section(le), iface(le, 1, 2, 0, 9, 0)...), "resolution": append(section(le), iface(le, 1, 9, 0, 1, 0, 0x86, 0, 0, 0)...),
		"packet": append(section(le), block(le, 6, nil)...), "no interface": append(section(le), enhanced(le, 0, 0, p)...),
		"monitor header": monitored(1)[:31], "monitor version": change(5, 1), "monitor link": change(6, 0), "monitor table": change(28, 5), "monitor end": change(28, 8),
		"monitor frame": change(len(monitored(1, p))-4, 31), "monitor frame behind the end": change(len(monitored(1, p))-3, 1), "monitor frame length": change(32+13, 1), "monitor frame twice": again,
		"packet length": bytes.Join([][]byte{section(le), iface(le, 1), toolong}, nil),
		"packet time":   bytes.Join([][]byte{section(le), iface(le, 1, 9, 0, 1, 0, 0, 0, 0, 0), enhanced(le, 0, 1<<63, p)}, nil),
	} {
		if _, err := capture.Read(bytes.NewReader(b)); !errors.Is(err, capture.ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := capture.Read(io.LimitReader(zeros{}, capture.MaxFile+1)); !errors.Is(err, capture.ErrFormat) {
		t.Error(err)
	}
	if _, err := capture.Read(iotest.ErrReader(io.ErrClosedPipe)); !errors.Is(err, io.ErrClosedPipe) {
		t.Error(err)
	}
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// Packets that are not read are counted, and a damaged one ends nothing.
func TestOtherPackets(t *testing.T) {
	change := func(b []byte, at int, v byte) []byte { b[at] = v; return b }
	f := read(t, file(
		[]byte("short"), change(up(0, 0, ""), 12, 9), up(0, 0, "")[:20],
		change(up(0, 0, ""), 14, 0x65), change(up(0, 0, ""), 14, 0x44), change(up(0, 0, ""), 16, 0xFF), change(up(0, 0, ""), 21, 1),
		ip(1, 1, 2, nil), ip(17, 1, 2, nil), change(ip(17, 1, 2, udp(1, 2, "")), 39, 9), ip(17, 1, 2, udp(1, 2, "")),
		ip(6, 1, 2, nil), change(up(0, 0, ""), 46, 0x40), change(up(0, 0, ""), 46, 0xF0), ip(6, 1, 2, tcp(1, 2, 0, 0, "x")),
	))
	want := map[string]int{"damaged": 10, "ethertype 0x0900": 1, "IP fragment": 1, "IP protocol 1": 1, "other UDP port": 1, "other TCP port": 1}
	n := 0
	for k, v := range f.Other {
		n += v
		if want[k] != v {
			t.Errorf("%s: %d, want %d", k, v, want[k])
		}
	}
	if len(f.Messages) != 0 || n != 15 || f.Packets != 15 || f.Segments != 0 {
		t.Errorf("%+v", f)
	}
}

// The ADS Monitor of TwinCAT records AMS messages without TCP.
func TestMonitor(t *testing.T) {
	damaged := inside(1, 4, "")
	damaged[14+2+20] = 1
	f := read(t, monitored(1, inside(4, 4, ""), inside(8, 4, "sample"), damaged, inside(4, 4, "")[:20], append(make([]byte, 12), 0x88, 0xA4, 0, 0x10), make([]byte, 14)))
	if len(f.Messages) != 2 || f.Other["damaged"] != 2 || f.Other["EtherCAT without AMS"] != 1 || f.Other["ethertype 0x0000"] != 1 {
		t.Fatalf("%+v", f)
	}
	m := f.Messages[1]
	if !m.Monitor || m.Stream != -1 || m.Frame != 2 || m.Src.IsValid() || string(m.Data) != message(string(inside(8, 4, "sample")[16:])) {
		t.Errorf("%+v", m)
	}
	if all, short := f.Exchanges(); len(all) != 1 || short != 0 || all[0].Request.Frame != 1 {
		t.Errorf("a notification is no exchange: %+v, %d", all, short)
	}
	b := file(loopback(24, up(0, 0, "")), []byte("abc"))
	b[20] = 0
	if f := read(t, b); f.Other["ethertype 0x0000"] != 1 || f.Other["damaged"] != 1 {
		t.Errorf("%+v", f)
	}
}

// datagram is one of an EtherCAT frame, with the AMS message in a mailbox.
func datagram(command byte, counter uint16, more bool, mailbox string) []byte {
	b := le.AppendUint16([]byte{command, 0, 0xEA, 3, 0, 0x10}, uint16(len(mailbox)))
	if more {
		b[7] |= 0x80
	}
	return le.AppendUint16(append(append(b, 0, 0), mailbox...), counter)
}

// The messages in the mailboxes of EtherCAT devices, each from one of the two
// times that a frame passes the recorder.
func TestMailbox(t *testing.T) {
	const get, write, readPosition, writePosition, readWrite = 4, 5, 1, 2, 12
	mail := func(text string, kind byte) string {
		ams := string(inside(3, 4, text)[16:])
		return string(le.AppendUint16(nil, uint16(len(ams)))) + "\x00\x00\x00" + string([]byte{kind}) + ams
	}
	frame := func(datagrams ...[]byte) []byte {
		return append(append(make([]byte, 12), 0x88, 0xA4, 0, 0x10), bytes.Join(datagrams, nil)...)
	}
	long := mail("long", 0x11)
	for name, c := range map[string]struct {
		frame []byte
		want  string
	}{
		"write":               {frame(datagram(write, 0, false, mail("one", 0x11))), "one"},
		"write, coming back":  {frame(datagram(write, 1, false, mail("one", 0x11))), ""},
		"read":                {frame(datagram(get, 1, false, mail("one", 1)+"\x00\x00")), "one"},
		"read, on its way":    {frame(datagram(get, 0, false, mail("one", 1))), ""},
		"by position":         {frame(datagram(readPosition, 1, true, mail("one", 1)), datagram(writePosition, 0, false, mail("two", 1))), "onetwo"},
		"another command":     {frame(datagram(readWrite, 1, false, mail("one", 1))), ""},
		"last one ends it":    {frame(datagram(write, 0, false, mail("one", 1)), datagram(write, 0, false, mail("two", 1))), "one"},
		"another protocol":    {frame(datagram(write, 0, false, mail("one", 3))), ""},
		"short mailbox":       {frame(datagram(write, 0, false, "12345")), ""},
		"mailbox cut":         {frame(datagram(write, 0, false, long[:len(long)-1])), ""},
		"no AMS":              {frame(datagram(write, 0, false, "\x01\x00\x00\x00\x00\x01x")), ""},
		"longer than a frame": {frame(datagram(write, 0, false, long)[:20]), ""},
		"nothing":             {frame(), ""},
	} {
		f, got := frameData(t, c.frame)
		if got != c.want || (c.want == "") != (f.Other["EtherCAT without AMS"] == 1) {
			t.Errorf("%s: %q, want %q: %+v", name, got, c.want, f)
		}
	}
}

// frameData reads a file with one frame, and returns the data of the messages.
func frameData(t *testing.T, frame []byte) (*capture.File, string) {
	t.Helper()
	f, text := read(t, monitored(1, frame)), ""
	for _, m := range f.Messages {
		if len(m.Parts) != 1 || !bytes.Equal(frame[m.Parts[0].Offset:][:m.Parts[0].Len], m.Data[6:]) {
			t.Errorf("%+v", m.Parts)
		}
		text += string(m.Data[capture.HeaderLen:])
	}
	return f, text
}

func TestStreams(t *testing.T) {
	// 41 and 44 bytes: the first byte of one has the sequence number 6, that of two 47,
	// and the stream ends before 91.
	one, two := with("one"), with("twotwo")
	both := one + two
	huge := "\x00\x00\xFF\xFF\xFF\xFF"
	for name, c := range map[string]struct {
		packets [][]byte
		want    string
		file    capture.File
	}{
		"one segment each": {[][]byte{up(5, syn, ""), up(6, 0, one), up(47, 0, two)}, "one,twotwo", capture.File{}},
		"two in one":       {[][]byte{up(6, 0, both)}, "one,twotwo", capture.File{}},
		"cut":              {[][]byte{up(6, 0, both[:3]), up(9, 0, both[3:43]), up(49, 0, both[43:])}, "one,twotwo", capture.File{}},
		"out of order":     {[][]byte{up(5, syn, ""), up(9, 0, both[3:]), up(6, 0, both[:3])}, "one,twotwo", capture.File{}},
		"first is late":    {[][]byte{up(9, 0, both[3:]), up(6, 0, both[:3])}, "one,twotwo", capture.File{}},
		"wrap around":      {[][]byte{up(0xFFFFFFFD, 0, both[:5]), up(2, 0, both[5:])}, "one,twotwo", capture.File{}},
		"sent again":       {[][]byte{up(6, 0, one), up(6, 0, one), up(10, 0, both[4:]), up(8, 0, both[2:9])}, "one,twotwo", capture.File{Repeated: 41 + 37 + 7}},
		"other content":    {[][]byte{up(6, 0, one), up(6, 0, with("eno")), up(47, 0, two)}, "one", capture.File{Conflicts: 1}},
		"gap":              {[][]byte{up(6, 0, one), up(48, 0, two[1:])}, "one", capture.File{Gaps: 1}},
		"ends in header":   {[][]byte{up(6, 0, both[:43])}, "one", capture.File{Incomplete: 1, Rest: 2}},
		"ends in message":  {[][]byte{up(6, 0, both[:49])}, "one", capture.File{Incomplete: 1, Rest: 8}},
		"one byte":         {[][]byte{up(6, 0, one+"\x00")}, "one", capture.File{Incomplete: 1, Rest: 1}},
		"no header":        {[][]byte{up(6, 0, one+"xx")}, "one", capture.File{Conflicts: 1}},
		"too long":         {[][]byte{up(6, 0, one+huge)}, "one", capture.File{Conflicts: 1}},
		// A frame without room for an AMS header is no message. What follows it is read.
		"no AMS header":   {[][]byte{up(6, 0, message("abc")+one+message("")+message(amsHeader[:31])+two)}, "one,twotwo", capture.File{Short: 3}},
		"only such ones":  {[][]byte{up(6, 0, message("")+message("x"))}, "", capture.File{Short: 2}},
		"the least there": {[][]byte{up(6, 0, with(""))}, "", capture.File{}},
	} {
		f := read(t, file(c.packets...))
		if texts(f) != c.want || f.Repeated != c.file.Repeated || f.Conflicts != c.file.Conflicts || f.Gaps != c.file.Gaps || f.Incomplete != c.file.Incomplete || f.Rest != c.file.Rest || f.Short != c.file.Short {
			t.Errorf("%s: %q, %+v", name, texts(f), f)
		}
	}
	if f := read(t, file(up(6, 0, with("")))); len(f.Messages) != 1 || len(f.Messages[0].Data) != capture.HeaderLen {
		t.Errorf("%+v", f)
	}
	for name, c := range map[string]struct {
		packets [][]byte
		want    []int // the frame of each message
	}{
		"out of order":                    {[][]byte{up(5, syn, ""), up(9, 0, one[3:]), up(6, 0, one[:3])}, []int{3}},
		"three parts, the middle is last": {[][]byte{up(6, 0, one[:3]), up(12, 0, one[6:]), up(9, 0, one[3:6])}, []int{3}},
		"sent again later":                {[][]byte{up(6, 0, one), up(6, 0, one), up(8, 0, one[2:])}, []int{1}},
		"all of it sent again":            {[][]byte{up(6, 0, both[:5]), up(11, 0, both[5:]), up(6, 0, both)}, []int{2, 2}},
		"one part sent again before":      {[][]byte{up(6, 0, one[:3]), up(6, 0, one[:3]), up(9, 0, one[3:])}, []int{3}},
		"several with one segment":        {[][]byte{up(47, 0, two), up(91, 0, one), up(6, 0, one)}, []int{3, 3, 3}},
		"the first waits for no other":    {[][]byte{up(6, 0, one), up(50, 0, two[3:]), up(47, 0, two[:3])}, []int{1, 3}},
		"gap":                             {[][]byte{up(52, 0, two), up(6, 0, one)}, []int{2}},
	} {
		f := read(t, file(c.packets...))
		var got []int
		for i, m := range f.Messages {
			got = append(got, m.Frame)
			if want := time.Unix(1000, int64(m.Frame)*1000); !m.Time.Equal(want) {
				t.Errorf("%s: message %d at %v, want %v", name, i, m.Time, want)
			}
			// The parts are in the packets, and are the whole message.
			again := make([]byte, len(m.Data))
			for _, p := range m.Parts {
				copy(again[p.At:], c.packets[p.Frame-1][p.Offset:p.Offset+p.Len])
			}
			if !bytes.Equal(again, m.Data) {
				t.Errorf("%s: %+v have %q, want %q", name, m.Parts, again, m.Data)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: frames %v, want %v", name, got, c.want)
		}
	}
	// Every copy of a byte has a place.
	if p := read(t, file(up(6, 0, both), up(8, 0, both[2:43]))).Messages; len(p) != 2 || !slices.Equal(p[0].Parts, []capture.Part{{1, 54, 0, 41}, {2, 54, 2, 39}}) || !slices.Equal(p[1].Parts, []capture.Part{{1, 95, 0, 44}, {2, 93, 0, 2}}) {
		t.Errorf("%+v", p)
	}
	// Both directions have one number, and a new connection between the same ports
	// another one. A repeated SYN does not start one.
	f := read(t, file(up(5, syn, ""), down(70, syn, ""), up(5, syn, ""), up(6, 0, one), down(71, 0, two), up(900, syn, ""), down(800, syn, ""), up(901, 0, one), down(801, 0, two)))
	var streams []int
	for _, m := range f.Messages {
		streams = append(streams, m.Stream)
	}
	if len(streams) != 4 || streams[0] != 0 || streams[1] != 0 || streams[2] != 1 || streams[3] != 1 || f.Messages[2].Frame != 8 {
		t.Errorf("%v, %+v", streams, f)
	}
}

func TestExchangePairs(t *testing.T) {
	frame := func(target, source string, flags byte, invoke byte) string {
		return message(target + source + "\x04\x00" + string(flags) + "\x00" + strings.Repeat("\x00", 8) + string(invoke) + "\x00\x00\x00")
	}
	device, client := "device\x10\x27", "client\x01\x80"
	ask, reply := frame(device, client, 4, 7), frame(client, device, 5, 7)
	f := read(t, file(ip(17, 1, 2, udp(1, capture.PortUDP, "x")), up(1, 0, ask), up(39, 0, ask), down(1, 0, reply), down(39, 0, reply), down(77, 0, reply), up(77, 0, message("short")+frame(device, client, 4, 8))))
	// The frame without an AMS header is no message. One that somebody puts among them
	// by hand is counted, and paired with nothing.
	if f.Short != 1 || len(f.Messages) != 7 {
		t.Fatalf("%+v", f)
	}
	f.Messages = append(f.Messages, capture.Message{Frame: 8, Data: []byte(message("short"))})
	all, short := f.Exchanges()
	if short != 1 || len(all) != 4 {
		t.Fatalf("%d short, %+v", short, all)
	}
	for i, want := range [][2]int{{2, 4}, {3, 5}, {0, 6}, {7, 0}} {
		got := [2]int{}
		if all[i].Request != nil {
			got[0] = all[i].Request.Frame
		}
		if all[i].Response != nil {
			got[1] = all[i].Response.Frame
		}
		if got != want {
			t.Errorf("%d: %v, want %v", i, got, want)
		}
	}
}

func TestLoad(t *testing.T) {
	data := file(up(1, 0, message("x")))
	pack := func(s string) []byte {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		_, _ = z.Write([]byte(s))
		_ = z.Close()
		return b.Bytes()
	}
	manifest := func(files ...string) []byte {
		var m capture.Manifest
		for _, f := range files {
			m.Captures = append(m.Captures, capture.Capture{File: f, SHA256: capture.Sum(data)})
		}
		b, _ := json.Marshal(m)
		return b
	}
	reference := func(d string) string { return capture.ReferenceName("a/x.pcap", d) }
	good, raw := pack(`{"frame":1,"fields":{"a":"b"}}`), []byte("no gzip")
	sums := func(extra string) []byte {
		return []byte(capture.Sum(data) + "  a/x.pcap\n" + capture.Sum(good) + "  " + reference(capture.Tshark) + "\n" + capture.Sum(raw) + "  " + reference(capture.AdsAsync) + "\n" + extra)
	}
	remove := []byte("no file")
	for name, c := range map[string]struct {
		files map[string][]byte
		want  string // in the error
	}{
		"good":                  {map[string][]byte{"manifest.json": manifest("a/x.pcap")}, ""},
		"no manifest":           {nil, "manifest.json"},
		"no JSON":               {map[string][]byte{"manifest.json": []byte("{")}, "JSON"},
		"none":                  {map[string][]byte{"manifest.json": manifest()}, "has no captures"},
		"outside":               {map[string][]byte{"manifest.json": manifest("a/x.pcap", "a/../../x.pcap")}, "is no file below"},
		"a full path":           {map[string][]byte{"manifest.json": manifest(filepath.Join(os.TempDir(), "x.pcap"))}, "is no file below"},
		"no name":               {map[string][]byte{"manifest.json": manifest("")}, "is no file below"},
		"missing":               {map[string][]byte{"manifest.json": manifest("a/x.pcap", "a/y.pcap")}, "y.pcap"},
		"twice":                 {map[string][]byte{"manifest.json": manifest("a/x.pcap", "a/x.pcap")}, "twice"},
		"unknown":               {map[string][]byte{"manifest.json": manifest("a/x.pcap"), "a/z.pcap": data}, "a/z.pcap is not in"},
		"changed":               {map[string][]byte{"manifest.json": manifest("a/x.pcap"), "a/x.pcap": data[1:]}, "SHA-256"},
		"no sums":               {map[string][]byte{"manifest.json": manifest("a/x.pcap"), "SHA256SUMS": nil}, "SHA256SUMS has"},
		"a changed reference":   {map[string][]byte{"manifest.json": manifest("a/x.pcap"), reference(capture.Tshark): raw}, "x.pcap.tshark.jsonl.gz has the SHA-256"},
		"a sum too many":        {map[string][]byte{"manifest.json": manifest("a/x.pcap"), "SHA256SUMS": sums("00  a/y.pcap\n")}, "a/y.pcap"},
		"a sum twice":           {map[string][]byte{"manifest.json": manifest("a/x.pcap"), "SHA256SUMS": sums("00  a/x.pcap\n")}, "twice there"},
		"no file with the sums": {map[string][]byte{"manifest.json": manifest("a/x.pcap"), "SHA256SUMS": remove}, "SHA256SUMS"},
		"no reference":          {map[string][]byte{"manifest.json": manifest("a/x.pcap"), reference(capture.AdsAsync): remove}, "ads-async"},
	} {
		dir := t.TempDir()
		all := map[string][]byte{"a/x.pcap": data, reference(capture.Tshark): good, reference(capture.AdsAsync): raw, "SHA256SUMS": sums("")}
		for k, v := range c.files {
			all[k] = v
		}
		for k, v := range all {
			if string(v) == string(remove) {
				continue
			}
			p := filepath.Join(dir, filepath.FromSlash(k))
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, v, 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := capture.Load(dir); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if name != "good" {
			continue
		}
		list := t.TempDir()
		for want, files := range map[string][]string{"": {"a/x.pcap"}, "y.pcap": {"a/x.pcap", "a/y.pcap"}} {
			if err := os.WriteFile(filepath.Join(list, "extended.json"), manifest(files...), 0o600); err != nil {
				t.Fatal(err)
			}
			if m, err := capture.LoadExtended(list, dir); len(m.Captures) != len(files) || (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
				t.Errorf("extended: %v", err)
			}
			if err := os.Rename(filepath.Join(list, "extended.json"), filepath.Join(list, "aoe.json")); err != nil {
				t.Fatal(err)
			}
			if m, err := capture.LoadAoE(list, dir); len(m.Captures) != len(files) || (err == nil) != (want == "") {
				t.Errorf("ADS over EtherCAT: %v", err)
			}
		}
		odd := filepath.Join(t.TempDir(), "[")
		if err := os.Rename(dir, odd); err != nil {
			t.Fatal(err)
		}
		if _, err := capture.Load(odd); !errors.Is(err, filepath.ErrBadPattern) {
			t.Error(err)
		}
		if err := os.Rename(odd, dir); err != nil {
			t.Fatal(err)
		}
		if r, err := capture.References(dir, "a/x.pcap", capture.Tshark); err != nil || len(r) != 1 || r[0].Frame != 1 || r[0].Fields["a"] != "b" {
			t.Errorf("%+v, %v", r, err)
		}
		for want, b := range map[string][]byte{"invalid header": []byte("this is no gzip file"), "unexpected EOF": pack("{}")[:15], "invalid character": pack("x")} {
			if err := os.WriteFile(filepath.Join(dir, "a", "x.pcap.ads-async.jsonl.gz"), b, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := capture.References(dir, "a/x.pcap", capture.AdsAsync); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v", want, err)
			}
		}
	}
	if _, err := capture.References(t.TempDir(), "x", capture.Tshark); !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
	if _, err := capture.Open(filepath.Join(t.TempDir(), "x")); !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
}

// The same capture under another name, in another list or before it was masked is
// found.
func TestDistinct(t *testing.T) {
	if err := capture.Distinct(corpus); err != nil {
		t.Error(err)
	}
	one := func(file, sum, original string) capture.Manifest {
		return capture.Manifest{Captures: []capture.Capture{{File: file, SHA256: sum, Original: capture.Original{SHA256: original}}}}
	}
	for want, lists := range map[string][]capture.Manifest{
		"":                   {one("a", "1", "2"), one("b", "3", "3"), one("c", "4", "4")},
		"b is the same as a": {one("a", "1", "2"), one("b", "2", "2"), one("c", "4", "4")},
		"c is the same as b": {one("a", "1", "2"), one("b", "3", "3"), one("c", "3", "3")},
		"extended.json":      {one("a", "1", "2")},
		"has no captures":    {one("a", "1", "2"), {}},
		"is no file below":   {one("a", "1", "2"), one("../b", "3", "3")},
		"aoe.json":           {one("a", "1", "2"), one("b", "3", "3")},
	} {
		dir := t.TempDir()
		for i, m := range lists {
			b, _ := json.Marshal(m)
			if err := os.WriteFile(filepath.Join(dir, []string{"manifest.json", "extended.json", "aoe.json"}[i]), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := capture.Distinct(dir); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
}

func TestSeeds(t *testing.T) {
	seeds, err := capture.Seeds(corpus)
	if err != nil || len(seeds) != 75 {
		t.Errorf("%d seeds, %v", len(seeds), err)
	}
	if _, err := capture.Seeds(t.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
	dir := t.TempDir()
	list, _ := json.Marshal(capture.Manifest{Captures: []capture.Capture{{File: "x", SHA256: capture.Sum([]byte("no capture"))}}})
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "x"), []byte("no capture"), 0o600), os.WriteFile(filepath.Join(dir, "manifest.json"), list, 0o600)); err != nil {
		t.Fatal(err)
	}
	sums := ""
	for name, text := range map[string]string{"x": "no capture", capture.ReferenceName("x", capture.Tshark): "", capture.ReferenceName("x", capture.AdsAsync): ""} {
		sums += capture.Sum([]byte(text)) + "  " + name + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := capture.Seeds(dir); !errors.Is(err, capture.ErrFormat) {
		t.Error(err)
	}
}

// No file makes the reader fail in another way than with an error, or return
// more than is in it.
func FuzzRead(f *testing.F) {
	f.Add(file(up(5, syn, ""), up(6, 0, message("one")), down(1, 0, message("two")), ip(17, 1, 2, udp(1, capture.PortUDP, "x"))))
	f.Add(bytes.Join([][]byte{section(be), iface(be, 1), enhanced(be, 0, 7, up(6, 0, message("one")))}, nil))
	f.Add(monitored(1, inside(4, 4, ""), inside(8, 4, "sample")))
	f.Add(bytes.Join([][]byte{section(le), iface(le, 0), enhanced(le, 0, 7, loopback(2, up(6, 0, message("one"))))}, nil))
	b, err := os.ReadFile(filepath.Join(corpus, "iti", "unknown_cx1020_route-by-name.pcap"))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := capture.Read(bytes.NewReader(b))
		if err != nil {
			return
		}
		n := 0
		packets, _ := capture.Packets(bytes.NewReader(b))
		for _, m := range r.Messages {
			n += len(m.Data)
			for _, p := range m.Parts {
				if !bytes.Equal(packets[p.Frame-1].Data[p.Offset:p.Offset+p.Len], m.Data[p.At:p.At+p.Len]) {
					t.Errorf("%+v is not in the message", p)
				}
			}
			if m.Frame < 1 || m.Frame > r.Packets {
				t.Errorf("frame %d of %d", m.Frame, r.Packets)
			}
		}
		if n > len(b) || r.Rest > len(b) {
			t.Errorf("%d bytes of messages in a file of %d", n, len(b))
		}
		all, short := r.Exchanges()
		if short > len(r.Messages) || len(all) > len(r.Messages) {
			t.Errorf("%d and %d of %d", len(all), short, len(r.Messages))
		}
	})
}

// A file of a list is read below the directory of the captures, also when a link there
// leads elsewhere.
func TestLoadStaysInside(t *testing.T) {
	outside, dir, lists := t.TempDir(), t.TempDir(), t.TempDir()
	data := file(up(1, 0, message("x")))
	list, _ := json.Marshal(capture.Manifest{Captures: []capture.Capture{{File: "a/x.pcap", SHA256: capture.Sum(data)}}})
	if err := errors.Join(os.WriteFile(filepath.Join(outside, "x.pcap"), data, 0o600), os.WriteFile(filepath.Join(lists, "extended.json"), list, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "a")); err != nil {
		t.Log("this system makes no link:", err) // Windows without the right to
		return
	}
	if _, err := capture.LoadExtended(lists, dir); err == nil {
		t.Error("read a capture outside of the directory")
	}
	if err := os.Remove(filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(outside, filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := capture.LoadExtended(lists, dir); err != nil {
		t.Error(err)
	}
}

// A stream of frames without content is kept as far as a file can have messages, and the
// rest is counted.
func TestMessagesHaveALimit(t *testing.T) {
	defer capture.SetMaxMessages(100)()
	empty := strings.Repeat(with(""), 500)
	f := read(t, file(up(6, 0, empty), down(6, 0, with("answer"))))
	if len(f.Messages) != 100 || f.Incomplete != 2 || f.Rest != 400*capture.HeaderLen+len(with("answer")) {
		t.Errorf("%d messages, %d incomplete, %d bytes left", len(f.Messages), f.Incomplete, f.Rest)
	}
}

// Frames that have no room for an AMS header take no room among the messages, however
// many a stream has: six bytes of a file must not stand for a message each.
func TestShortFramesAreNoMessages(t *testing.T) {
	defer capture.SetMaxMessages(100)()
	f := read(t, file(up(6, 0, strings.Repeat(message(""), 5000)+with("request")), down(6, 0, with("answer"))))
	if texts(f) != "request,answer" || f.Short != 5000 || f.Incomplete != 0 || f.Rest != 0 || f.Conflicts != 0 {
		t.Errorf("%q, %+v", texts(f), f)
	}
}
