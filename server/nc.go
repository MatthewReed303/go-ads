// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"time"

	"github.com/otfabric/go-ads/adscodec"
)

// NCService is what clients see of an NC. TwinCAT has it at AMS port [adscodec.PortNC], and
// the PLC at another one: a server of its own, behind the same [Router], is the way to have
// both. This is experimental; see docs/adr/0018-nc-axes.md.
type NCService struct {
	SAF, SVB time.Duration // the cycle times of its tasks, in steps of 100 ns
	Axes     []NCAxis
}

// NCAxis is an axis that clients see. This package moves nothing: the application says
// with [Server.SetAxis] where the axis is.
type NCAxis struct {
	// Info has an ID from 1 to [adscodec.MaxAxisID], a name of up to 30 bytes, a unit of
	// up to 10, and a cycle time in steps of a microsecond.
	Info adscodec.AxisInfo

	State  adscodec.AxisState // the first ones
	Status adscodec.AxisStatus

	// What clients can ask for. A function that is nil is not there for them; see
	// [RealtimeService].
	Reset func(context.Context) error
	Stop  func(context.Context) error
}

// axis is what clients read of an axis: by index group and offset. It is never changed,
// only replaced.
type axis map[[2]uint32][]byte

// ServeNC gives clients an NC, or takes it away with a zero n. Clients can read the state of
// an axis and subscribe to it.
//
// An axis has index groups that a PLC has for its memory: the parameters of axis 32 are at
// that of %M. So a server with an NC has no %M for clients, and it fails when an area of
// [Server.AddArea] is in the way, or a value of [Server.Publish].
//
// A subscription to a value of an axis that a later call takes away ends: the client gets
// one sample without data, as for a handle that became invalid.
func (s *Server) ServeNC(n NCService) error {
	fail := func(format string, a ...any) error {
		return fmt.Errorf("ads: NC: %w: %s", adscodec.ErrValue, fmt.Sprintf(format, a...))
	}
	saf, okSAF := steps(n.SAF, 100)
	svb, okSVB := steps(n.SVB, 100)
	if !okSAF || !okSVB {
		return fail("cycle times of %v and %v", n.SAF, n.SVB)
	}
	var ids []byte
	axes := map[uint32]axis{}
	var services []service
	for _, a := range n.Axes {
		i := a.Info
		cycle, ok := steps(i.Cycle, time.Microsecond)
		if !ok || i.ID == 0 || i.ID > adscodec.MaxAxisID || axes[i.ID] != nil || len(i.Name) >= adscodec.AxisNameLen || len(i.Unit) >= adscodec.AxisUnitLen {
			return fail("axis %d, %q, with the unit %q and a cycle of %v: see NCAxis for what it can have", i.ID, i.Name, i.Unit, i.Cycle)
		}
		for _, group := range []uint32{adscodec.GroupNCAxisParameter, adscodec.GroupNCAxisState, adscodec.GroupNCAxisCyclic} {
			if kind, ok := areaOf(group + i.ID); ok && kind != 0 && s.table.hasArea(kind) {
				return fail("axis %d has the index group %#x, which is that of an area", i.ID, group+i.ID)
			}
			services = append(services, service{id: group + i.ID, read: s.readAxis})
		}
		services = append(services, service{id: adscodec.GroupNCAxisFunction + i.ID, change: offsets(map[uint32]Handler{
			adscodec.OffsetAxisReset: written(a.Reset, 0), adscodec.OffsetAxisStop: written(a.Stop, 0),
		})})
		ids = binary.LittleEndian.AppendUint32(ids, i.ID)
		values := axisValues(i.ID, a.State, a.Status)
		parameters := adscodec.GroupNCAxisParameter + i.ID
		values[[2]uint32{parameters, adscodec.OffsetAxisID}] = encodeUint32(i.ID)
		values[[2]uint32{parameters, adscodec.OffsetAxisName}] = filled(i.Name, adscodec.AxisNameLen)
		values[[2]uint32{parameters, adscodec.OffsetAxisType}] = encodeUint32(uint32(i.Type))
		values[[2]uint32{parameters, adscodec.OffsetAxisCycle}] = encodeUint32(cycle)
		values[[2]uint32{parameters, adscodec.OffsetAxisUnit}] = filled(i.Unit, adscodec.AxisUnitLen)
		axes[i.ID] = values
	}
	there := n.Axes != nil || saf != 0 || svb != 0
	if there {
		constant := func(b []byte) Handler {
			return func(_ context.Context, r Request) ([]byte, error) { return fixed(r, b) }
		}
		services = append(services,
			service{id: adscodec.GroupNCParameter, read: offsets(map[uint32]Handler{adscodec.OffsetNCCycleSAF: constant(encodeUint32(saf)), adscodec.OffsetNCCycleSVB: constant(encodeUint32(svb))})},
			service{id: adscodec.GroupNCState, read: offsets(map[uint32]Handler{adscodec.OffsetNCAxisCount: constant(encodeUint32(count32(len(n.Axes)))), adscodec.OffsetNCAxisIDs: constant(ids)})})
	}
	return s.serveWith("NC", func() {
		s.axes = axes
		s.table.noMemory.Store(there)
	}, services...)
}

