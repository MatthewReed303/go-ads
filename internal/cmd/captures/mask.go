// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"iter"
	"maps"
	"math"
	"net/netip"
	"slices"
	"strings"

	"github.com/otfabric/go-ads/internal/capture"
)

// masker keeps the packets of the ADS ports, and replaces what tells of people
// and what opens a device, each with something of the same length:
//
//   - the password in a request for a route
//   - names of computers, in that request and in the list of connections of a
//     router. The name of the device itself stays
//   - hardware addresses that are not Beckhoff's
//
// It finds them by their place in the message, so the names are not in this
// repository.
type masker struct {
	names map[string]string
	macs  map[[6]byte][6]byte
	// passwords are those that were in a request.
	passwords map[string]bool
}

func newMasker() *masker {
	return &masker{names: map[string]string{}, macs: map[[6]byte][6]byte{}, passwords: map[string]bool{}}
}

// capture works on whole messages, since a TCP segment can have a part of one or
// several, and writes what it changed to every place where the bytes are, also
// when they were sent again. It fails for a capture that it cannot read to the
// end: there could be something in it that is not masked.
func (k *masker) capture(packets []capture.Packet) ([]byte, error) {
	packets = slices.Clone(packets)
	for i := range packets {
		packets[i].Data = bytes.Clone(packets[i].Data)
	}
	f, err := capture.Read(bytes.NewReader(pcap(packets)))
	if err != nil {
		return nil, err
	}
	if f.Gaps+f.Conflicts+f.Incomplete+f.Other["damaged"]+f.Other["IP fragment"] > 0 {
		return nil, fmt.Errorf("not all of it can be read: %d gaps, %d conflicts, %d incomplete, %v", f.Gaps, f.Conflicts, f.Incomplete, f.Other)
	}
	for _, m := range f.Messages {
		data := bytes.Clone(m.Data)
		if m.UDP {
			err = k.service(data)
		} else {
			err = k.ams(data)
		}
		if err != nil {
			return nil, fmt.Errorf("packet %d: %w", m.Frame, err)
		}
		for _, p := range m.Parts {
			copy(packets[p.Frame-1].Data[p.Offset:], data[p.At:p.At+p.Len])
		}
	}
	var kept []capture.Packet
	for _, p := range packets {
		if k.packet(p.Data) {
			kept = append(kept, p)
		}
	}
	// A replaced address has the number of its station in one byte.
	if len(k.macs) > math.MaxUint8 {
		return nil, fmt.Errorf("%d hardware addresses to replace, and there are numbers for %d", len(k.macs), math.MaxUint8)
	}
	return pcap(kept), nil
}

// pcap returns a file, little-endian, with microseconds and Ethernet.
func pcap(packets []capture.Packet) []byte {
	out := binary.LittleEndian.AppendUint32(nil, 0xA1B2C3D4)
	out = append(out, 2, 0, 4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 4, 0, 1, 0, 0, 0)
	for _, p := range packets {
		for _, v := range []int64{p.Time.Unix(), int64(p.Time.Nanosecond() / 1000), int64(len(p.Data)), int64(len(p.Data))} {
			out = binary.LittleEndian.AppendUint32(out, uint32(v))
		}
		out = append(out, p.Data...)
	}
	return out
}

// packet masks what is around the messages in a frame, and makes its checksums
// right again. It returns false for one that is not of the ADS ports.
func (k *masker) packet(d []byte) bool {
	const ethernet, tcp, udp = 14, 6, 17
	if len(d) >= ethernet && binary.BigEndian.Uint16(d[12:]) == 0x88A4 { // of the ADS Monitor, with no addresses
		return true
	}
	if len(d) < ethernet+20 || binary.BigEndian.Uint16(d[12:]) != 0x0800 {
		return false
	}
	ip := d[ethernet:]
	head, total := int(ip[0]&0xF)*4, int(binary.BigEndian.Uint16(ip[2:]))
	segment := ip[head:total]
	if len(segment) < 8 {
		return false
	}
	has := func(port uint16) bool {
		return binary.BigEndian.Uint16(segment) == port || binary.BigEndian.Uint16(segment[2:]) == port
	}
	sum := 0
	switch protocol := ip[9]; {
	case protocol == tcp && has(capture.PortTCP):
		sum = 16
	case protocol == udp && has(capture.PortUDP):
		sum = 6
	default:
		return false
	}
	k.mac(d[0:6])
	k.mac(d[6:12])
	checksum(ip, segment, sum)
	// What is behind the IP packet is padding.
	clear(d[ethernet+total:])
	return true
}

