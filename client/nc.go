// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// NC is the part of TwinCAT that moves axes, on AMS port [adscodec.PortNC]. Beckhoff
// documents the requests. This is experimental: no other implementation and no device was
// there to test it with.
//
// It tells what the axes do, and can reset and stop them. Nothing here moves an axis: see
// docs/adr/0018-nc-axes.md.
type NC struct{ d *Device }

// NC returns the NC of the device with a NetID. It sends nothing.
func (c *Client) NC(id ams.NetID) *NC {
	return &NC{c.Device(ams.Addr{NetID: id, Port: adscodec.PortNC})}
}

// CycleTimes reads the cycle times of the two tasks of the NC: SAF, which makes the set
// values, and SVB, which prepares the movements.
func (n *NC) CycleTimes(ctx context.Context) (saf, svb time.Duration, err error) {
	for _, t := range []struct {
		offset uint32
		to     *time.Duration
	}{{adscodec.OffsetNCCycleSAF, &saf}, {adscodec.OffsetNCCycleSVB, &svb}} {
		v, err := readAs(ctx, n.d, "cycle times of the NC", adscodec.GroupNCParameter, t.offset, 4, parseUint32)
		if err != nil {
			return 0, 0, err
		}
		*t.to = time.Duration(v) * 100
	}
	return saf, svb, nil
}

// Axes reads the IDs of the axes, with two requests.
func (n *NC) Axes(ctx context.Context) ([]uint32, error) {
	const op = "axes of the NC"
	count, err := readAs(ctx, n.d, op, adscodec.GroupNCState, adscodec.OffsetNCAxisCount, 4, parseUint32)
	if err != nil || count == 0 {
		return nil, err
	}
	if count > adscodec.MaxAxisID {
		return nil, n.d.invalid(op, fmt.Errorf("%w: %d axes", adscodec.ErrMalformed, count))
	}
	return readAs(ctx, n.d, op, adscodec.GroupNCState, adscodec.OffsetNCAxisIDs, 4*int(count), func(b []byte) ([]uint32, error) {
		if len(b) != 4*int(count) {
			return nil, fmt.Errorf("%w: the IDs of %d axes in %d bytes", adscodec.ErrMalformed, count, len(b))
		}
		var ids []uint32
		for id := range slices.Chunk(b, 4) {
			v, _ := parseUint32(id)
			if !validAxis(v) {
				return nil, fmt.Errorf("%w: an axis with the ID %d", adscodec.ErrMalformed, v)
			}
			ids = append(ids, v)
		}
		return ids, nil
	})
}

func validAxis(id uint32) bool { return id != 0 && id <= adscodec.MaxAxisID }

// Axis is an axis of an [NC].
type Axis struct {
	d  *Device
	id uint32
}

// Axis returns the axis with an ID, which is not its position in the list of the project:
// see [NC.Axes]. It sends nothing. An ID that no axis can have is refused by each method,
// with [ErrNotSent] and [adscodec.ErrValue].
func (n *NC) Axis(id uint32) *Axis { return &Axis{n.d, id} }

// ID returns the ID of the axis.
func (a *Axis) ID() uint32 { return a.id }

func (a *Axis) valid(op string) error {
	if !validAxis(a.id) {
		return fmt.Errorf("%s: %w: %w: %d is no ID of an axis, want 1 to %d", op, ErrNotSent, adscodec.ErrValue, a.id, adscodec.MaxAxisID)
	}
	return nil
}

// each reads several offsets of a group with one sum command.
func (a *Axis) each(ctx context.Context, op string, group uint32, items []adscodec.ReadRequest, set func(i int, b []byte) error) error {
	if err := a.valid(op); err != nil {
		return err
	}
	for i := range items {
		items[i].Group = group + a.id
	}
	all, err := a.d.SumReadEx2(ctx, items)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	for i, r := range all {
		if err := r.Err(); err != nil {
			return fmt.Errorf("%s, index offset %#x: %w", op, items[i].Offset, err)
		}
		if err := set(i, r.Data); err != nil {
			return a.d.invalid(op, err)
		}
	}
	return nil
}

