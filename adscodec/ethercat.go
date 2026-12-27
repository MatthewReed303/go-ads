// SPDX-License-Identifier: MIT

package adscodec

import (
	"fmt"
	"strings"
)

// Index groups and offsets of the I/O devices of TwinCAT, from the source of
// AdsLib. A device with an ID has the group [GroupIODevices] + ID.
const (
	PortIO uint16 = 300

	GroupIODevices uint32 = 0x5000

	OffsetIODeviceIDs   uint32 = 1 // Read, [GroupIODevices]: the number and the IDs, 2 bytes each
	OffsetIODeviceCount uint32 = 2 // Read, [GroupIODevices]: 4 bytes
	OffsetIODeviceName  uint32 = 1 // Read, the group of the device: text
	OffsetIODeviceNetID uint32 = 5 // Read, the group of the device: 6 bytes
	OffsetIODeviceType  uint32 = 7 // Read, the group of the device: 2 bytes
)

// PortEtherCATMaster is the AMS port of an EtherCAT master, which has a NetID of
// its own. A slave has its fixed address as port, at the same NetID.
const PortEtherCATMaster uint16 = 0xFFFF

// Index groups of an EtherCAT master (AMS port [PortEtherCATMaster]) and of its
// slaves, from the documentation of Beckhoff.
const (
	GroupEtherCATState         uint32 = 0x03 // Read, offset 0x100: an [EtherCATState] in 2 bytes; Write, the offset is the state
	GroupEtherCATSlaveCount    uint32 = 0x06 // Read: 2 bytes
	GroupEtherCATAddresses     uint32 = 0x07 // Read: 2 bytes for each slave
	GroupEtherCATSlaveStates   uint32 = 0x09 // Read, offset 0: a [SlaveState] for each; or the address of one, also to write 2 bytes
	GroupEtherCATFrames        uint32 = 0x0C // Read: [FrameCounters]; a write resets them
	GroupEtherCATIdentity      uint32 = 0x11 // Read, offset: the address of a slave; a [SlaveIdentity]
	GroupEtherCATErrorCounters uint32 = 0x12 // Read, offset 0: 4 bytes for each slave; or the address of one: 4 bytes for each port

	GroupCoE uint32 = 0xF302 // at a slave; see [CoEOffset]
	GroupSoE uint32 = 0xF420 // at a slave; see [SoEOffset]

	OffsetEtherCATMasterState uint32 = 0x100
)

// EtherCATState is the state of an EtherCAT master or slave.
type EtherCATState uint8

// States of EtherCAT.
const (
	EtherCATInit      EtherCATState = 1
	EtherCATPreOp     EtherCATState = 2
	EtherCATBootstrap EtherCATState = 3
	EtherCATSafeOp    EtherCATState = 4
	EtherCATOp        EtherCATState = 8
)

func (s EtherCATState) String() string {
	switch s {
	case EtherCATInit:
		return "INIT"
	case EtherCATPreOp:
		return "PREOP"
	case EtherCATBootstrap:
		return "BOOT"
	case EtherCATSafeOp:
		return "SAFEOP"
	case EtherCATOp:
		return "OP"
	}
	return fmt.Sprintf("EtherCATState(%d)", uint8(s))
}

// SlaveFault is a set of faults of a slave, next to its state. Unknown bits are kept.
type SlaveFault uint8

// Faults of a slave.
const (
	SlaveFaultError    SlaveFault = 0x10
	SlaveFaultIdentity SlaveFault = 0x20 // another vendor, product, revision or serial number than configured
	SlaveFaultInit     SlaveFault = 0x40 // an initialization command failed

	slaveStateMask = 0x0F
)

// LinkStatus is a set of properties of the links of a slave. 0 is without fault.
type LinkStatus uint8

// Properties of the links of a slave, and the ports that they are about.
const (
	LinkNotPresent      LinkStatus = 0x01
	LinkNoCommunication LinkStatus = 0x02
	LinkMissing         LinkStatus = 0x04
	LinkAdditional      LinkStatus = 0x08
	LinkPortA           LinkStatus = 0x10
	LinkPortB           LinkStatus = 0x20
	LinkPortC           LinkStatus = 0x40
	LinkPortD           LinkStatus = 0x80
)

func (s LinkStatus) String() string {
	if s == 0 {
		return "ok"
	}
	var all []string
	for i, name := range [...]string{"not present", "no communication", "missing link", "additional link", "port A", "port B", "port C", "port D"} {
		if s&(1<<i) != 0 {
			all = append(all, name)
		}
	}
	return strings.Join(all, ", ")
}

// SlaveStateLen is the length of an encoded [SlaveState].
const SlaveStateLen = 2

// SlaveState is the state of a slave.
type SlaveState struct {
	State EtherCATState
	Fault SlaveFault
	Link  LinkStatus
}

