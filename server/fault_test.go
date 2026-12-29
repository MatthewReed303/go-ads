// SPDX-License-Identifier: MIT

package server_test

import (
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

// A fault of the server with a request in its hands leaves nothing of the request in the
// memory that it counts, wherever the fault is: the memory is given back by who reserved
// it, however that ends. And each connection that ended has the event of its end, the
// one that the fault was on too.
func TestMemoryAndEventsAfterFault(t *testing.T) {
	over := func(t *testing.T, ln *pipe.Listener) rawProgram {
		c, err := ln.Dialer(clientIP.String()+":50000")(t.Context(), "", "")
		must(t, err)
		return play(t, c)
	}
	read := words(0x4040, 0, 4)
	sum := append(words(adscodec.GroupSumRead, 1, 8, uint32(len(read))), read...)
	byName := append(words(adscodec.GroupHandleByName, 0, 4, 7), "Main.x\x00"...)
	subscribe, err := adscodec.AddNotificationRequest{Group: server.SymbolGroup, Length: 2, Mode: adscodec.TransOnChange}.Append(nil)
	must(t, err)
	var joined *server.Server // the symbols of a device have the probe of the device
	onDevice := func(t *testing.T, test func(t *testing.T, r *routed, to ams.Addr)) {
		route(t, nil, func(t *testing.T, r *routed) {
			joined = device(t, plc, 7)
			join(t, r, joined)
			test(t, r, plc)
		})
	}
	onProgram := func(t *testing.T, test func(t *testing.T, r *routed, to ams.Addr)) {
		withLocal(t, nil, func(t *testing.T, r localRouter) {
			s, err := server.New(helper)
			must(t, err)
			reg := r.serve(t, s)
			t.Cleanup(func() { _ = reg.Close() })
			test(t, r.routed, helper)
		})
	}
	onFarDevice := func(t *testing.T, test func(t *testing.T, r *routed, to ams.Addr)) {
		f := server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}
		atDeviceWith(t, nil, f, nil, func(t *testing.T, g gateway, _ *server.Server) { test(t, g.routed, far) })
	}
	for name, x := range map[string]struct {
		place   string
		on      func(t *testing.T, test func(t *testing.T, r *routed, to ams.Addr))
		command uint16
		body    []byte
		whole   bool // the fault is in what all connections share, and the server closes
		device  bool // the fault is on a goroutine of the connection to a device elsewhere, which ends
	}{
		"a request for a device":                 {"command", onDevice, adscodec.CmdRead, read, false, false},
		"a sum for a device":                     {"sum", onDevice, adscodec.CmdReadWrite, sum, false, false},
		"the client of a device":                 {"request", onDevice, adscodec.CmdRead, read, true, false},
		"a request for a program":                {"program", onProgram, adscodec.CmdRead, read, true, false},
		"a request for a device elsewhere":       {"forward", onFarDevice, adscodec.CmdRead, read, true, false},
		"the end of a connection, with a client": {"end", onDevice, 0, nil, true, false},
		"a handle, with the handles":             {"handles", onDevice, adscodec.CmdReadWrite, byName, false, false},
		"a name, with the symbols":               {"table", onDevice, adscodec.CmdReadWrite, byName, false, false},
		"a subscription that has its memory":     {"subscribe", onDevice, adscodec.CmdAddNotification, subscribe, false, false},
		"an answer on its way to the client":     {"write", onDevice, adscodec.CmdRead, read, false, false},
		"an answer of a device elsewhere":        {"device read", onFarDevice, adscodec.CmdRead, read, false, true},
		"the same, with what all share":          {"device answer", onFarDevice, adscodec.CmdRead, read, true, false},
		"a request on its way to that device":    {"device write", onFarDevice, adscodec.CmdRead, read, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			x.on(t, func(t *testing.T, r *routed, to ams.Addr) {
				c := over(t, r.ln)
				ask := func(id uint32, command uint16, body []byte) {
					c.send(ams.Header{Source: source, Target: to, Command: command, InvokeID: id}, body)
					synctest.Wait()
				}
				ask(1, adscodec.CmdRead, read) // so that the device has this client
				if len(c.frames) != 1 {
					t.Fatal("no answer before the fault")
				}
				<-c.frames
				if x.place == "table" {
					joined.FailAt(x.place)
				} else {
					r.FailAt(x.place)
				}
				if x.body != nil {
					ask(2, x.command, x.body)
				} else {
					_ = c.Close()
					synctest.Wait()
				}
				if x.whole {
					<-r.Done()
				}
				synctest.Wait()
				st := r.Stats()
				if st.Memory != 0 {
					t.Errorf("%d bytes of memory are counted, and no request is under way", st.Memory)
				}
				faults := uint64(0)
				if x.whole {
					faults = 1
				}
				if st.Panics != 1 || st.Faults != faults {
					t.Errorf("%+v", st)
				}
				if x.device {
					synctest.Wait()
					lost := 0
					r.mu.Lock()
					for _, e := range r.events {
						if e.Kind == server.DeviceLost {
							lost++
						}
					}
					r.mu.Unlock()
					if lost != 1 {
						t.Errorf("%d connections to the device ended, want the one that the fault was on", lost)
					}
				}
				if !x.whole { // the fault ended one connection, and the server goes on
					other := over(t, r.ln)
					other.send(ams.Header{Source: source, Target: to, Command: adscodec.CmdRead, InvokeID: 3}, read)
					synctest.Wait()
					if len(other.frames) != 1 {
						t.Error("no answer for another connection after the fault")
					}
					_ = other.Close()
					synctest.Wait()
					if st := r.Stats(); st.Memory != 0 {
						t.Errorf("%d bytes of memory are counted afterwards", st.Memory)
					}
				}
				must(t, r.Close())
				<-r.Done()
				synctest.Wait()
				r.mu.Lock()
				defer r.mu.Unlock()
				closed, byFault := uint64(0), 0
				for _, e := range r.events {
					if e.Kind == server.ConnectionClosed {
						if closed++; e.Cause == server.CauseFault {
							byFault++
						}
					}
				}
				if accepted := r.Stats().Accepted; closed != accepted || (!x.whole && !x.device && byFault != 1) || (x.device && byFault != 0) {
					t.Errorf("%d connections, %d ended with an event, %d of them by the fault", accepted, closed, byFault)
				}
			})
		})
	}
}

