// SPDX-License-Identifier: MIT

package client_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/capture"
	"github.com/otfabric/go-ads/internal/pipe"
)

const captures = "../testdata/captures"

// recordedDevice is the end of a connection that answers with what the CX1020
// sent.
type recordedDevice struct {
	t    *testing.T
	conn net.Conn
	got  chan []byte // requests of the client
	// chunk is how many bytes are sent at once; 0 for a whole frame.
	chunk int
}

func (d *recordedDevice) read() {
	defer close(d.got)
	for {
		head := make([]byte, 6)
		if _, err := io.ReadFull(d.conn, head); err != nil {
			return
		}
		body := make([]byte, binary.LittleEndian.Uint32(head[2:]))
		if _, err := io.ReadFull(d.conn, body); err != nil {
			return
		}
		d.got <- append(head, body...)
	}
}

func (d *recordedDevice) send(b []byte) {
	n := d.chunk
	if n == 0 {
		n = len(b)
	}
	for ; len(b) > 0; b = b[min(n, len(b)):] {
		if _, err := d.conn.Write(b[:min(n, len(b))]); err != nil {
			d.t.Fatal(err)
		}
	}
}

// Places in an AMS/TCP frame.
const (
	atSource = 6 + 8
	atInvoke = 6 + 28
	atCycle  = capture.HeaderLen + 20
)

// call is a request that the client sent, with what the client made of the
// answer.
type call struct {
	cancel context.CancelFunc
	invoke [4]byte // that the client chose
	done   chan error
	data   []byte
	info   adscodec.DeviceInfo
	state  adscodec.DeviceState
	sub    *client.Subscription
	// unsubscribes is the subscription that the request ends.
	unsubscribes *subKey
	// samples are what the subscription got.
	samples []client.Sample
}

// start sends a recorded request with the API of the client.
func start(t *testing.T, cl *client.Client, frame []byte, subs map[subKey]*call) *call {
	t.Helper()
	h, err := ams.ParseHeader(frame[6:])
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	c := &call{cancel: cancel, done: make(chan error, 1)}
	d, data := cl.Device(h.Target), frame[capture.HeaderLen:]
	number := func(at int) uint32 { return binary.LittleEndian.Uint32(data[at:]) }
	var do func() error
	switch h.Command {
	case adscodec.CmdReadDeviceInfo:
		do = func() (err error) { c.info, err = d.Info(ctx); return err }
	case adscodec.CmdReadState:
		do = func() (err error) { c.state, err = d.State(ctx); return err }
	case adscodec.CmdRead:
		do = func() (err error) { c.data, err = d.Read(ctx, number(0), number(4), int(number(8))); return err }
	case adscodec.CmdReadWrite:
		do = func() (err error) {
			c.data, err = d.ReadWrite(ctx, number(0), number(4), int(number(8)), data[16:16+number(12)])
			return err
		}
	case adscodec.CmdWrite:
		do = func() error { return d.Write(ctx, number(0), number(4), data[12:]) }
	case adscodec.CmdWriteControl:
		r, err := adscodec.ParseWriteControlRequest(data)
		if err != nil {
			t.Fatal(err)
		}
		do = func() error {
			return d.WriteControl(ctx, r.ADSState, r.DeviceState, r.Data)
		}
	case adscodec.CmdAddNotification:
		do = func() (err error) {
			c.sub, err = d.Subscribe(ctx, client.SubscribeRequest{Group: number(0), Offset: number(4), Length: int(number(8)), Mode: adscodec.TransMode(number(12)), MaxDelay: 100 * time.Duration(number(16)), Cycle: 100 * time.Duration(number(20))}, func(s client.Sample) { c.samples = append(c.samples, s) })
			return err
		}
	case adscodec.CmdDeleteNotification:
		c.unsubscribes = &subKey{capture.Addr(frame[6:]), number(0)}
		of := subs[*c.unsubscribes]
		if of == nil {
			t.Fatalf("no subscription %d of %v", number(0), h.Target)
		}
		do = func() error { return of.sub.Unsubscribe(ctx) }
	default:
		t.Fatalf("command %d has no test", h.Command)
	}
	go func() { c.done <- do() }()
	return c
}

