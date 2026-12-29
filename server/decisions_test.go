package server_test

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

// acted counts what a device did for its clients.
type acted struct {
	s                       *server.Server
	handled, routes, states int
	names                   []string
	clients                 func() []server.ClientInfo // of the server, or of its router
}

// equip gives a device what a request can reach: a symbol, handlers for an index group
// of the application, routes and the state.
func equip(t *testing.T, s *server.Server, clients func() []server.ClientInfo, names ...string) *acted {
	t.Helper()
	a := &acted{s: s, names: append(names, "Main.v"), clients: clients}
	count := func(context.Context, server.Request) ([]byte, error) { a.handled++; return make([]byte, 4), nil }
	must(t, s.AddSymbol(server.Symbol{Name: "Main.v", Type: "INT", Writable: true, Data: []byte{7, 0}}),
		s.HandleRead(0x4040, count), s.HandleChange(0x4040, count),
		s.ServeRoutes(server.RouteService{Add: func(context.Context, adscodec.RouteEntry) error { a.routes++; return nil }}))
	s.HandleControl(func(context.Context, server.Request) ([]byte, error) { a.states++; return nil, nil })
	return a
}

// did returns what the device did, in numbers that are all zero when it did nothing.
func (a *acted) did() (handled, routes, states, written, subscribed int) {
	for _, name := range a.names {
		if v, _ := a.s.Value(name); len(v) != 2 || v[0] != 7 || v[1] != 0 {
			written++
		}
	}
	for _, c := range a.clients() {
		subscribed += c.Subscriptions
	}
	return a.handled, a.routes, a.states, written, subscribed
}

func (a *acted) nothing() bool {
	handled, routes, states, written, subscribed := a.did()
	return handled+routes+states+written+subscribed == 0
}

func words(v ...uint32) (b []byte) {
	for _, w := range v {
		b = binary.LittleEndian.AppendUint32(b, w)
	}
	return b
}

// asking is a request of the table: what it is, and whether a server can read it.
type asking struct {
	name    string
	command uint16
	body    []byte
	read    bool // each part of it can be asked about
}

