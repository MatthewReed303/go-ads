// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"encoding/binary"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// serviceCall is a request of a client for a service of the system.
type serviceCall struct {
	port    uint16
	command uint16
	request []byte // index group, index offset, the length to read, and for ReadWrite that of the data and the data
	answer  []byte
	want    any
	do      func(ctx context.Context) (any, error)
	short   bool // an answer without data is no error
}

func readRequest(group, offset, length uint32) []byte {
	b := binary.LittleEndian.AppendUint32(nil, group)
	return binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(b, offset), length)
}

func readWriteRequest(group, offset, length uint32, data ...byte) []byte {
	return append(binary.LittleEndian.AppendUint32(readRequest(group, offset, length), uint32(len(data))), data...)
}

// check runs every call three times: with its answer, with the refusal of the device, and
// with an answer without data.
func (s serviceCall) check(t *testing.T, d *device) {
	t.Helper()
	exchange := func(answer []byte) (any, error) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			h, data := d.next()
			if h.Target.Port != s.port || h.Command != s.command || !reflect.DeepEqual(data, s.request) {
				t.Errorf("port %d, command %d, % x, want port %d, command %d, % x", h.Target.Port, h.Command, data, s.port, s.command, s.request)
			}
			d.send(answerTo(h), answer)
		}()
		v, err := s.do(t.Context())
		<-done
		return v, err
	}
	if v, err := exchange(counted(s.answer...)); err != nil || !reflect.DeepEqual(v, s.want) {
		t.Errorf("%+v, %v, want %+v", v, err, s.want)
	}
	if _, err := exchange(refusal); !errors.Is(err, adscodec.CodeInvalidIndexGroup) {
		t.Errorf("a refusal: %v", err)
	}
	if _, err := exchange(counted()); !s.short && !errors.Is(err, adscodec.ErrMalformed) {
		t.Errorf("an answer without data: %v", err)
	}
}

func asAny[T any](f func(context.Context) (T, error)) func(context.Context) (any, error) {
	return func(ctx context.Context) (any, error) { return f(ctx) }
}

func TestServicesOfTheSystem(t *testing.T) {
	id := ams.NetID{5, 1, 2, 3, 1, 1}
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		rt, task, router, lic := c.Realtime(id), c.Task(ams.Addr{NetID: id, Port: 301}), c.RouterService(id), c.Licenses(id)
		settings := adscodec.ProcessorSettings{Shared: 1, Isolated: 3, Affinity: 0xE, Realtime: 3}
		late := adscodec.Latency{Current: 1, Maximum: 9, Limit: 100}
		counters := adscodec.TaskCounters{Cycles: 1, CPU: 2, Total: 3}
		status := adscodec.RouterStatus{Memory: 32 << 20, Available: 1, Ports: 2}
		ports := []adscodec.RouterPort{{Port: 1, Name: []byte("Router")}, {Port: 851, Name: []byte("PLC")}}
		guid := adscodec.GUID{1, 2, 3}
		four := []byte{42, 0, 0, 0}
		const r, rw = adscodec.CmdRead, adscodec.CmdReadWrite
		type found struct {
			all []adscodec.PCIDevice
			n   uint32
		}
		cx := adscodec.PCIDevice{Bus: 1}
		for name, s := range map[string]serviceCall{
			// The first and the third as they were recorded.
			"load":     {200, r, readRequest(1, 6, 4), four, uint32(42), asAny(rt.Load), false},
			"limit":    {200, r, readRequest(1, 7, 4), four, uint32(42), asAny(rt.LoadLimit), false},
			"counters": {301, r, readRequest(0xF200, 0, 16), counters.Append(nil), counters, asAny(task.Counters), false},
			"exceeded": {301, r, readRequest(0xF200, 0x100, 4), four, uint32(42), asAny(task.Exceeded), false},
			"settings": {200, r, readRequest(1, 0xD, 32), settings.Append(nil), settings, asAny(rt.Settings), false},
			"latency":  {200, rw, readWriteRequest(1, 2, 12, 3, 0, 0, 0), late.Append(nil), late, asAny(func(ctx context.Context) (adscodec.Latency, error) { return rt.Latency(ctx, 3) }), false},
			"status":   {1, r, readRequest(1, 1, 40), status.Append(nil), status, asAny(router.Status), false},
			"ports":    {1, r, readRequest(2, 1, 1<<16*48), ports[1].Append(ports[0].Append(nil)), ports, asAny(router.Ports), true},
			"PCI": {1, rw, readWriteRequest(5, 3, adscodec.PCIDevicesLen, 0xEC, 0x15, 0, 0x50, 0, 0, 0, 0), adscodec.AppendPCIDevices(nil, []adscodec.PCIDevice{cx}), found{[]adscodec.PCIDevice{cx}, 1}, func(ctx context.Context) (any, error) {
				all, n, err := router.SearchPCI(ctx, adscodec.PCIID{Vendor: 0x15EC, Device: 0x5000})
				return found{all, n}, err
			}, false},
			"system ID": {30, r, readRequest(0x01010004, 1, 16), guid[:], guid, asAny(lic.SystemID), false},
			"platform":  {30, r, readRequest(0x01010004, 2, 2), []byte{40, 0}, uint16(40), asAny(lic.Platform), false},
			"volume":    {30, r, readRequest(0x01010004, 5, 4), four, uint32(42), asAny(lic.Volume), false},
			"name":      {30, rw, readWriteRequest(0x0101000C, 0, 64, guid[:]...), []byte("TC3 PLC\x00\x00"), "TC3 PLC", asAny(func(ctx context.Context) (string, error) { return lic.Name(ctx, guid) }), true},
			"order":     {30, rw, readWriteRequest(0x0101000D, 0, 16, guid[:]...), []byte("TC1200"), "TC1200", asAny(func(ctx context.Context) (string, error) { return lic.OrderNumber(ctx, guid) }), true},
			"none":      {30, r, readRequest(0x01010006, 0, 4), []byte{0, 0, 0, 0}, []adscodec.License(nil), asAny(lic.List), false},
		} {
			t.Log(name)
			s.check(t, d)
		}
	})
}

func TestLicenses(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		l, ctx := c.Licenses(ams.NetID{5, 1, 2, 3, 1, 1}), t.Context()
		a := adscodec.License{ID: adscodec.GUID{1}, Status: adscodec.LicenseTrial, Expires: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
		d.answers(t, counted(2, 0, 0, 0), counted(adscodec.License{}.Append(a.Append(nil))...))
		if got, err := l.List(ctx); err != nil || !reflect.DeepEqual(got, []adscodec.License{a, {}}) {
			t.Errorf("%+v, %v", got, err)
		}
		d.answers(t, counted(0xFF, 0xFF, 0xFF, 0xFF))
		if _, err := l.List(ctx); !errors.Is(err, ErrLimit) {
			t.Errorf("a number that no device has: %v", err)
		}
	})
}

func TestLoadOf(t *testing.T) {
	before, after := adscodec.TaskCounters{Cycles: 1<<32 - 50, CPU: 100, Total: 1<<32 - 1}, adscodec.TaskCounters{Cycles: 50, CPU: 100_100, Total: 199_999}
	want := TaskLoad{Cycles: 100, CPU: 100 * time.Microsecond, Total: 200 * time.Microsecond, Load: 0.1}
	if got := LoadOf(before, after, time.Millisecond); got != want {
		t.Errorf("%+v", got)
	}
	if LoadOf(before, before, time.Millisecond) != (TaskLoad{}) || LoadOf(before, after, 0) != (TaskLoad{}) {
		t.Error("nothing to divide by")
	}
}
