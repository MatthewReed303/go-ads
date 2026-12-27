// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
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
}

func newMasker() *masker {
	return &masker{names: map[string]string{}, macs: map[[6]byte][6]byte{}}
}

func (k *masker) capture(packets []capture.Packet) ([]byte, error) {
	var kept []capture.Packet
	for i, p := range packets {
		data, err := k.packet(bytes.Clone(p.Data))
		if err != nil {
			return nil, fmt.Errorf("packet %d: %w", i+1, err)
		}
		if data == nil {
			continue
		}
		kept = append(kept, capture.Packet{Time: p.Time, Data: data})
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

// packet returns a frame that is not of the ADS ports as nil.
func (k *masker) packet(d []byte) ([]byte, error) {
	const ethernet, tcp, udp = 14, 6, 17
	if len(d) >= ethernet && binary.BigEndian.Uint16(d[12:]) == 0x88A4 { // of the ADS Monitor
		return d, k.ams(append(make([]byte, 6), d[ethernet+2:]...))
	}
	if len(d) < ethernet+20 || binary.BigEndian.Uint16(d[12:]) != 0x0800 {
		return nil, nil
	}
	ip := d[ethernet:]
	head, total := int(ip[0]&0xF)*4, int(binary.BigEndian.Uint16(ip[2:]))
	if total > len(ip) || head+8 > total {
		return nil, errors.New("a damaged IP packet")
	}
	segment := ip[head:total]
	has := func(port uint16) bool {
		return binary.BigEndian.Uint16(segment) == port || binary.BigEndian.Uint16(segment[2:]) == port
	}
	var err error
	sum := 0
	switch protocol := ip[9]; {
	case protocol == tcp && has(capture.PortTCP):
		sum = 16
		err = k.ams(segment[int(segment[12]>>4)*4:])
	case protocol == udp && has(capture.PortUDP):
		sum = 6
		err = k.service(segment[8:])
	default:
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	k.mac(d[0:6])
	k.mac(d[6:12])
	checksum(ip, segment, sum)
	// What is behind the IP packet is padding.
	clear(d[ethernet+total:])
	return d, nil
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
