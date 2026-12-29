// SPDX-License-Identifier: MIT

package capture_test

import (
	"bytes"
	"runtime"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/internal/capture"
)

// readBase and readFactor bound what reading a file allocates in all, with the pairing
// of its requests and answers: readBase and readFactor times the bytes of the file. The
// files here have the most messages, packets and segments for their bytes, in each of
// the three formats.
const (
	readBase   = 4 << 20
	readFactor = 24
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
		var before, after, later runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		f, err := capture.Read(bytes.NewReader(file))
		if err != nil {
			t.Fatal(name, err)
		}
		all, _ := f.Exchanges()
		runtime.ReadMemStats(&after)
		runtime.GC()
		runtime.ReadMemStats(&later)
		made, kept, bound := int(after.TotalAlloc-before.TotalAlloc), int(later.HeapAlloc)-int(before.HeapAlloc), readBase+readFactor*len(file)
		t.Logf("%s: a file of %d bytes, %d packets, %d messages, %d exchanges: %d bytes allocated (%.1f times the file, %d %% of the bound), %d kept (%.1f times)",
			name, len(file), f.Packets, len(f.Messages), len(all), made, float64(made)/float64(len(file)), 100*made/bound, kept, float64(kept)/float64(len(file)))
		if made > bound {
			t.Errorf("%s: %d bytes allocated for a file of %d, and the bound is %d", name, made, len(file), bound)
		}
		if len(file) > size/2 && len(f.Messages) < 1000 && !strings.Contains(name, "a byte") {
			t.Errorf("%s: only %d messages", name, len(f.Messages))
		}
		runtime.KeepAlive(f)
		runtime.KeepAlive(all)
	}
}
