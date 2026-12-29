// SPDX-License-Identifier: MIT

package capture

import (
	"bytes"
	"io"
	"math"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// Sizes of a [Recorder].
const (
	DefaultRecorder = 4 << 20
	MaxRecorder     = 32 << 20
)

// frameCost is what a frame takes besides its bytes, here and in a file.
const frameCost = 112

// Recorder keeps the last traffic of one or more clients in memory: see
// client.WithRecorder. It gives the same report as a file, while the clients
// run, and writes a file that Wireshark reads. It is safe for concurrent use.
//
// It has what the clients sent and received, before TLS and without the framing
// of MQTT or a serial line. When it is full, the oldest frames go. The requests
// that made handles and subscriptions stay longer, in a quarter of the memory, so
// that a report has the names of variables after days, too.
//
// It holds the values that were read and written, also those that TLS protected. The report
// leaves them out, and has names, addresses, sizes, times and errors. Only
// [Recorder.WriteTo] gives them away.
type Recorder struct {
	max int

	mu          sync.Mutex
	connections int
	recent      frames
	opening     frames           // older ones, that say what a handle stands for
	open        map[request]bool // requests of that kind without an answer yet
	dropped     int
	now         func() time.Time
	room        uint64 // of a test: the interfaces that a file can have, when it is not 0
}

// request names a request of a connection.
type request struct {
	connection int
	id         uint32
}

type frame struct {
	at        time.Time
	of        request
	sent      bool
	opening   bool
	data      []byte
	transport string
}

// frames is a queue with the size of what is in it.
type frames struct {
	all  []frame
	size int
}

func (f *frames) push(x frame) {
	f.all = append(f.all, x)
	f.size += len(x.data) + frameCost
}

func (f *frames) pop() frame {
	x := f.all[0]
	f.all[0] = frame{}
	f.all = f.all[1:]
	f.size -= len(x.data) + frameCost
	return x
}

// NewRecorder returns a Recorder that keeps up to size bytes: 0 is
// [DefaultRecorder], and more than [MaxRecorder] is that.
func NewRecorder(size int) *Recorder {
	if size <= 0 {
		size = DefaultRecorder
	}
	return &Recorder{max: min(size, MaxRecorder), open: map[request]bool{}, now: time.Now}
}

// Tap records one connection. It is safe for concurrent use.
type Tap struct {
	r         *Recorder
	n         int
	transport string
}

// Connection returns a Tap for a new connection. transport is a name for a file, such as
// "TLS". A client does this itself.
func (r *Recorder) Connection(transport string) *Tap {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.connections++
	return &Tap{r, r.connections - 1, transport}
}

// Record keeps a copy of an AMS frame, from its AMS header on, with the time of
// now. sent tells that the client sent it. One that is no whole frame counts as dropped.
func (t *Tap) Record(sent bool, data []byte) {
	r := t.r
	h, err := ams.ParseHeader(data)
	whole := err == nil && int64(len(data)) == ams.HeaderLen+int64(h.Length) && uint64(len(data)) <= math.MaxUint32 // the length in front of a frame has 32 bits
	data = slices.Clone(data)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !whole {
		r.dropped++
		return
	}
	x := frame{at: r.now(), of: request{t.n, h.InvokeID}, sent: sent, data: data, transport: t.transport}
	if h.StateFlags&adscodec.FlagResponse == 0 {
		if x.opening = opens(h.Command, data[ams.HeaderLen:]); x.opening {
			r.open[x.of] = true
		}
	} else if r.open[x.of] {
		x.opening = true
		delete(r.open, x.of)
	}
	r.recent.push(x)
	for r.recent.size+r.opening.size > r.max && len(r.recent.all) > 0 {
		r.retire(r.recent.pop())
	}
}

// opens tells whether a request gives a handle or a subscription.
func opens(command uint16, data []byte) bool {
	switch command {
	case adscodec.CmdAddNotification:
		return true
	case adscodec.CmdReadWrite:
		q, err := adscodec.ParseReadWriteRequest(data)
		return err == nil && (q.Group == adscodec.GroupHandleByName || q.Group == adscodec.GroupSumReadWrite || q.Group == adscodec.GroupSumAddNotification)
	}
	return false
}

// retire keeps a frame that says what a handle is, and drops others.
func (r *Recorder) retire(x frame) {
	if !x.opening {
		r.dropped++
		return
	}
	r.opening.push(x)
	for r.opening.size > r.max/4 {
		delete(r.open, r.opening.pop().of)
		r.dropped++
	}
}

// Recording says what the traffic so far has in it. [Quality].Dropped counts the frames
// that are not in it any more. The report has no Request and Answer of an [Exchange], since
// they have values, and no IP addresses, since they are not known.
func (r *Recorder) Recording() *Recording {
	b, dropped, _ := r.file()          // what has no place in a file counts as dropped
	all, _ := Read(bytes.NewReader(b)) // it reads what writer makes
	all.Quality.Dropped = dropped
	for i := range all.Exchanges {
		e := &all.Exchanges[i]
		e.Request, e.Answer = nil, nil
		e.ClientIP, e.DeviceIP = netip.Addr{}, netip.Addr{}
	}
	return all
}

// WriteTo writes the frames, with the values in them, as a pcapng file that Wireshark, [Read]
// and adsctl read. The numbers of its packets are those of [Recorder.Recording] at that time.
//
// It is no recording of a network, and says so in its comment, which Wireshark shows in the
// properties of the file. Only the AMS frames are those of the traffic. The TCP connections
// around them are made up, between two addresses of the loopback network, and the interface
// names the transport.
func (r *Recorder) WriteTo(w io.Writer) (int64, error) {
	b, _, err := r.file()
	if err != nil {
		return 0, err // no file that looks whole and is not
	}
	n, err := w.Write(b)
	return int64(n), err
}

// file makes the file of the frames. With an error, it has the frames before the one
// that had no place, and dropped counts the others too.
func (r *Recorder) file() (b []byte, dropped int, err error) {
	r.mu.Lock()
	all := slices.Concat(r.opening.all, r.recent.all) // the bytes of a frame never change
	dropped = r.dropped
	r.mu.Unlock()
	w := newWriter()
	if r.room != 0 {
		w.room = r.room
	}
	for i := range all {
		if !w.frame(&all[i]) {
			dropped++
		}
	}
	return w.b, dropped, w.err
}
