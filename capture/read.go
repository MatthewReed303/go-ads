// SPDX-License-Identifier: MIT

package capture

import (
	"bytes"
	"encoding/binary"
	"slices"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/capture"
)

// handle is what a number stands for: that of a symbol, or of a notification.
type handle struct {
	client, device ams.Addr
	number         uint32
}

type reader struct {
	f       *capture.File
	r       *Recording
	names   map[handle]string
	watched map[handle]int // places in r.Subscriptions
	items   int            // that can still be kept
	memory  int            // that they can still take, by the estimates below
}

// A part of a sum command and a subscription are small in a recording and larger here:
// a sample of a subscription that the recording has no request for takes 8 bytes of a
// frame, and makes a Subscription. So what is kept of them is bounded by the bytes of
// the messages too: itemsBase and itemsFactor times those bytes, in the estimates
// subscriptionMemory and itemMemory, which have the room that a growing list and the
// index of the subscriptions take while they are made.
const (
	itemsBase          = 4 << 20
	itemsFactor        = 8
	subscriptionMemory = 512
	itemMemory         = 96
)

func newReader(f *capture.File, items int) *reader {
	memory := itemsBase
	for i := range f.Messages {
		memory += itemsFactor * len(f.Messages[i].Data)
	}
	return &reader{f: f, r: &Recording{}, names: map[handle]string{}, watched: map[handle]int{}, items: items, memory: memory}
}

// A datagram of the discovery protocol: four bytes that are always the same, an invoke ID, and
// the service.
const (
	serviceAt    = 8
	serviceRoute = 6
)

func (r *reader) read() *Recording {
	q := &r.r.Quality
	*q = Quality{Packets: r.f.Packets, Other: r.f.Other, Repeated: r.f.Repeated, Gaps: r.f.Gaps, Conflicts: r.f.Conflicts, Incomplete: r.f.Incomplete}
	r.r.Reconstructed = r.f.Reconstructed
	exchanges, short := r.f.Exchanges()
	q.Malformed = short + r.f.Short // those without room for an AMS header are no messages
	// What a message says holds from its place in the file on, so answers and samples are
	// looked at in that order, and requests when they come.
	// For each message the exchange that it is the request of, or the answer of when it
	// is negative, counted from 1: two numbers for a message, and no table that grows.
	of := make([]int32, len(r.f.Messages))
	r.r.Exchanges = make([]Exchange, len(exchanges))
	for i, e := range exchanges {
		if e.Request != nil {
			of[e.RequestAt] = int32(i + 1)
		}
		if e.Response != nil {
			of[e.ResponseAt] = -int32(i + 1)
		}
	}
	for i := range r.f.Messages {
		m := &r.f.Messages[i]
		if r.r.Start.IsZero() || m.Time.Before(r.r.Start) {
			r.r.Start = m.Time
		}
		if m.Time.After(r.r.End) {
			r.r.End = m.Time
		}
		if m.UDP {
			r.datagram(m)
			continue
		}
		q.Messages++
		if n := of[i]; n > 0 {
			r.request(&r.r.Exchanges[n-1], m)
		} else if n < 0 {
			r.answer(&r.r.Exchanges[-n-1], m)
		} else if len(m.Data) >= capture.HeaderLen {
			r.samples(m)
		}
	}
	// A list that was doubled can have room for as many again: it is kept as long as
	// it is.
	if list := r.r.Subscriptions; cap(list)-len(list) > len(list)/4 {
		r.r.Subscriptions = slices.Clone(list)
	}
	for _, s := range r.r.Subscriptions {
		if !s.Requested {
			q.Unknown += s.Samples
		}
	}
	for i := range r.r.Exchanges {
		switch e := &r.r.Exchanges[i]; {
		case e.AnswerFrame == 0:
			q.Unanswered++
		case e.Frame == 0:
			q.Unrequested++
		}
	}
	return r.r
}