// Append appends the encoded state.
func (s SlaveState) Append(b []byte) []byte {
	return append(b, uint8(s.State)&slaveStateMask|uint8(s.Fault)&^slaveStateMask, uint8(s.Link))
}

// ParseSlaveStates decodes the states of slaves.
func ParseSlaveStates(b []byte) ([]SlaveState, error) {
	if len(b)%SlaveStateLen != 0 {
		return nil, malformed("states of slaves in %d bytes", len(b))
	}
	all := make([]SlaveState, len(b)/SlaveStateLen)
	for i := range all {
		s := b[SlaveStateLen*i:]
		all[i] = SlaveState{EtherCATState(s[0] & slaveStateMask), SlaveFault(s[0] &^ slaveStateMask), LinkStatus(s[1])}
	}
	return all, nil
}

// SlaveIdentityLen is the length of an encoded [SlaveIdentity].
const SlaveIdentityLen = 16

// SlaveIdentity says what a slave is, as its CANopen object 0x1018.
type SlaveIdentity struct{ Vendor, Product, Revision, Serial uint32 }

// Append appends the encoded identity.
func (id SlaveIdentity) Append(b []byte) []byte {
	return le.AppendUint32(le.AppendUint32(le.AppendUint32(le.AppendUint32(b, id.Vendor), id.Product), id.Revision), id.Serial)
}

// ParseSlaveIdentity decodes an identity.
func ParseSlaveIdentity(b []byte) (SlaveIdentity, error) {
	if len(b) < SlaveIdentityLen {
		return SlaveIdentity{}, malformed("identity of a slave in %d bytes, want %d", len(b), SlaveIdentityLen)
	}
	return SlaveIdentity{le.Uint32(b), le.Uint32(b[4:]), le.Uint32(b[8:]), le.Uint32(b[12:])}, nil
}

// FrameCountersLen is the length of encoded [FrameCounters].
const FrameCountersLen = 20

// FrameCounters are the frames that an EtherCAT master sent and lost.
type FrameCounters struct {
	Time                 uint32 // of the system; Beckhoff gives no unit
	Cyclic, LostCyclic   uint32
	Acyclic, LostAcyclic uint32
}

// Append appends the encoded counters.
func (c FrameCounters) Append(b []byte) []byte {
	b = le.AppendUint32(b, c.Time)
	b = le.AppendUint32(le.AppendUint32(b, c.Cyclic), c.LostCyclic)
	return le.AppendUint32(le.AppendUint32(b, c.Acyclic), c.LostAcyclic)
}

// ParseFrameCounters decodes the counters.
func ParseFrameCounters(b []byte) (FrameCounters, error) {
	if len(b) < FrameCountersLen {
		return FrameCounters{}, malformed("frame counters of %d bytes, want %d", len(b), FrameCountersLen)
	}
	return FrameCounters{le.Uint32(b), le.Uint32(b[4:]), le.Uint32(b[8:]), le.Uint32(b[12:]), le.Uint32(b[16:])}, nil
}

// CoEOffset returns the index offset of an object of a slave, for [GroupCoE].
// Complete access is for all subindexes at once, from subindex on.
func CoEOffset(index uint16, subindex uint8, complete bool) uint32 {
	o := uint32(index)<<16 | uint32(subindex)
	if complete {
		o |= 1 << 8
	}
	return o
}

// ParseCoEOffset returns what [CoEOffset] was made of.
func ParseCoEOffset(o uint32) (index uint16, subindex uint8, complete bool) {
	return uint16(o >> 16), uint8(o), o&(1<<8) != 0
}

// SoEElement is a set of parts of an IDN of a drive.
type SoEElement uint8

// Parts of an IDN.
const (
	SoEDataStatus SoEElement = 0x01
	SoEName       SoEElement = 0x02
	SoEAttribute  SoEElement = 0x04
	SoEUnit       SoEElement = 0x08
	SoEMinimum    SoEElement = 0x10
	SoEMaximum    SoEElement = 0x20
	SoEValue      SoEElement = 0x40
	SoEDefault    SoEElement = 0x80
)

// MaxSoEDrive is the highest number of a drive in a slave.
const MaxSoEDrive = 7

// SoEOffset returns the index offset of an IDN of a slave, for [GroupSoE].
func SoEOffset(drive uint8, element SoEElement, idn uint16) (uint32, error) {
	if drive > MaxSoEDrive {
		return 0, fmt.Errorf("%w: SoE drive %d, at most %d", ErrValue, drive, MaxSoEDrive)
	}
	return uint32(drive)<<24 | uint32(element)<<16 | uint32(idn), nil
}

// ParseSoEOffset returns what [SoEOffset] was made of.
func ParseSoEOffset(o uint32) (drive uint8, element SoEElement, idn uint16) {
	return uint8(o>>24) & MaxSoEDrive, SoEElement(o >> 16), uint16(o)
}
