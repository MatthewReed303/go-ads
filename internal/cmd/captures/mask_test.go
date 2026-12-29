// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/internal/capture"
)

const secretName, secretPassword = "ENGINEER-PC", "hunter22"

var secretMAC = []byte{0x3C, 0x52, 0x82, 1, 2, 3}

// connections is the answer of a router with the list of its connections, and
// framed one with the header of AMS/TCP.
func connections(names ...string) []byte {
	const router, response = 1, 5
	b := make([]byte, 32)
	binary.LittleEndian.PutUint16(b[14:], router)
	binary.LittleEndian.PutUint16(b[16:], 2) // Read
	binary.LittleEndian.PutUint16(b[18:], response)
	binary.LittleEndian.PutUint32(b[20:], uint32(8+58*len(names)))
	b = binary.LittleEndian.AppendUint32(append(b, 0, 0, 0, 0), uint32(58*len(names)))
	for _, name := range names {
		entry := make([]byte, 58)
		copy(entry[16:], name)
		b = append(b, entry...)
	}
	return b
}

func framed(b []byte) []byte {
	return append(binary.LittleEndian.AppendUint32([]byte{0, 0}, uint32(len(b))), b...)
}

// packet is an Ethernet frame with a TCP segment (protocol 6) or a datagram.
func packet(protocol byte, seq uint32, data []byte) capture.Packet {
	head := binary.BigEndian.AppendUint16(nil, 50000)
	if protocol == 6 {
		head[0], head[1] = 0xBF, 2 // from the device: 48898
		head = append(head, 0xC3, 0x50)
		head = append(binary.BigEndian.AppendUint32(head, seq), 0, 0, 0, 0, 0x50, 0x18, 0xFF, 0xFF, 0, 0, 0, 0)
	} else {
		head = append(head, 0xBF, 3)
		head = append(binary.BigEndian.AppendUint16(head, uint16(8+len(data))), 0, 0)
	}
	ip := binary.BigEndian.AppendUint16([]byte{0x45, 0}, uint16(20+len(head)+len(data)))
	ip = append(ip, 0, 0, 0, 0, 64, protocol, 0, 0, 192, 0, 2, 1, 192, 0, 2, 2)
	return capture.Packet{Time: time.Unix(1, 0), Data: slices.Concat(secretMAC, secretMAC, []byte{8, 0}, ip, head, data)}
}

// monitor is a frame of the ADS Monitor.
func monitor(ams []byte) capture.Packet {
	return capture.Packet{Time: time.Unix(1, 0), Data: slices.Concat(make([]byte, 12), []byte{0x88, 0xA4, 0, 0x20}, ams)}
}

func route(name, password string) []byte {
	b := make([]byte, 24)
	b[8] = 6
	for _, tag := range []struct {
		id   uint16
		text string
	}{{2, password}, {5, name}, {12, name}, {1, "1234"}} {
		b = binary.LittleEndian.AppendUint16(binary.LittleEndian.AppendUint16(b, tag.id), uint16(len(tag.text)+1))
		b = append(append(b, tag.text...), 0)
	}
	return b
}

// TestMask looks for the names in all bytes of the masked file, however the
// messages were cut into packets.
func TestMask(t *testing.T) {
	one := framed(connections(secretName, "Device 1 (EtherCAT)"))
	two := slices.Concat(one, framed(connections(secretName, "10.0.0.1")))
	inName := 6 + 32 + 8 + 16 + 4 // cuts the first name after 4 bytes
	for name, packets := range map[string][]capture.Packet{
		"whole":           {packet(6, 1, one)},
		"in two segments": {packet(6, 1, one[:inName]), packet(6, 1+uint32(inName), one[inName:])},
		"out of order":    {packet(6, 1, one[:6]), packet(6, 1+uint32(inName), one[inName:]), packet(6, 7, one[6:inName])},
		"sent again":      {packet(6, 1, one[:inName]), packet(6, 1+uint32(inName), one[inName:]), packet(6, 21, one[20:inName+3])},
		"two in one":      {packet(6, 1, two)},
		"two in three":    {packet(6, 1, two[:20]), packet(6, 21, two[20:len(one)+inName]), packet(6, 1+uint32(len(one)+inName), two[len(one)+inName:])},
		"byte by byte": func() (all []capture.Packet) {
			for i := range two {
				all = append(all, packet(6, 1+uint32(i), two[i:i+1]))
			}
			return all
		}(),
		"of the ADS Monitor": {monitor(connections(secretName))},
		"a route":            {packet(17, 0, route(secretName, secretPassword))},
	} {
		k := newMasker()
		originals := fmt.Sprintf("%x", packets)
		b, err := k.capture(packets)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if fmt.Sprintf("%x", packets) != originals {
			t.Errorf("%s: the original changed", name)
		}
		if err := k.check(b); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		// The same without the masker, in each message and in the bytes of the file.
		before, _ := capture.Read(bytes.NewReader(pcap(packets)))
		after, err := capture.Read(bytes.NewReader(b))
		if err != nil || len(after.Messages) != len(before.Messages) || len(before.Messages) == 0 || after.Packets != before.Packets {
			t.Fatalf("%s: %+v, %v", name, after, err)
		}
		for i, m := range before.Messages {
			now := after.Messages[i].Data
			if !bytes.Contains(m.Data, []byte(secretName)) || bytes.Contains(now, []byte(secretName)) || bytes.Contains(now, []byte(secretPassword)) || len(now) != len(m.Data) || now[6] != m.Data[6] {
				t.Errorf("%s: %q", name, now)
			}
			if !bytes.Contains(now, []byte("HOST1XXXXX")) || bytes.Contains(m.Data, []byte("Device 1")) != bytes.Contains(now, []byte("Device 1 (EtherCAT)")) || bytes.Contains(m.Data, []byte("10.0.0.1")) != bytes.Contains(now, []byte("10.0.0.1")) {
				t.Errorf("%s: %q", name, now)
			}
		}
		for _, secret := range [][]byte{[]byte(secretName), []byte(secretName[:4]), []byte(secretName[4:]), []byte(secretPassword), secretMAC} {
			if bytes.Contains(b, secret) {
				t.Errorf("%s: %q is in the file", name, secret)
			}
		}
	}
}

