// SPDX-License-Identifier: MIT

package server

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// holds is what a handle stands for.
type holds int

const (
	aSymbol holds = iota
	aSubscription
	aFile // or a search
	kinds
)

// part is a request, or one of those in a sum, as the forwarding looks at it.
type part struct {
	command uint16
	group   uint32
	offset  uint32 // the index offset, where the request has one
	// The handle that it uses: where it is in the frame, and of what. nil without.
	uses   []byte
	kind   holds
	ends   bool // it releases that handle
	repeat bool // the answer has the handle once more: the next file of a search
	// It makes a handle, of what.
	makes bool
	made  holds
	// It is about files in a form that nobody describes: see undescribedFiles.
	undescribed bool
}

// apart is what the forwarding knows about a request.
type apart struct {
	parts []part
	sum   uint32 // the index group of the sum; 0 without
	// What the answer to a sum is compared with.
	items []adscodec.ReadWriteRequest
	bare  bool  // a sum whose answer has no return codes
	most  int64 // the longest answer that the client takes
	size  int   // of the head of each item; their data is behind all heads
	slots []behind
	// The code of each part that the device does not get; nil when it gets all.
	refused []adscodec.ReturnCode

	group, offset uint32 // for the events
	command       uint16
}

// behind is what an item of a sum has behind the heads: the bytes in the request, and those that
// it asks for.
type behind struct {
	data int
	read uint32
}

var (
	errCommand = errors.New("unknown command")
	errInside  = errors.New("a sum in a sum")
	errRelease = errors.New("a handle is released with a write of 4 bytes")
	errFiles   = errors.New("an index group of files whose form is not known")
)

// undescribedFiles tells the index groups of the system service for files whose data is not
// known: those of TwinCAT 2 (100 to 102), and of the present ones the position in a file,
// checksums, copies, directories and the size of an open file (124 to 130 and 135 to 139).
// Some have the handle of an open file, and nothing says where. See docs/adr/0009 and 0013.
func undescribedFiles(id uint32) bool {
	return id >= 100 && id <= 102 || id >= 124 && id <= 130 || id >= 135 && id <= 139
}

func sumGroup(id uint32) bool {
	return id >= adscodec.GroupSumRead && id <= adscodec.GroupSumDeleteNotification
}

// takeApart finds the handles in a request. What it cannot read is refused: a handle in it
// could be that of another client.
func takeApart(h ams.Header, body []byte, most int) (*apart, error) {
	q := &apart{command: h.Command}
	files := h.Target.Port == adscodec.PortSystemService
	add := func(command uint16, group uint32, offset, data []byte) error {
		p, err := onePart(files, command, group, offset, data)
		q.parts = append(q.parts, p)
		return err
	}
	q.group, q.offset = 0, 0
	switch h.Command {
	case adscodec.CmdReadDeviceInfo, adscodec.CmdReadState:
		if len(body) > 0 {
			return nil, fmt.Errorf("%w: %d bytes of data, want none", adscodec.ErrMalformed, len(body))
		}
		return q, add(h.Command, 0, nil, nil)
	case adscodec.CmdWriteControl:
		if _, err := adscodec.ParseWriteControlRequest(body); err != nil {
			return nil, err
		}
		return q, add(h.Command, 0, nil, nil)
	case adscodec.CmdRead:
		r, err := adscodec.ParseReadRequest(body)
		if err != nil {
			return nil, err
		}
		q.group, q.offset = r.Group, r.Offset
		return q, add(h.Command, r.Group, body[4:8], nil)
	case adscodec.CmdWrite:
		r, err := adscodec.ParseWriteRequest(body)
		if err != nil {
			return nil, err
		}
		q.group, q.offset = r.Group, r.Offset
		return q, add(h.Command, r.Group, body[4:8], r.Data)
	case adscodec.CmdAddNotification:
		r, err := adscodec.ParseAddNotificationRequest(body, true) // whether it may be short is for the device to say
		if err != nil {
			return nil, err
		}
		q.group, q.offset = r.Group, r.Offset
		return q, add(h.Command, r.Group, body[4:8], nil)
	case adscodec.CmdDeleteNotification:
		if _, err := adscodec.ParseHandle(body); err != nil {
			return nil, err
		}
		return q, add(h.Command, 0, nil, body)
	case adscodec.CmdReadWrite:
	default:
		return nil, errCommand
	}
	r, err := adscodec.ParseReadWriteRequest(body)
	if err != nil {
		return nil, err
	}
	q.group, q.offset = r.Group, r.Offset
	if !sumGroup(r.Group) {
		return q, add(h.Command, r.Group, body[4:8], r.Data)
	}
	return q, q.takeSum(r, most, func(command uint16, group uint32, offset, data []byte) error {
		if sumGroup(group) {
			return errInside
		}
		return add(command, group, offset, data)
	})
}

