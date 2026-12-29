// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

var (
	farNet = ams.NetID{198, 51, 100, 5, 1, 1}
	nearID = ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}
)

// still is a forwarding whose connection does nothing: the test looks at its queue.
func still(t *testing.T, opts ...Option) (*forwarding, *link) {
	t.Helper()
	r, l, _ := testRouter(t, opts...)
	err := r.Forward(Forwarding{Target: farNet, Address: "198.51.100.5", Source: ams.NetID{1}, Rules: []ForwardRule{{Clients: []ams.NetID{nearID.NetID}, Ports: []uint16{851}, Access: Full}}})
	if err != nil {
		t.Fatal(err)
	}
	f := r.forwards[farNet]
	f.trunk = &trunk{f: f, wake: make(chan struct{}, 1), waiting: map[uint32]*asked{}, load: map[*link]int{}}
	f.trunk.ctx, f.trunk.cancel = context.WithCancel(t.Context())
	return f, l
}

// ask queues a request of a client.
func (f *forwarding) ask(t *testing.T, l *link, from ams.Addr, cmd uint16, data []byte) adscodec.ReturnCode {
	t.Helper()
	return f.askAt(t, l, from, 851, cmd, data)
}

// askAt is ask for a port of the device.
func (f *forwarding) askAt(t *testing.T, l *link, from ams.Addr, port, cmd uint16, data []byte) adscodec.ReturnCode {
	t.Helper()
	h := ams.Header{Source: from, Target: ams.Addr{NetID: farNet, Port: port}, Command: cmd, StateFlags: adscodec.FlagCommand, Length: uint32(len(data))}
	b := append(h.Append(nil), data...)
	q, err := takeApart(h, b[ams.HeaderLen:], 500)
	if err != nil {
		t.Fatal(err)
	}
	if !f.h.reserve(int64(len(b))) {
		t.Fatal("no memory")
	}
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	code := f.admitLocked(party{link: l}, h, q, b, &lease{f.h, int64(len(b))})
	if code != adscodec.CodeOK {
		f.h.memory.Add(-int64(len(b)))
	}
	return code
}

// sent takes the frames out of the queue, as if they had left.
func (f *forwarding) sent() (all []queued) {
	for {
		q, ok := f.trunk.nextFrame()
		if !ok {
			return all
		}
		f.h.memory.Add(-q.reserved)
		all = append(all, q)
	}
}

// reply is an answer of the device to a frame.
func (f *forwarding) reply(t *testing.T, q queued, data []byte) bool {
	t.Helper()
	h, err := ams.ParseHeader(q.b)
	if err != nil {
		t.Fatal(err)
	}
	h.Source, h.Target, h.StateFlags, h.Length = h.Target, h.Source, adscodec.FlagCommand|adscodec.FlagResponse, uint32(len(data))
	b := append(h.Append(nil), data...)
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	return f.trunk.answerLocked(f.ports[h.Target.Port], h, b, &lease{h: f.h})
}

func (f *forwarding) leave(l *link) {
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	f.h.endGuestsLocked(func(g *guest) bool { return g.link == l })
}

func openRequest() []byte {
	b, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("x\x00")}.Append(nil)
	return b
}

func handleAnswer(h uint32) []byte {
	return append([]byte{0, 0, 0, 0, 4, 0, 0, 0}, adscodec.AppendHandle(nil, h)...)
}