func (r *reader) datagram(m *capture.Message) {
	r.r.Datagrams++
	if len(m.Data) >= serviceAt+4 && binary.LittleEndian.Uint32(m.Data[serviceAt:]) == serviceRoute {
		r.r.Logins = append(r.r.Logins, m.Frame)
	}
}

func (r *reader) malformed(err error) bool {
	if err != nil {
		r.r.Quality.Malformed++
	}
	return err != nil
}

// begin fills in what a request and an answer without one have in common.
func begin(e *Exchange, m *capture.Message) {
	k := m.Key()
	e.Time, e.Connection, e.Command = m.Time, m.Stream, k.Command
	e.Client, e.Device = addr(k.Client), addr(k.Device)
	e.ClientIP, e.DeviceIP = m.Src.Addr(), m.Dst.Addr()
	if m.Response() {
		e.ClientIP, e.DeviceIP = e.DeviceIP, e.ClientIP
	}
}

func (r *reader) request(e *Exchange, m *capture.Message) {
	begin(e, m)
	e.Frame, e.Request = m.Frame, m.Data[capture.HeaderLen:]
	e.Sent = len(e.Request)
	var err error
	switch e.Command {
	case adscodec.CmdRead:
		var q adscodec.ReadRequest
		q, err = adscodec.ParseReadRequest(e.Request)
		r.place(e, q.Group, q.Offset, nil)
	case adscodec.CmdWrite:
		var q adscodec.WriteRequest
		q, err = adscodec.ParseWriteRequest(e.Request)
		r.place(e, q.Group, q.Offset, q.Data)
		r.release(e, q)
	case adscodec.CmdReadWrite:
		var q adscodec.ReadWriteRequest
		if q, err = adscodec.ParseReadWriteRequest(e.Request); err == nil {
			r.place(e, q.Group, q.Offset, q.Data)
			err = r.parts(e, q)
		}
	case adscodec.CmdAddNotification:
		var q adscodec.AddNotificationRequest
		q, err = adscodec.ParseAddNotificationRequest(e.Request, true)
		r.place(e, q.Group, q.Offset, nil)
	}
	r.malformed(err)
}

func (r *reader) place(e *Exchange, group, offset uint32, data []byte) {
	e.Group, e.Offset = group, offset
	e.Name = r.name(e, group, offset, data)
}

// name is what the recording calls the memory at a place.
func (r *reader) name(e *Exchange, group, offset uint32, data []byte) string {
	switch group {
	case adscodec.GroupHandleByName, adscodec.GroupValueByName, adscodec.GroupInfoByName, adscodec.GroupInfoByNameEx, adscodec.GroupTypeByName:
		name, _, _ := bytes.Cut(data, []byte{0})
		return string(name)
	case adscodec.GroupValueByHandle:
		return r.names[handle{e.Client, e.Device, offset}]
	case adscodec.GroupReleaseHandle:
		if len(data) == 4 {
			return r.names[handle{e.Client, e.Device, binary.LittleEndian.Uint32(data)}]
		}
	}
	return ""
}

func (r *reader) release(e *Exchange, q adscodec.WriteRequest) {
	if q.Group == adscodec.GroupReleaseHandle && len(q.Data) == 4 {
		delete(r.names, handle{e.Client, e.Device, binary.LittleEndian.Uint32(q.Data)})
	}
}

// room takes the place of one part of a sum command or of one subscription, and the memory
// that it is estimated to take. Without room it counts what is left out.
func (r *reader) room(memory int) bool {
	if r.items == 0 || r.memory < memory {
		r.r.Quality.LeftOut++
		return false
	}
	r.items--
	r.memory -= memory
	return true
}

// add keeps a part of a sum command, as far as there is room.
func (r *reader) add(e *Exchange, group, offset uint32, data []byte) {
	if !r.room(itemMemory) {
		return
	}
	e.Items = append(e.Items, Item{Group: group, Offset: offset, Name: r.name(e, group, offset, data)})
}

