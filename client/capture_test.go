// SPDX-License-Identifier: MIT

package client_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"path/filepath"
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
	// samples are what the subscription got.
	samples []client.Sample
}

// start sends a recorded request with the API of the client. It returns false
// for one that the API cannot send.
func start(t *testing.T, cl *client.Client, frame []byte, subs map[uint32]*client.Subscription) *call {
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
		s := subs[number(0)]
		if s == nil {
			t.Fatalf("no subscription %d", number(0))
		}
		do = func() error { return s.Unsubscribe(ctx) }
	default:
		t.Fatalf("command %d has no test", h.Command)
	}
	go func() { c.done <- do() }()
	return c
}

// check compares what the client returned with the bytes of the answer.
func (c *call) check(t *testing.T, frame int, answer []byte, subs map[uint32]*client.Subscription) {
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
	case adscodec.CmdAddNotification:
		subs[binary.LittleEndian.Uint32(data[4:])] = c.sub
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

// deviceFrame reports whether a message came from the device.
func deviceFrame(m capture.Message) bool {
	return m.Data[24]&1 != 0 || m.Data[22] == byte(adscodec.CmdNotification) || m.Src.Port() == capture.PortTCP
}

// subKey is the address of a device and a handle.
type subKey struct {
	source [8]byte
	handle uint32
}

// checkSamples compares the last sample that each subscription got with the bytes
// of a notification with one stamp. It returns the number of samples for handles
// that no subscription of this connection has.
func checkSamples(t *testing.T, m capture.Message, subs map[subKey]*call) (unknown int) {
	t.Helper()
	b := m.Data[capture.HeaderLen:]
	if binary.LittleEndian.Uint32(b[4:]) != 1 {
		t.Fatalf("frame %d has more than one stamp", m.Frame)
	}
	const epoch = 116444736000000000 // of 1970, in 100 ns since 1601
	ticks := int64(binary.LittleEndian.Uint64(b[8:])) - epoch
	at := 20
	for range binary.LittleEndian.Uint32(b[16:]) {
		handle, size := binary.LittleEndian.Uint32(b[at:]), int(binary.LittleEndian.Uint32(b[at+4:]))
		data := b[at+8 : at+8+size]
		at += 8 + size
		c := subs[subKey{[8]byte(m.Data[14:22]), handle}]
		if c == nil {
			unknown++
			continue
		}
		if len(c.samples) == 0 {
			t.Fatalf("frame %d: no sample", m.Frame)
		}
		if s := c.samples[len(c.samples)-1]; !s.Time.Equal(time.Unix(ticks/1e7, ticks%1e7*100)) || !bytes.Equal(s.Data, data) || s.Lost != 0 {
			t.Errorf("frame %d: %+v, want %x", m.Frame, s, data)
		}
	}
	return unknown
}

// replaySession replays what one AMS address of the tool sent and got on one
// connection. Each request is sent when it was recorded, each answer comes when
// it was recorded, so requests are open at the same time as they were.
func replaySession(t *testing.T, messages []capture.Message, source ams.Addr, chunk int) (n replayed) {
	t.Helper()
	near, far := pipe.Conns("192.168.1.99:50000", "192.168.1.8:48898")
	d := &recordedDevice{t: t, conn: far, got: make(chan []byte, 1), chunk: chunk}
	go d.read()
	cl, err := client.Dial(t.Context(), "192.168.1.8", client.WithLocalAddr(source), client.WithRequestTimeout(time.Hour),
		client.WithDialer(func(context.Context, string, string) (net.Conn, error) { return near, nil }))
	if err != nil {
		t.Fatal(err)
	}
	open := map[[4]byte][]*call{} // by the recorded invoke ID and command
	subs := map[uint32]*client.Subscription{}
	subscriptions := map[subKey]*call{}
	for _, m := range messages {
		recorded := m.Data
		if deviceFrame(m) && m.Data[24]&1 == 0 {
			// A notification, or a request of the client that came back.
			before := cl.Stats()
			count := func() (n int) {
				for _, c := range subscriptions {
					n += len(c.samples)
				}
				return n
			}
			had := count()
			d.send(recorded)
			synctest.Wait()
			after := cl.Stats()
			unmatched := int(after.Unmatched - before.Unmatched)
			n.unknown += unmatched
			n.malformed += int(after.Malformed - before.Malformed)
			n.samples += count() - had
			if m.Data[22] == byte(adscodec.CmdNotification) && after.Malformed == before.Malformed {
				if want := checkSamples(t, m, subscriptions); unmatched != want {
					t.Errorf("frame %d: %d samples are for no subscription, want %d", m.Frame, unmatched, want)
				}
			}
			continue
		}
		key := [4]byte{recorded[atInvoke], recorded[atInvoke+1], recorded[atInvoke+2], recorded[22]}
		if recorded[24]&1 == 0 { // a request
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
		c.check(t, m.Frame, recorded, subs)
		if c.sub != nil {
			subscriptions[subKey{[8]byte(recorded[14:22]), binary.LittleEndian.Uint32(recorded[capture.HeaderLen+4:])}] = c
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
			// One client for each address of the tool on a connection.
			bySource := map[ams.Addr][]capture.Message{}
			var order []ams.Addr
			for _, m := range messages {
				h, err := ams.ParseHeader(m.Data[6:])
				if err != nil {
					t.Fatal(err)
				}
				source := h.Source
				if deviceFrame(m) {
					source = h.Target
				}
				if bySource[source] == nil {
					order = append(order, source)
				}
				bySource[source] = append(bySource[source], m)
			}
			for _, source := range order {
				synctest.Test(t, func(t *testing.T) {
					n := replaySession(t, bySource[source], source, chunk)
					total.requests += n.requests
					total.answers += n.answers
					total.cancelled += n.cancelled
					total.unknown += n.unknown
					total.samples += n.samples
					total.malformed += n.malformed
				})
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