// Each index group has a place in the list of what Observe permits, or here: a new one makes
// somebody decide.
func TestObserveKnowsEveryGroup(t *testing.T) {
	refused := strings.Fields(`GroupJSON GroupJSONGet GroupJSONSet GroupJSONDelete GroupJSONLength GroupProperty
		GroupInputClear GroupOutputClear GroupImageExchange GroupImageWatchdog
		GroupProductVersion GroupStartProgram GroupTime GroupHostName GroupSharedCores
		GroupIODevices GroupEtherCATState GroupEtherCATSlaveCount GroupEtherCATAddresses GroupEtherCATSlaveStates GroupEtherCATFrames
		GroupEtherCATIdentity GroupEtherCATErrorCounters GroupCoE GroupCoEList GroupSoE GroupEtherCATCommand GroupEtherCATClocks
		GroupFileOpen GroupFileClose GroupFileRead GroupFileWrite GroupFileDelete GroupFileRename GroupFileFind GroupSystemState GroupTargetDescription
		GroupLicenseSystem GroupLicenses GroupLicenseName GroupLicenseOrder GroupLog GroupNCParameter GroupNCState GroupNCAxisParameter GroupNCAxisState GroupNCAxisFunction GroupNCAxisCyclic GroupRealtime GroupTask
		GroupAddRoute GroupRemoveRoute GroupListRoutes GroupSwitchRoute GroupRouterSystem GroupRouterPorts GroupRouterHardware GroupRegistry GroupRegistryDelete`)
	special := []string{"GroupReleaseHandle", "GroupDataBit0"} // a write, and the first of eight
	files, err := filepath.Glob("../adscodec/*.go")
	if err != nil {
		t.Fatal(err)
	}
	own, err := parser.ParseFile(token.NewFileSet(), "parts.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	permitted := map[string]bool{}
	ast.Inspect(own, func(n ast.Node) bool {
		if v, ok := n.(*ast.ValueSpec); ok && len(v.Names) == 1 && strings.HasPrefix(v.Names[0].Name, "observed") {
			ast.Inspect(v, func(n ast.Node) bool {
				if s, ok := n.(*ast.SelectorExpr); ok {
					permitted[s.Sel.Name] = true
				}
				return true
			})
		}
		return true
	})
	found := 0
	for _, name := range files {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			v, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for _, name := range v.Names {
				if !strings.HasPrefix(name.Name, "Group") || strings.HasPrefix(name.Name, "GroupSum") {
					continue
				}
				found++
				if no := slices.Contains(refused, name.Name); no == (permitted[name.Name] || slices.Contains(special, name.Name)) {
					t.Errorf("%s: decide whether Observe permits it", name.Name)
				}
			}
			return true
		})
	}
	if found < 70 || len(permitted) < 20 {
		t.Error("the test found only", found, len(permitted))
	}
}

// A port where the device may still have something comes after all others.
func TestSourcePorts(t *testing.T) {
	f, l := still(t)
	if c := f.ask(t, l, nearID, adscodec.CmdReadState, nil); c != 0 {
		t.Fatal(c)
	}
	first := f.guests[guestKey{l, nearID}].port
	f.sent()
	f.leave(l)
	if len(f.guests) != 0 || f.ports[first] == nil {
		t.Error("the port is free before the device has answered")
	}
	f.h.mu.Lock()
	f.trunk.pruneLocked(time.Now().Add(2 * waitingAge))
	f.h.mu.Unlock()
	if f.ports[first] != nil || !f.unsure[first] {
		t.Error("the port is not marked")
	}
	seen := map[uint16]bool{}
	for range firstChosenPort {
		port, fresh := f.freePort()
		if fresh == (port == first) || seen[port] {
			t.Fatal(port, fresh)
		}
		seen[port] = true
		f.ports[port] = &guest{}
	}
	if port, _ := f.freePort(); port != 0 {
		t.Error(port, "was given twice")
	}
	if c := f.ask(t, l, nearID, adscodec.CmdReadState, nil); c != adscodec.CodeNoMemory {
		t.Error(c)
	}
}

