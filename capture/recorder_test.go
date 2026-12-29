// SPDX-License-Identifier: MIT

package capture_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/capture"
	"github.com/otfabric/go-ads/client"
	files "github.com/otfabric/go-ads/internal/capture"
	"github.com/otfabric/go-ads/internal/measure"
	"github.com/otfabric/go-ads/server"
)

var (
	plc = ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	pc  = ams.NetID{192, 0, 2, 30, 1, 1}
)

// recordTraffic lets a client with a recorder work with a server.
func recordTraffic(t *testing.T, r *capture.Recorder, serve []server.Option, with []client.Option, work func(*client.Client, *client.Device)) {
	t.Helper()
	srv, err := server.New(plc, append(serve, server.WithRoute(pc, netip.MustParseAddr("127.0.0.1")))...)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.AddSymbol(server.Symbol{Name: "Main.speed", Type: "DINT", Data: make([]byte, 4), Writable: true}); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(l) }()
	defer func() { _ = srv.Close() }()
	c, err := client.Dial(t.Context(), l.Addr().String(), append(with, client.WithRecorder(r), client.WithLocalAddr(ams.Addr{NetID: pc, Port: 33000}))...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	work(c, c.Device(plc))
}

// mixed makes requests of each kind, and one that fails.
func mixed(t *testing.T, d *client.Device, n byte) {
	t.Helper()
	ctx := t.Context()
	h, err := d.OpenHandle(ctx, "Main.speed")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Write(ctx, []byte{1, 2, 3, n}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Read(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Read(ctx, 0x9999, 7, 4); err == nil {
		t.Fatal("no error")
	}
	got := make(chan struct{}, 100)
	if _, err := h.Subscribe(ctx, client.SubscribeRequest{Mode: adscodec.TransOnChange}, func(client.Sample) { got <- struct{}{} }); err != nil {
		t.Fatal(err)
	}
	<-got
}

func TestRecorder(t *testing.T) {
	r := capture.NewRecorder(0)
	for i := range 2 { // two connections
		recordTraffic(t, r, nil, nil, func(_ *client.Client, d *client.Device) { mixed(t, d, byte(i)) })
	}
	all := r.Recording()
	named, failed, connections := 0, 0, map[int]bool{}
	for _, e := range all.Exchanges {
		connections[e.Connection] = true
		if e.Group == adscodec.GroupValueByHandle && e.Name == "Main.speed" && e.Answered() {
			named++
		}
		if e.Failed() {
			failed++
		}
		if e.Took < 0 || e.Request != nil || e.Answer != nil || e.ClientIP.IsValid() || e.DeviceIP.IsValid() {
			t.Errorf("%+v", e)
		}
	}
	if named != 6 || failed != 2 || len(connections) != 2 || len(all.Subscriptions) != 2 || all.Subscriptions[0].Samples == 0 {
		t.Errorf("%d by name, %d failed, %d connections, %+v", named, failed, len(connections), all.Subscriptions)
	}
	if q := all.Quality; q.Gaps+q.Conflicts+q.Incomplete+q.Malformed+q.Unrequested+q.Dropped+q.Repeated != 0 || q.Packets != q.Messages {
		t.Errorf("%+v", q)
	}

	// The file says the same.
	name := filepath.Join(t.TempDir(), "x.pcapng")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	n, err := r.WriteTo(f)
	if err = errors.Join(err, f.Close()); err != nil || n == 0 {
		t.Fatal(n, err)
	}
	read, err := capture.Open(name)
	if err != nil || !read.Reconstructed || !all.Reconstructed || !read.Quality.Complete() || read.Exchanges[1].Request == nil || len(read.Exchanges) != len(all.Exchanges) || !read.Start.Equal(all.Start) || !read.End.Equal(all.End) {
		t.Errorf("%v: %+v", err, read)
	}
}

// amsFrame is a request, or its answer.
func amsFrame(command uint16, answer bool, id uint32, data []byte) []byte {
	h := ams.Header{Target: plc, Source: ams.Addr{Port: 1}, Command: command, StateFlags: adscodec.FlagCommand, Length: uint32(len(data)), InvokeID: id}
	if answer {
		h.Target, h.Source, h.StateFlags = h.Source, h.Target, h.StateFlags|adscodec.FlagResponse
	}
	return append(h.Append(nil), data...)
}

// The variable of a handle is known long after the frames around it are gone.
func TestRecorderFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const size = 64 << 10
		r := capture.NewRecorder(size)
		tap := r.Connection("tcp")
		id := uint32(0)
		do := func(command uint16, request, answer []byte) {
			id++
			tap.Record(true, amsFrame(command, false, id, request))
			time.Sleep(time.Millisecond)
			tap.Record(false, amsFrame(command, true, id, answer))
		}
		handle := func(name string, n uint32) {
			q, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte(name)}.Append(nil)
			do(adscodec.CmdReadWrite, q, binary.LittleEndian.AppendUint32([]byte{0, 0, 0, 0, 4, 0, 0, 0}, n))
		}
		read := func(n uint32) {
			do(adscodec.CmdRead, adscodec.ReadRequest{Group: adscodec.GroupValueByHandle, Offset: n, Length: 1}.Append(nil), []byte{0, 0, 0, 0, 1, 0, 0, 0, 5})
		}
		handle("Main.a", 1)
		for range 5000 {
			read(1)
		}
		all := r.Recording()
		last := all.Exchanges[len(all.Exchanges)-1]
		if last.Name != "Main.a" || last.Took != time.Millisecond || all.Quality.Dropped == 0 || all.Quality.Malformed != 0 {
			t.Errorf("%+v %+v", last, all.Quality)
		}
		if got := len(all.Exchanges) + all.Quality.Dropped/2; got < 5000 || got > 5002 {
			t.Errorf("%d kept, %d dropped", len(all.Exchanges), all.Quality.Dropped)
		}
		var b bytes.Buffer
		if _, err := r.WriteTo(&b); err != nil || b.Len() > size*5/4 {
			t.Errorf("%d bytes, %v", b.Len(), err)
		}
		// Handles have a quarter of the memory. The latest ones stay.
		for i := range uint32(1000) {
			handle("Main.b", 2+i)
		}
		for range 1000 {
			read(1)
			read(1001)
		}
		all = r.Recording()
		if e := all.Exchanges[len(all.Exchanges)-1]; e.Name != "Main.b" {
			t.Errorf("%+v", e)
		}
		if e := all.Exchanges[len(all.Exchanges)-2]; e.Name != "" {
			t.Errorf("%+v", e)
		}
	})
}