// SetAxis says where an axis of [Server.ServeNC] is and what it does. Clients that
// subscribed get it with their next cycle: the newest, and not each.
func (s *Server) SetAxis(id uint32, state adscodec.AxisState, status adscodec.AxisStatus) error {
	s.deviceMu.Lock()
	defer s.deviceMu.Unlock()
	old, ok := s.axes[id]
	if !ok {
		return fmt.Errorf("ads: NC: no axis %d", id)
	}
	now := maps.Clone(old)
	maps.Copy(now, axisValues(id, state, status))
	s.axes[id] = now
	return nil
}

// axisAt returns the value of an axis at an address, or nil. The caller has the mutex of the
// device.
func (s *Server) axisAt(group, offset uint32) []byte {
	return s.axes[group&adscodec.MaxAxisID][[2]uint32{group, offset}]
}

func (s *Server) readAxis(_ context.Context, r Request) ([]byte, error) {
	b := s.publishedAt(r.Group, r.Offset)
	if b == nil {
		return nil, adscodec.CodeInvalidIndexOffset
	}
	return fixed(r, b)
}

// steps returns a time as a number of units, and whether it is one.
func steps(d, unit time.Duration) (uint32, bool) {
	if n := d / unit; d >= 0 && d%unit == 0 && n >= 0 && n <= math.MaxUint32 {
		return uint32(n), true
	}
	return 0, false
}

// filled returns a text with zeros up to a length.
func filled(text []byte, n int) []byte { return append(make([]byte, 0, n), text...)[:n] }

// axisValues has the state as a whole, the values of it that have an index offset too, and
// the status.
func axisValues(id uint32, a adscodec.AxisState, status adscodec.AxisStatus) axis {
	group := adscodec.GroupNCAxisState + id
	all := axis{
		{group, adscodec.OffsetAxisState}: a.Append(nil),
		{group, 0x1}:                      encodeUint32(a.Error),
		{group, 0x20}:                     encodeUint32(a.Coupling),
	}
	for offset, v := range map[uint32]float64{
		0x0A: a.SetPosition, 0x0B: a.SetPositionModulo, 0x0E: a.SetVelocity, 0x0F: a.SetAcceleration, 0x10: a.SetJerk, 0x11: a.SetTorque,
		0x10002: a.Position, 0x10003: a.PositionModulo, 0x10005: a.Velocity, 0x10006: a.Acceleration, 0x2000F: a.Lag,
	} {
		all[[2]uint32{group, offset}] = binary.LittleEndian.AppendUint64(nil, math.Float64bits(v))
	}
	for _, f := range adscodec.AxisStatusFields() {
		all[[2]uint32{adscodec.GroupNCAxisCyclic + id, f.Offset}] = f.Append(nil, status)
	}
	return all
}