// takeSum does it for each part of a sum.
func (q *apart) takeSum(r adscodec.ReadWriteRequest, most int, add func(command uint16, group uint32, offset, data []byte) error) error {
	n := r.Offset
	if r.Group == adscodec.GroupSumRead && n == 0 { // the form without return codes, see sumRequest
		q.bare = true
		n = count32(len(r.Data) / 12)
	}
	if int64(n) > int64(most) {
		return errSumItems
	}
	q.sum, q.most = r.Group, int64(r.ReadLength)
	var all error
	each := func(i, size int, command uint16, group uint32, data []byte, read uint32) {
		q.size, q.slots = size, append(q.slots, behind{len(data), read})
		if err := add(command, group, r.Data[i*size+4:i*size+8], data); err != nil && all == nil {
			all = err
		}
	}
	switch r.Group {
	case adscodec.GroupSumRead, adscodec.GroupSumReadEx, adscodec.GroupSumReadEx2:
		items, err := adscodec.ParseSumReadRequest(r.Data, n)
		if err != nil {
			return err
		}
		for i, p := range items {
			each(i, 12, adscodec.CmdRead, p.Group, nil, p.Length)
		}
	case adscodec.GroupSumWrite:
		items, err := adscodec.ParseSumWriteRequest(r.Data, n)
		if err != nil {
			return err
		}
		for i, p := range items {
			each(i, 12, adscodec.CmdWrite, p.Group, p.Data, 0)
		}
	case adscodec.GroupSumReadWrite:
		items, err := adscodec.ParseSumReadWriteRequest(r.Data, n)
		if err != nil {
			return err
		}
		for i, p := range items {
			each(i, 16, adscodec.CmdReadWrite, p.Group, p.Data, p.ReadLength)
			q.items = append(q.items, adscodec.ReadWriteRequest{ReadLength: p.ReadLength})
		}
	case adscodec.GroupSumAddNotification:
		items, err := adscodec.ParseSumAddNotificationRequest(r.Data, n)
		if err != nil {
			return err
		}
		for i, p := range items {
			each(i, adscodec.AddNotificationLen, adscodec.CmdAddNotification, p.Group, nil, 0)
		}
	default:
		if _, err := adscodec.ParseSumDeleteNotificationRequest(r.Data, n); err != nil {
			return err
		}
		for i := range int(n) {
			q.size, q.slots = 4, append(q.slots, behind{})
			_ = add(adscodec.CmdDeleteNotification, 0, nil, r.Data[i*4:i*4+4]) // it takes any handle
		}
	}
	return all
}