func TestRecorderInput(t *testing.T) {
	r := capture.NewRecorder(capture.MaxRecorder + 1)
	tap := r.Connection("tcp")
	tap.Record(true, nil)
	tap.Record(true, append(amsFrame(adscodec.CmdRead, false, 1, nil), 0)) // longer than it says
	if all := r.Recording(); all.Quality.Packets != 0 || len(all.Exchanges) != 0 || all.Quality.Dropped != 2 || all.Quality.Complete() {
		t.Errorf("%+v", all)
	}
	// One that is larger than a packet, and a method call that is no request for a handle.
	large := adscodec.WriteRequest{Group: 1, Data: make([]byte, 200_000)}
	b, err := large.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	tap.Record(true, amsFrame(adscodec.CmdWrite, false, 2, b))
	tap.Record(true, amsFrame(adscodec.CmdReadWrite, false, 3, []byte{1})) // no request at all
	all := r.Recording()
	if len(all.Exchanges) != 2 || all.Exchanges[0].Sent != len(b) || all.Quality.Packets != 5 || all.Quality.Malformed != 1 {
		t.Errorf("%d exchanges, %+v", len(all.Exchanges), all.Quality)
	}
	if _, err := r.WriteTo(brokenWriter{}); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, context.Canceled }

// The report of a recorder that is full of samples of subscriptions that it has no
// request for keeps as many of them as its size allows, and counts the others.
func TestRecorderReportOfManySamples(t *testing.T) {
	r := capture.NewRecorder(0)
	tap := r.Connection("TCP")
	handle, sent := uint32(0), 0
	for sent < 2*capture.DefaultRecorder {
		samples := make([]adscodec.Sample, 2000)
		for i := range samples {
			handle++
			samples[i] = adscodec.Sample{Handle: handle, Time: time.Unix(1_800_000_000, 0)}
		}
		b, err := adscodec.AppendNotification(nil, samples)
		if err != nil {
			t.Fatal(err)
		}
		frame := amsFrame(adscodec.CmdNotification, false, 0, b)
		tap.Record(false, frame)
		sent += len(frame)
	}
	all := r.Recording()
	// 4 MiB, and 8 times what the recorder holds, with 512 bytes for a subscription.
	most := (4<<20 + 8*capture.DefaultRecorder) / 512
	if n := len(all.Subscriptions); n == 0 || n > most || all.Quality.LeftOut == 0 || all.Quality.Complete() {
		t.Errorf("%d subscriptions, at most %d: %+v", n, most, all.Quality)
	}
}