// A fault of the server on the goroutine of a handshake ends that connection alone: the
// place of the handshake is free for the next one, and the server goes on.
func TestHandshakeAfterFault(t *testing.T) {
	withTLS(t, false, []server.Option{server.WithRoute(clientID, clientIP), server.WithLimits(server.Limits{Handshakes: 1})}, func(t *testing.T, b *bench, c secure.Client) {
		dial := func() (*client.Client, error) {
			return client.Dial(t.Context(), "plc", client.WithTLS(c), client.WithDialer(b.ln.Dialer(clientIP.String()+":5000")), client.WithLocalAddr(source))
		}
		b.FailAt("handshake")
		if failed, err := dial(); err == nil {
			_, err = failed.Device(plc).State(t.Context())
			if err == nil {
				t.Error("the connection of the handshake that failed answers")
			}
			_ = failed.Close()
		}
		synctest.Wait()
		if st := b.Stats(); st.Panics != 1 || st.Faults != 0 || st.Connections != 0 || st.Memory != 0 {
			t.Errorf("%+v", st)
		}
		for range 3 { // with one place for a handshake, each needs the one before to have given it back
			next, err := dial()
			must(t, err)
			if _, err := next.Device(plc).State(t.Context()); err != nil {
				t.Error(err)
			}
			shut(t, next)
		}
		if st := b.Stats(); st.Panics != 1 || st.Refused != 0 {
			t.Errorf("%+v", st)
		}
	})
}
