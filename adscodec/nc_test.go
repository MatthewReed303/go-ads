// SPDX-License-Identifier: MIT

package adscodec_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

// The offsets are counted from the list of members that Beckhoff publishes, and not taken
// from the code: 4 and 8 bytes each, without gaps.
func TestAxisState(t *testing.T) {
	b := make([]byte, 256)
	for at, v := range map[int]float64{8: 1, 16: 2, 24: 3, 32: 4, 40: 5, 48: 6, 64: 7, 72: 8, 80: 9, 88: 10, 96: 11, 120: 12, 128: 13, 136: 14, 144: 15, 152: 16, 160: 17, 168: 18} {
		binary.LittleEndian.PutUint64(b[at:], math.Float64bits(v))
	}
	for at, v := range map[int]uint32{0: 0x4655, 56: 1000000, 104: 21, 108: 22, 112: 23, 116: 24} {
		binary.LittleEndian.PutUint32(b[at:], v)
	}
	want := adscodec.AxisState{Error: 0x4655, Position: 1, PositionModulo: 2, SetPosition: 3, SetPositionModulo: 4, Velocity: 5, SetVelocity: 6, Override: 1000000,
		Lag: 7, LagMin: 8, LagMax: 9, ControllerOutput: 10, TotalOutput: 11, Status: 21, Control: 22, Coupling: 23, ControlLoop: 24,
		Acceleration: 12, SetAcceleration: 13, SetJerk: 14, SetTorque: 15, Torque: 16, SetTorqueChange: 17, AdditionalSetTorque: 18}
	if a, err := adscodec.ParseAxisState(b); err != nil || a != want {
		t.Errorf("%+v, %v", a, err)
	}
	if got := want.Append(nil); !bytes.Equal(got, b) {
		t.Errorf("% x", got)
	}
	if _, err := adscodec.ParseAxisState(b[:176]); err != nil {
		t.Error("what is documented:", err)
	}
	if _, err := adscodec.ParseAxisState(b[:175]); !errors.Is(err, adscodec.ErrMalformed) {
		t.Error("one byte less:", err)
	}
}

func TestAxisStatus(t *testing.T) {
	fields := adscodec.AxisStatusFields()
	seen := map[adscodec.AxisStatus]uint32{}
	for _, f := range fields {
		var s adscodec.AxisStatus
		one := append([]byte{1}, make([]byte, f.Len()-1)...)
		if err := f.Set(&s, one); err != nil {
			t.Errorf("%#x: %v", f.Offset, err)
		}
		if other, ok := seen[s]; ok || s == (adscodec.AxisStatus{}) {
			t.Errorf("%#x sets what %#x does, or nothing", f.Offset, other)
		}
		seen[s] = f.Offset
		if b := f.Append(nil, s); !bytes.Equal(b, one) {
			t.Errorf("%#x: % x", f.Offset, b)
		}
		if b := f.Append(nil, adscodec.AxisStatus{}); !bytes.Equal(b, make([]byte, f.Len())) {
			t.Errorf("%#x: % x for nothing", f.Offset, b)
		}
		if err := f.Set(&s, one[1:]); !errors.Is(err, adscodec.ErrMalformed) {
			t.Errorf("%#x, too short: %v", f.Offset, err)
		}
	}
	if len(fields) != 21 {
		t.Errorf("%d fields", len(fields))
	}
}

func TestAxisNames(t *testing.T) {
	for got, want := range map[string]string{
		adscodec.AxisContinuous.String(): "servo", adscodec.AxisType(100).String(): "type 100",
		adscodec.MotionSynchronous.String(): "synchronous", adscodec.AxisMotion(9).String(): "motion 9",
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
