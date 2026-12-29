// SPDX-License-Identifier: MIT

package capture

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/capture"
)

const captures = "../testdata/captures"

// The numbers of every recording are those of its manifest, which was compared with Wireshark.
func TestRecordings(t *testing.T) {
	m, err := capture.Load(captures)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range m.Captures {
		r, err := Open(filepath.Join(captures, c.File))
		if err != nil {
			t.Fatal(err)
		}
		failed, sums := 0, [4]int{}
		for i := range r.Exchanges {
			if r.Exchanges[i].Code != 0 {
				failed++
			}
		}
		for _, x := range r.Traffic() {
			sums[0] += x.Requests
			sums[1] += x.Answers
			sums[2] += x.Errors
			sums[3] += x.Times.Count + x.Times.Negative
		}
		q := r.Quality
		if q.Packets != c.Packets || q.Messages != c.Messages || r.Datagrams != c.Datagrams || q.Unanswered != c.Unanswered || q.Unrequested != c.Unrequested || failed != c.DeviceErrors || q.Malformed != 0 {
			t.Errorf("%s: %+v, %d datagrams, %d errors; want %+v", c.File, q, r.Datagrams, failed, c)
		}
		if n := len(r.Exchanges); sums != [4]int{n - q.Unrequested, n - q.Unanswered, failed, n - q.Unanswered - q.Unrequested} {
			t.Errorf("%s: sums %v of %d", c.File, sums, n)
		}
		if strings.Contains(c.File, "route-") == (len(r.Logins) == 0) {
			t.Errorf("%s: logins in %v", c.File, r.Logins)
		}
	}
}

// What the library of PLC4X read by handle has the names that it asked the handles with.
func TestNames(t *testing.T) {
	r, err := Open(captures + "/plc4x/plc4x_twincat3_iec-types.pcap")
	if err != nil {
		t.Fatal(err)
	}
	named := 0
	for _, e := range r.Exchanges {
		if e.Group == adscodec.GroupValueByHandle {
			if e.Name == "" || e.Operation() != "Read, value by handle" {
				t.Errorf("frame %d: %q %s", e.Frame, e.Name, e.Operation())
			}
			named++
		}
	}
	if named != 23 {
		t.Errorf("%d reads by handle", named)
	}
}

// The login of a route request is in the file, and in nothing that this package returns.
func TestLogins(t *testing.T) {
	name := captures + "/iti/unknown_cx1020_route-by-name.pcap"
	r, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	all, err := capture.Read(f)
	if err != nil {
		t.Fatal(err)
	}
	shown := fmt.Sprintf("%+v %+v", r, r.Traffic())
	for _, e := range r.Exchanges {
		shown += string(e.Request) + string(e.Answer)
	}
	checked := 0
	for _, m := range all.Messages {
		if !m.UDP || !slices.Contains(r.Logins, m.Frame) {
			continue
		}
		for _, text := range bytes.FieldsFunc(m.Data[12:], func(r rune) bool { return r < ' ' || r > '~' }) {
			if len(text) > 4 { // the user name, the password, the name of the route
				checked++
				if strings.Contains(shown, string(text)) {
					t.Errorf("%d bytes of the login are shown", len(text))
				}
			}
		}
	}
	if checked == 0 {
		t.Error("there was no login to look for")
	}
}

func TestOpen(t *testing.T) {
	if _, err := Open(t.TempDir() + "/none"); !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
	if _, err := Read(strings.NewReader("no recording")); !errors.Is(err, ErrFormat) {
		t.Error(err)
	}
	if r, err := Open(captures + "/plc4x/plc4x_twincat3_iec-types.pcap"); err != nil || !r.End.After(r.Start) {
		t.Error(r, err)
	}
}

var (
	plc = ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	pc  = ams.Addr{NetID: ams.NetID{192, 0, 2, 30, 1, 1}, Port: 33000}
)

// tape is a recording that a test makes.
type tape struct {
	f      capture.File
	invoke uint32
	now    time.Time
}