func (k *masker) mac(b []byte) {
	old := [6]byte(b)
	if bytes.HasPrefix(b, []byte{0x00, 0x01, 0x05}) || b[0]&1 != 0 { // Beckhoff, or a group
		return
	}
	if _, ok := k.macs[old]; !ok {
		k.macs[old] = [6]byte{2, 0, 0, 0, 0, byte(len(k.macs) + 1)}
	}
	now := k.macs[old]
	copy(b, now[:])
}

// name replaces the text up to the first zero byte in b.
func (k *masker) name(b []byte) {
	text, _, _ := bytes.Cut(b, []byte{0})
	old := string(text)
	if _, err := netip.ParseAddr(old); err == nil || old == "" {
		return
	}
	if _, ok := k.names[old]; !ok {
		now := fmt.Sprintf("HOST%d", len(k.names)+1)
		k.names[old] = (now + strings.Repeat("X", max(0, len(old)-len(now))))[:len(old)]
	}
	copy(b, k.names[old])
}

// service masks a datagram of UDP port 48899.
func (k *masker) service(d []byte) error {
	const addRoute, answer = 6, 0x80000000
	const password, computer, route = 2, 5, 12
	if len(d) < 24 {
		return errors.New("a short datagram")
	}
	if binary.LittleEndian.Uint32(d[8:]) != addRoute {
		return nil
	}
	for tags := d[24:]; len(tags) > 0; {
		if len(tags) < 4 || len(tags)-4 < int(binary.LittleEndian.Uint16(tags[2:])) {
			return errors.New("a damaged request for a route")
		}
		id, n := binary.LittleEndian.Uint16(tags), int(binary.LittleEndian.Uint16(tags[2:]))
		switch data := tags[4 : 4+n]; id {
		case password:
			if text, _, _ := bytes.Cut(data, []byte{0}); len(text) > 0 {
				k.passwords[string(text)] = true
			}
			for i := range max(0, n-1) {
				data[i] = 'x'
			}
		case computer, route:
			k.name(data)
		}
		tags = tags[4+n:]
	}
	return nil
}

// ams masks the list of connections of a router: the answer of AMS port 1 to a
// read has entries of 58 bytes, with a name after 16 and a NetID at the end.
func (k *masker) ams(d []byte) error {
	const header, router, read, entry, text, end = 6 + 32, 1, 2, 58, 16, 52
	if len(d) < header+8 || binary.LittleEndian.Uint16(d[20:]) != router || binary.LittleEndian.Uint16(d[22:]) != read {
		return nil
	}
	list := d[header+8:]
	if len(list) == 4 { // the number of entries
		return nil
	}
	if len(list)%entry != 0 {
		return fmt.Errorf("a list of connections of %d bytes", len(list))
	}
	for ; len(list) > 0; list = list[entry:] {
		if name := list[text:end]; !bytes.HasPrefix(name, []byte("Device ")) { // of the I/O configuration
			k.name(name)
		}
	}
	return nil
}

// check looks in a file that capture made for everything that was replaced in any
// of them, at every place and also as UTF-16. A value of less than four bytes is
// also there by chance, and is not looked for.
func (k *masker) check(file []byte) error {
	const shortest = 4
	packets, err := capture.Packets(bytes.NewReader(file))
	if err != nil {
		return err
	}
	var secrets [][]byte
	for _, all := range []iter.Seq[string]{maps.Keys(k.names), maps.Keys(k.passwords)} {
		for s := range all {
			if len(s) < shortest || strings.Trim(s, "x") == "" || strings.HasPrefix(s, "HOST") {
				continue
			}
			wide := make([]byte, 0, 2*len(s))
			for _, c := range []byte(s) {
				wide = append(wide, c, 0)
			}
			secrets = append(secrets, []byte(s), wide)
		}
	}
	for a := range maps.Keys(k.macs) {
		if a != [6]byte{} {
			secrets = append(secrets, a[:])
		}
	}
	for i, p := range packets {
		for _, s := range secrets {
			if bytes.Contains(p.Data, s) {
				return fmt.Errorf("packet %d still has something of %d bytes that was replaced elsewhere", i+1, len(s)) // not what
			}
		}
	}
	return nil
}

// checksum writes the checksum of a TCP or UDP segment at a place in it.
func checksum(ip, segment []byte, at int) {
	segment[at], segment[at+1] = 0, 0
	sum := uint32(ip[9]) + uint32(len(segment))
	add := func(b []byte) {
		for i := 0; i+1 < len(b); i += 2 {
			sum += uint32(b[i])<<8 | uint32(b[i+1])
		}
		if len(b)%2 == 1 {
			sum += uint32(b[len(b)-1]) << 8
		}
	}
	add(ip[12:20])
	add(segment)
	for sum > 0xFFFF {
		sum = sum>>16 + sum&0xFFFF
	}
	binary.BigEndian.PutUint16(segment[at:], ^uint16(sum))
}