// What a whole Recording keeps goes by the bytes of its ADS messages: 4 MiB and 16 times
// those bytes at most, as LIMITATIONS.md says. Half of that is for the parts of sum
// commands and the subscriptions, which have their own count, and half for the
// exchanges: a request without data has 32 bytes, and its Exchange several times that.
// The recordings here have what keeps the most of both: requests without data, and
// samples of subscriptions that nothing asked for. One is the report of a recorder of the
// default size, the other a file of the largest recorder. All that reading one allocates
// is 4 MiB and 48 times the bytes of its file at most: the lists have their size from a
// count, or grow without a copy. TestReadTakesMemoryOfTheFile of the package that reads
// the files has those of the other formats, with the most packets for their bytes.
func TestRecordingTakesMemoryOfItsSize(t *testing.T) {
	const base, factor, all, peak, stepBytes = recordingBase, recordingKept, recordingFactor, recordingPeak, recordingStep
	for name, mix := range map[string]struct{ size, requests, samples int }{
		"the default":                                 {0, 600, 2000},
		"the default, requests":                       {0, 600, 0},
		"the default, mostly requests":                {0, 3000, 1000},
		"the default, samples":                        {0, 0, 2000},
		"the default, a sample a request":             {0, 2000, 2000},
		"the default, a request and a sample in turn": {0, 1, 1},
		"the default, three samples for a request":    {0, 1, 3},
		"the largest":                                 {capture.MaxRecorder, 600, 2000},
	} {
		size := mix.size
		r := capture.NewRecorder(size)
		tap := r.Connection("TCP")
		handle, id, sent, frames := uint32(0), uint32(0), 0, 0
		for sent+96*frames < cmp.Or(size, capture.DefaultRecorder)*3/4 { // nothing is dropped: a recorder counts 88 bytes for a frame, and its bytes
			frames += mix.requests + 1
			for range mix.requests {
				id++
				frame := amsFrame(adscodec.CmdReadDeviceInfo, false, id, nil)
				tap.Record(true, frame)
				sent += len(frame)
			}
			samples := make([]adscodec.Sample, mix.samples)
			for i := range samples {
				handle++
				samples[i] = adscodec.Sample{Handle: handle, Time: time.Unix(1_800_000_000, 0)}
			}
			b, err := adscodec.AppendNotification(nil, samples)
			if err != nil {
				t.Fatal(err)
			}
			frame := amsFrame(adscodec.CmdNotification, false, 0, b)
			tap.Record(false, frame)
			sent += len(frame)
		}
		var file bytes.Buffer
		if _, err := r.WriteTo(&file); err != nil {
			t.Fatal(err)
		}
		for from, read := range map[string]func() (*capture.Recording, error){
			"the recorder": func() (*capture.Recording, error) { return r.Recording(), nil },
			"its file":     func() (*capture.Recording, error) { return capture.Read(bytes.NewReader(file.Bytes())) },
		} {
			var got *capture.Recording
			var err error
			steps := files.Steps()
			took := measure.Of(func() any { got, err = read(); return got })
			steps = files.Steps() - steps
			if err != nil {
				t.Fatal(err)
			}
			kept, made, most := took.Kept, took.Allocated, base+factor*sent
			atOnce, work := base+peak*file.Len(), int64(file.Len())/stepBytes+16
			t.Logf("%s, from %s: %d bytes of messages in a file of %d: %d exchanges, %d subscriptions, %d left out: %d bytes kept (%.1f times), %d allocated (%.1f times the file), bound %d, %d in use at one time (%.1f times the file, %d looks), %d steps of %d, in %v",
				name, from, sent, file.Len(), len(got.Exchanges), len(got.Subscriptions), got.Quality.LeftOut, kept, float64(kept)/float64(sent), made, float64(made)/float64(file.Len()), most,
				took.Peak, float64(took.Peak)/float64(file.Len()), took.Samples, steps, work, took.Time)
			if len(got.Exchanges) != int(id) || got.Quality.Dropped != 0 || (len(got.Subscriptions) == 0) != (mix.samples == 0) || kept > most || made > base+all*file.Len() {
				t.Errorf("%s, from %s: %d exchanges and %d subscriptions keep %d bytes, of %d allocated, for %d bytes of messages: the bounds are %d and %d",
					name, from, len(got.Exchanges), len(got.Subscriptions), kept, made, sent, most, base+all*file.Len())
			}
			if took.Peak > atOnce || steps > work {
				t.Errorf("%s, from %s: %d bytes in use at one time and %d steps for a file of %d: the bounds are %d and %d", name, from, took.Peak, steps, file.Len(), atOnce, work)
			}
		}
	}
}

// What a Recording takes, as LIMITATIONS.md has it: recordingBase and recordingKept
// times the bytes of its messages kept, recordingBase and recordingFactor times the
// bytes of its file allocated in all, recordingBase and recordingPeak times those in use
// at one time, and a step of reading for recordingStep bytes of the file, and 16: a
// packet, a segment, a message or a part of one.
const (
	recordingBase   = 4 << 20
	recordingKept   = 16
	recordingFactor = 48
	recordingPeak   = 16
	recordingStep   = 8
)

// The figures of LIMITATIONS.md for a recording of MaxFile bytes are those of the
// bounds here.
func TestWorstCaseIsWhatTheDocumentSays(t *testing.T) {
	const file int64 = capture.MaxFile
	measure.Figures(t, "../LIMITATIONS.md", map[string]string{
		"allocated in all":           measure.GiB(recordingBase + recordingFactor*file),
		"kept, and in use at a time": measure.GiB(recordingBase + recordingKept*file),
		"in use at one time":         measure.GiB(recordingBase + recordingPeak*file),
	})
}
