// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"math"
)

// PortRouter is the AMS port of the router of a device.
const PortRouter uint16 = 1

// Index groups of the router (AMS port [PortRouter]). The numbers and the
// layouts of the status and the ports are those of Beckhoff's .NET package, the
// search is in the source of AdsLib.
const (
	GroupRouterSystem   uint32 = 1 // Read, offset 1: a [RouterStatus]
	GroupRouterPorts    uint32 = 2 // Read, offset 1: a [RouterPort] for each port
	GroupRouterHardware uint32 = 5 // ReadWrite, [OffsetSearchPCI]; data: a [PCIID]; answer: see [ParsePCIDevices]

	OffsetRouterStatus uint32 = 1
	OffsetRouterPorts  uint32 = 1
	OffsetSearchPCI    uint32 = 3
)

// Lengths of an encoded [RouterStatus]. The longer one has 8 bytes for each size
// of memory.
const (
	RouterStatusLen   = 32
	RouterStatus64Len = 40
)

// RouterStatus is the memory of a router and what is registered at it.
type RouterStatus struct {
	Memory     uint64 // bytes
	Available  uint64 // bytes
	Ports      uint32
	Drivers    uint32 // ports of TwinCAT servers
	Transports uint32
	Debugging  bool // the router records its messages

	MailboxSize uint32
	MailboxUsed uint32
}

// ParseRouterStatus decodes both forms of the status, which it tells apart by
// their length.
func ParseRouterStatus(b []byte) (RouterStatus, error) {
	var s RouterStatus
	switch {
	case len(b) >= RouterStatus64Len:
		s.Memory, s.Available, b = le.Uint64(b), le.Uint64(b[8:]), b[16:]
	case len(b) == RouterStatusLen:
		s.Memory, s.Available, b = uint64(le.Uint32(b)), uint64(le.Uint32(b[4:])), b[8:]
	default:
		return s, malformed("router status of %d bytes, want %d or %d", len(b), RouterStatusLen, RouterStatus64Len)
	}
	s.Ports, s.Drivers, s.Transports = le.Uint32(b), le.Uint32(b[4:]), le.Uint32(b[8:])
	s.Debugging = le.Uint32(b[12:]) != 0
	s.MailboxSize, s.MailboxUsed = le.Uint32(b[16:]), le.Uint32(b[20:])
	return s, nil
}

// Append appends the status in the longer form.
func (s RouterStatus) Append(b []byte) []byte {
	b = le.AppendUint64(le.AppendUint64(b, s.Memory), s.Available)
	b = le.AppendUint32(le.AppendUint32(le.AppendUint32(b, s.Ports), s.Drivers), s.Transports)
	b = appendFlag(b, s.Debugging)
	return le.AppendUint32(le.AppendUint32(b, s.MailboxSize), s.MailboxUsed)
}

func appendFlag(b []byte, on bool) []byte {
	if on {
		return le.AppendUint32(b, 1)
	}
	return le.AppendUint32(b, 0)
}

// RouterPortLen is the length of an encoded [RouterPort].
const RouterPortLen = 48

const routerPortNameAt = 16

// PortAttributes is a set of properties of a [RouterPort].
type PortAttributes uint32

// Attributes of a port that say something to a client; there are more.
const (
	PortADS     PortAttributes = 0x01
	PortServer  PortAttributes = 0x02
	PortClient  PortAttributes = 0x04
	PortSymbols PortAttributes = 0x08 // it has symbols
	PortSecure  PortAttributes = 0x80 // Secure ADS
)

// RouterPort is a port that is registered at a router.
type RouterPort struct {
	Fixed      bool // the program chose the number, and not the router
	Port       uint16
	Queue      uint16
	Type       uint32
	Attributes PortAttributes
	Name       []byte // at most 32 bytes, whose encoding is not published
}

// ParseRouterPorts decodes the ports of a router.
func ParseRouterPorts(b []byte) ([]RouterPort, error) {
	if len(b)%RouterPortLen != 0 {
		return nil, malformed("router ports of %d bytes, want a multiple of %d", len(b), RouterPortLen)
	}
	all := make([]RouterPort, 0, len(b)/RouterPortLen)
	for ; len(b) > 0; b = b[RouterPortLen:] {
		name, _, _ := bytes.Cut(b[routerPortNameAt:RouterPortLen], []byte{0})
		all = append(all, RouterPort{
			Fixed: le.Uint32(b) != 0, Port: le.Uint16(b[4:]), Queue: le.Uint16(b[6:]),
			Type: le.Uint32(b[8:]), Attributes: PortAttributes(le.Uint32(b[12:])), Name: bytes.Clone(name),
		})
	}
	return all, nil
}