// check compares what the client returned with the bytes of the answer.
func (c *call) check(t *testing.T, frame int, answer []byte) {
	t.Helper()
	var err error
	select {
	case err = <-c.done:
	default:
		t.Fatalf("frame %d: the client still waits", frame)
	}
	c.cancel()
	h, _ := ams.ParseHeader(answer[6:])
	data := answer[capture.HeaderLen:]
	want := adscodec.ReturnCode(h.ErrorCode)
	if want == adscodec.CodeOK {
		want = adscodec.ReturnCode(binary.LittleEndian.Uint32(data))
	}
	if want != adscodec.CodeOK {
		if code, ok := errors.AsType[adscodec.ReturnCode](err); !ok || code != want {
			t.Errorf("frame %d: %v, want the error %#x", frame, err, uint32(want))
		}
		return
	}
	if err != nil {
		t.Errorf("frame %d: %v", frame, err)
		return
	}
	switch h.Command {
	case adscodec.CmdRead, adscodec.CmdReadWrite:
		if !bytes.Equal(c.data, data[8:]) {
			t.Errorf("frame %d: %x, want %x", frame, c.data, data[8:])
		}
	case adscodec.CmdReadState:
		if want := (adscodec.DeviceState{ADS: adscodec.State(binary.LittleEndian.Uint16(data[4:])), Device: binary.LittleEndian.Uint16(data[6:])}); c.state != want {
			t.Errorf("frame %d: %+v, want %+v", frame, c.state, want)
		}
	case adscodec.CmdReadDeviceInfo:
		name, _, _ := bytes.Cut(data[8:24], []byte{0})
		if want := (adscodec.DeviceInfo{Name: string(name), Major: data[4], Minor: data[5], Build: binary.LittleEndian.Uint16(data[6:])}); c.info != want {
			t.Errorf("frame %d: %+v, want %+v", frame, c.info, want)
		}
	}
}

// replayed counts what a replay did.
type replayed struct {
	requests, answers int
	cancelled         int // requests without an answer
	// unknown are frames for no request: an answer whose request is not in the
	// recording, and requests that came back.
	unknown int
	samples int
	// malformed are the notifications that the client refuses.
	malformed int
}

// subKey is the address of a device and a handle: two devices behind one
// connection can give the same.
type subKey struct {
	device capture.Addr
	handle uint32
}

// recordedSamples reads a notification without the codec, and returns the samples
// for each handle, in order.
func recordedSamples(m capture.Message) (all []client.Sample, handles []uint32) {
	const epoch = 116444736000000000 // of 1970, in 100 ns since 1601
	b := m.Data[capture.HeaderLen:]
	next := func() uint32 {
		n := binary.LittleEndian.Uint32(b)
		b = b[4:]
		return n
	}
	next() // the length
	for range next() {
		ticks := int64(binary.LittleEndian.Uint64(b)) - epoch
		b = b[8:]
		for range next() {
			handle, size := next(), next()
			data := b[:size]
			b = b[len(data):]
			all, handles = append(all, client.Sample{Time: time.Unix(ticks/1e7, ticks%1e7*100), Data: data}), append(handles, handle)
		}
	}
	return all, handles
}

// home returns the end of the TCP connection where an AMS address of a client is:
// where the answers and samples for it go, or its first request comes from when
// there are none. The port does not tell: a router opens connections too, and
// both ends of one can send requests.
func home(messages []capture.Message, client capture.Addr) netip.AddrPort {
	for _, m := range messages {
		if m.Target() == client && (m.Response() || m.Notification()) {
			return m.Dst
		}
	}
	for _, m := range messages {
		if m.Source() == client {
			return m.Src
		}
	}
	return netip.AddrPort{}
}

// clients returns the AMS addresses on a connection that send requests, or get
// answers or samples, in the order in which they are there.
func clients(messages []capture.Message) (all []capture.Addr) {
	for _, m := range messages {
		a := m.Source()
		if m.Response() || m.Notification() {
			a = m.Target()
		}
		if !slices.Contains(all, a) {
			all = append(all, a)
		}
	}
	return all
}

