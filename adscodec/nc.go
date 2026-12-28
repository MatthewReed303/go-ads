// SPDX-License-Identifier: MIT

package adscodec

import (
	"math"
	"strconv"
	"time"
)

// PortNC is the AMS port of the NC, which moves the axes.
const PortNC uint16 = 500

// Index groups of the NC, at [PortNC]. Those of an axis have its ID added, from 1 to
// [MaxAxisID]. Beckhoff documents them: see docs/STANDARDS.md.
const (
	GroupNCParameter     uint32 = 0x1000
	GroupNCState         uint32 = 0x1100
	GroupNCAxisParameter uint32 = 0x4000
	GroupNCAxisState     uint32 = 0x4100
	GroupNCAxisFunction  uint32 = 0x4200
	GroupNCAxisCyclic    uint32 = 0x4300
)

// MaxAxisID is the largest ID of an axis. A larger one would be in the next index group.
const MaxAxisID = 0xFF

// Index offsets of the NC as a whole.
const (
	OffsetNCCycleSAF  uint32 = 0x10 // of [GroupNCParameter]: 4 bytes, in units of 100 ns
	OffsetNCCycleSVB  uint32 = 0x12 // the same
	OffsetNCAxisCount uint32 = 0x03 // of [GroupNCState]: 4 bytes
	OffsetNCAxisIDs   uint32 = 0x33 // 4 bytes for each axis
)

// Index offsets of an axis.
const (
	OffsetAxisID    uint32 = 0x1 // of [GroupNCAxisParameter]: 4 bytes
	OffsetAxisName  uint32 = 0x2 // [AxisNameLen] bytes
	OffsetAxisType  uint32 = 0x3 // an [AxisType]
	OffsetAxisCycle uint32 = 0x4 // 4 bytes, in microseconds
	OffsetAxisUnit  uint32 = 0x5 // [AxisUnitLen] bytes

	OffsetAxisState uint32 = 0x0 // of [GroupNCAxisState]: an [AxisState]

	OffsetAxisReset uint32 = 0x1 // of [GroupNCAxisFunction]: a write without data
	OffsetAxisStop  uint32 = 0x2 // the same
)

// The lengths of the texts of an axis, with the zero at the end.
const (
	AxisNameLen = 31
	AxisUnitLen = 11
)

// AxisType is the kind of an axis.
type AxisType uint32

// Kinds of axes.
const (
	AxisContinuous AxisType = 1 // a servo axis
	AxisDiscrete   AxisType = 2 // high and low speed
	AxisStepper    AxisType = 3
	AxisEncoder    AxisType = 5
	AxisPressure   AxisType = 6 // changes between position and pressure
	AxisTimeBase   AxisType = 7
)

func (t AxisType) String() string {
	return named(map[AxisType]string{AxisContinuous: "servo", AxisDiscrete: "high/low speed", AxisStepper: "stepper",
		AxisEncoder: "encoder", AxisPressure: "position/pressure", AxisTimeBase: "time base"}, t, "type")
}

// AxisMotion is what an axis does.
type AxisMotion uint32

// What an axis does. From 11 to 13 are those of an axis that follows another one.
const (
	MotionInactive         AxisMotion = 0
	MotionRunning          AxisMotion = 1
	MotionOverrideZero     AxisMotion = 2
	MotionConstantVelocity AxisMotion = 3
	MotionAccelerating     AxisMotion = 4
	MotionDecelerating     AxisMotion = 5
	MotionPrePhase         AxisMotion = 11
	MotionSynchronizing    AxisMotion = 12
	MotionSynchronous      AxisMotion = 13
	MotionExternal1        AxisMotion = 41 // the set values come from outside the NC
	MotionExternal2        AxisMotion = 42
)

func (m AxisMotion) String() string {
	return named(map[AxisMotion]string{MotionInactive: "inactive", MotionRunning: "running", MotionOverrideZero: "override is zero",
		MotionConstantVelocity: "constant velocity", MotionAccelerating: "accelerating", MotionDecelerating: "decelerating",
		MotionPrePhase: "pre-phase", MotionSynchronizing: "synchronizing", MotionSynchronous: "synchronous",
		MotionExternal1: "external set values, mode 1", MotionExternal2: "external set values, mode 2"}, m, "motion")
}

func named[T ~uint32](names map[T]string, v T, what string) string {
	if s, ok := names[v]; ok {
		return s
	}
	return what + " " + strconv.FormatUint(uint64(v), 10)
}

