// SPDX-License-Identifier: MIT

package adscodec_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
)

// numbered returns bytes that say where they are, from first on.
func numbered(first byte, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = first + byte(i)
	}
	return b
}

// What Beckhoff's .NET package 8.0.123 made of the same bytes, in
// RouterStatusInfo, RouterStatusInfo64 and AmsRegisterPortMarshaller. This is an
// independent decoder; no device was asked.
func TestRouterLikeNet(t *testing.T) {
	short, err := adscodec.ParseRouterStatus(numbered(0, adscodec.RouterStatusLen))
	if want := (adscodec.RouterStatus{0x03020100, 0x07060504, 0x0b0a0908, 0x0f0e0d0c, 0x13121110, true, 0x1b1a1918, 0x1f1e1d1c}); err != nil || short != want {
		t.Errorf("short status %+v, %v", short, err)
	}
	long, err := adscodec.ParseRouterStatus(numbered(0, adscodec.RouterStatus64Len))
	if want := (adscodec.RouterStatus{0x0706050403020100, 0x0f0e0d0c0b0a0908, 0x13121110, 0x17161514, 0x1b1a1918, true, 0x23222120, 0x27262524}); err != nil || long != want {
		t.Errorf("long status %+v, %v", long, err)
	}
	ports, err := adscodec.ParseRouterPorts(numbered(1, adscodec.RouterPortLen))
	if want := []adscodec.RouterPort{{true, 0x0605, 0x0807, 0x0c0b0a09, 0x100f0e0d, numbered(0x11, 32)}}; err != nil || !reflect.DeepEqual(ports, want) {
		t.Errorf("ports %+v, %v", ports, err)
	}
}

// From a recording of a device: two readings of a task of 1 ms, 209 ms apart.
func TestTaskCountersRecorded(t *testing.T) {
	first := []byte{0x6c, 0xc0, 0, 0, 0x05, 0x27, 0x4b, 0, 0x53, 0xb4, 0x54, 0, 0, 0, 0, 0}
	second := []byte{0x41, 0xc1, 0, 0, 0xeb, 0x7c, 0x4b, 0, 0xd6, 0x11, 0x55, 0, 0, 0, 0, 0}
	a, err := adscodec.ParseTaskCounters(first)
	if err != nil || !bytes.Equal(a.Append(nil), first) {
		t.Fatalf("%+v, %v", a, err)
	}
	b, err := adscodec.ParseTaskCounters(second)
	if err != nil {
		t.Fatal(err)
	}
	if cycles, cpu, total := b.Since(a); cycles != 213 || cpu != 2199*time.Microsecond || total != 2393900*time.Nanosecond {
		t.Errorf("%d cycles, %v, %v", cycles, cpu, total)
	}
	over := adscodec.TaskCounters{Cycles: 4, CPU: 1, Total: 9}
	if cycles, cpu, total := over.Since(adscodec.TaskCounters{Cycles: 1<<32 - 6, CPU: 1<<32 - 1, Total: 1<<32 - 1}); cycles != 10 || cpu != 200*time.Nanosecond || total != time.Microsecond {
		t.Errorf("counters that started again: %d, %v, %v", cycles, cpu, total)
	}
}