// replayAll replays each AMS address of a recorded connection that is a client,
// and returns what each did.
func replayAll(t *testing.T, messages []capture.Message, chunk int) (all []replayed) {
	t.Helper()
	seen := make([]bool, len(messages))
	for _, source := range clients(messages) {
		synctest.Test(t, func(t *testing.T) { all = append(all, replaySession(t, messages, source, chunk, seen)) })
	}
	for i, ok := range seen {
		if !ok {
			t.Errorf("frame %d is in no session", messages[i].Frame)
		}
	}
	return all
}

// replaySession replays what one AMS address sent and got on one connection. Each
// request is sent when it was recorded, each answer comes when it was recorded,
// so requests are open at the same time as they were. It marks the messages that
// it used in seen.
func replaySession(t *testing.T, messages []capture.Message, source capture.Addr, chunk int, seen []bool) (n replayed) {
	t.Helper()
	near, far := pipe.Conns("192.168.1.99:50000", "192.168.1.8:48898")
	d := &recordedDevice{t: t, conn: far, got: make(chan []byte, 1), chunk: chunk}
	go d.read()
	cl, err := client.Dial(t.Context(), "192.168.1.8", client.WithLocalAddr(ams.Addr{NetID: ams.NetID(source[:6]), Port: binary.LittleEndian.Uint16(source[6:])}), client.WithRequestTimeout(time.Hour),
		client.WithDialer(func(context.Context, string, string) (net.Conn, error) { return near, nil }))
	if err != nil {
		t.Fatal(err)
	}
	end := home(messages, source)
	open := map[capture.Key][]*call{}
	subs := map[subKey]*call{}
	for i, m := range messages {
		recorded := m.Data
		// Without TCP (a Monitor message) both ends are the zero address, and nothing
		// tells about a request that came back.
		sent := m.Source() == source && m.Src == end
		if request := !m.Response() && !m.Notification(); !sent || !request {
			if m.Dst != end || m.Target() != source && (!request || m.Source() != source) {
				continue // of another client, or what this address answers as a device
			}
			if !m.Response() {
				// A notification, a request to the client, or one of its own that came
				// back.
				seen[i] = seen[i] || m.Notification() || m.Source() == source
				before := cl.Stats()
				had := map[*call]int{}
				for _, c := range subs {
					had[c] = len(c.samples)
				}
				d.send(recorded)
				synctest.Wait()
				after := cl.Stats()
				unmatched := int(after.Unmatched - before.Unmatched)
				n.unknown += unmatched
				malformed := int(after.Malformed - before.Malformed)
				n.malformed += malformed
				// Every sample, in order, and no other.
				want, unknown := map[*call][]client.Sample{}, 0
				if m.Notification() && malformed == 0 {
					samples, handles := recordedSamples(m)
					for i, s := range samples {
						if c := subs[subKey{m.Source(), handles[i]}]; c != nil {
							want[c] = append(want[c], s)
						} else {
							unknown++
						}
					}
				}
				if m.Notification() && unmatched != unknown {
					t.Errorf("frame %d: %d samples are for no subscription, want %d", m.Frame, unmatched, unknown)
				}
				for key, c := range subs {
					got := c.samples[had[c]:]
					n.samples += len(got)
					if !slices.EqualFunc(got, want[c], func(a, b client.Sample) bool {
						return a.Time.Equal(b.Time) && bytes.Equal(a.Data, b.Data) && a.Lost == b.Lost
					}) {
						t.Errorf("frame %d: subscription %v got %+v, want %+v", m.Frame, key, got, want[c])
					}
				}
				continue
			}
		}
		seen[i] = true
		key := m.Key()
		if !m.Response() {
			c := start(t, cl, recorded, subs)
			synctest.Wait()
			var sent []byte
			select {
			case sent = <-d.got:
			default:
				t.Fatalf("frame %d: the client sent nothing: %v", m.Frame, <-c.done)
			}
			c.invoke = [4]byte(sent[atInvoke:])
			// The client has its own invoke IDs. It has no cycle time of 0, which
			// some tools send, and takes 100 ms.
			want := bytes.Clone(recorded)
			copy(want[atInvoke:], c.invoke[:])
			// It sends zeros in the reserved bytes, where a tool of Beckhoff has what
			// was in its memory, and no bytes behind the data of a ReadWrite.
			switch uint16(recorded[22]) {
			case adscodec.CmdAddNotification:
				if binary.LittleEndian.Uint32(want[atCycle:]) == 0 {
					binary.LittleEndian.PutUint32(want[atCycle:], 1_000_000)
				}
				clear(want[atCycle+4:])
			case adscodec.CmdReadWrite:
				if data := binary.LittleEndian.Uint32(want[capture.HeaderLen+12:]); int(data) < len(want)-capture.HeaderLen-16 {
					want = want[:capture.HeaderLen+16+int(data)]
					binary.LittleEndian.PutUint32(want[2:], uint32(len(want)-6))
					binary.LittleEndian.PutUint32(want[6+20:], uint32(len(want)-capture.HeaderLen))
				}
			}
			if !bytes.Equal(sent, want) {
				t.Errorf("frame %d: sent\n%x, want\n%x", m.Frame, sent, want)
			}
			open[key] = append(open[key], c)
			n.requests++
			continue
		}
		answer := bytes.Clone(recorded)
		if len(open[key]) == 0 {
			// The recording does not have the request. The client did not send it, so
			// the answer changes nothing.
			copy(answer[atInvoke:], []byte{0xFF, 0xFF, 0xFF, 0xFF})
			d.send(answer)
			synctest.Wait()
			n.unknown++
			continue
		}
		c := open[key][0]
		open[key] = open[key][1:]
		copy(answer[atInvoke:], c.invoke[:])
		d.send(answer)
		synctest.Wait()
		c.check(t, m.Frame, recorded)
		switch {
		case c.sub != nil:
			subs[subKey{key.Device, binary.LittleEndian.Uint32(recorded[capture.HeaderLen+4:])}] = c
		case c.unsubscribes != nil && binary.LittleEndian.Uint32(recorded[capture.HeaderLen:]) == 0:
			delete(subs, *c.unsubscribes)
		}
		n.answers++
	}
	// The recording ends here, with requests that have no answer.
	for _, all := range open {
		for _, c := range all {
			select {
			case err := <-c.done:
				t.Errorf("%v without an answer", err)
			default:
			}
			c.cancel()
			if err := <-c.done; !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
			n.cancelled++
		}
	}
	select {
	case b := <-d.got:
		t.Errorf("a request that the tool did not send: %x", b)
	default:
	}
	if err := cl.Close(); err != nil {
		t.Error(err)
	}
	<-cl.Done()
	_ = far.Close()
	return n
}