func TestForwardNoRoom(t *testing.T) {
	f, l := still(t, WithLimits(Limits{Memory: 4096}))
	if c := f.ask(t, l, nearID, adscodec.CmdReadWrite, openRequest()); c != 0 {
		t.Fatal(c)
	}
	big, _ := adscodec.WriteRequest{Group: 1, Data: make([]byte, 1000)}.Append(nil)
	if c := f.ask(t, l, nearID, adscodec.CmdWrite, big); c != adscodec.CodeBusy {
		t.Error("the queue has its share of the memory:", c)
	}
	if !f.reply(t, f.sent()[0], handleAnswer(7)) {
		t.Fatal("no answer")
	}
	g := f.guests[guestKey{l, nearID}]
	// Without memory, a handle stays at the device, and an answer is not delivered.
	f.h.memory.Add(4096)
	f.h.mu.Lock()
	l.deliverLocked(outFrame{b: make([]byte, 10)}, party{link: l})
	f.h.mu.Unlock()
	if f.h.stats.unrouted.Load() != 1 {
		t.Error("not counted")
	}
	f.h.memory.Add(-4096)
	// An answer that gets longer, for a part that the device did not have.
	sum, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupSumRead, Offset: 2, ReadLength: 16, Data: adscodec.AppendSumReadRequest(nil, []adscodec.ReadRequest{{Group: 1, Length: 4}, {Group: adscodec.GroupValueByHandle, Offset: 99, Length: 4}})}.Append(nil)
	if c := f.ask(t, l, nearID, adscodec.CmdReadWrite, sum); c != 0 {
		t.Fatal(c)
	}
	q := f.sent()
	f.h.memory.Add(4096)
	if f.reply(t, q[0], append([]byte{0, 0, 0, 0, 8}, make([]byte, 11)...)) {
		t.Error("an answer without memory for it")
	}
	f.leave(l)
	f.h.memory.Add(-4096)
	if len(f.sent()) != 0 || !f.unsure[g.port] {
		t.Error("the port of a client whose handle stayed is not marked")
	}
	f.h.number = 1<<32 - 1000
	if c := f.ask(t, l, nearID, adscodec.CmdReadWrite, openRequest()); c != adscodec.CodeNoMoreHandles {
		t.Error("the numbers are used up:", c)
	}
	if c := f.ask(t, l, nearID, adscodec.CmdReadState, nil); c != 0 {
		t.Error(c)
	}
	f.guests[guestKey{l, nearID}].left = true
	if c := f.ask(t, l, nearID, adscodec.CmdReadState, nil); c != adscodec.CodeBusy {
		t.Error("the address of somebody who is just leaving:", c)
	}
	f.guests[guestKey{l, nearID}].left = false
	bits := func(group uint32) bool {
		return (&apart{parts: []part{{command: adscodec.CmdRead, group: group}}}).observes(nil)
	}
	if !bits(adscodec.GroupDataBit0) || !bits(adscodec.GroupDataBit0+7) || bits(adscodec.GroupDataBit0+8) || bits(adscodec.GroupDataBit0-1) {
		t.Error("the bits of the data")
	}
	delete(f.h.forwards, farNet)
	if c := f.ask(t, l, nearID, adscodec.CmdReadState, nil); c != adscodec.CodeHostUnreachable {
		t.Error("after StopForwarding:", c)
	}
}

// The answers of a device in an order that nobody expects.
func TestForwardStrangeAnswers(t *testing.T) {
	f, l := still(t)
	for range 2 {
		if c := f.ask(t, l, nearID, adscodec.CmdAddNotification, make([]byte, 40)); c != 0 {
			t.Fatal(c)
		}
	}
	add := f.sent()
	answer := append([]byte{0, 0, 0, 0}, adscodec.AppendHandle(nil, 9)...)
	if !f.reply(t, add[0], answer) || !f.reply(t, add[1], answer) { // the same handle twice
		t.Fatal("no answer")
	}
	g := f.guests[guestKey{l, nearID}]
	if len(g.held) != 1 || g.count[aSubscription] != 1 || f.held[2] == nil {
		t.Error(g.held, g.count)
	}
	if f.reply(t, add[0], answer) {
		t.Error("a second answer")
	}
	// Two requests that delete it are on their way.
	for range 2 {
		if c := f.ask(t, l, nearID, adscodec.CmdDeleteNotification, adscodec.AppendHandle(nil, 2)); c != 0 {
			t.Fatal(c)
		}
	}
	for _, q := range f.sent() {
		if !f.reply(t, q, []byte{0, 0, 0, 0}) {
			t.Error("no answer")
		}
	}
	if len(g.held) != 0 || g.count[aSubscription] != 0 {
		t.Error(g.held, g.count)
	}
	// An answer without a code, and one for a handle that is too short.
	for _, data := range [][]byte{{1}, {0, 0, 0, 0, 2, 0, 0, 0, 1, 1}, {0, 0, 0, 0, 9, 0, 0, 0}} {
		f.ask(t, l, nearID, adscodec.CmdReadWrite, openRequest())
		if f.reply(t, f.sent()[0], data) || g.count[aSymbol] != 0 || g.waiting != 0 {
			t.Error(data, "was passed on")
		}
	}
	for _, group := range []uint32{adscodec.GroupSumWrite, adscodec.GroupSumAddNotification} {
		size := map[uint32]int{adscodec.GroupSumWrite: 12, adscodec.GroupSumAddNotification: 40}[group]
		b, _ := adscodec.ReadWriteRequest{Group: group, Offset: 1, ReadLength: 8, Data: make([]byte, size)}.Append(nil)
		f.ask(t, l, nearID, adscodec.CmdReadWrite, b)
		if f.reply(t, f.sent()[0], []byte{0, 0, 0, 0, 1, 0, 0, 0, 1}) || g.count[aSubscription] != 0 || g.adding != 0 {
			t.Errorf("%#x was passed on", group)
		}
	}
}