func TestSystemServicesRoundTrip(t *testing.T) {
	when := time.Date(2026, 12, 27, 21, 0, 0, 100, time.UTC)

	set := adscodec.ProcessorSettings{Shared: 2, Isolated: 2, Affinity: 0b1010 | 1<<63, Realtime: 3, Type: 5, Family: 6, Clock: 2400}
	if got, err := adscodec.ParseProcessorSettings(set.Append(nil)); err != nil || got != set || len(set.Append(nil)) != adscodec.ProcessorSettingsLen {
		t.Errorf("settings %+v, %v", got, err)
	}
	if got := set.Processors(); !reflect.DeepEqual(got, []uint32{1, 3, 63}) {
		t.Errorf("processors %v", got)
	}
	late := adscodec.Latency{Current: 1, Maximum: 2, Limit: 3}
	if got, err := adscodec.ParseLatency(late.Append(nil)); err != nil || got != late || len(late.Append(nil)) != adscodec.LatencyLen {
		t.Errorf("latency %+v, %v", got, err)
	}
	for _, s := range []adscodec.RouterStatus{{Memory: 1 << 33, Available: 5, Ports: 1, Drivers: 2, Transports: 3, MailboxSize: 4, MailboxUsed: 5}, {Debugging: true}} {
		if got, err := adscodec.ParseRouterStatus(s.Append(nil)); err != nil || got != s {
			t.Errorf("status %+v, %v", got, err)
		}
	}
	port := adscodec.RouterPort{Port: 851, Queue: 7, Type: 3, Attributes: adscodec.PortADS | adscodec.PortServer, Name: []byte("PLC")}
	if got, err := adscodec.ParseRouterPorts(port.Append(port.Append(nil))); err != nil || !reflect.DeepEqual(got, []adscodec.RouterPort{port, port}) {
		t.Errorf("ports %+v, %v", got, err)
	}
	id := adscodec.PCIID{Vendor: 0x15ec, Device: 0x5000, SubVendor: 3, SubSystem: 4}
	if got, err := adscodec.ParsePCIID(id.Append(nil)); err != nil || got != id {
		t.Errorf("PCI ID %+v, %v", got, err)
	}
	dev := adscodec.PCIDevice{Addresses: [6]uint32{1, 2, 3, 4, 5, 6}, Sizes: [6]uint32{7, 8, 9, 10, 11, 12}, Bus: 13, Slot: 14, Interrupt: 15, ViaPorts: 16}
	if got, found, err := adscodec.ParsePCIDevices(adscodec.AppendPCIDevices(nil, []adscodec.PCIDevice{dev, dev})); err != nil || found != 2 || !reflect.DeepEqual(got, []adscodec.PCIDevice{dev, dev}) {
		t.Errorf("PCI devices %+v, %d, %v", got, found, err)
	}
	if dev.Address() != 2<<32|1 {
		t.Errorf("address %#x", dev.Address())
	}
	lic := adscodec.License{ID: adscodec.GUID(numbered(1, 16)), Expires: when, Instances: 1, Used: 2, Status: adscodec.LicenseTrial, Volume: 9}
	if got, err := adscodec.ParseLicenses(lic.Append(adscodec.License{}.Append(nil))); err != nil || !reflect.DeepEqual(got, []adscodec.License{{}, lic}) {
		t.Errorf("licences %+v, %v", got, err)
	}
	if !lic.Status.Valid() || adscodec.LicenseStatus(0x725).Valid() {
		t.Error("which licences are valid")
	}
	entry := adscodec.LogEntry{Time: when, Kind: adscodec.LogError | 1<<20, Port: 851, Sender: []byte("PlcTask"), Text: []byte("too hot")}
	raw, err := entry.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := adscodec.ParseLogEntry(append(bytes.Clone(raw), 1, 2, 3)); err != nil || !reflect.DeepEqual(got, entry) {
		t.Errorf("log entry %+v, %v", got, err)
	}
	// The length does not count the zero byte. It is not used: some are wrong, and a sample can be cut.
	if n := binary.LittleEndian.Uint32(raw[32:]); n != 7 || len(raw) != 36+7+1 {
		t.Errorf("length %d in % x", n, raw)
	}
	for _, n := range []uint32{0, 3, math.MaxUint32} {
		binary.LittleEndian.PutUint32(raw[32:], n)
		for _, b := range [][]byte{raw, raw[:len(raw)-1]} {
			if got, err := adscodec.ParseLogEntry(b); err != nil || string(got.Text) != "too hot" {
				t.Errorf("length %d: %+v, %v", n, got, err)
			}
		}
	}
}