func (p *tape) add(h ams.Header, data []byte) {
	h.Length = uint32(len(data))
	b := binary.LittleEndian.AppendUint32([]byte{0, 0}, uint32(ams.HeaderLen+len(data)))
	if p.now.IsZero() {
		p.now = time.Unix(1_800_000_000, 0)
	}
	p.now = p.now.Add(time.Millisecond)
	p.f.Messages = append(p.f.Messages, capture.Message{Frame: len(p.f.Messages) + 1, Time: p.now, Data: append(h.Append(b), data...)})
}

func (p *tape) request(command uint16, data []byte) {
	p.invoke++
	p.add(ams.Header{Target: plc, Source: pc, Command: command, StateFlags: adscodec.FlagCommand, InvokeID: p.invoke}, data)
}

func (p *tape) answer(command uint16, data []byte) {
	p.add(ams.Header{Target: pc, Source: plc, Command: command, StateFlags: adscodec.FlagCommand | adscodec.FlagResponse, InvokeID: p.invoke}, data)
}

// readWrite has a request and its answer with these bytes.
func (p *tape) readWrite(group, offset uint32, data, answer []byte) {
	q, _ := adscodec.ReadWriteRequest{Group: group, Offset: offset, ReadLength: 100, Data: data}.Append(nil)
	p.request(adscodec.CmdReadWrite, q)
	counted, _ := adscodec.AppendCounted(adscodec.AppendResult(nil, 0), answer)
	p.answer(adscodec.CmdReadWrite, counted)
}

func (p *tape) sample(handle uint32) {
	b, _ := adscodec.AppendNotification(nil, []adscodec.Sample{{Handle: handle, Time: p.now, Data: []byte{1, 2}}})
	p.add(ams.Header{Target: pc, Source: plc, Command: adscodec.CmdNotification, StateFlags: adscodec.FlagCommand}, b)
}

func (p *tape) read(items int) *Recording { return newReader(&p.f, items).read() }

func ok(more ...byte) []byte { return append(adscodec.AppendResult(nil, 0), more...) }

func handleOf(n uint32) []byte { return adscodec.AppendHandle(nil, n) }

func TestHandles(t *testing.T) {
	p := &tape{}
	read := adscodec.ReadRequest{Group: adscodec.GroupValueByHandle, Offset: 7, Length: 2}.Append(nil)
	release, _ := adscodec.WriteRequest{Group: adscodec.GroupReleaseHandle, Data: handleOf(7)}.Append(nil)
	p.request(adscodec.CmdRead, read) // before the name is known
	p.readWrite(adscodec.GroupHandleByName, 0, []byte("Main.a\x00"), handleOf(7))
	p.request(adscodec.CmdRead, read)
	p.request(adscodec.CmdWrite, release)
	p.answer(adscodec.CmdWrite, ok())
	p.request(adscodec.CmdRead, read) // after the release
	// With room for it, a device gives the size and the type after the handle.
	p.readWrite(adscodec.GroupHandleByName, 0, []byte("Main.b\x00"), append(handleOf(7), 2, 0, 0, 0, 0, 0, 0, 0, 3, 0, 'I', 'N', 'T', 0))
	p.request(adscodec.CmdRead, read)
	names := []string{}
	r := p.read(10)
	for _, e := range r.Exchanges {
		names = append(names, e.Name)
	}
	if want := []string{"", "Main.a", "Main.a", "Main.a", "", "Main.b", "Main.b"}; !slices.Equal(names, want) {
		t.Errorf("%q", names)
	}
	if r.Quality.Unanswered != 4 || r.Quality.Malformed != 0 {
		t.Errorf("%+v", r.Quality)
	}
}