// TestCaptureClient replays all recorded sessions with the client.
func TestCaptureClient(t *testing.T) {
	m, err := capture.Load(captures)
	if err != nil {
		t.Fatal(err)
	}
	checkClient(t, captures, m, replayed{requests: 2751, answers: 2741, cancelled: 10, unknown: 1, samples: 2})
}

func checkClient(t *testing.T, dir string, m capture.Manifest, want replayed) {
	t.Helper()
	for _, chunk := range []int{0, 7} { // frames as they were recorded, and in many segments
		total, sessions := replayed{}, 0
		for _, messages := range recordings(t, dir, m) {
			for _, n := range replayAll(t, messages, chunk) {
				total.requests += n.requests
				total.answers += n.answers
				total.cancelled += n.cancelled
				total.unknown += n.unknown
				total.samples += n.samples
				total.malformed += n.malformed
				sessions++
			}
		}
		if total != want || sessions == 0 {
			t.Errorf("%d sessions, %+v, want %+v", sessions, total, want)
		}
	}
}

// recordings returns the messages of each recorded connection.
func recordings(t *testing.T, dir string, m capture.Manifest) (all [][]capture.Message) {
	t.Helper()
	for _, c := range m.Captures {
		f, err := capture.Open(filepath.Join(dir, c.File))
		if err != nil {
			t.Fatal(err)
		}
		streams := map[int]int{} // place in all
		for _, x := range f.Messages {
			if x.UDP {
				continue
			}
			i, ok := streams[x.Stream]
			if !ok {
				i = len(all)
				streams[x.Stream] = i
				all = append(all, nil)
			}
			all[i] = append(all[i], x)
		}
	}
	return all
}

