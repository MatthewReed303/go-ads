// SPDX-License-Identifier: MIT

// Package capture says what a recording of ADS traffic has in it: who talks to whom, the
// requests with their answers and times, the errors, and the variables behind the handles.
//
//	r, err := capture.Open("problem.pcapng")
//	for _, e := range r.Exchanges {
//		if e.Failed() {
//			fmt.Println(e.Frame, e.Device, e.Operation(), e.Name, e.Code)
//		}
//	}
//
// It reads pcap, pcapng and Network Monitor files, opens no connection and needs no rights.
// Traffic in TLS stays closed. It is experimental; see docs/adr/0019-analysis-of-captures.md.
//
// # Security
//
// A recording can have values of a plant and, in the request for a route, the user name and
// password of a device in clear. [Recording.Logins] says where. This package never returns
// what is in such a datagram. A file is not trusted: what is kept of it is limited.
package capture

import (
	"encoding/binary"
	"io"
	"net/netip"
	"os"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/capture"
)

// MaxFile is the size of the largest file that is read.
const MaxFile = capture.MaxFile

// MaxItems is how many parts of sum commands and subscriptions a [Recording] keeps, both
// together. A recording that is small keeps fewer: they take no more memory than 4 MiB and
// 8 times the bytes of its ADS messages, where a subscription counts as 512 bytes and a
// part of a sum command as 96. What has no room is counted in [Quality].LeftOut.
const MaxItems = 1 << 20

// ErrFormat reports a file that is no recording, or a damaged one.
var ErrFormat = capture.ErrFormat

// Recording is what a file has of ADS.
type Recording struct {
	Start, End time.Time // of the first and the last message; zero without one

	Exchanges     []Exchange     // in the order of the requests
	Subscriptions []Subscription // in the order in which they were first seen

	// Reconstructed tells that this is from a [Recorder], or from a file of one, and not from a
	// network. The times then are those in the program: from giving a request to the connection
	// until all of the answer was read. They have the network, TLS and the transport in them.
	Reconstructed bool

	// Quality says what could not be read.
	Quality Quality

	// Datagrams are those of the discovery protocol, and Logins the packets with a request
	// for a route, which has a user name and a password in clear.
	Datagrams int
	Logins    []int
}

// Quality counts what is missing in a recording, or was not read.
type Quality struct {
	Packets  int
	Messages int            // of AMS
	Other    map[string]int // packets without ADS, by the reason

	Repeated   int // bytes that were sent again
	Gaps       int // directions of a connection with bytes missing; nothing is read after that
	Conflicts  int // the same, with bytes that are no AMS or were sent twice with other content
	Incomplete int // directions that end in the middle of a message

	Unanswered  int // requests without an answer here; it can have come after the recording
	Unrequested int // answers without a request here
	Malformed   int // messages that are not as their command says, and frames too short for an AMS header
	Unknown     int // samples for a subscription from before the recording
	LeftOut     int // parts of sum commands, subscriptions and their samples over [MaxItems]
	Dropped     int // frames that a [Recorder] had no more room for
}

// Complete tells whether nothing is known to be missing: all was read, nothing was dropped,
// and each request and answer has its other part. A subscription from before the start, and a
// request that was still waiting at the end, make a recording incomplete too.
func (q *Quality) Complete() bool {
	return q.Gaps+q.Conflicts+q.Incomplete+q.Unanswered+q.Unrequested+q.Malformed+q.Unknown+q.LeftOut+q.Dropped == 0
}

// Exchange is a request with its answer.
type Exchange struct {
	// Frame and AnswerFrame are the numbers of the packets that completed them, as Wireshark
	// counts. One of them can be 0: that part is not in the recording.
	Frame, AnswerFrame int

	Time time.Time // of the request, or of the answer without one
	// Took is from the request to the answer, as it was seen where the recording was made:
	// the network can be in it. It is negative when the clock went back.
	Took time.Duration

	Connection     int // number of the TCP connection, or -1 for a recording without TCP
	Client, Device ams.Addr
	ClientIP       netip.Addr // zero without TCP
	DeviceIP       netip.Addr

	Command       uint16 // such as [adscodec.CmdRead]
	Group, Offset uint32 // for the commands that have them
	// Name is that of the symbol, as far as the recording says it: in the request itself, or
	// in the earlier one that gave the handle.
	Name string

	Sent, Received int                 // bytes of ADS data
	Code           adscodec.ReturnCode // of the header or of the answer
	Items          []Item              // the parts of a sum command

	// Request and Answer are the ADS data. They can have values of a plant.
	Request, Answer []byte
}

// Item is a part of a sum command.
type Item struct {
	Group, Offset uint32
	Name          string
	Code          adscodec.ReturnCode
}

// Subscription is a notification and its samples.
type Subscription struct {
	Client, Device ams.Addr
	Handle         uint32

	// Requested tells whether the recording has the request for it, which says these.
	Requested     bool
	Group, Offset uint32
	Name          string
	Cycle         time.Duration

	Frame       int // of the request, or of the first sample when it began before
	Samples     int
	Bytes       int
	First, Last time.Time // of the samples, by the clock of the device
	Ended       bool      // the client ended it
}

// Answered tells whether the recording has both parts.
func (e *Exchange) Answered() bool { return e.Frame != 0 && e.AnswerFrame != 0 }

// Failed tells whether the device refused it, or a part of it.
func (e *Exchange) Failed() bool {
	if e.Code != adscodec.CodeOK {
		return true
	}
	for _, i := range e.Items {
		if i.Code != adscodec.CodeOK {
			return true
		}
	}
	return false
}

// Open reads a file.
func Open(name string) (*Recording, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return Read(f)
}

// Read reads a recording.
func Read(r io.Reader) (*Recording, error) {
	f, err := capture.Read(r)
	if err != nil {
		return nil, err
	}
	return newReader(f, MaxItems).read(), nil
}

func addr(a capture.Addr) ams.Addr {
	return ams.Addr{NetID: ams.NetID(a[:6]), Port: binary.LittleEndian.Uint16(a[6:])}
}