// onePart says which handles a request uses and makes. files is for the port of the system
// service, where the index groups of files are.
func onePart(files bool, command uint16, group uint32, offset, data []byte) (part, error) {
	p := part{command: command, group: group}
	if len(offset) == 4 {
		p.offset = binary.LittleEndian.Uint32(offset)
	}
	switch {
	case command == adscodec.CmdDeleteNotification:
		p.uses, p.kind, p.ends = data, aSubscription, true
		return p, nil
	case command == adscodec.CmdAddNotification:
		p.makes, p.made = true, aSubscription
	case sumGroup(group) && command != adscodec.CmdWriteControl && command != adscodec.CmdReadWrite:
		return p, errInside // no sum has this form
	}
	readWrite := command == adscodec.CmdReadWrite
	switch {
	case group == adscodec.GroupValueByHandle:
		p.uses, p.kind = offset, aSymbol
	case group == adscodec.GroupReleaseHandle:
		if command != adscodec.CmdWrite || len(data) != 4 {
			return p, errRelease
		}
		p.uses, p.kind, p.ends = data, aSymbol, true
	case group == adscodec.GroupHandleByName && readWrite:
		p.makes, p.made = true, aSymbol
	case !files:
	case group == adscodec.GroupFileOpen && readWrite:
		p.makes, p.made = true, aFile
	case group == adscodec.GroupFileClose:
		p.uses, p.kind, p.ends = offset, aFile, true
	case group == adscodec.GroupFileRead || group == adscodec.GroupFileWrite:
		p.uses, p.kind = offset, aFile
	case group == adscodec.GroupFileFind && len(data) > 0:
		p.makes, p.made = true, aFile
	case group == adscodec.GroupFileFind:
		p.uses, p.kind, p.repeat = offset, aFile, true
	case undescribedFiles(group):
		p.undescribed = true
	}
	return p, nil
}

// known fails for a request that can have a handle which nobody finds. Clients of a device
// on another machine share a connection to it, so such a handle could be that of another one.
func (q *apart) known() error {
	if slices.ContainsFunc(q.parts, func(p part) bool { return p.undescribed }) {
		return errFiles
	}
	return nil
}

// These are what [Observe] permits, besides the commands without an index group. An index
// group that is not in a list is refused.
var (
	observedReads = []uint32{
		adscodec.GroupValueByHandle, adscodec.GroupSymbolVersion, adscodec.GroupSymbolUpload, adscodec.GroupUploadInfo,
		adscodec.GroupTypeUpload, adscodec.GroupUploadInfo2, adscodec.GroupDeviceState,
		adscodec.GroupMemory, adscodec.GroupMemoryBit, adscodec.GroupMemorySize, adscodec.GroupRetain, adscodec.GroupRetainSize,
		adscodec.GroupData, adscodec.GroupDataSize, adscodec.GroupInput, adscodec.GroupInputBit, adscodec.GroupInputSize,
		adscodec.GroupOutput, adscodec.GroupOutputBit, adscodec.GroupOutputSize,
	}
	observedReadWrites = []uint32{
		adscodec.GroupHandleByName, adscodec.GroupValueByName, adscodec.GroupInfoByName, adscodec.GroupInfoByNameEx, adscodec.GroupTypeByName,
	}
)

// observedRead reports whether a Read of an index group is one that [Observe] permits
// without a rule for the group.
func observedRead(group uint32) bool {
	bit := group >= adscodec.GroupDataBit0 && group < adscodec.GroupDataBit0+8
	return bit || slices.Contains(observedReads, group)
}

// observes reports whether [Observe] permits every part. more has the index groups of the
// rule.
func (q *apart) observes(more []uint32) bool {
	for _, p := range q.parts {
		ok := false
		switch p.command {
		case adscodec.CmdReadDeviceInfo, adscodec.CmdReadState, adscodec.CmdDeleteNotification:
			ok = true
		case adscodec.CmdRead, adscodec.CmdAddNotification:
			ok = observedRead(p.group) || slices.Contains(more, p.group)
		case adscodec.CmdWrite:
			ok = p.group == adscodec.GroupReleaseHandle
		case adscodec.CmdReadWrite:
			ok = slices.Contains(observedReadWrites, p.group)
		}
		if !ok {
			return false
		}
	}
	return true
}