// The limits for handles and subscriptions are those of a connection, whatever the
// source addresses of its requests are, and what ends gives its place back.
func TestForwardLimitCountsForConnection(t *testing.T) {
	f, l := still(t, WithLimits(Limits{Handles: 2, Subscriptions: 1}))
	from := func(port uint16) ams.Addr { return ams.Addr{NetID: nearID.NetID, Port: port} }
	open := func(port uint16) adscodec.ReturnCode {
		return f.ask(t, l, from(port), adscodec.CmdReadWrite, openRequest())
	}
	add := func(port uint16) adscodec.ReturnCode {
		return f.ask(t, l, from(port), adscodec.CmdAddNotification, make([]byte, 40))
	}
	counts := func(what string, handles, subs int32) {
		t.Helper()
		if h, s := l.handles.Load(), l.subs.Load(); h != handles || s != subs {
			t.Errorf("%s: %d handles and %d subscriptions of the connection, want %d and %d", what, h, s, handles, subs)
		}
	}
	if a, b, c := open(1), open(2), open(3); a != 0 || b != 0 || c != adscodec.CodeNoMoreHandles {
		t.Error("handles:", a, b, c)
	}
	if a, b := add(1), add(4); a != 0 || b != adscodec.CodeNoMoreHandles {
		t.Error("subscriptions:", a, b)
	}
	if n := len(f.guests); n != 2 {
		t.Error(n, "clients: one that is refused is not remembered")
	}
	counts("on their way", 2, 1)
	sent := f.sent()
	// One handle is refused by the device, the other given, and the subscription made.
	if !f.reply(t, sent[0], []byte{0x10, 7, 0, 0, 0, 0, 0, 0}) || !f.reply(t, sent[1], handleAnswer(5)) || !f.reply(t, sent[2], []byte{0, 0, 0, 0, 9, 0, 0, 0}) {
		t.Fatal("no answer")
	}
	counts("answered", 1, 1)
	if a, b := open(3), open(4); a != 0 || b != adscodec.CodeNoMoreHandles {
		t.Error("after a refusal of the device:", a, b)
	}
	// A handle at a device in the process counts for the same connection.
	l.handles.Add(-1)
	if c := open(4); c != 0 {
		t.Error(c)
	}
	counts("with a place more", 2, 1)
	l.handles.Add(1)
	// A request without an answer, and clients that end.
	f.sent()
	f.h.mu.Lock()
	f.trunk.pruneLocked(time.Now().Add(2 * waitingAge))
	f.h.mu.Unlock()
	counts("not answered", 1, 1)
	f.leave(l)
	counts("the clients ended", 0, 0)
	f.sent() // what the router releases at the device

	// Files and listings at the device have one limit for the connection, too.
	file, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupFileOpen, ReadLength: 4, Data: []byte("a")}.Append(nil)
	l.files.Store(maxGuestFiles - 1)
	if a, b := f.askAt(t, l, from(7), adscodec.PortSystemService, adscodec.CmdReadWrite, file), f.askAt(t, l, from(8), adscodec.PortSystemService, adscodec.CmdReadWrite, file); a != 0 || b != adscodec.CodeNoMoreHandles {
		t.Error("files:", a, b)
	}
	// A sum is taken as a whole or not at all: what it took of one kind goes back.
	item := func(group uint32) []byte {
		b := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(make([]byte, 0, 16), group), 0)
		return binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(b, 4), 2)
	}
	both := slices.Concat(item(adscodec.GroupHandleByName), item(adscodec.GroupFileOpen), []byte("x\x00"), []byte("x\x00"))
	sum, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupSumReadWrite, Offset: 2, ReadLength: 24, Data: both}.Append(nil)
	l.handles.Store(1)
	if c := f.askAt(t, l, from(7), adscodec.PortSystemService, adscodec.CmdReadWrite, sum); c != adscodec.CodeNoMoreHandles || l.handles.Load() != 1 {
		t.Error("a sum of a handle and a file without room for the file:", c, l.handles.Load())
	}
	l.handles.Store(0)
	f.sent()
	f.h.mu.Lock()
	f.trunk.pruneLocked(time.Now().Add(2 * waitingAge))
	f.h.mu.Unlock()
	if n := l.files.Swap(0); n != maxGuestFiles-1 {
		t.Error(n, "files are counted after a request without an answer")
	}

	// What the clients have when the connection to the device ends.
	if a, b := open(1), add(1); a != 0 || b != 0 {
		t.Fatal(a, b)
	}
	sent = f.sent()
	if !f.reply(t, sent[0], handleAnswer(6)) || !f.reply(t, sent[1], []byte{0, 0, 0, 0, 10, 0, 0, 0}) {
		t.Fatal("no answer")
	}
	counts("again", 1, 1)
	f.h.mu.Lock()
	f.reset()
	f.h.mu.Unlock()
	counts("the device is lost", 0, 0)
}