// What cannot be read to the end is not written.
func TestMaskRefuses(t *testing.T) {
	one := framed(connections(secretName))
	fragment := packet(6, 1, one)
	fragment.Data[14+6] = 0x20
	cut := packet(6, 1, one)
	cut.Data = cut.Data[:60]
	odd := connections(secretName)
	odd = odd[:len(odd)-1]
	binary.LittleEndian.PutUint32(odd[20:], uint32(len(odd)-32))
	badRoute := route(secretName, secretPassword)
	for name, c := range map[string]struct {
		packets []capture.Packet
		want    string
	}{
		"a gap":              {[]capture.Packet{packet(6, 1, one), packet(6, 1000, one)}, "1 gaps"},
		"the end is missing": {[]capture.Packet{packet(6, 1, one[:90])}, "1 incomplete"},
		"other content":      {[]capture.Packet{packet(6, 1, one), packet(6, 1, bytes.ToLower(one))}, "1 conflicts"},
		"an IP fragment":     {[]capture.Packet{fragment}, "IP fragment"},
		"a cut packet":       {[]capture.Packet{cut}, "damaged"},
		"an unknown list":    {[]capture.Packet{monitor(odd)}, "list of connections"},
		"a damaged route":    {[]capture.Packet{packet(17, 0, badRoute[:len(badRoute)-1])}, "damaged request"},
		"a short datagram":   {[]capture.Packet{packet(17, 0, badRoute[:20])}, "short datagram"},
	} {
		if b, err := newMasker().capture(c.packets); err == nil || !strings.Contains(err.Error(), c.want) || b != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Each station gets a number of one byte in its new address, so 255 can be told apart.
	for _, stations := range []int{math.MaxUint8, math.MaxUint8 + 1} {
		var packets []capture.Packet
		for i := range stations {
			p := packet(17, 0, route(secretName, secretPassword))
			station := []byte{0x10, 0x20, 0x30, 0, byte(i >> 8), byte(i)}
			copy(p.Data[0:6], station)
			copy(p.Data[6:12], station)
			packets = append(packets, p)
		}
		b, err := newMasker().capture(packets)
		if fits := stations <= math.MaxUint8; fits != (err == nil) || !fits && (b != nil || !strings.Contains(err.Error(), "hardware addresses")) {
			t.Errorf("%d stations: %v", stations, err)
		}
		if err == nil {
			after, _ := capture.Packets(bytes.NewReader(b))
			seen := map[[6]byte]bool{}
			for _, p := range after {
				seen[[6]byte(p.Data[6:12])] = true
			}
			if len(seen) != stations {
				t.Errorf("%d stations have %d addresses", stations, len(seen))
			}
		}
	}
	// A name that was replaced in one place is found in another, also as UTF-16.
	k := newMasker()
	if _, err := k.capture([]capture.Packet{packet(6, 1, one), packet(17, 0, route(secretName, secretPassword))}); err != nil {
		t.Fatal(err)
	}
	wide := strings.Join(strings.Split(secretName, ""), "\x00")
	for _, left := range []string{secretName, wide + "\x00", secretPassword, string(secretMAC)} {
		if err := k.check(pcap([]capture.Packet{{Data: []byte("abc" + left + "def")}})); err == nil || strings.Contains(err.Error(), secretName) {
			t.Errorf("%q: %v", left, err)
		}
	}
	if err := k.check(pcap([]capture.Packet{{Data: []byte("nothing")}})); err != nil {
		t.Error(err)
	}
	if err := k.check(nil); err == nil {
		t.Error("no file")
	}
}