// askings returns requests of every form: alone, in each sum, and those that no server
// can read.
func askings() []asking {
	route, _ := adscodec.RouteEntry{Name: "x", NetID: ams.NetID{10, 0, 0, 66, 1, 1}, Address: "10.0.0.66", Transport: 1}.Append(nil)
	symbol := []byte{0x39, 5}
	notification := append(words(server.SymbolGroup, 0, 2, uint32(adscodec.TransCyclic), 0, 1_000_000), make([]byte, 16)...)
	sum := func(group, n, read uint32, data ...[]byte) []byte {
		var all []byte
		for _, d := range data {
			all = append(all, d...)
		}
		return append(words(group, n, read, uint32(len(all))), all...)
	}
	writes := func(n int) []byte { // n writes of the symbol
		var heads, data []byte
		for range n {
			heads, data = append(heads, words(server.SymbolGroup, 0, 2)...), append(data, symbol...)
		}
		return sum(adscodec.GroupSumWrite, uint32(n), uint32(4*n), heads, data)
	}
	notifications := func(n int) []byte {
		var items []byte
		for range n {
			items = append(items, notification...)
		}
		return sum(adscodec.GroupSumAddNotification, uint32(n), uint32(8*n), items)
	}
	inner := writes(1)[4:] // without the index group: the offset is the number of items
	one := words(0x4040, 0, 4)
	return []asking{
		{"read", adscodec.CmdRead, one, true},
		{"write", adscodec.CmdWrite, append(words(0x4040, 0, 1), 1), true},
		{"write of the symbol", adscodec.CmdWrite, append(words(server.SymbolGroup, 0, 2), symbol...), true},
		{"read and write", adscodec.CmdReadWrite, append(words(0x4040, 0, 4, 1), 1), true},
		{"route", adscodec.CmdWrite, append(words(adscodec.GroupAddRoute, 0, uint32(len(route))), route...), true},
		{"state", adscodec.CmdWriteControl, make([]byte, 8), true},
		{"notification", adscodec.CmdAddNotification, notification, true},
		{"end of a notification", adscodec.CmdDeleteNotification, words(77), true},
		{"0xF080", adscodec.CmdReadWrite, sum(adscodec.GroupSumRead, 1, 8, one), true},
		{"0xF080 without codes", adscodec.CmdReadWrite, sum(adscodec.GroupSumRead, 0, 4, one), true},
		{"0xF081", adscodec.CmdReadWrite, sum(adscodec.GroupSumWrite, 3, 12, words(adscodec.GroupAddRoute, 0, uint32(len(route))), words(server.SymbolGroup, 0, 2), words(0x4040, 0, 1), route, symbol, []byte{1}), true},
		{"0xF082", adscodec.CmdReadWrite, sum(adscodec.GroupSumReadWrite, 1, 12, words(0x4040, 0, 4, 1), []byte{1}), true},
		{"0xF083", adscodec.CmdReadWrite, sum(adscodec.GroupSumReadEx, 1, 12, one), true},
		{"0xF084", adscodec.CmdReadWrite, sum(adscodec.GroupSumReadEx2, 1, 12, one), true},
		{"0xF085", adscodec.CmdReadWrite, notifications(1), true},
		{"0xF086", adscodec.CmdReadWrite, sum(adscodec.GroupSumDeleteNotification, 1, 4, words(77)), true},
		{"0xF081 around 0xF081", adscodec.CmdReadWrite, sum(adscodec.GroupSumWrite, 1, 4, words(adscodec.GroupSumWrite, 1, uint32(len(inner)-8)), inner[8:]), false},
		{"0xF082 around 0xF081", adscodec.CmdReadWrite, sum(adscodec.GroupSumReadWrite, 1, 12, words(adscodec.GroupSumWrite, 1, 4, uint32(len(inner)-8)), inner[8:]), false},
		{"0xF086 around 0xF081", adscodec.CmdReadWrite, sum(adscodec.GroupSumDeleteNotification, 1, 4, words(adscodec.GroupSumWrite)), true}, // a handle with that number
		{"0xF081 without items", adscodec.CmdReadWrite, sum(adscodec.GroupSumWrite, 0, 0), false},
		{"0xF081 with 501 items", adscodec.CmdReadWrite, writes(501), false},
		{"0xF085 with 600 items", adscodec.CmdReadWrite, notifications(600), false},
		{"0xF081 of 2 items with the bytes of 1", adscodec.CmdReadWrite, sum(adscodec.GroupSumWrite, 2, 8, words(server.SymbolGroup, 0, 2), symbol), false},
		{"0xF082 with 3 bytes", adscodec.CmdReadWrite, sum(adscodec.GroupSumReadWrite, 1, 8, []byte{1, 2, 3}), false},
		{"0xF086 of 7 items with 5 bytes", adscodec.CmdReadWrite, sum(adscodec.GroupSumDeleteNotification, 7, 28, make([]byte, 5)), false},
		{"0xF080 without codes with 13 bytes", adscodec.CmdReadWrite, sum(adscodec.GroupSumRead, 0, 8, make([]byte, 13)), false},
		{"write that is cut off", adscodec.CmdWrite, append(words(server.SymbolGroup, 0, 5), symbol...), false},
		{"state that is cut off", adscodec.CmdWriteControl, make([]byte, 3), false},
		{"notification that is cut off", adscodec.CmdAddNotification, notification[:30], false},
		{"state with data", adscodec.CmdReadState, []byte{1}, false},
		{"samples for a device that takes none", adscodec.CmdNotification, words(8, 0), false},
		{"no command", 99, symbol, false},
	}
}