func TestSums(t *testing.T) {
	p := &tape{}
	readWrites, _ := adscodec.AppendSumReadWriteRequest(nil, []adscodec.ReadWriteRequest{
		{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("Main.a")}, {Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("Main.none")},
	})
	both := binary.LittleEndian.AppendUint32(nil, 0)
	for _, n := range []uint32{4, uint32(adscodec.CodeSymbolNotFound), 0} {
		both = binary.LittleEndian.AppendUint32(both, n)
	}
	p.readWrite(adscodec.GroupSumReadWrite, 2, readWrites, append(both, handleOf(9)...))
	reads := []adscodec.ReadRequest{{Group: adscodec.GroupValueByHandle, Offset: 9, Length: 1}, {Group: 0x4020, Offset: 3, Length: 1}}
	p.readWrite(adscodec.GroupSumRead, 2, adscodec.AppendSumReadRequest(nil, reads), append(append(ok(), adscodec.AppendResult(nil, adscodec.CodeInvalidIndexOffset)...), 1, 2))
	adds, _ := adscodec.AppendSumAddNotificationRequest(nil, []adscodec.AddNotificationRequest{{Group: adscodec.GroupValueByHandle, Offset: 9, Length: 2, Cycle: time.Second}, {Group: 1, Length: 2}})
	p.readWrite(adscodec.GroupSumAddNotification, 2, adds, adscodec.AppendSumHandles(nil, []adscodec.SumHandle{{Handle: 5}, {Code: adscodec.CodeInvalidIndexGroup}}))
	p.sample(5)
	p.readWrite(adscodec.GroupSumDeleteNotification, 2, adscodec.AppendSumDeleteNotificationRequest(nil, []uint32{5, 6}), append(ok(), adscodec.AppendResult(nil, adscodec.ReturnCode(0x714))...))
	writes, _ := adscodec.AppendSumWriteRequest(nil, []adscodec.WriteRequest{{Group: adscodec.GroupReleaseHandle, Data: handleOf(9)}})
	p.readWrite(adscodec.GroupSumWrite, 1, writes, ok())
	r := p.read(100)
	if r.Quality.Malformed != 0 {
		t.Errorf("%+v", r.Quality)
	}
	want := [][]Item{
		{{adscodec.GroupHandleByName, 0, "Main.a", 0}, {adscodec.GroupHandleByName, 0, "Main.none", adscodec.CodeSymbolNotFound}},
		{{adscodec.GroupValueByHandle, 9, "Main.a", 0}, {0x4020, 3, "", adscodec.CodeInvalidIndexOffset}},
		{{adscodec.GroupValueByHandle, 9, "Main.a", 0}, {1, 0, "", adscodec.CodeInvalidIndexGroup}},
		nil,
		{{adscodec.GroupReleaseHandle, 0, "Main.a", 0}},
	}
	for i, e := range r.Exchanges {
		if !slices.Equal(e.Items, want[i]) {
			t.Errorf("%d: %+v", i, e.Items)
		}
		if e.Failed() != (i < 3) {
			t.Errorf("%d: failed %t", i, e.Failed())
		}
	}
	if s := r.Subscriptions; len(s) != 1 || s[0].Name != "Main.a" || s[0].Samples != 1 || s[0].Bytes != 2 || !s[0].Ended || !s[0].Requested || s[0].Cycle != time.Second {
		t.Errorf("%+v", s)
	}
	short := p.read(3)
	if n := len(short.Exchanges[0].Items) + len(short.Exchanges[1].Items); n != 3 || short.Quality.LeftOut != 4+2 || len(short.Subscriptions) != 0 { // the subscription and its sample too
		t.Errorf("%d items, %+v", n, short.Quality)
	}
}

func TestSubscriptions(t *testing.T) {
	p := &tape{}
	p.sample(4) // from before
	add, _ := adscodec.AddNotificationRequest{Group: 0x4020, Offset: 8, Length: 2, Cycle: time.Second}.Append(nil)
	p.request(adscodec.CmdAddNotification, add)
	p.sample(5) // comes before the answer
	p.answer(adscodec.CmdAddNotification, ok(handleOf(5)...))
	p.sample(5)
	for _, n := range []uint32{5, 77} {
		p.request(adscodec.CmdDeleteNotification, handleOf(n))
		p.answer(adscodec.CmdDeleteNotification, ok())
	}
	p.request(adscodec.CmdAddNotification, add) // the number of the first one again
	p.answer(adscodec.CmdAddNotification, ok(handleOf(4)...))
	r := p.read(3)
	type sub struct {
		handle    uint32
		requested bool
		samples   int
		ended     bool
	}
	got := []sub{}
	for _, s := range r.Subscriptions {
		got = append(got, sub{s.Handle, s.Requested, s.Samples, s.Ended})
	}
	if !slices.Equal(got, []sub{{4, false, 1, false}, {5, true, 2, true}, {4, true, 0, false}}) || r.Quality.Unknown != 1 {
		t.Errorf("%+v, %+v", got, r.Quality)
	}
}