// parts takes a sum command apart. Its offset is how many parts it has.
func (r *reader) parts(e *Exchange, q adscodec.ReadWriteRequest) error {
	switch q.Group {
	case adscodec.GroupSumRead, adscodec.GroupSumReadEx, adscodec.GroupSumReadEx2:
		all, err := adscodec.ParseSumReadRequest(q.Data, q.Offset)
		for _, i := range all {
			r.add(e, i.Group, i.Offset, nil)
		}
		return err
	case adscodec.GroupSumWrite:
		all, err := adscodec.ParseSumWriteRequest(q.Data, q.Offset)
		for _, i := range all {
			r.add(e, i.Group, i.Offset, i.Data)
			r.release(e, i)
		}
		return err
	case adscodec.GroupSumReadWrite:
		all, err := adscodec.ParseSumReadWriteRequest(q.Data, q.Offset)
		for _, i := range all {
			r.add(e, i.Group, i.Offset, i.Data)
		}
		return err
	case adscodec.GroupSumAddNotification:
		all, err := adscodec.ParseSumAddNotificationRequest(q.Data, q.Offset)
		for _, i := range all {
			r.add(e, i.Group, i.Offset, nil)
		}
		return err
	}
	return nil
}

func (r *reader) answer(e *Exchange, m *capture.Message) {
	if e.Frame == 0 {
		begin(e, m)
	} else {
		e.Took = m.Time.Sub(e.Time)
	}
	e.AnswerFrame, e.Answer = m.Frame, m.Data[capture.HeaderLen:]
	e.Received = len(e.Answer)
	if h, _ := ams.ParseHeader(m.Data[capture.HeaderLen-ams.HeaderLen:]); h.ErrorCode != 0 { // it has its length
		e.Code = adscodec.ReturnCode(h.ErrorCode)
		return
	}
	code, data, err := adscodec.SplitResult(e.Answer)
	e.Code = code
	if r.malformed(err) || code != adscodec.CodeOK || e.Frame == 0 {
		return
	}
	switch e.Command {
	case adscodec.CmdReadWrite:
		data, err = adscodec.ParseCounted(data)
		if q, bad := adscodec.ParseReadWriteRequest(e.Request); err == nil && bad == nil { // a bad one was counted with the request
			err = r.given(e, q, data)
		}
	case adscodec.CmdAddNotification:
		var n uint32
		if n, err = adscodec.ParseHandle(data); err == nil {
			q, _ := adscodec.ParseAddNotificationRequest(e.Request, true) // it was looked at with the request
			r.subscribed(e, n, q, e.Name)
		}
	case adscodec.CmdDeleteNotification:
		if n, err := adscodec.ParseHandle(e.Request); err == nil {
			r.unsubscribed(e, n)
		}
	}
	r.malformed(err)
}

// symbolHandle returns the handle of a symbol. When the client has room for it, the size and
// the type of the symbol come after it.
func symbolHandle(b []byte) (uint32, error) { return adscodec.ParseHandle(b[:min(len(b), 4)]) }