// changes reports whether the request may change the device: everything that [Observe] does
// not permit, but a read.
func (q *apart) changes() bool {
	return slices.ContainsFunc(q.parts, func(p part) bool { return p.command != adscodec.CmdRead && p.command != adscodec.CmdAddNotification }) && !q.observes(nil)
}

// refuse notes that the device does not get a part. It returns false when the client cannot
// be told for that part alone: then nothing is sent.
func (q *apart) refuse(i int, code adscodec.ReturnCode) bool {
	if q.sum == 0 || q.bare {
		return false
	}
	if q.refused == nil {
		q.refused = make([]adscodec.ReturnCode, len(q.parts))
	}
	q.refused[i] = code
	return true
}

func (q *apart) left(i int) bool { return q.refused != nil && q.refused[i] != adscodec.CodeOK }

// head is how long the head of each item is in the answer, and filled whether an item has as
// many bytes behind the heads as it asked for, whatever it read.
func (q *apart) head() (n int, filled bool) {
	switch q.sum {
	case adscodec.GroupSumRead:
		return 4, true
	case adscodec.GroupSumWrite, adscodec.GroupSumDeleteNotification:
		return 4, false
	}
	return 8, q.sum == adscodec.GroupSumReadEx
}

// longest is the length of the longest answer to the parts for which ok is true.
func (q *apart) longest(ok func(i int) bool) int64 {
	head, _ := q.head()
	n := int64(0)
	for i, s := range q.slots {
		if ok(i) {
			n += int64(head) + int64(s.read)
		}
	}
	return n
}

// leaveOut takes the refused parts out of the frame, and returns what is left of it.
func (q *apart) leaveOut(h ams.Header, b []byte) (ams.Header, []byte) {
	const before = ams.HeaderLen + 16
	from := before + len(q.slots)*q.size // the data of an item
	heads, data, n := b[:before], []byte(nil), uint32(0)
	for i, s := range q.slots {
		if !q.left(i) {
			at := before + i*q.size
			heads = append(heads, b[at:at+q.size]...) // never beyond at
			data = append(data, b[from:from+s.data]...)
			n++
		}
		from += s.data
	}
	b = append(heads, data...)
	f := b[ams.HeaderLen:]
	binary.LittleEndian.PutUint32(f[4:], n)
	binary.LittleEndian.PutUint32(f[8:], uint32(q.most-q.longest(q.left)))
	binary.LittleEndian.PutUint32(f[12:], count32(len(f)-16))
	h.Length = count32(len(f))
	return h, b
}

// putBack makes the answer to the whole sum from that to the parts which the device got.
func (q *apart) putBack(b []byte) ([]byte, error) {
	head, filled := q.head()
	n := 0
	for i := range q.slots {
		if !q.left(i) {
			n += head
		}
	}
	if len(b) < n {
		return nil, fmt.Errorf("%w: %d bytes in the answer to a sum, want %d or more", adscodec.ErrMalformed, len(b), n)
	}
	heads, data := b[:n], b[n:]
	// The answer to 0xF083 has one of two forms (docs/STANDARDS.md). A device that sends only
	// the bytes it announces gets no others put between them.
	lengths := q.sum == adscodec.GroupSumReadEx
	if lengths && int64(len(data)) != q.longest(func(i int) bool { return !q.left(i) })-int64(n) {
		filled = false
	}
	var out, tail []byte
	for i, s := range q.slots {
		if q.left(i) {
			out = binary.LittleEndian.AppendUint32(out, uint32(q.refused[i]))
			if filled && lengths {
				// The length of its bytes, as for an item that failed in this server.
				out = binary.LittleEndian.AppendUint32(out, s.read)
			} else {
				out = append(out, make([]byte, head-4)...)
			}
			if filled {
				tail = append(tail, make([]byte, s.read)...)
			}
			continue
		}
		size := uint32(0)
		switch {
		case filled:
			size = s.read
		case head == 8 && q.sum != adscodec.GroupSumAddNotification:
			size = handleIn(heads[4:])
		}
		if uint64(size) > uint64(len(data)) {
			return nil, fmt.Errorf("%w: an item of %d bytes in the answer to a sum, %d left", adscodec.ErrMalformed, size, len(data))
		}
		out, tail = append(out, heads[:head]...), append(tail, data[:size]...)
		heads, data = heads[head:], data[size:]
	}
	return append(append(out, tail...), data...), nil // what is left over is for the client to see
}

