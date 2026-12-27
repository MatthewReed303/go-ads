// SPDX-License-Identifier: MIT

package adscodec

import (
	"math/bits"
	"time"
)

// PortRealtime is the AMS port of the real-time system. A task has one of its own.
const PortRealtime uint16 = 200

// Index group and offsets of the real-time system (AMS port [PortRealtime]).
// The settings and the latency are in the source of AdsLib. The load and its
// limit are known from other open source projects, and the load from recordings.
const (
	GroupRealtime uint32 = 1

	OffsetRealtimeLatency      uint32 = 0x2 // ReadWrite, data: the number of a processor; answer: a [Latency]
	OffsetRealtimeLoad         uint32 = 0x6 // Read: percent, 4 bytes
	OffsetRealtimeLoadLimit    uint32 = 0x7 // Read: percent, 4 bytes
	OffsetRealtimeLatencyReset uint32 = 0xB // ReadWrite, as the latency, which it starts anew
	OffsetRealtimeSettings     uint32 = 0xD // Read: a [ProcessorSettings]
)

// Index group and offsets of a task, at the AMS port of the task. Beckhoff does
// not publish them; two open source projects have them, and recordings.
const (
	GroupTask uint32 = 0xF200

	OffsetTaskCounters uint32 = 0     // Read: a [TaskCounters]
	OffsetTaskExceeded uint32 = 0x100 // Read: 4 bytes; a write of 4 zero bytes resets it
)

// ProcessorSettingsLen is the length of an encoded [ProcessorSettings].
const ProcessorSettingsLen = 32

// ProcessorSettings is how the processor cores are divided between the operating
// system and TwinCAT.
type ProcessorSettings struct {
	Shared   uint32 // cores that the operating system uses too
	Isolated uint32 // cores for TwinCAT only
	Affinity uint64 // a bit for each core that the real-time system uses
	Realtime uint32 // cores that the real-time system uses
	Type     uint32
	Family   uint32
	Clock    uint32 // no source says in which unit; MHz in what AdsLib shows
}

// ParseProcessorSettings decodes the settings.
func ParseProcessorSettings(b []byte) (ProcessorSettings, error) {
	if len(b) < ProcessorSettingsLen {
		return ProcessorSettings{}, malformed("processor settings of %d bytes, want %d", len(b), ProcessorSettingsLen)
	}
	return ProcessorSettings{
		Shared: le.Uint32(b), Isolated: le.Uint32(b[4:]), Affinity: le.Uint64(b[8:]), Realtime: le.Uint32(b[16:]),
		Type: le.Uint32(b[20:]), Family: le.Uint32(b[24:]), Clock: le.Uint32(b[28:]),
	}, nil
}

// Append appends the encoded settings.
func (p ProcessorSettings) Append(b []byte) []byte {
	b = le.AppendUint32(b, p.Shared)
	b = le.AppendUint32(b, p.Isolated)
	b = le.AppendUint64(b, p.Affinity)
	b = le.AppendUint32(b, p.Realtime)
	b = le.AppendUint32(b, p.Type)
	b = le.AppendUint32(b, p.Family)
	return le.AppendUint32(b, p.Clock)
}

// Processors returns the numbers of the cores in Affinity, in order.
func (p ProcessorSettings) Processors() []uint32 {
	var all []uint32
	for m := p.Affinity; m != 0; m &= m - 1 {
		all = append(all, uint32(bits.TrailingZeros64(m)))
	}
	return all
}

// LatencyLen is the length of an encoded [Latency].
const LatencyLen = 12

// Latency is how late the real-time system started on a processor core. No
// source gives the unit; TwinCAT shows microseconds.
type Latency struct {
	Current uint32
	Maximum uint32 // since the last reset
	Limit   uint32
}

// ParseLatency decodes a latency.
func ParseLatency(b []byte) (Latency, error) {
	if len(b) < LatencyLen {
		return Latency{}, malformed("latency of %d bytes, want %d", len(b), LatencyLen)
	}
	return Latency{le.Uint32(b), le.Uint32(b[4:]), le.Uint32(b[8:])}, nil
}

// Append appends the encoded latency.
func (l Latency) Append(b []byte) []byte {
	return le.AppendUint32(le.AppendUint32(le.AppendUint32(b, l.Current), l.Maximum), l.Limit)
}

// TaskCountersLen is the length of encoded [TaskCounters]. The last 4 bytes are
// not known, and were 0 in every recording.
const TaskCountersLen = 16

const taskCountersKnown = 12

// taskTick is the unit of the times of a task.
const taskTick = 100 * time.Nanosecond

// TaskCounters are what a task counts since it started. Each of them starts again
// at 0 after its largest value; see [TaskCounters.Since].
type TaskCounters struct {
	Cycles uint32
	CPU    uint32 // time that the task computed, in 100 ns
	Total  uint32 // time from the start to the end of each cycle, in 100 ns
}

// ParseTaskCounters decodes the counters of a task.
func ParseTaskCounters(b []byte) (TaskCounters, error) {
	if len(b) < taskCountersKnown {
		return TaskCounters{}, malformed("task counters of %d bytes, want %d", len(b), TaskCountersLen)
	}
	return TaskCounters{le.Uint32(b), le.Uint32(b[4:]), le.Uint32(b[8:])}, nil
}

// Append appends the encoded counters.
func (c TaskCounters) Append(b []byte) []byte {
	return append(le.AppendUint32(le.AppendUint32(le.AppendUint32(b, c.Cycles), c.CPU), c.Total), 0, 0, 0, 0)
}

// Since returns what was counted after an earlier reading: the cycles, and the
// two times. It is right as long as less than 2^32 was counted in between, also
// when a counter started again: for the times that is 7 minutes of work. Longer
// intervals give too little, and nothing shows it.
func (c TaskCounters) Since(before TaskCounters) (cycles uint32, cpu, total time.Duration) {
	return c.Cycles - before.Cycles, time.Duration(c.CPU-before.CPU) * taskTick, time.Duration(c.Total-before.Total) * taskTick
}