// given takes the answer of a ReadWrite: a handle, or the results of a sum command.
func (r *reader) given(e *Exchange, q adscodec.ReadWriteRequest, data []byte) error {
	if e.Group == adscodec.GroupHandleByName {
		n, err := symbolHandle(data)
		if err == nil {
			r.names[handle{e.Client, e.Device, n}] = e.Name
		}
		return err
	}
	var err error
	var results []adscodec.SumResult
	switch e.Group {
	case adscodec.GroupSumRead, adscodec.GroupSumReadEx, adscodec.GroupSumReadEx2:
		all, _ := adscodec.ParseSumReadRequest(q.Data, q.Offset)
		parse := map[uint32]func([]byte, []adscodec.ReadRequest) ([]adscodec.SumResult, error){
			adscodec.GroupSumRead: adscodec.ParseSumReadAnswer, adscodec.GroupSumReadEx: adscodec.ParseSumReadExAnswer, adscodec.GroupSumReadEx2: adscodec.ParseSumReadEx2Answer,
		}[e.Group]
		results, err = parse(data, all)
	case adscodec.GroupSumWrite, adscodec.GroupSumDeleteNotification:
		results, err = adscodec.ParseSumWriteAnswer(data, int(q.Offset))
		if e.Group == adscodec.GroupSumDeleteNotification && err == nil {
			all, _ := adscodec.ParseSumDeleteNotificationRequest(q.Data, q.Offset)
			for i, n := range all {
				if results[i].Code == adscodec.CodeOK {
					r.unsubscribed(e, n)
				}
			}
		}
	case adscodec.GroupSumReadWrite:
		all, _ := adscodec.ParseSumReadWriteRequest(q.Data, q.Offset)
		results, err = adscodec.ParseSumReadWriteAnswer(data, all)
		for i, s := range results {
			if n, bad := symbolHandle(s.Data); bad == nil && all[i].Group == adscodec.GroupHandleByName && s.Code == adscodec.CodeOK {
				r.names[handle{e.Client, e.Device, n}] = r.name(e, all[i].Group, 0, all[i].Data)
			}
		}
	case adscodec.GroupSumAddNotification:
		all, _ := adscodec.ParseSumAddNotificationRequest(q.Data, q.Offset)
		var given []adscodec.SumHandle
		given, err = adscodec.ParseSumHandles(data, len(all))
		for i, g := range given {
			results = append(results, adscodec.SumResult{Code: g.Code})
			if g.Code == adscodec.CodeOK {
				r.subscribed(e, g.Handle, all[i], r.name(e, all[i].Group, all[i].Offset, nil))
			}
		}
	}
	for i := range min(len(results), len(e.Items)) {
		e.Items[i].Code = results[i].Code
	}
	return err
}

func (r *reader) subscribed(e *Exchange, n uint32, q adscodec.AddNotificationRequest, name string) {
	k := handle{e.Client, e.Device, n}
	i, ok := r.watched[k]
	if !ok || r.r.Subscriptions[i].Requested || r.r.Subscriptions[i].Frame < e.Frame {
		if !r.room(subscriptionMemory) {
			return
		}
		i = len(r.r.Subscriptions)
		r.watched[k] = i
		r.r.Subscriptions = push(r.r.Subscriptions, Subscription{Client: e.Client, Device: e.Device, Handle: n})
	} // else a device sent the first sample before this answer
	s := &r.r.Subscriptions[i]
	s.Requested, s.Group, s.Offset, s.Name, s.Cycle, s.Frame = true, q.Group, q.Offset, name, q.Cycle, e.Frame
}

func (r *reader) unsubscribed(e *Exchange, n uint32) {
	k := handle{e.Client, e.Device, n}
	if i, ok := r.watched[k]; ok {
		r.r.Subscriptions[i].Ended = true
		delete(r.watched, k)
	}
}

func (r *reader) samples(m *capture.Message) {
	n, err := adscodec.ParseNotification(m.Data[capture.HeaderLen:], true)
	if r.malformed(err) {
		return
	}
	client, device := addr(m.Target()), addr(m.Source())
	for s := range n.Samples() {
		k := handle{client, device, s.Handle}
		i, ok := r.watched[k]
		if !ok {
			if !r.room(subscriptionMemory) {
				continue
			}
			i = len(r.r.Subscriptions)
			r.watched[k] = i
			r.r.Subscriptions = push(r.r.Subscriptions, Subscription{Client: client, Device: device, Handle: s.Handle, Frame: m.Frame})
		}
		w := &r.r.Subscriptions[i]
		if w.Samples == 0 {
			w.First = s.Time
		}
		w.Samples++
		w.Bytes += len(s.Data)
		w.Last = s.Time
	}
}

// push appends v to a list that can get long, and doubles one that is full: all that
// it allocates as it grows is four times what it has at the end, at most, and read
// keeps no more than a quarter of room in it.
func push[T any](list []T, v T) []T {
	if len(list) == cap(list) {
		list = slices.Grow(list, max(len(list), 16))
	}
	return append(list, v)
}