// With an authorizer that refuses everything, no request does anything, whatever it is
// for and whatever its form is: alone, in any sum, or so that no server can read it. A
// request that can be read is asked about, and one that cannot is not passed on. The
// same requests do something when the authorizer lets them.
func TestRefusedRequestsDoNothing(t *testing.T) {
	a := new(asked)
	auth := server.WithAuthorizer(a.authorize)
	type sender struct {
		rawProgram
		from, to ams.Addr
	}
	program := func(t *testing.T, r localRouter) *acted {
		s, err := server.New(helper, server.WithLimits(server.Limits{SumItems: 1000}))
		must(t, err)
		did := equip(t, s, s.Clients)
		reg := r.serve(t, s)
		t.Cleanup(func() { _ = reg.Close() })
		return did
	}
	over := func(t *testing.T, ln *pipe.Listener, from string) rawProgram {
		c, err := ln.Dialer(from)(t.Context(), "", "")
		must(t, err)
		return play(t, c)
	}
	kinds := map[string]func(t *testing.T, test func(sender, *acted)){
		"device": func(t *testing.T, test func(sender, *acted)) {
			route(t, []server.Option{auth}, func(t *testing.T, r *routed) {
				s := device(t, plc, 7)
				join(t, r, s)
				test(sender{over(t, r.ln, clientIP.String()+":50000"), source, plc}, equip(t, s, r.Clients, "Main.x"))
			})
		},
		"device, for a peer of another transport": func(t *testing.T, test func(sender, *acted)) {
			route(t, []server.Option{auth, server.WithPeer(otherID)}, func(t *testing.T, r *routed) {
				s := device(t, plc, 7)
				join(t, r, s)
				ln := vouching{pipe.Listen("192.0.2.10:1883"), otherID}
				served := make(chan error, 1)
				go func() { served <- r.Serve(ln) }()
				test(sender{over(t, ln.Listener, "192.0.2.99:1"), ams.Addr{NetID: otherID, Port: 33000}, plc}, equip(t, s, r.Clients, "Main.x"))
				_ = r.Close()
				<-served
			})
		},
		"device on another machine": func(t *testing.T, test func(sender, *acted)) {
			f := server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}
			atDeviceWith(t, []server.Option{auth}, f, []server.Option{server.WithLimits(server.Limits{SumItems: 1000})}, func(t *testing.T, g gateway, d *server.Server) {
				test(sender{over(t, g.ln, clientIP.String()+":50000"), source, far}, equip(t, d, d.Clients, "Main.x", "Main.y"))
			})
		},
		"program": func(t *testing.T, test func(sender, *acted)) {
			withLocal(t, []server.Option{auth}, func(t *testing.T, r localRouter) {
				test(sender{over(t, r.ln, clientIP.String()+":50000"), source, helper}, program(t, r))
			})
		},
		"program, for another program": func(t *testing.T, test func(sender, *acted)) {
			withLocal(t, []server.Option{auth}, func(t *testing.T, r localRouter) {
				did := program(t, r)
				p := play(t, r.conn(t))
				test(sender{p, p.port(26000), helper}, did)
			})
		},
		"device, for a program": func(t *testing.T, test func(sender, *acted)) {
			withLocal(t, []server.Option{auth}, func(t *testing.T, r localRouter) {
				s := device(t, ams.Addr{NetID: plc.NetID, Port: 852}, 7)
				join(t, r.routed, s)
				p := play(t, r.conn(t))
				test(sender{p, p.port(26000), ams.Addr{NetID: plc.NetID, Port: 852}}, equip(t, s, r.Clients, "Main.x"))
			})
		},
	}
	for kind, with := range kinds {
		t.Run(kind, func(t *testing.T) {
			with(t, func(c sender, did *acted) {
				send := func(i int, k asking) {
					c.send(ams.Header{Source: c.from, Target: c.to, Command: k.command, InvokeID: uint32(100 + i)}, k.body)
					synctest.Wait()
					for len(c.frames) > 0 {
						<-c.frames
					}
				}
				a.set(func(context.Context, server.AccessRequest) error { return errors.New("policy: nothing") })
				for i, k := range askings() {
					a.requests()
					send(i, k)
					asked := len(a.requests())
					if !did.nothing() {
						handled, routes, states, written, subscribed := did.did()
						t.Fatalf("%s: %d calls of a handler, %d routes, %d states, %d symbols written, %d subscriptions, after %d questions", k.name, handled, routes, states, written, subscribed, asked)
					}
					if k.read && asked == 0 {
						t.Errorf("%s: not asked", k.name)
					}
				}
				// What can be read does something when it may.
				a.set(nil)
				for i, k := range askings() {
					if k.read {
						send(i, k)
					}
				}
				if handled, routes, states, written, subscribed := did.did(); handled < 7 || routes != 2 || states != 1 || written != 1 || subscribed != 2 {
					t.Errorf("allowed: %d calls of a handler, %d routes, %d states, %d symbols written, %d subscriptions", handled, routes, states, written, subscribed)
				}
				_ = c.Close()
				synctest.Wait()
			})
		})
	}
}