// The subscriptions that have ended are remembered up to a number for each connection, and
// forgotten with the client.
func TestEndedSubscriptionsAreBounded(t *testing.T) {
	f, l := still(t)
	cycle := func(from ams.Addr, handle uint32) {
		t.Helper()
		if c := f.ask(t, l, from, adscodec.CmdAddNotification, make([]byte, 40)); c != 0 {
			t.Fatal(c)
		}
		if !f.reply(t, f.sent()[0], append([]byte{0, 0, 0, 0}, adscodec.AppendHandle(nil, handle)...)) {
			t.Fatal("no answer")
		}
		g := f.guests[guestKey{l, from}]
		f.h.mu.Lock()
		f.letGoLocked(g.subs[atPort{851, aSubscription, handle}])
		f.h.mu.Unlock()
	}
	other := ams.Addr{NetID: nearID.NetID, Port: 1}
	for i := range uint32(10) {
		cycle(other, 1<<24+i)
	}
	// Sums of notifications, made and deleted: 500 with each pair of requests.
	const items = 500
	for round := range uint32(maxEnded/items + 1) {
		add, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupSumAddNotification, Offset: items, ReadLength: items * 8, Data: make([]byte, items*adscodec.AddNotificationLen)}.Append(nil)
		if c := f.ask(t, l, nearID, adscodec.CmdReadWrite, add); c != 0 {
			t.Fatal(c)
		}
		made := binary.LittleEndian.AppendUint32(make([]byte, 4, 8+items*8), items*8)
		for i := range uint32(items) {
			made = binary.LittleEndian.AppendUint32(append(made, 0, 0, 0, 0), round*items+i)
		}
		if !f.reply(t, f.sent()[0], made) {
			t.Fatal("no answer")
		}
		var numbers []byte
		for _, u := range f.guests[guestKey{l, nearID}].subs {
			numbers = binary.LittleEndian.AppendUint32(numbers, u.number)
		}
		end, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupSumDeleteNotification, Offset: items, ReadLength: items * 4, Data: numbers}.Append(nil)
		if c := f.ask(t, l, nearID, adscodec.CmdReadWrite, end); c != 0 || len(numbers) != items*4 {
			t.Fatal(c, len(numbers))
		}
		if !f.reply(t, f.sent()[0], binary.LittleEndian.AppendUint32(make([]byte, 4, 8+items*4), items*4)[:8+items*4]) {
			t.Fatal("no answer")
		}
	}
	a, b := f.guests[guestKey{l, nearID}], f.guests[guestKey{l, other}]
	if n := len(a.ended) + len(b.ended); n != maxEnded || l.ended != maxEnded {
		t.Errorf("%d are remembered, and %d counted: want %d", n, l.ended, maxEnded)
	}
	if l.subs.Load() != 0 {
		t.Error(l.subs.Load(), "subscriptions are counted")
	}
	// From then on no sample waits for an answer: it could be one of a subscription before.
	if c := f.ask(t, l, nearID, adscodec.CmdAddNotification, make([]byte, 40)); c != 0 {
		t.Fatal(c)
	}
	body, _ := adscodec.AppendNotification(nil, []adscodec.Sample{{Handle: 1 << 20, Time: time.Now(), Data: []byte{1}}})
	f.h.mu.Lock()
	f.samplesLocked(a, 851, body)
	f.h.mu.Unlock()
	if len(a.subs) != 0 || a.kept != 0 {
		t.Error("a sample waits")
	}
	f.sent()
	f.h.mu.Lock()
	f.leaveLocked(b)
	f.h.mu.Unlock()
	if l.ended != len(a.ended) || len(b.ended) != 0 {
		t.Errorf("after a client ended: %d counted, %d and %d remembered", l.ended, len(a.ended), len(b.ended))
	}
	f.h.mu.Lock()
	f.reset()
	f.h.mu.Unlock()
	if l.ended != 0 || len(a.ended) != 0 {
		t.Errorf("after the device was lost: %d counted, %d remembered", l.ended, len(a.ended))
	}
}