// Append appends the encoded port. A longer name is cut.
func (p RouterPort) Append(b []byte) []byte {
	b = appendFlag(b, p.Fixed)
	b = le.AppendUint16(le.AppendUint16(b, p.Port), p.Queue)
	b = le.AppendUint32(le.AppendUint32(b, p.Type), uint32(p.Attributes))
	var name [RouterPortLen - routerPortNameAt]byte
	copy(name[:], p.Name)
	return append(b, name[:]...)
}

// PCIIDLen is the length of an encoded [PCIID].
const PCIIDLen = 8

// PCIID is what kind of PCI device to search for.
type PCIID struct{ Vendor, Device, SubVendor, SubSystem uint16 }

// Append appends the encoded ID.
func (id PCIID) Append(b []byte) []byte {
	b = le.AppendUint16(le.AppendUint16(b, id.Vendor), id.Device)
	return le.AppendUint16(le.AppendUint16(b, id.SubVendor), id.SubSystem)
}

// ParsePCIID decodes an ID.
func ParsePCIID(b []byte) (PCIID, error) {
	if len(b) != PCIIDLen {
		return PCIID{}, malformed("PCI ID of %d bytes, want %d", len(b), PCIIDLen)
	}
	return PCIID{le.Uint16(b), le.Uint16(b[2:]), le.Uint16(b[4:]), le.Uint16(b[6:])}, nil
}

const (
	pciDeviceLen = 60

	// MaxPCIDevices is the most devices in one answer.
	MaxPCIDevices = 64
	// PCIDevicesLen is the length of the answer with all of them.
	PCIDevicesLen = 4 + MaxPCIDevices*pciDeviceLen
)

// PCIDevice is where a PCI device was found.
type PCIDevice struct {
	Addresses [6]uint32
	Sizes     [6]uint32
	Bus, Slot uint32
	Interrupt uint16
	ViaPorts  uint16 // meaning not known; lePciRegViaPorts in AdsLib
}

// Address returns the first base address, with the second one as its upper half.
// AdsLib shows it like this for every device. With a device that has 32-bit
// addresses, the upper half is another address.
func (d PCIDevice) Address() uint64 { return uint64(d.Addresses[1])<<32 | uint64(d.Addresses[0]) }

// ParsePCIDevices decodes the result of a search. Found is the number that the
// device gives, which can be more than there are entries.
func ParsePCIDevices(b []byte) (all []PCIDevice, found uint32, err error) {
	if len(b) < 4 {
		return nil, 0, malformed("PCI devices of %d bytes, want 4 or more", len(b))
	}
	found, b = le.Uint32(b), b[4:]
	for n := found; n > 0 && len(b) >= pciDeviceLen; n, b = n-1, b[pciDeviceLen:] {
		var d PCIDevice
		for i := range d.Addresses {
			d.Addresses[i], d.Sizes[i] = le.Uint32(b[4*i:]), le.Uint32(b[24+4*i:])
		}
		d.Bus, d.Slot = le.Uint32(b[48:]), le.Uint32(b[52:])
		d.Interrupt, d.ViaPorts = le.Uint16(b[56:]), le.Uint16(b[58:])
		all = append(all, d)
	}
	return all, found, nil
}

// AppendPCIDevices appends the result of a search.
func AppendPCIDevices(b []byte, all []PCIDevice) []byte {
	b = le.AppendUint32(b, uint32(min(uint64(len(all)), math.MaxUint32)))
	for _, d := range all[:min(len(all), MaxPCIDevices)] {
		for _, v := range d.Addresses {
			b = le.AppendUint32(b, v)
		}
		for _, v := range d.Sizes {
			b = le.AppendUint32(b, v)
		}
		b = le.AppendUint32(le.AppendUint32(b, d.Bus), d.Slot)
		b = le.AppendUint16(le.AppendUint16(b, d.Interrupt), d.ViaPorts)
	}
	return b
}
