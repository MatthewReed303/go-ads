// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// IODevice is an I/O device that clients see, such as an EtherCAT master.
type IODevice struct {
	ID    uint16 // not 0; at most 0x8FFF
	Type  uint16
	Name  string    // at most 253 bytes
	NetID ams.NetID // without it, a client that asks is refused
}

// ServeIO gives clients a list of I/O devices in place of the one before, or takes it away
// without devices. TwinCAT has it at AMS port [adscodec.PortIO]. See [RealtimeService] for
// what is known.
func (s *Server) ServeIO(devices ...IODevice) error {
	const name = "I/O devices"
	if len(devices) == 0 {
		return s.serve(name)
	}
	constant := func(b []byte) Handler {
		return func(_ context.Context, r Request) ([]byte, error) { return fixed(r, b) }
	}
	var count uint16 // an ID is there once, so there are fewer devices than IDs
	var ids []byte
	seen := map[uint16]bool{}
	var all []service
	for _, d := range devices {
		if d.ID == 0 || d.ID > 0x8FFF || seen[d.ID] || len(d.Name) > 253 {
			return fmt.Errorf("ads: I/O device %d: its ID is not possible, or there twice, or its name is too long", d.ID)
		}
		seen[d.ID] = true
		count++
		ids = binary.LittleEndian.AppendUint16(ids, d.ID)
		m := map[uint32]Handler{adscodec.OffsetIODeviceName: constant(encodeText(d.Name)), adscodec.OffsetIODeviceType: constant(encodeUint16(d.Type))}
		if d.NetID != (ams.NetID{}) {
			m[adscodec.OffsetIODeviceNetID] = constant(d.NetID[:])
		}
		all = append(all, service{adscodec.GroupIODevices + uint32(d.ID), offsets(m), nil, nil})
	}
	all = append(all, service{adscodec.GroupIODevices, offsets(map[uint32]Handler{
		adscodec.OffsetIODeviceCount: constant(encodeUint32(uint32(count))),
		adscodec.OffsetIODeviceIDs:   constant(append(encodeUint16(count), ids...)),
	}), nil, nil})
	return s.serve(name, all...)
}

// EtherCATSlave is a slave as clients see it.
type EtherCATSlave struct {
	Address  uint16 // not 0
	Identity adscodec.SlaveIdentity
	adscodec.SlaveState
	Errors [4]uint32 // CRC errors of ports A to D
}

// EtherCATService is what clients see of an EtherCAT master, at AMS port
// [adscodec.PortEtherCATMaster] of its own NetID. See [RealtimeService] for functions that
// are nil.
type EtherCATService struct {
	State  func(context.Context) (adscodec.EtherCATState, error)
	Slaves func(context.Context) ([]EtherCATSlave, error)
	Frames func(context.Context) (adscodec.FrameCounters, error)
	Clocks func(context.Context) (adscodec.ClockStatistics, error)
	// Command carries out commands that only read. AdsLib counts the slaves with one, in
	// which each slave adds 1 to Position.
	Command func(context.Context, adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error)

	SetState      func(context.Context, adscodec.EtherCATState) error
	SetSlaveState func(ctx context.Context, address uint16, state adscodec.EtherCATState) error
	ResetFrames   func(context.Context) error
	StartClocks   func(context.Context) error
	StopClocks    func(context.Context) error
	ClearClocks   func(context.Context) error
	ChangeCommand func(context.Context, adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error)
}