// Samples that come before the answer wait for it, within limits, and leave nothing behind.
func TestSamplesThatWait(t *testing.T) {
	f, l := still(t)
	add := func() queued {
		t.Helper()
		if c := f.ask(t, l, nearID, adscodec.CmdAddNotification, make([]byte, 40)); c != 0 {
			t.Fatal(c)
		}
		return f.sent()[0]
	}
	var g *guest
	sample := func(handle uint32, data ...[]byte) {
		t.Helper()
		var s []adscodec.Sample
		for _, d := range data {
			s = append(s, adscodec.Sample{Handle: handle, Time: time.Now(), Data: d})
		}
		body, err := adscodec.AppendNotification(nil, s)
		if err != nil {
			t.Fatal(err)
		}
		f.h.mu.Lock()
		defer f.h.mu.Unlock()
		g = f.guests[guestKey{l, nearID}]
		f.samplesLocked(g, 851, body)
	}
	confirm := func(q queued, handle uint32) {
		t.Helper()
		if !f.reply(t, q, append([]byte{0, 0, 0, 0}, adscodec.AppendHandle(nil, handle)...)) {
			t.Fatal("no answer")
		}
	}
	// got returns how many bytes each frame for the client has, 0 for an answer.
	got := func() (sizes []int) {
		t.Helper()
		for {
			o, ok := l.queue.next()
			if !ok {
				return sizes
			}
			f.h.memory.Add(-o.reserved)
			size := 0
			if h, _ := ams.ParseHeader(o.b); h.Command == adscodec.CmdNotification {
				n, err := adscodec.ParseNotification(o.b[ams.HeaderLen:], true)
				if err != nil {
					t.Fatal(err)
				}
				for s := range n.Samples() {
					size += len(s.Data)
				}
			}
			sizes = append(sizes, size)
		}
	}
	empty := func(what string) {
		t.Helper()
		if n := f.h.memory.Load(); n != 0 || g.kept != 0 {
			t.Errorf("%s: %d bytes are reserved, %d kept", what, n, g.kept)
		}
	}
	is := func(what string, want ...int) {
		t.Helper()
		if sizes := got(); !slices.Equal(sizes, want) {
			t.Errorf("%s: %v, want %v", what, sizes, want)
		}
	}
	dropped := func(what string, want uint64) {
		t.Helper()
		if n := f.h.stats.unrouted.Swap(0); n != want {
			t.Errorf("%s: %d dropped, want %d", what, n, want)
		}
	}

	q := add()
	sample(9, []byte{1}, []byte{1, 2})
	sample(9, []byte{1, 2, 3})
	is("before the answer")
	confirm(q, 9)
	is("after it, in order", 0, 1, 2, 3)
	sample(9, []byte{1, 2, 3, 4})
	is("from then on at once", 4)
	empty("passed on")

	big := make([]byte, maxKept/2)
	q = add()
	sample(10, big, big) // the second is too much, with what each takes
	confirm(q, 10)
	is("a limit", 0, len(big))
	dropped("a limit", 1)

	q = add()
	f.h.memory.Add(int64(f.h.cfg.limits.Memory))
	sample(11, []byte{1})
	f.h.memory.Add(-int64(f.h.cfg.limits.Memory))
	confirm(q, 11)
	is("no memory", 0)
	dropped("no memory", 1)

	// A sample without data is the last one.
	q = add()
	sample(12, []byte{1}, nil, []byte{1, 2})
	confirm(q, 12)
	is("the end", 0, 1, 0)
	if g.subs[atPort{851, aSubscription, 12}] != nil {
		t.Error("a subscription that has ended")
	}
	empty("the end")

	// The number of one that has ended: this can be a late sample of that.
	q = add()
	sample(12, []byte{1})
	confirm(q, 12)
	is("a number again", 0)
	dropped("a number again", 1)

	q = add()
	sample(13, []byte{1})
	if !f.reply(t, q, []byte{1, 7, 0, 0, 0, 0, 0, 0}) {
		t.Fatal("no answer")
	}
	is("refused", 0)
	dropped("refused", 1)
	empty("refused")

	// Each waits for its own answer.
	first, second := add(), add()
	sample(21, []byte{1, 2})
	sample(20, []byte{1})
	confirm(first, 20)
	is("the first of two", 0, 1)
	confirm(second, 21)
	is("the second of two", 0, 2)
	empty("two")

	add()
	sample(14, []byte{1})
	f.h.mu.Lock()
	f.reset()
	f.h.mu.Unlock()
	empty("the connection to the device is lost")
}

