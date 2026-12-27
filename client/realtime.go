// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// readAs reads and decodes an answer.
func readAs[T any](ctx context.Context, d *Device, op string, group, offset uint32, length int, parse func([]byte) (T, error)) (T, error) {
	var none T
	b, err := d.Read(ctx, group, offset, length)
	if err != nil {
		return none, fmt.Errorf("%s: %w", op, err)
	}
	v, err := parse(b)
	if err != nil {
		return none, d.invalid(op, err)
	}
	return v, nil
}

func parseUint32(b []byte) (uint32, error) {
	if len(b) < 4 {
		return 0, fmt.Errorf("%w: a number of %d bytes, want 4", adscodec.ErrMalformed, len(b))
	}
	return binary.LittleEndian.Uint32(b), nil
}

// Realtime is the real-time system of a TwinCAT device, on AMS port
// [adscodec.PortRealtime]. This is experimental: Beckhoff does not publish the
// requests. They come from the source of other implementations, and only the
// load was seen in a recording of a device.
type Realtime struct{ d *Device }

// Realtime returns the real-time system of the device with a NetID. It sends
// nothing.
func (c *Client) Realtime(id ams.NetID) *Realtime {
	return &Realtime{c.Device(ams.Addr{NetID: id, Port: adscodec.PortRealtime})}
}

// Load reads how much of the processor the real-time system uses, in percent.
func (r *Realtime) Load(ctx context.Context) (uint32, error) {
	return readAs(ctx, r.d, "real-time load", adscodec.GroupRealtime, adscodec.OffsetRealtimeLoad, 4, parseUint32)
}

// LoadLimit reads how much of the processor the real-time system may use, in
// percent.
func (r *Realtime) LoadLimit(ctx context.Context) (uint32, error) {
	return readAs(ctx, r.d, "real-time load limit", adscodec.GroupRealtime, adscodec.OffsetRealtimeLoadLimit, 4, parseUint32)
}

// Settings reads how the processor cores are divided.
func (r *Realtime) Settings(ctx context.Context) (adscodec.ProcessorSettings, error) {
	return readAs(ctx, r.d, "processor settings", adscodec.GroupRealtime, adscodec.OffsetRealtimeSettings, adscodec.ProcessorSettingsLen, adscodec.ParseProcessorSettings)
}

// Latency reads how late the real-time system starts on a processor core; see
// [adscodec.ProcessorSettings.Processors].
func (r *Realtime) Latency(ctx context.Context, processor uint32) (adscodec.Latency, error) {
	return r.latency(ctx, "real-time latency", adscodec.OffsetRealtimeLatency, processor)
}

// ResetLatency starts the maximum of [Realtime.Latency] anew, also for others who read
// it, and returns what the device answers.
func (r *Realtime) ResetLatency(ctx context.Context, processor uint32) (adscodec.Latency, error) {
	l, err := r.latency(ctx, "reset the real-time latency", adscodec.OffsetRealtimeLatencyReset, processor)
	return l, noAnswer(err)
}

func (r *Realtime) latency(ctx context.Context, op string, offset, processor uint32) (adscodec.Latency, error) {
	b, err := r.d.ReadWrite(ctx, adscodec.GroupRealtime, offset, adscodec.LatencyLen, binary.LittleEndian.AppendUint32(nil, processor))
	if err != nil {
		return adscodec.Latency{}, fmt.Errorf("%s: %w", op, err)
	}
	l, err := adscodec.ParseLatency(b)
	if err != nil {
		return adscodec.Latency{}, r.d.invalid(op, err)
	}
	return l, nil
}

// Task is a task of the real-time system. This is experimental: Beckhoff does
// not publish the requests. They were seen in a recording of a device, and in the
// source of other implementations.
type Task struct{ d *Device }

// Task returns the task with an AMS address. A task has a port of its own, which
// the TwinCAT project shows. It sends nothing.
func (c *Client) Task(addr ams.Addr) *Task { return &Task{c.Device(addr)} }

// Counters reads what the task counts.
func (t *Task) Counters(ctx context.Context) (adscodec.TaskCounters, error) {
	return readAs(ctx, t.d, "task counters", adscodec.GroupTask, adscodec.OffsetTaskCounters, adscodec.TaskCountersLen, adscodec.ParseTaskCounters)
}

// Exceeded reads how often the task took longer than its cycle time.
func (t *Task) Exceeded(ctx context.Context) (uint32, error) {
	return readAs(ctx, t.d, "exceeded cycles", adscodec.GroupTask, adscodec.OffsetTaskExceeded, 4, parseUint32)
}

// ResetExceeded sets the counter of [Task.Exceeded] to 0, also for others who read it.
// One other implementation, tc-otel, is all that is known about the request.
func (t *Task) ResetExceeded(ctx context.Context) error {
	return changing("reset the exceeded cycles", t.d.Write(ctx, adscodec.GroupTask, adscodec.OffsetTaskExceeded, make([]byte, 4)))
}

// TaskLoad is what a task did between two readings of its counters.
type TaskLoad struct {
	Cycles uint32
	CPU    time.Duration // per cycle, on average, that the task computed
	Total  time.Duration // per cycle, on average, from its start to its end
	Load   float64       // CPU as a share of the cycle time: 1 is all of it
}

// LoadOf returns the load of a task with a cycle time, which the task does not
// tell, from two readings of [Task.Counters]. They have to be less than 7 minutes
// of computing apart; see [adscodec.TaskCounters.Since]. Without a cycle in
// between, everything is 0.
func LoadOf(before, after adscodec.TaskCounters, cycle time.Duration) TaskLoad {
	n, cpu, total := after.Since(before)
	if n == 0 || cycle <= 0 {
		return TaskLoad{}
	}
	return TaskLoad{n, cpu / time.Duration(n), total / time.Duration(n), float64(cpu) / (float64(cycle) * float64(n))}
}