// TestCaptureCut ends the connection inside of a recorded answer.
func TestCaptureCut(t *testing.T) {
	list, err := capture.Load(captures)
	if err != nil {
		t.Fatal(err)
	}
	list.Captures = list.Captures[:10]  // of the CX1020
	var request, answer capture.Message // of the target description, the longest answer
	for _, messages := range recordings(t, captures, list) {
		for i, m := range messages {
			if i > 0 && len(m.Data) > len(answer.Data) {
				request, answer = messages[i-1], m
			}
		}
	}
	if len(answer.Data) != 708 {
		t.Fatalf("%d bytes", len(answer.Data))
	}
	for _, n := range []int{0, 1, 5, 6, 37, 38, 42, 46, 707} {
		synctest.Test(t, func(t *testing.T) {
			near, far := pipe.Conns("192.168.1.99:50000", "192.168.1.8:48898")
			d := &recordedDevice{t: t, conn: far, got: make(chan []byte, 1)}
			go d.read()
			cl, err := client.Dial(t.Context(), "192.168.1.8", client.WithLocalAddr(ams.Addr{NetID: ams.NetID(request.Data[atSource : atSource+6]), Port: binary.LittleEndian.Uint16(request.Data[atSource+6:])}),
				client.WithDialer(func(context.Context, string, string) (net.Conn, error) { return near, nil }))
			if err != nil {
				t.Fatal(err)
			}
			c := start(t, cl, request.Data, nil)
			sent := <-d.got
			b := bytes.Clone(answer.Data)
			copy(b[atInvoke:], sent[atInvoke:atInvoke+4])
			d.send(b[:n])
			_ = far.Close()
			if err := <-c.done; !errors.Is(err, client.ErrOutcomeUnknown) || c.data != nil {
				t.Errorf("after %d bytes: %v, %d bytes", n, err, len(c.data))
			}
			c.cancel()
			_ = cl.Close()
			<-cl.Done()
		})
	}
}

// amsMessage is a message on a connection with a device, from a client at port
// 50000 or from the other end.
func amsMessage(frame int, fromClient bool, target, source ams.Addr, command, flags uint16, invoke uint32, data []byte) capture.Message {
	h := ams.Header{Target: target, Source: source, Command: command, StateFlags: flags, Length: uint32(len(data)), InvokeID: invoke}
	b := append(h.Append(binary.LittleEndian.AppendUint32([]byte{0, 0}, uint32(ams.HeaderLen+len(data)))), data...)
	m := capture.Message{Frame: frame, Src: netip.MustParseAddrPort("192.168.1.99:50000"), Dst: netip.MustParseAddrPort("192.168.1.8:48898"), Data: b}
	if !fromClient {
		m.Src, m.Dst = m.Dst, m.Src
	}
	return m
}