func TestDamaged(t *testing.T) {
	p := &tape{}
	for _, c := range []uint16{adscodec.CmdRead, adscodec.CmdWrite, adscodec.CmdReadWrite, adscodec.CmdAddNotification} {
		p.request(c, []byte{1})
		p.answer(c, ok())
	}
	p.request(adscodec.CmdReadWrite, []byte{2})
	p.answer(adscodec.CmdReadWrite, ok(0, 0, 0, 0))                                                               // whole, for a request that is not
	p.answer(adscodec.CmdRead, nil)                                                                               // no result, and no request
	p.readWrite(adscodec.GroupHandleByName, 0, []byte("a"), []byte{1})                                            // no handle
	p.readWrite(adscodec.GroupSumRead, 9, []byte{1}, nil)                                                         // no parts
	p.add(ams.Header{Target: pc, Source: plc, Command: adscodec.CmdNotification}, []byte{1})                      // no samples
	p.request(77, nil)                                                                                            // no command of ADS
	p.add(ams.Header{Target: pc, Source: plc, Command: 77, StateFlags: 1, InvokeID: p.invoke, ErrorCode: 6}, nil) // refused by a router
	p.f.Messages = append(p.f.Messages, capture.Message{Frame: 99, Time: p.now, Data: make([]byte, 7)})
	p.f.Short = 3 // frames of a connection without room for an AMS header, which are no messages
	r := p.read(10)
	// Five requests, the answers of ReadWrite and AddNotification, and the last ones: the
	// answer without a result, the handle, the parts, the samples and the short message.
	// And the three frames.
	if r.Quality.Malformed != 12+3 {
		t.Errorf("%+v", r.Quality)
	}
	last := r.Exchanges[len(r.Exchanges)-1]
	if last.Code != adscodec.CodeTargetPortNotFound || !last.Failed() || last.Operation() != "command 77" || !last.Answered() {
		t.Errorf("%+v", last)
	}
}

func TestTimes(t *testing.T) {
	for n, want := range map[int]Times{
		0:   {},
		1:   {Count: 1, Min: 1, Median: 1, Max: 1},
		4:   {Count: 4, Min: 1, Median: 2, Max: 4},
		20:  {Count: 20, Min: 1, Median: 10, Max: 20, P95: 19},
		100: {Count: 100, Min: 1, Median: 50, Max: 100, P95: 95, P99: 99},
	} {
		all := []time.Duration{}
		for i := range n {
			all = append(all, time.Duration(n-i))
		}
		var got Times
		if got.set(all); got != want {
			t.Errorf("%d: %+v", n, got)
		}
	}
	// A clock that goes back between a request and its answer.
	p := &tape{}
	p.request(adscodec.CmdReadState, nil)
	p.now = p.now.Add(-time.Hour)
	p.answer(adscodec.CmdReadState, ok(5, 0, 0, 0))
	r := p.read(0)
	all := r.Traffic()
	if len(all) != 1 || all[0].Times != (Times{Negative: 1}) || all[0].Operation() != "ReadState" || !r.Start.Before(r.End) {
		t.Errorf("%+v", all)
	}
	other := Traffic{Command: adscodec.CmdRead, Group: 0x4020}
	if got := other.Operation(); got != "Read, group 0x4020" {
		t.Error(got)
	}
}

func FuzzRead(f *testing.F) {
	for _, name := range []string{"/plc4x/plc4x_twincat3_read-wstring.pcap", "/dsian/unknown_twincat3_symbols.pcap", "/iti/unknown_cx1020_route-by-name.pcap"} {
		b, err := os.ReadFile(captures + name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b[:min(len(b), 8000)])
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := Read(bytes.NewReader(b))
		if err != nil {
			return
		}
		requests, answers := 0, 0
		for _, x := range r.Traffic() {
			requests, answers = requests+x.Requests, answers+x.Answers
		}
		if n := len(r.Exchanges); requests != n-r.Quality.Unrequested || answers != n-r.Quality.Unanswered {
			t.Errorf("%d requests and %d answers of %d", requests, answers, n)
		}
	})
}