// ended is a connection at its end.
type ended struct{ err error }

func (e ended) Next() (ams.Header, error) { return ams.Header{}, e.err }
func (e ended) Body() ([]byte, error)     { return nil, e.err }
func (e ended) Read([]byte) (int, error)  { return 0, e.err }
func (e ended) Write([]byte) (int, error) { return 0, e.err }
func (e ended) Close() error              { return nil }

func (e ended) CloseContext(context.Context) error { return nil }
func (e ended) Closing() bool                      { return false }
func (e ended) MaxData() int                       { return 1000 }

type whole struct{ ended }

func (whole) Body() ([]byte, error) { return []byte{}, nil }

func TestTrunkEnds(t *testing.T) {
	f, l := still(t)
	tr := f.trunk
	gone := errors.New("gone")
	tr.conn = ended{gone}
	if err := tr.frame(ams.Header{Length: 4}); !errors.Is(err, gone) {
		t.Error(err)
	}
	// Nothing of this left the machine: the client gets to know that.
	if c := f.ask(t, l, nearID, adscodec.CmdWriteControl, make([]byte, 8)); c != 0 {
		t.Fatal(c)
	}
	tr.write()
	if b, ok := l.queue.next(); !ok {
		t.Error("no answer")
	} else if h, _ := ams.ParseHeader(b.b); h.ErrorCode != uint32(adscodec.CodeHostUnreachable) {
		t.Errorf("%+v", h)
	} else {
		f.h.memory.Add(-b.reserved)
	}
	tr.end(gone) // again
	tr.conn = whole{}
	if err := tr.frame(ams.Header{}); err != nil || f.h.memory.Load() != 0 {
		t.Error(err, f.h.memory.Load())
	}
}

// An answer of a device behind the router can be too long for the connection of the client.
func TestFit(t *testing.T) {
	l := &link{frame: 8}
	h := ams.Header{Target: ams.Addr{Port: 1}, Source: ams.Addr{Port: 2}, Command: adscodec.CmdRead, StateFlags: adscodec.FlagCommand | adscodec.FlagResponse, Length: 8, InvokeID: 3}
	fits := append(h.Append(nil), make([]byte, 8)...)
	if got := l.fit(fits); !bytes.Equal(got, fits) {
		t.Errorf("% x", got)
	}
	h.Length = 9
	want := h
	want.Length = 8
	if got, err := ams.ParseHeader(l.fit(append(h.Append(nil), make([]byte, 9)...))); err != nil || got != want {
		t.Errorf("%+v, %v, want %+v", got, err, want)
	}
	if b := l.fit(append(h.Append(nil), make([]byte, 9)...))[ams.HeaderLen:]; !bytes.Equal(b, []byte{5, 7, 0, 0, 0, 0, 0, 0}) {
		t.Errorf("% x", b)
	}
	h.StateFlags = adscodec.FlagCommand
	if sample := append(h.Append(nil), make([]byte, 9)...); !bytes.Equal(l.fit(sample), sample) {
		t.Error("a frame that is no answer was changed")
	}
}