func words(all ...uint32) (b []byte) {
	for _, v := range all {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	return b
}

// TestCaptureReplay has made up messages, which the recordings have none of: what
// belongs together is found by the whole invoke ID, the command, both addresses
// and the end of the connection. Taking the wrong one is an error of the replay,
// since each answer has other bytes.
func TestCaptureReplay(t *testing.T) {
	var (
		tool  = ams.Addr{NetID: ams.NetID{10, 0, 0, 1, 1, 1}, Port: 40000}
		plc   = ams.Addr{NetID: ams.NetID{10, 0, 0, 2, 1, 1}, Port: 851}
		other = ams.Addr{NetID: ams.NetID{10, 0, 0, 2, 1, 1}, Port: 852}
	)
	const request, response = 4, 5
	read := func(n int, target, source ams.Addr, up bool, invoke, offset uint32) capture.Message {
		return amsMessage(n, up, target, source, adscodec.CmdRead, request, invoke, words(0x4020, offset, 4))
	}
	answer := func(n int, target, source ams.Addr, up bool, invoke, value uint32) capture.Message {
		return amsMessage(n, up, target, source, adscodec.CmdRead, response, invoke, words(0, 4, value))
	}
	subscribe := func(n int, d ams.Addr, invoke uint32) capture.Message {
		return amsMessage(n, true, d, tool, adscodec.CmdAddNotification, request, invoke, append(words(0x4020, 0, 4, uint32(adscodec.TransOnChange), 0, 1_000_000), make([]byte, 16)...))
	}
	unsubscribe := func(n int, d ams.Addr, invoke, handle uint32) capture.Message {
		return amsMessage(n, true, d, tool, adscodec.CmdDeleteNotification, request, invoke, words(handle))
	}
	result := func(n int, d ams.Addr, command uint16, invoke uint32, data ...uint32) capture.Message {
		return amsMessage(n, false, tool, d, command, response, invoke, words(append([]uint32{0}, data...)...))
	}
	// sample has two stamps, the first with two values.
	sample := func(n int, d ams.Addr, handle, value uint32) capture.Message {
		const year2020 = 132223104000000000
		b := binary.LittleEndian.AppendUint64(words(2), year2020)
		b = append(b, words(2, handle, 4, value, handle, 4, value+1)...)
		b = append(binary.LittleEndian.AppendUint64(b, year2020+10), words(1, handle, 4, value+2)...)
		return amsMessage(n, false, tool, d, adscodec.CmdNotification, request, 0, append(words(uint32(len(b))), b...))
	}
	for name, c := range map[string]struct {
		messages []capture.Message
		want     []replayed
	}{
		"requests that differ in the last byte of the invoke ID": {[]capture.Message{
			read(1, plc, tool, true, 0x01000001, 0), read(2, plc, tool, true, 0x02000001, 4),
			answer(3, tool, plc, false, 0x02000001, 44), answer(4, tool, plc, false, 0x01000001, 11),
		}, []replayed{{requests: 2, answers: 2}}},
		"one invoke ID for two devices": {[]capture.Message{
			read(1, plc, tool, true, 7, 0), read(2, other, tool, true, 7, 4),
			answer(3, tool, other, false, 7, 44), answer(4, tool, plc, false, 7, 11),
		}, []replayed{{requests: 2, answers: 2}}},
		"an answer of another device": {[]capture.Message{
			read(1, plc, tool, true, 7, 0), answer(2, tool, other, false, 7, 44),
		}, []replayed{{requests: 1, unknown: 1, cancelled: 1}}},
		"one invoke ID for two commands": {[]capture.Message{
			read(1, plc, tool, true, 7, 0), amsMessage(2, true, plc, tool, adscodec.CmdReadState, request, 7, nil),
			amsMessage(3, false, tool, plc, adscodec.CmdReadState, response, 7, append(words(0), 5, 0, 0, 0)), answer(4, tool, plc, false, 7, 11),
		}, []replayed{{requests: 2, answers: 2}}},
		"one handle of two devices": {[]capture.Message{
			subscribe(1, plc, 1), result(2, plc, adscodec.CmdAddNotification, 1, 9),
			subscribe(3, other, 2), result(4, other, adscodec.CmdAddNotification, 2, 9),
			sample(5, plc, 9, 100), sample(6, other, 9, 200),
			unsubscribe(7, plc, 3, 9), result(8, plc, adscodec.CmdDeleteNotification, 3),
			sample(9, plc, 9, 300), sample(10, other, 9, 400),
			unsubscribe(11, other, 4, 9), result(12, other, adscodec.CmdDeleteNotification, 4),
		}, []replayed{{requests: 4, answers: 4, samples: 9, unknown: 3}}},
		"requests of both ends": {[]capture.Message{
			read(1, plc, tool, true, 7, 0), read(2, tool, plc, false, 7, 4),
			answer(3, plc, tool, true, 7, 44), answer(4, tool, plc, false, 7, 11),
		}, []replayed{{requests: 1, answers: 1, unknown: 1}, {requests: 1, answers: 1, unknown: 1}}},
		"only the device asks": {[]capture.Message{
			read(1, tool, plc, false, 7, 4), answer(2, plc, tool, true, 7, 44),
		}, []replayed{{requests: 1, answers: 1}}},
		"a request that came back": {[]capture.Message{
			read(1, plc, tool, true, 7, 0), read(2, plc, tool, false, 7, 0),
		}, []replayed{{requests: 1, cancelled: 1, unknown: 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := replayAll(t, c.messages, 0); !slices.Equal(got, c.want) {
				t.Errorf("%+v, want %+v", got, c.want)
			}
		})
	}
}