// A subscription takes a place as a part of a sum command does: a file with a handle of its
// own in every sample keeps no more of them than there is room.
func TestSubscriptionsHaveALimit(t *testing.T) {
	var p tape
	add, _ := adscodec.AddNotificationRequest{Group: 0x4020, Offset: 8, Length: 2, Cycle: time.Second}.Append(nil)
	for n := range uint32(10) {
		p.sample(n)
		p.sample(n)
	}
	for n := range uint32(4) {
		p.request(adscodec.CmdAddNotification, add)
		p.answer(adscodec.CmdAddNotification, ok(handleOf(100+n)...))
	}
	if r := p.read(100); len(r.Subscriptions) != 14 || r.Quality.LeftOut != 0 {
		t.Errorf("%d subscriptions, %+v", len(r.Subscriptions), r.Quality)
	}
	r := p.read(6)
	if len(r.Subscriptions) != 6 || r.Quality.LeftOut != 2*4+4 || r.Quality.Complete() || r.Subscriptions[5].Samples != 2 {
		t.Errorf("%d subscriptions, %+v", len(r.Subscriptions), r.Quality)
	}
}

// A sample of a subscription that the recording has no request for takes 8 bytes of a
// frame and makes a Subscription, and a part of a sum command takes 12. What is kept of
// them takes no more memory than the bytes of the recording allow.
func TestItemsTakeMemoryOfTheRecording(t *testing.T) {
	const frames, each = 300, 2000
	var p tape
	handle := uint32(0)
	for range frames {
		samples := make([]adscodec.Sample, each)
		for i := range samples {
			handle++
			samples[i] = adscodec.Sample{Handle: handle, Time: time.Unix(1_800_000_000, 0)}
		}
		b, err := adscodec.AppendNotification(nil, samples)
		if err != nil {
			t.Fatal(err)
		}
		p.add(ams.Header{Target: pc, Source: plc, Command: adscodec.CmdNotification, StateFlags: adscodec.FlagCommand}, b)
	}
	bytes := 0
	for _, m := range p.f.Messages {
		bytes += len(m.Data)
	}
	budget := itemsBase + itemsFactor*bytes
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	r := p.read(MaxItems)
	runtime.GC()
	runtime.ReadMemStats(&after)
	if n := len(r.Subscriptions); n != budget/subscriptionMemory || r.Quality.LeftOut != frames*each-n || r.Quality.Complete() {
		t.Errorf("%d subscriptions of %d for %d bytes, %+v", n, frames*each, bytes, r.Quality)
	}
	// Measured with go1.27.5 on darwin/arm64: 9.0 MB kept and 77.9 MB allocated in all,
	// most of it by lists that grew, for 4.8 MB of messages, whose limit is 42.7 MB.
	kept, made := int(after.HeapAlloc)-int(before.HeapAlloc), int(after.TotalAlloc-before.TotalAlloc)
	t.Logf("%d bytes of messages with %d samples: %d subscriptions, %d bytes kept, %d allocated, limit %d", bytes, frames*each, len(r.Subscriptions), kept, made, budget)
	if kept > budget {
		t.Errorf("%d bytes kept for a recording of %d, with room for %d", kept, bytes, budget)
	}
	if made > 3*budget {
		t.Errorf("%d bytes allocated for a recording of %d, with room for %d", made, bytes, budget)
	}
	runtime.KeepAlive(r)

	// The parts of sum commands take from the same room. Each has 12 bytes in its request,
	// which is room for it: no recording has too many of them for its size.
	p = tape{}
	var sum []byte
	for range 500 {
		sum = adscodec.ReadRequest{Group: 0x4020, Length: 1}.Append(sum)
	}
	for range 200 {
		q, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupSumRead, Offset: 500, ReadLength: 2500, Data: sum}.Append(nil)
		p.request(adscodec.CmdReadWrite, q)
	}
	bytes, kept = 0, 0
	for _, m := range p.f.Messages {
		bytes += len(m.Data)
	}
	r = p.read(MaxItems)
	for _, e := range r.Exchanges {
		kept += len(e.Items)
	}
	if kept != 200*500 || r.Quality.LeftOut != 0 || kept*itemMemory > itemsBase+itemsFactor*bytes {
		t.Errorf("%d parts of %d for %d bytes: %+v", kept, 200*500, bytes, r.Quality)
	}
}
