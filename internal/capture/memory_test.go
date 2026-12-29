// SPDX-License-Identifier: MIT

package capture_test

import (
	"bytes"
	"runtime"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/internal/capture"
	"github.com/otfabric/go-ads/internal/measure"
)

// readBase and readFactor bound what reading a file allocates in all, with the pairing
// of its requests and answers: readBase and readFactor times the bytes of the file. The
// files here have the most messages, packets and segments for their bytes, in each of
// the three formats.
const (
	readBase   = 4 << 20
	readFactor = 24
	// What is in use at one time: readBase and peakFactor times the bytes of the file.
	peakFactor = 16
	// Its work: a step for each stepBytes bytes of the file at most, and 16. A step is
	// a packet, a segment, a message or a part of one: see capture.Steps.
	stepBytes = 8
)

func TestReadTakesMemoryOfTheFile(t *testing.T) {
	const size = 3 << 20
	request := func(invoke uint32, response bool) string { // of 32 bytes: no data
		flags := byte(4)
		if response {
			flags = 5
		}
		b := append([]byte{0, 0, 32, 0, 0, 0}, "device\x53\x03client\x01\x80\x04\x00"...)
		if response {
			b = append([]byte{0, 0, 32, 0, 0, 0}, "client\x01\x80device\x53\x03\x04\x00"...)
		}
		b = append(b, flags, 0, 0, 0, 0, 0, 0, 0, 0, 0)
		return string(le.AppendUint32(b, invoke))
	}
	sample := func(handle uint32) string { // one sample without data for a handle
		data := le.AppendUint32(le.AppendUint32(nil, 4+8+4+8), 1)
		data = le.AppendUint32(le.AppendUint64(data, 0), 1)
		data = le.AppendUint32(le.AppendUint32(data, handle), 0)
		b := le.AppendUint32([]byte{0, 0}, uint32(32+len(data)))
		b = append(b, "client\x01\x80device\x53\x03\x08\x00\x04\x00"...)
		b = le.AppendUint32(b, uint32(len(data)))
		return string(append(append(b, 0, 0, 0, 0, 0, 0, 0, 0), data...))
	}
	stream := func(mixed bool) string {
		var b strings.Builder
		for i := uint32(0); b.Len() < size; i++ {
			b.WriteString(request(i, false))
			if mixed {
				b.WriteString(sample(i))
			}
		}
		return b.String()
	}
	segments := func(s string, each int) (all [][]byte) {
		for seq := 0; seq < len(s); seq += each {
			all = append(all, up(uint32(1+seq), 0, s[seq:min(seq+each, len(s))]))
		}
		return all
	}
	var clients, answered, inner [][]byte
	for i := uint32(0); 100*len(clients) < size; i++ {
		clients = append(clients, ip(6, 1, 2, tcp(uint16(1024+i%60000), capture.PortTCP, 1+i/60000*38, 0, request(i, false))))
		answered = append(answered, up(1+38*i, 0, request(i, false)), down(1+38*i, 0, request(i, true)))
		inner = append(inner, inside(4, 4, ""))
	}
	var blocks, other []byte
	for i, p := range segments(stream(false), 38) {
		blocks = append(blocks, enhanced(le, 0, uint64(i), p)...)
		other = append(other, enhanced(be, 0, uint64(i), p)...)
	}
	for name, file := range map[string][]byte{
		"pcap, a request in each packet":                file(segments(stream(false), 38)...),
		"pcap, a byte in each packet":                   file(segments(stream(false)[:size/40], 1)...),
		"pcap, long packets of requests":                file(segments(stream(false), 1400)...),
		"pcap, long packets of requests and samples":    file(segments(stream(true), 1400)...),
		"pcap, each request of another connection":      file(clients...),
		"pcap, each request with its answer":            file(answered...),
		"pcapng, a request in each packet":              append(append(section(le), iface(le, 1)...), blocks...),
		"pcapng in the other byte order":                append(append(section(be), iface(be, 1)...), other...),
		"the ADS Monitor, a request in each packet":     monitored(0, inner...),
		"the ADS Monitor, a request that is cut in two": monitored(0, inner[0][:20]),
	} {
		var f *capture.File
		var all []capture.Exchange
		var err error
		steps := capture.Steps()
		got := measure.Of(func() any {
			if f, err = capture.Read(bytes.NewReader(file)); err == nil {
				all, _ = f.Exchanges()
			}
			return []any{f, all}
		})
		steps = capture.Steps() - steps
		if err != nil {
			t.Fatal(name, err)
		}
		bound, atOnce, work := readBase+readFactor*len(file), readBase+peakFactor*len(file), int64(len(file))/stepBytes+16
		t.Logf("%s: a file of %d bytes, %d packets, %d messages, %d exchanges: %d bytes allocated (%.1f times the file, %d %% of the bound), %d in use at one time (%.1f times, %d %%, %d looks), %d kept (%.1f times), %d steps of %d (%d %%), in %v",
			name, len(file), f.Packets, len(f.Messages), len(all), got.Allocated, float64(got.Allocated)/float64(len(file)), 100*int64(got.Allocated)/int64(bound),
			got.Peak, float64(got.Peak)/float64(len(file)), 100*int64(got.Peak)/int64(atOnce), got.Samples, got.Kept, float64(got.Kept)/float64(len(file)), steps, work, 100*steps/work, got.Time)
		if got.Allocated > bound || got.Peak > atOnce || steps > work {
			t.Errorf("%s: %d bytes allocated, %d in use at one time and %d steps for a file of %d, and the bounds are %d, %d and %d", name, got.Allocated, got.Peak, steps, len(file), bound, atOnce, work)
		}
		if len(file) > size/2 && len(f.Messages) < 1000 && !strings.Contains(name, "a byte") {
			t.Errorf("%s: only %d messages", name, len(f.Messages))
		}
		runtime.KeepAlive(file)
	}
}

// The figures of LIMITATIONS.md for a file of MaxFile bytes are those of the bounds here.
func TestWorstCaseIsWhatTheDocumentSays(t *testing.T) {
	const file int64 = capture.MaxFile
	measure.Figures(t, "../../LIMITATIONS.md", map[string]string{
		"allocated in all":   measure.GiB(readBase + readFactor*file),
		"in use at one time": measure.GiB(readBase + peakFactor*file),
		"steps":              measure.Count(file/stepBytes+16) + " steps",
	})
}