// ServeEtherCAT gives clients an EtherCAT master, or takes it away with a zero m.
func (s *Server) ServeEtherCAT(m EtherCATService) error {
	// list makes the handler of what is read of all slaves, or of one.
	list := func(all func([]EtherCATSlave) []byte, one func(EtherCATSlave) []byte) Handler {
		if m.Slaves == nil {
			return nil
		}
		return func(ctx context.Context, r Request) ([]byte, error) {
			slaves, err := m.Slaves(ctx)
			if err != nil {
				return nil, err
			}
			if r.Offset == 0 && all != nil {
				return fixed(r, all(slaves))
			}
			for _, v := range slaves {
				if one != nil && uint32(v.Address) == r.Offset && v.Address != 0 {
					return fixed(r, one(v))
				}
			}
			return nil, adscodec.CodeInvalidIndexOffset
		}
	}
	each := func(encode func([]byte, EtherCATSlave) []byte) func([]EtherCATSlave) []byte {
		return func(all []EtherCATSlave) (b []byte) {
			for _, v := range all {
				b = encode(b, v)
			}
			return b
		}
	}
	count := list(func(all []EtherCATSlave) []byte { return encodeUint32(uint32(min(len(all), math.MaxUint16))) }, nil)
	if of := count; of != nil {
		// Beckhoff has it in 2 bytes. AdsLib asks for 4 and takes nothing else.
		count = func(ctx context.Context, r Request) ([]byte, error) {
			short := r.ReadLength < 4
			if short && r.ReadLength >= 2 {
				r.ReadLength = 4
			}
			b, err := of(ctx, r)
			if err == nil && short {
				b = b[:2]
			}
			return b, err
		}
	}
	var state Handler
	if m.SetState != nil {
		state = func(ctx context.Context, r Request) ([]byte, error) {
			if r.Command != adscodec.CmdWrite || len(r.Data) > 0 {
				return nil, adscodec.CodeInvalidSize
			}
			if !knownState(r.Offset) {
				return nil, adscodec.CodeInvalidIndexOffset
			}
			return nil, m.SetState(ctx, adscodec.EtherCATState(r.Offset&0xFF))
		}
	}
	var slaveState Handler
	if m.SetSlaveState != nil {
		slaveState = func(ctx context.Context, r Request) ([]byte, error) {
			if r.Command != adscodec.CmdWrite || len(r.Data) != 2 {
				return nil, adscodec.CodeInvalidSize
			}
			if r.Offset == 0 || r.Offset > math.MaxUint16 {
				return nil, adscodec.CodeInvalidIndexOffset
			}
			v := binary.LittleEndian.Uint16(r.Data)
			if !knownState(uint32(v)) {
				return nil, adscodec.CodeInvalidData
			}
			return nil, m.SetSlaveState(ctx, uint16(r.Offset), adscodec.EtherCATState(v&0xFF))
		}
	}
	var command Handler
	if m.Command != nil || m.ChangeCommand != nil {
		command = func(ctx context.Context, r Request) ([]byte, error) {
			c, err := adscodec.ParseEtherCATCommand(r.Data)
			if err != nil || r.Command != adscodec.CmdReadWrite || r.ReadLength < adscodec.EtherCATCommandLen {
				return nil, adscodec.CodeInvalidSize
			}
			do := m.ChangeCommand
			if c.Type.OnlyReads() {
				do = m.Command
			}
			if do == nil {
				return nil, adscodec.CodeInvalidAccess
			}
			got, err := do(ctx, c)
			if err != nil {
				return nil, err
			}
			got.Type = c.Type
			return got.Append(nil), nil
		}
	}
	return s.serve("EtherCAT master",
		service{adscodec.GroupEtherCATState, offsets(map[uint32]Handler{adscodec.OffsetEtherCATMasterState: reading(m.State, func(v adscodec.EtherCATState) []byte { return encodeUint16(uint16(v)) })}), state, nil},
		service{adscodec.GroupEtherCATSlaveCount, count, nil, nil},
		service{adscodec.GroupEtherCATAddresses, list(each(func(b []byte, v EtherCATSlave) []byte { return binary.LittleEndian.AppendUint16(b, v.Address) }), nil), nil, nil},
		service{adscodec.GroupEtherCATSlaveStates, list(each(func(b []byte, v EtherCATSlave) []byte { return v.Append(b) }), func(v EtherCATSlave) []byte { return v.Append(nil) }), slaveState, nil},
		service{adscodec.GroupEtherCATIdentity, list(nil, func(v EtherCATSlave) []byte { return v.Identity.Append(nil) }), nil, nil},
		service{adscodec.GroupEtherCATErrorCounters, list(each(func(b []byte, v EtherCATSlave) []byte {
			sum := uint32(0)
			for _, n := range v.Errors {
				sum += n
			}
			return binary.LittleEndian.AppendUint32(b, sum)
		}), func(v EtherCATSlave) (b []byte) {
			for _, n := range v.Errors {
				b = binary.LittleEndian.AppendUint32(b, n)
			}
			return b
		}), nil, nil},
		service{adscodec.GroupEtherCATFrames, offsets(map[uint32]Handler{0: reading(m.Frames, func(v adscodec.FrameCounters) []byte { return v.Append(nil) })}), offsets(map[uint32]Handler{0: written(m.ResetFrames, 0)}), nil},
		service{adscodec.GroupEtherCATClocks, offsets(map[uint32]Handler{0: reading(m.Clocks, func(v adscodec.ClockStatistics) []byte { return v.Append(nil) })}), offsets(map[uint32]Handler{
			adscodec.OffsetClocksClear: written(m.ClearClocks, 0), adscodec.OffsetClocksStart: written(m.StartClocks, 0), adscodec.OffsetClocksStop: written(m.StopClocks, 0),
		}), nil},
		service{adscodec.GroupEtherCATCommand, nil, command, func(_ uint32, data []byte) bool {
			c, err := adscodec.ParseEtherCATCommand(data)
			return err == nil && c.Type.OnlyReads()
		}},
	)
}