// AxisStateLen is the length of the structure with the state of an axis. Beckhoff
// describes the first 176 bytes.
const AxisStateLen = 256

const axisStateKnown = 176

// AxisState is where an axis is and what the NC does with it. Positions are in the unit of
// the axis, such as mm, and times in seconds. What a member has when a controller has no such
// value, such as the torque, is not documented.
type AxisState struct {
	Error uint32 // 0 for none

	Position, PositionModulo       float64 // the actual ones
	SetPosition, SetPositionModulo float64
	Velocity, SetVelocity          float64
	Override                       uint32 // of the velocity: 1000000 is 100 %

	Lag, LagMin, LagMax           float64 // how far the position is behind, with the extremes kept
	ControllerOutput, TotalOutput float64 // in percent

	Status, Control     uint32 // the double words of the axis; see [AxisStatus] for their flags
	Coupling            uint32 // to a master; the numbers are not documented
	ControlLoop         uint32 // the number of the one in use
	Acceleration        float64
	SetAcceleration     float64
	SetJerk             float64
	SetTorque, Torque   float64 // or force
	SetTorqueChange     float64
	AdditionalSetTorque float64
}

func (a *AxisState) floats() [18]*float64 {
	return [...]*float64{&a.Position, &a.PositionModulo, &a.SetPosition, &a.SetPositionModulo, &a.Velocity, &a.SetVelocity,
		&a.Lag, &a.LagMin, &a.LagMax, &a.ControllerOutput, &a.TotalOutput,
		&a.Acceleration, &a.SetAcceleration, &a.SetJerk, &a.SetTorque, &a.Torque, &a.SetTorqueChange, &a.AdditionalSetTorque}
}

// ParseAxisState decodes the state of an axis.
func ParseAxisState(b []byte) (AxisState, error) {
	if len(b) < axisStateKnown {
		return AxisState{}, malformed("state of an axis in %d bytes, want %d", len(b), axisStateKnown)
	}
	a := AxisState{Error: le.Uint32(b), Override: le.Uint32(b[56:]),
		Status: le.Uint32(b[104:]), Control: le.Uint32(b[108:]), Coupling: le.Uint32(b[112:]), ControlLoop: le.Uint32(b[116:])}
	for i, v := range a.floats() {
		*v = math.Float64frombits(le.Uint64(b[axisFloat(i):]))
	}
	return a, nil
}

// axisFloat returns where the i-th floating point number is: numbers of 4 bytes are before
// the first one, the seventh and the twelfth.
func axisFloat(i int) int {
	switch {
	case i < 6:
		return 8 + 8*i
	case i < 11:
		return 64 + 8*(i-6)
	}
	return 120 + 8*(i-11)
}

// Append appends the encoded state. What Beckhoff does not describe is zero.
func (a AxisState) Append(b []byte) []byte {
	var out [AxisStateLen]byte
	for at, v := range map[int]uint32{0: a.Error, 56: a.Override, 104: a.Status, 108: a.Control, 112: a.Coupling, 116: a.ControlLoop} {
		le.PutUint32(out[at:], v)
	}
	for i, v := range a.floats() {
		le.PutUint64(out[axisFloat(i):], math.Float64bits(*v))
	}
	return append(b, out[:]...)
}

// AxisInfo describes an axis.
type AxisInfo struct {
	ID    uint32
	Name  []byte // in the code page of the device
	Type  AxisType
	Cycle time.Duration
	Unit  []byte // of its positions, in the same code page
}

// AxisStatus says what an axis is ready for and does.
type AxisStatus struct {
	Ready            bool
	Referenced       bool // it knows where it is
	Protected        bool // it takes no commands, as when it follows another axis
	Rapid            bool
	InvalidIO        bool // the data of its encoder or drive are not valid
	Failed           bool // see ErrorCode
	MovingUp         bool // to larger values
	MovingDown       bool
	Standstill       bool // by its set values; the motor can still turn
	Referencing      bool
	InPositionWindow bool
	AtTarget         bool
	ConstantVelocity bool
	ModePending      bool // a mode was asked for and is not there yet
	Busy             bool // it has a command

	ErrorCode  uint32
	Motion     AxisMotion
	Mode       uint32 // the numbers of these three are not documented
	Homing     uint32
	Coupling   uint32
	Monitoring uint32 // a bit for each check that is on: see [MonitorPositionRange]
}