// Info reads what the axis is.
func (a *Axis) Info(ctx context.Context) (adscodec.AxisInfo, error) {
	var info adscodec.AxisInfo
	number := func(set func(uint32)) func([]byte) error {
		return func(b []byte) error {
			v, err := parseUint32(b)
			set(v)
			return err
		}
	}
	text := func(to *[]byte) func([]byte) error {
		return func(b []byte) error { *to, _, _ = bytes.Cut(b, []byte{0}); return nil }
	}
	set := []func([]byte) error{
		number(func(v uint32) { info.ID = v }), text(&info.Name), number(func(v uint32) { info.Type = adscodec.AxisType(v) }),
		number(func(v uint32) { info.Cycle = time.Duration(v) * time.Microsecond }), text(&info.Unit),
	}
	err := a.each(ctx, "axis", adscodec.GroupNCAxisParameter, []adscodec.ReadRequest{
		{Offset: adscodec.OffsetAxisID, Length: 4}, {Offset: adscodec.OffsetAxisName, Length: adscodec.AxisNameLen},
		{Offset: adscodec.OffsetAxisType, Length: 4}, {Offset: adscodec.OffsetAxisCycle, Length: 4}, {Offset: adscodec.OffsetAxisUnit, Length: adscodec.AxisUnitLen},
	}, func(i int, b []byte) error { return set[i](b) })
	if err != nil {
		return adscodec.AxisInfo{}, err
	}
	return info, nil
}

// State reads where the axis is, and what the NC does with it.
func (a *Axis) State(ctx context.Context) (adscodec.AxisState, error) {
	const op = "state of an axis"
	if err := a.valid(op); err != nil {
		return adscodec.AxisState{}, err
	}
	return readAs(ctx, a.d, op, adscodec.GroupNCAxisState+a.id, adscodec.OffsetAxisState, adscodec.AxisStateLen, adscodec.ParseAxisState)
}

// Status reads what the axis is ready for. Each part has an index offset of its own. They
// are read with one request, and still need not be of the same cycle of the NC.
func (a *Axis) Status(ctx context.Context) (adscodec.AxisStatus, error) {
	fields := adscodec.AxisStatusFields()
	items := make([]adscodec.ReadRequest, len(fields))
	for i, f := range fields {
		items[i] = adscodec.ReadRequest{Offset: f.Offset, Length: uint32(f.Len())}
	}
	var s adscodec.AxisStatus
	if err := a.each(ctx, "status of an axis", adscodec.GroupNCAxisCyclic, items, func(i int, b []byte) error { return fields[i].Set(&s, b) }); err != nil {
		return adscodec.AxisStatus{}, err
	}
	return s, nil
}

// AxisSample is the state of an axis at one moment.
type AxisSample struct {
	Time  time.Time // set by the device
	State adscodec.AxisState
	Err   error  // when State could not be read from what came
	Lost  uint64 // as in [Sample]
}

// WatchState calls handler with the state of the axis every cycle, 100 ms when it is 0.
// The rules for the handler are those of [Device.Subscribe].
func (a *Axis) WatchState(ctx context.Context, cycle time.Duration, handler func(AxisSample)) (*Subscription, error) {
	if err := a.valid("state of an axis"); err != nil {
		return nil, err
	}
	r := SubscribeRequest{Group: adscodec.GroupNCAxisState + a.id, Offset: adscodec.OffsetAxisState, Length: adscodec.AxisStateLen, Mode: adscodec.TransCyclic, Cycle: cycle}
	if handler == nil {
		return a.d.Subscribe(ctx, r, nil)
	}
	return a.d.Subscribe(ctx, r, func(s Sample) {
		v, err := adscodec.ParseAxisState(s.Data)
		if err != nil {
			err = fmt.Errorf("axis %d of %s: %w: %w", a.id, a.d.addr, ErrInvalidAnswer, err)
		}
		handler(AxisSample{s.Time, v, err, s.Lost})
	})
}

// Reset ends the error of the axis. It can end a fault that kept a machine still: a program
// that waits for the axis goes on. It is sent once, and without an answer the error is
// [ErrOutcomeUnknown].
func (a *Axis) Reset(ctx context.Context) error {
	return a.function(ctx, "reset an axis", adscodec.OffsetAxisReset)
}

// Stop makes the NC bring the axis to a halt. The answer says that the NC took the command,
// and [Axis.State] when the axis stands. It is sent once, as [Axis.Reset].
//
// This is no safety function: it needs the network, this program and the NC, and nothing
// keeps the program of the PLC from moving the axis again.
func (a *Axis) Stop(ctx context.Context) error {
	return a.function(ctx, "stop an axis", adscodec.OffsetAxisStop)
}

func (a *Axis) function(ctx context.Context, op string, offset uint32) error {
	if err := a.valid(op); err != nil {
		return err
	}
	return changing(op, a.d.Write(ctx, adscodec.GroupNCAxisFunction+a.id, offset, nil))
}