// More devices than fit in an answer: the number is that of all.
func TestManyPCIDevices(t *testing.T) {
	b := adscodec.AppendPCIDevices(nil, make([]adscodec.PCIDevice, adscodec.MaxPCIDevices+1))
	if all, found, err := adscodec.ParsePCIDevices(b); err != nil || len(b) != adscodec.PCIDevicesLen || len(all) != adscodec.MaxPCIDevices || found != adscodec.MaxPCIDevices+1 {
		t.Errorf("%d bytes, %d of %d, %v", len(b), len(all), found, err)
	}
	// A number that no answer could hold takes no memory.
	if all, found, err := adscodec.ParsePCIDevices([]byte{0xFF, 0xFF, 0xFF, 0xFF}); err != nil || len(all) != 0 || found != 1<<32-1 {
		t.Errorf("%d of %d, %v", len(all), found, err)
	}
}

func TestLogLine(t *testing.T) {
	line := adscodec.LogLine{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Kind: adscodec.LogHint, Sender: "go-ads", Text: "50 %d"}
	b, err := line.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	got, format, argument, err := adscodec.ParseLogLine(b)
	line.Text = ""
	if err != nil || got != line || string(format) != "%s" || string(argument) != "50 %d" {
		t.Errorf("%+v, %q, %q, %v", got, format, argument, err)
	}
	// Where tcads-rs has the fields.
	if n := binary.LittleEndian.Uint32(b); int(n) != len(b)-4 || binary.LittleEndian.Uint32(b[24:]) != 9 || string(b[32:38]) != "go-ads" || string(b[52:]) != "%s\x0050 %d\x00" {
		t.Errorf("% x", b)
	}
	if b, err := (adscodec.LogLine{Kind: adscodec.LogUTF8, Text: "é"}).Append(nil); err != nil || !bytes.Contains(b, []byte("é")) {
		t.Errorf("UTF-8: %v", err)
	}
	for name, l := range map[string]adscodec.LogLine{
		"long sender": {Sender: strings.Repeat("x", 20)}, "sender with a zero byte": {Sender: "a\x00"}, "sender not ASCII": {Sender: "é"},
		"long text": {Text: strings.Repeat("x", adscodec.MaxLogText+1)}, "text with a zero byte": {Kind: adscodec.LogUTF8, Text: "a\x00b"}, "text not ASCII": {Text: "é"},
	} {
		if _, err := l.Append(nil); !errors.Is(err, adscodec.ErrValue) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSystemServicesMalformed(t *testing.T) {
	line, err := adscodec.LogLine{Text: "x"}.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	change := func(at int, v byte) []byte {
		b := bytes.Clone(line)
		b[at] = v
		return b
	}
	for name, err := range map[string]error{
		"settings":          second(adscodec.ParseProcessorSettings(make([]byte, 31))),
		"latency":           second(adscodec.ParseLatency(make([]byte, 11))),
		"counters":          second(adscodec.ParseTaskCounters(make([]byte, 11))),
		"short status":      second(adscodec.ParseRouterStatus(make([]byte, 31))),
		"status in between": second(adscodec.ParseRouterStatus(make([]byte, 33))),
		"ports":             second(adscodec.ParseRouterPorts(make([]byte, 49))),
		"PCI ID":            second(adscodec.ParsePCIID(make([]byte, 7))),
		"licences":          second(adscodec.ParseLicenses(make([]byte, 47))),
		"short entry":       second(adscodec.ParseLogEntry(make([]byte, 35))),
	} {
		if !errors.Is(err, adscodec.ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := adscodec.ParsePCIDevices(make([]byte, 3)); !errors.Is(err, adscodec.ErrMalformed) {
		t.Errorf("PCI devices: %v", err)
	}
	for name, b := range map[string][]byte{"short": line[:51], "length": change(0, 1), "stamps": change(4, 1), "texts": change(24, 1), "no end": change(len(line)-1, 1), "three texts": change(52, 0)} {
		if _, _, _, err := adscodec.ParseLogLine(b); !errors.Is(err, adscodec.ErrMalformed) {
			t.Errorf("log line, %s: %v", name, err)
		}
	}
}

func second[T any](_ T, err error) error { return err }
