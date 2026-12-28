// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// ErrSlavesChanged reports that the slaves of an EtherCAT master were not the same before
// and after their states were read.
var ErrSlavesChanged = errors.New("ads: the EtherCAT slaves changed")

func parseUint16(b []byte) (uint16, error) {
	if len(b) < 2 {
		return 0, fmt.Errorf("%w: a number of %d bytes, want 2", adscodec.ErrMalformed, len(b))
	}
	return binary.LittleEndian.Uint16(b), nil
}

func parseUint16s(b []byte) ([]uint16, error) {
	if len(b)%2 != 0 {
		return nil, fmt.Errorf("%w: numbers of 2 bytes in %d bytes", adscodec.ErrMalformed, len(b))
	}
	all := make([]uint16, len(b)/2)
	for i := range all {
		all[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return all, nil
}

// IO is the I/O server of a TwinCAT device, on AMS port [adscodec.PortIO]. This is
// experimental: the requests come from the source of AdsLib, and no device was tested.
type IO struct{ d *Device }

// IO returns the I/O server of the device with a NetID. It sends nothing.
func (c *Client) IO(id ams.NetID) *IO {
	return &IO{c.Device(ams.Addr{NetID: id, Port: adscodec.PortIO})}
}

// IODevice is an I/O device of TwinCAT, such as an EtherCAT master.
type IODevice struct {
	ID    uint16
	Type  uint16
	Name  []byte // in the code page of the device
	NetID ams.NetID
	// NoNetID is the answer of the device when it gave no NetID, which not every type of
	// device needs to have.
	NoNetID error
}

// Devices reads the I/O devices, with three requests for each. A NetID that is relative
// to the system, 0.0.0.0.x.y, is completed with the first four numbers of its NetID.
func (o *IO) Devices(ctx context.Context) ([]IODevice, error) {
	const op = "I/O devices"
	n, err := readAs(ctx, o.d, op, adscodec.GroupIODevices, adscodec.OffsetIODeviceCount, 4, parseUint32)
	if err != nil || n == 0 {
		return nil, err
	}
	if n > math.MaxUint16 {
		return nil, o.d.invalid(op, fmt.Errorf("%w: %d devices", adscodec.ErrMalformed, n))
	}
	ids, err := readAs(ctx, o.d, op, adscodec.GroupIODevices, adscodec.OffsetIODeviceIDs, 2+2*int(n), func(b []byte) ([]uint16, error) {
		ids, err := parseUint16s(b)
		if err == nil && (len(ids) == 0 || len(ids)-1 != int(ids[0])) {
			err = fmt.Errorf("%w: a list of devices in %d bytes", adscodec.ErrMalformed, len(b))
		}
		return ids, err
	})
	if err != nil {
		return nil, err
	}
	all := make([]IODevice, 0, len(ids)-1)
	for _, id := range ids[1:] {
		v := IODevice{ID: id}
		group := adscodec.GroupIODevices + uint32(id)
		if v.Type, err = readAs(ctx, o.d, op, group, adscodec.OffsetIODeviceType, 2, parseUint16); err != nil {
			return nil, err
		}
		if v.Name, err = o.d.Read(ctx, group, adscodec.OffsetIODeviceName, 254); err != nil {
			return nil, fmt.Errorf("%s: %w", op, err)
		}
		v.Name, _, _ = bytes.Cut(v.Name, []byte{0})
		v.NetID, err = readAs(ctx, o.d, op, group, adscodec.OffsetIODeviceNetID, len(ams.NetID{}), func(b []byte) (ams.NetID, error) {
			if len(b) < len(ams.NetID{}) {
				return ams.NetID{}, fmt.Errorf("%w: a NetID of %d bytes", adscodec.ErrMalformed, len(b))
			}
			return absolute(ams.NetID(b[:len(ams.NetID{})]), o.d.addr.NetID), nil
		})
		if answered(err) {
			v.NoNetID, err = err, nil
		}
		if err != nil {
			return nil, err
		}
		all = append(all, v)
	}
	return all, nil
}

// answered reports whether err is an answer of the device to a request that reads.
func answered(err error) bool {
	_, ok := errors.AsType[adscodec.ReturnCode](err)
	return ok && !errors.Is(noAnswer(err), ErrOutcomeUnknown)
}

func absolute(id, system ams.NetID) ams.NetID {
	if [4]byte(id[:4]) == ([4]byte{}) && id[4] != 0 && id[5] != 0 {
		copy(id[:4], system[:4])
	}
	return id
}

// EtherCATMaster is an EtherCAT master, which has a NetID of its own and AMS port
// [adscodec.PortEtherCATMaster]. This is experimental: Beckhoff documents the requests,
// except for those of the clocks and of [EtherCATMaster.Command], and no device was
// tested.
type EtherCATMaster struct{ d *Device }

// EtherCATMaster returns the EtherCAT master with a NetID, which [IO.Devices] reads. It
// sends nothing.
func (c *Client) EtherCATMaster(id ams.NetID) *EtherCATMaster {
	return &EtherCATMaster{c.Device(ams.Addr{NetID: id, Port: adscodec.PortEtherCATMaster})}
}

// State reads the state of the master.
func (m *EtherCATMaster) State(ctx context.Context) (adscodec.EtherCATState, error) {
	n, err := readAs(ctx, m.d, "state of the EtherCAT master", adscodec.GroupEtherCATState, adscodec.OffsetEtherCATMasterState, 2, parseUint16)
	// Beckhoff gives five values for the 16 bits, all in the low byte. The meaning of the
	// high byte is not documented: it is left out, as it was.
	return adscodec.EtherCATState(n & 0xFF), err
}

// SetEtherCATState says what [EtherCATMaster.SetState] asks for.
type SetEtherCATState struct {
	State   adscodec.EtherCATState
	Confirm bool // has to be true: outputs of the slaves can change, or go off
}

// SetState asks the master for another state. Without an error the master took the
// request; [EtherCATMaster.State] tells when it is there.
func (m *EtherCATMaster) SetState(ctx context.Context, s SetEtherCATState) error {
	const op = "set the state of the EtherCAT master"
	if err := confirmed(op, s.Confirm); err != nil {
		return err
	}
	if !knownState(s.State) {
		return fmt.Errorf("%s: %w: %w: %s", op, ErrNotSent, adscodec.ErrValue, s.State)
	}
	return changing(op, m.d.Write(ctx, adscodec.GroupEtherCATState, uint32(s.State), nil))
}

func knownState(s adscodec.EtherCATState) bool {
	return s >= adscodec.EtherCATInit && s <= adscodec.EtherCATSafeOp || s == adscodec.EtherCATOp
}

// SlaveInfo is an EtherCAT slave as its master sees it.
type SlaveInfo struct {
	Address  uint16 // the AMS port of [EtherCATSlave] too
	Identity adscodec.SlaveIdentity
	// NoIdentity is the answer of the master when it did not give the identity.
	NoIdentity error
	adscodec.SlaveState
}

// member is what has to be the same of a slave before and after.
type member struct {
	address  uint16
	identity adscodec.SlaveIdentity
	refusal  adscodec.ReturnCode
}

func (m *EtherCATMaster) members(ctx context.Context) ([]member, []error, error) {
	const op = "EtherCAT slaves"
	addresses, err := readAs(ctx, m.d, op, adscodec.GroupEtherCATAddresses, 0, 2*math.MaxUint16, parseUint16s)
	if err != nil {
		return nil, nil, err
	}
	all, refusals := make([]member, len(addresses)), make([]error, len(addresses))
	for i, a := range addresses {
		all[i].address = a
		all[i].identity, err = m.Identity(ctx, a)
		if answered(err) {
			_ = errors.As(err, &all[i].refusal)
			refusals[i], err = err, nil
		}
		if err != nil {
			return nil, nil, err
		}
	}
	return all, refusals, nil
}

// Slaves reads the slaves of the master with their states, in the order of the master.
//
// Addresses, identities and states are in answers of their own, so the addresses and the
// identities are read before the states and after them. When they are not the same,
// the error is [ErrSlavesChanged], and there is no list. For n slaves it takes 2n+3
// requests.
//
// The list is a best-effort observation and no snapshot. A slave can be exchanged and put
// back in between, slaves that have no serial number look alike, and the states can have
// changed since.
func (m *EtherCATMaster) Slaves(ctx context.Context) ([]SlaveInfo, error) {
	const op = "EtherCAT slaves"
	before, refusals, err := m.members(ctx)
	if err != nil || len(before) == 0 {
		return nil, err
	}
	states, err := readAs(ctx, m.d, op, adscodec.GroupEtherCATSlaveStates, 0, adscodec.SlaveStateLen*len(before), adscodec.ParseSlaveStates)
	if err != nil {
		return nil, err
	}
	after, _, err := m.members(ctx)
	if err != nil {
		return nil, err
	}
	if len(states) != len(before) || !slices.Equal(before, after) {
		return nil, fmt.Errorf("%s %s: %w", op, m.d.addr, ErrSlavesChanged)
	}
	all := make([]SlaveInfo, len(before))
	for i, s := range before {
		all[i] = SlaveInfo{s.address, s.identity, refusals[i], states[i]}
	}
	return all, nil
}

// Identity reads what a slave is.
func (m *EtherCATMaster) Identity(ctx context.Context, slave uint16) (adscodec.SlaveIdentity, error) {
	return readAs(ctx, m.d, "identity of an EtherCAT slave", adscodec.GroupEtherCATIdentity, uint32(slave), adscodec.SlaveIdentityLen, adscodec.ParseSlaveIdentity)
}

// SlaveState reads the state of one slave.
func (m *EtherCATMaster) SlaveState(ctx context.Context, slave uint16) (adscodec.SlaveState, error) {
	const op = "state of an EtherCAT slave"
	if slave == 0 {
		return adscodec.SlaveState{}, fmt.Errorf("%s: %w: %w: address 0", op, ErrNotSent, adscodec.ErrValue)
	}
	return readAs(ctx, m.d, op, adscodec.GroupEtherCATSlaveStates, uint32(slave), adscodec.SlaveStateLen, func(b []byte) (adscodec.SlaveState, error) {
		all, err := adscodec.ParseSlaveStates(b)
		if err == nil && len(all) != 1 {
			err = fmt.Errorf("%w: %d states, want 1", adscodec.ErrMalformed, len(all))
		}
		if err != nil {
			return adscodec.SlaveState{}, err
		}
		return all[0], nil
	})
}

// SetSlaveState asks for another state of a slave. Its outputs can change or go off. It
// needs no confirmation, unlike the state of the master, which is for all slaves.
func (m *EtherCATMaster) SetSlaveState(ctx context.Context, slave uint16, s adscodec.EtherCATState) error {
	const op = "set the state of an EtherCAT slave"
	if slave == 0 || !knownState(s) {
		return fmt.Errorf("%s: %w: %w: slave %d, %s", op, ErrNotSent, adscodec.ErrValue, slave, s)
	}
	return changing(op, m.d.Write(ctx, adscodec.GroupEtherCATSlaveStates, uint32(slave), []byte{uint8(s), 0}))
}

// Frames reads how many frames the master sent and lost.
func (m *EtherCATMaster) Frames(ctx context.Context) (adscodec.FrameCounters, error) {
	return readAs(ctx, m.d, "EtherCAT frames", adscodec.GroupEtherCATFrames, 0, adscodec.FrameCountersLen, adscodec.ParseFrameCounters)
}

// ResetFrames sets the counters of [EtherCATMaster.Frames] to 0, also for others who
// read them.
func (m *EtherCATMaster) ResetFrames(ctx context.Context) error {
	return changing("reset the EtherCAT frames", m.d.Write(ctx, adscodec.GroupEtherCATFrames, 0, nil))
}

// Errors reads the CRC errors of a slave, for each of its ports A to D.
func (m *EtherCATMaster) Errors(ctx context.Context, slave uint16) ([4]uint32, error) {
	const op = "CRC errors of an EtherCAT slave"
	if slave == 0 {
		return [4]uint32{}, fmt.Errorf("%s: %w: %w: address 0", op, ErrNotSent, adscodec.ErrValue)
	}
	return readAs(ctx, m.d, op, adscodec.GroupEtherCATErrorCounters, uint32(slave), 16, func(b []byte) (all [4]uint32, err error) {
		if len(b) < 16 {
			return all, fmt.Errorf("%w: counters in %d bytes, want 16", adscodec.ErrMalformed, len(b))
		}
		for i := range all {
			all[i] = binary.LittleEndian.Uint32(b[4*i:])
		}
		return all, nil
	})
}

// Clocks reads how far the distributed clocks are apart. The master counts after
// [EtherCATMaster.StartClocks]; before, AdsLib expects [adscodec.CodeInvalidState].
func (m *EtherCATMaster) Clocks(ctx context.Context) (adscodec.ClockStatistics, error) {
	return readAs(ctx, m.d, "EtherCAT clocks", adscodec.GroupEtherCATClocks, 0, adscodec.ClockStatisticsLen, adscodec.ParseClockStatistics)
}

// StartClocks starts the statistics of the clocks.
func (m *EtherCATMaster) StartClocks(ctx context.Context) error {
	return m.clocks(ctx, "start the clock statistics", adscodec.OffsetClocksStart)
}

// StopClocks stops them.
func (m *EtherCATMaster) StopClocks(ctx context.Context) error {
	return m.clocks(ctx, "stop the clock statistics", adscodec.OffsetClocksStop)
}

// ClearClocks sets them to 0.
func (m *EtherCATMaster) ClearClocks(ctx context.Context) error {
	return m.clocks(ctx, "clear the clock statistics", adscodec.OffsetClocksClear)
}

func (m *EtherCATMaster) clocks(ctx context.Context, op string, offset uint32) error {
	return changing(op, m.d.Write(ctx, adscodec.GroupEtherCATClocks, offset, nil))
}

// Command sends a command that only reads to the bus and returns it as it came back, with
// the working counter. It goes there while the machine runs. The error matches
// [adscodec.CodeDeviceTimeout] when no slave answers, as AdsLib has it.
func (m *EtherCATMaster) Command(ctx context.Context, c adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error) {
	const op = "EtherCAT command"
	if !c.Type.OnlyReads() {
		return adscodec.EtherCATCommand{}, fmt.Errorf("%s: %w: %w: type %d can write, use ChangeCommand", op, ErrNotSent, adscodec.ErrValue, c.Type)
	}
	got, err := m.command(ctx, op, c)
	if err != nil {
		return got, fmt.Errorf("%s: %w", op, err)
	}
	return got, nil
}

// EtherCATChange is a command that writes, for [EtherCATMaster.ChangeCommand].
type EtherCATChange struct {
	adscodec.EtherCATCommand
	Confirm bool // has to be true: it can write any register of a slave while the machine runs
}

// ChangeCommand sends a command that writes to the bus.
func (m *EtherCATMaster) ChangeCommand(ctx context.Context, c EtherCATChange) (adscodec.EtherCATCommand, error) {
	const op = "EtherCAT command that writes"
	if err := confirmed(op, c.Confirm); err != nil {
		return adscodec.EtherCATCommand{}, err
	}
	if c.Type < adscodec.EtherCATAPRD || c.Type > adscodec.EtherCATLRW {
		return adscodec.EtherCATCommand{}, fmt.Errorf("%s: %w: %w: type %d", op, ErrNotSent, adscodec.ErrValue, c.Type)
	}
	got, err := m.command(ctx, op, c.EtherCATCommand)
	return got, changing(op, err)
}

func (m *EtherCATMaster) command(ctx context.Context, op string, c adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error) {
	c.Counter = 0
	b, err := m.d.ReadWrite(ctx, adscodec.GroupEtherCATCommand, 0, adscodec.EtherCATCommandLen, c.Append(nil))
	if err != nil {
		return adscodec.EtherCATCommand{}, err
	}
	got, err := adscodec.ParseEtherCATCommand(b)
	if err == nil && got.Type != c.Type {
		err = fmt.Errorf("%w: a command of type %d, want %d", adscodec.ErrMalformed, got.Type, c.Type)
	}
	if err != nil {
		return adscodec.EtherCATCommand{}, m.d.invalid(op, err)
	}
	return got, nil
}

// EtherCATSlave is a slave of an EtherCAT master, for the objects and parameters behind
// its mailbox. An error of the slave comes as the error of ADS that the master makes of it.
// This is experimental: Beckhoff documents the requests; only one for an object was seen
// in recordings.
type EtherCATSlave struct{ d *Device }

// Slave returns the slave with an address. It sends nothing.
func (m *EtherCATMaster) Slave(address uint16) *EtherCATSlave {
	return &EtherCATSlave{m.d.c.Device(ams.Addr{NetID: m.d.addr.NetID, Port: address})}
}

// Object is an object of CANopen over EtherCAT.
type Object struct {
	Index    uint16
	Subindex uint8
	Complete bool // all subindexes at once, from Subindex on
}

func (o Object) offset() uint32 { return adscodec.CoEOffset(o.Index, o.Subindex, o.Complete) }

// ReadObject reads at most length bytes of an object.
func (s *EtherCATSlave) ReadObject(ctx context.Context, o Object, length int) ([]byte, error) {
	return readObject(ctx, s.d, o, length)
}

func readObject(ctx context.Context, d *Device, o Object, length int) ([]byte, error) {
	b, err := d.Read(ctx, adscodec.GroupCoE, o.offset(), length)
	if err != nil {
		return nil, fmt.Errorf("object %#04x:%02x: %w", o.Index, o.Subindex, err)
	}
	return b, nil
}

// WriteObject writes an object. It can configure a drive or an output that is in use.
func (s *EtherCATSlave) WriteObject(ctx context.Context, o Object, data []byte) error {
	return writeObject(ctx, s.d, o, data)
}

func writeObject(ctx context.Context, d *Device, o Object, data []byte) error {
	return changing(fmt.Sprintf("write object %#04x:%02x", o.Index, o.Subindex), d.Write(ctx, adscodec.GroupCoE, o.offset(), data))
}

// Objects reads the indexes of all objects of the slave.
func (s *EtherCATSlave) Objects(ctx context.Context) ([]uint16, error) {
	const all = 1
	return readAs(ctx, s.d, "objects of an EtherCAT slave", adscodec.GroupCoEList, all<<16, 2+2*math.MaxUint16, func(b []byte) ([]uint16, error) {
		list, err := parseUint16s(b)
		if err == nil && (len(list) == 0 || list[0] != all) {
			err = fmt.Errorf("%w: a list of objects in %d bytes without its type", adscodec.ErrMalformed, len(b))
		}
		if err != nil {
			return nil, err
		}
		return list[1:], nil
	})
}

// Parameter is a parameter of a servo drive over EtherCAT.
type Parameter struct {
	Drive   uint8 // of a slave with several, at most [adscodec.MaxSoEDrive]
	IDN     uint16
	Element adscodec.SoEElement // [adscodec.SoEValue] when it is 0
}

func (p Parameter) offset() (uint32, error) {
	if p.Element == 0 {
		p.Element = adscodec.SoEValue
	}
	return adscodec.SoEOffset(p.Drive, p.Element, p.IDN)
}

// ReadParameter reads at most length bytes of a parameter.
func (s *EtherCATSlave) ReadParameter(ctx context.Context, p Parameter, length int) ([]byte, error) {
	op := fmt.Sprintf("parameter %d of drive %d", p.IDN, p.Drive)
	offset, err := p.offset()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %w", op, ErrNotSent, err)
	}
	b, err := s.d.Read(ctx, adscodec.GroupSoE, offset, length)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	return b, nil
}

// WriteParameter writes a parameter. It can configure a drive that is moving.
func (s *EtherCATSlave) WriteParameter(ctx context.Context, p Parameter, data []byte) error {
	op := fmt.Sprintf("write parameter %d of drive %d", p.IDN, p.Drive)
	offset, err := p.offset()
	if err != nil {
		return fmt.Errorf("%s: %w: %w", op, ErrNotSent, err)
	}
	return changing(op, s.d.Write(ctx, adscodec.GroupSoE, offset, data))
}

// Diagnosis is the hardware diagnosis of an industrial PC of Beckhoff, the modular device
// profile (MDP). This is experimental: Beckhoff documents the tables, and no device was
// tested.
type Diagnosis struct{ d *Device }

// Diagnosis returns the hardware diagnosis of the device.
func (s *SystemService) Diagnosis() *Diagnosis { return &Diagnosis{s.d} }

// Module is a part of the hardware or software in the [Diagnosis]. Its ID is another one
// after a start of the device: read the modules again then.
type Module struct{ Type, ID uint16 }

// Object returns an entry of a table of the module, in the configuration area. A module has
// an ID of at most 0xFF, and tables up to 15.
func (m Module) Object(table, subindex uint8) (Object, error) {
	if m.ID > 0xFF || table > 0xF {
		return Object{}, fmt.Errorf("table %d of module %#x: %w: no index has it", table, m.ID, adscodec.ErrValue)
	}
	return Object{Index: 0x8000 | m.ID<<4 | uint16(table), Subindex: subindex}, nil
}

// diagnosisModules is the table that lists the modules.
const diagnosisModules = 0xF020

// Modules reads the list of the modules.
func (g *Diagnosis) Modules(ctx context.Context) ([]Module, error) {
	const op = "modules of the hardware diagnosis"
	b, err := g.Read(ctx, Object{Index: diagnosisModules}, 2)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	n, err := parseUint16(b)
	if err == nil && n > math.MaxUint8 {
		err = fmt.Errorf("%w: %d modules, a table has %d entries", adscodec.ErrMalformed, n, math.MaxUint8)
	}
	if err != nil {
		return nil, g.d.invalid(op, err)
	}
	all := make([]Module, n)
	for i := range all {
		b, err := g.Read(ctx, Object{Index: diagnosisModules, Subindex: uint8(i + 1)}, 4)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", op, err)
		}
		v, err := parseUint32(b)
		if err != nil {
			return nil, g.d.invalid(op, err)
		}
		all[i] = Module{Type: uint16(v >> 16), ID: uint16(v & 0xFFFF)}
	}
	return all, nil
}

// Read reads at most length bytes of an entry.
func (g *Diagnosis) Read(ctx context.Context, o Object, length int) ([]byte, error) {
	return readObject(ctx, g.d, o, length)
}

// Write writes an entry. Some configure the computer, such as its IP address.
func (g *Diagnosis) Write(ctx context.Context, o Object, data []byte) error {
	return writeObject(ctx, g.d, o, data)
}