// Bits of [AxisStatus].Monitoring.
const (
	MonitorPositionRange  uint32 = 1 << 0
	MonitorTargetWindow   uint32 = 1 << 1
	MonitorLoopDistance   uint32 = 1 << 2
	MonitorMotion         uint32 = 1 << 3
	MonitorPEHTime        uint32 = 1 << 4
	MonitorBacklash       uint32 = 1 << 5
	MonitorDelayedError   uint32 = 1 << 6
	MonitorModulo         uint32 = 1 << 7
	MonitorPositionLag    uint32 = 1 << 16
	MonitorVelocityLag    uint32 = 1 << 17
	MonitorEndPositionMin uint32 = 1 << 18
	MonitorEndPositionMax uint32 = 1 << 19
	MonitorCorrection     uint32 = 1 << 20
)

// AxisStatusField is a part of [AxisStatus] at an index offset of its own.
type AxisStatusField struct {
	Offset uint32 // in [GroupNCAxisCyclic]
	flag   func(*AxisStatus) *bool
	number func(*AxisStatus) *uint32
}

// Len returns how many bytes the field has.
func (f AxisStatusField) Len() int {
	if f.flag != nil {
		return 2
	}
	return 4
}

// Set decodes the field from b into s.
func (f AxisStatusField) Set(s *AxisStatus, b []byte) error {
	switch {
	case len(b) != f.Len():
		return malformed("status %#x of an axis in %d bytes, want %d", f.Offset, len(b), f.Len())
	case f.flag != nil:
		*f.flag(s) = le.Uint16(b) != 0
	default:
		*f.number(s) = le.Uint32(b)
	}
	return nil
}

// Append appends the encoded field of s.
func (f AxisStatusField) Append(b []byte, s AxisStatus) []byte {
	if f.flag == nil {
		return le.AppendUint32(b, *f.number(&s))
	}
	if *f.flag(&s) {
		return le.AppendUint16(b, 1)
	}
	return le.AppendUint16(b, 0)
}

// AxisStatusFields returns every field of [AxisStatus].
func AxisStatusFields() []AxisStatusField {
	flag := func(offset uint32, f func(*AxisStatus) *bool) AxisStatusField { return AxisStatusField{offset, f, nil} }
	number := func(offset uint32, f func(*AxisStatus) *uint32) AxisStatusField {
		return AxisStatusField{offset, nil, f}
	}
	return []AxisStatusField{
		flag(0x82, func(s *AxisStatus) *bool { return &s.Ready }),
		flag(0x83, func(s *AxisStatus) *bool { return &s.Referenced }),
		flag(0x84, func(s *AxisStatus) *bool { return &s.Protected }),
		flag(0x85, func(s *AxisStatus) *bool { return &s.Rapid }),
		flag(0x88, func(s *AxisStatus) *bool { return &s.InvalidIO }),
		flag(0x89, func(s *AxisStatus) *bool { return &s.Failed }),
		flag(0x8A, func(s *AxisStatus) *bool { return &s.MovingUp }),
		flag(0x8B, func(s *AxisStatus) *bool { return &s.MovingDown }),
		flag(0x8C, func(s *AxisStatus) *bool { return &s.Standstill }),
		flag(0x8D, func(s *AxisStatus) *bool { return &s.Referencing }),
		flag(0x8E, func(s *AxisStatus) *bool { return &s.InPositionWindow }),
		flag(0x8F, func(s *AxisStatus) *bool { return &s.AtTarget }),
		flag(0x90, func(s *AxisStatus) *bool { return &s.ConstantVelocity }),
		flag(0x9A, func(s *AxisStatus) *bool { return &s.ModePending }),
		flag(0x9B, func(s *AxisStatus) *bool { return &s.Busy }),
		number(0xB1, func(s *AxisStatus) *uint32 { return &s.ErrorCode }),
		number(0xB2, func(s *AxisStatus) *uint32 { return (*uint32)(&s.Motion) }),
		number(0xB3, func(s *AxisStatus) *uint32 { return &s.Mode }),
		number(0xB4, func(s *AxisStatus) *uint32 { return &s.Homing }),
		number(0xB5, func(s *AxisStatus) *uint32 { return &s.Coupling }),
		number(0xB9, func(s *AxisStatus) *uint32 { return &s.Monitoring }),
	}
}