func knownState(v uint32) bool {
	return v >= uint32(adscodec.EtherCATInit) && v <= uint32(adscodec.EtherCATSafeOp) || v == uint32(adscodec.EtherCATOp)
}

// Object is an object of CANopen that a client asks for.
type Object struct {
	Index    uint16
	Subindex uint8
	Complete bool // all subindexes at once, from Subindex on
}

// Parameter is a parameter of a servo drive that a client asks for.
type Parameter struct {
	Drive   uint8
	IDN     uint16
	Element adscodec.SoEElement
}

// MailboxService is what clients see of an EtherCAT slave, at the NetID of its master and
// with its address as AMS port. The hardware diagnosis of an industrial PC uses the
// functions for objects too, at AMS port [adscodec.PortSystemService]. See
// [RealtimeService] for functions that are nil.
type MailboxService struct {
	ReadObject    func(context.Context, Object) ([]byte, error)
	Objects       func(context.Context) ([]uint16, error) // the indexes of all
	ReadParameter func(context.Context, Parameter) ([]byte, error)

	WriteObject    func(ctx context.Context, o Object, data []byte) error
	WriteParameter func(ctx context.Context, p Parameter, data []byte) error
}

// ServeMailbox gives clients the objects and parameters of a slave, or takes them away with
// a zero m.
func (s *Server) ServeMailbox(m MailboxService) error {
	objects := reading(m.Objects, func(all []uint16) []byte {
		b := encodeUint16(1) // the type of the list: all objects
		for _, index := range all {
			b = binary.LittleEndian.AppendUint16(b, index)
		}
		return b
	})
	return s.serve("mailbox",
		service{adscodec.GroupCoE, readAt(m.ReadObject, objectAt), writeAt(m.WriteObject, objectAt), nil},
		service{adscodec.GroupCoEList, offsets(map[uint32]Handler{1 << 16: objects}), nil, nil},
		service{adscodec.GroupSoE, readAt(m.ReadParameter, parameterAt), writeAt(m.WriteParameter, parameterAt), nil},
	)
}

var errOffset = errors.New("ads: unknown bits in an index offset")

func objectAt(offset uint32) (Object, error) {
	index, subindex, complete := adscodec.ParseCoEOffset(offset)
	if adscodec.CoEOffset(index, subindex, complete) != offset {
		return Object{}, errOffset
	}
	return Object{index, subindex, complete}, nil
}

func parameterAt(offset uint32) (Parameter, error) {
	drive, element, idn := adscodec.ParseSoEOffset(offset)
	if back, err := adscodec.SoEOffset(drive, element, idn); err != nil || back != offset {
		return Parameter{}, errOffset
	}
	return Parameter{drive, idn, element}, nil
}

func readAt[T any](get func(context.Context, T) ([]byte, error), at func(uint32) (T, error)) Handler {
	if get == nil {
		return nil
	}
	return func(ctx context.Context, r Request) ([]byte, error) {
		v, err := at(r.Offset)
		if err != nil {
			return nil, adscodec.CodeInvalidIndexOffset
		}
		b, err := get(ctx, v)
		if err != nil {
			return nil, err
		}
		return fixed(r, b)
	}
}

func writeAt[T any](set func(context.Context, T, []byte) error, at func(uint32) (T, error)) Handler {
	if set == nil {
		return nil
	}
	return func(ctx context.Context, r Request) ([]byte, error) {
		v, err := at(r.Offset)
		if err != nil {
			return nil, adscodec.CodeInvalidIndexOffset
		}
		if r.Command != adscodec.CmdWrite {
			return nil, adscodec.CodeServiceNotSupported
		}
		return nil, set(ctx, v, r.Data)
	}
}