// counted is the body of an answer to a ReadWrite that did not fail.
func counted(b []byte) []byte {
	body := adscodec.AppendResult(make([]byte, 0, 8+len(b)), adscodec.CodeOK)
	return append(binary.LittleEndian.AppendUint32(body, count32(len(b))), b...)
}

// refusedAll is the answer when the device gets no part, without the return code.
func (q *apart) refusedAll() []byte {
	b, _ := q.putBack(nil)
	return counted(b)[4:]
}

// forgetFrame lets go of the request, whose frame is sent.
func (q *apart) forgetFrame() {
	for i := range q.parts {
		q.parts[i].uses = nil
	}
}

// answered is the answer to one part. handle is where that of a part which makes one is.
type answered struct {
	code   adscodec.ReturnCode
	handle []byte
}

// answers reads the answer to the request: the return code for each part, and the handles.
// A request that failed as a whole has the same code for all. The body that it returns is
// another one when the device did not get every part.
func (q *apart) answers(h ams.Header, body []byte) (adscodec.ReturnCode, []answered, []byte, error) {
	all := make([]answered, len(q.parts))
	code, rest := adscodec.ReturnCode(h.ErrorCode), []byte(nil)
	if code == adscodec.CodeOK {
		var err error
		if code, rest, err = adscodec.SplitResult(body); err != nil {
			return 0, nil, nil, err
		}
	}
	if code != adscodec.CodeOK {
		for i := range all {
			all[i].code = code
		}
		return code, all, body, nil
	}
	if q.command == adscodec.CmdReadWrite {
		var err error
		if rest, err = adscodec.ParseCounted(rest); err != nil {
			return 0, nil, nil, err
		}
	}
	if q.refused != nil {
		var err error
		if rest, err = q.putBack(rest); err != nil {
			return 0, nil, nil, err
		}
		body = counted(rest)
		rest = body[8:]
	}
	switch q.sum {
	case 0:
		all[0].handle = rest
	case adscodec.GroupSumWrite, adscodec.GroupSumDeleteNotification:
		results, err := adscodec.ParseSumWriteAnswer(rest, len(all))
		if err != nil {
			return 0, nil, nil, err
		}
		for i, r := range results {
			all[i].code = r.Code
		}
	case adscodec.GroupSumAddNotification:
		results, err := adscodec.ParseSumHandles(rest, len(all))
		if err != nil {
			return 0, nil, nil, err
		}
		for i, r := range results {
			all[i] = answered{r.Code, rest[i*8+4 : i*8+8]}
		}
	case adscodec.GroupSumReadWrite:
		results, err := adscodec.ParseSumReadWriteAnswer(rest, q.items)
		if err != nil {
			return 0, nil, nil, err
		}
		for i, r := range results {
			all[i] = answered{r.Code, r.Data}
		}
	}
	for i, p := range q.parts {
		if (p.makes || p.repeat) && all[i].code == adscodec.CodeOK {
			// There can be more behind it: what is known about a file that was found, or the
			// type of a symbol when the client has room for it.
			if n := len(all[i].handle); n < 4 {
				return 0, nil, nil, fmt.Errorf("%w: a handle of %d bytes", adscodec.ErrMalformed, n)
			}
		}
	}
	return code, all, body, nil
}

func handleIn(b []byte) uint32     { return binary.LittleEndian.Uint32(b) }
func putHandle(b []byte, n uint32) { binary.LittleEndian.PutUint32(b, n) }
