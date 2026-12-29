// SPDX-License-Identifier: MIT

package server_test

import (
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/pipe"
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
	onDevice := func(t *testing.T, test func(t *testing.T, r *routed, to ams.Addr)) {
		route(t, nil, func(t *testing.T, r *routed) {
			join(t, r, device(t, plc, 7))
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
	}{
		"a request for a device":                 {"command", onDevice, adscodec.CmdRead, read, false},
		"a sum for a device":                     {"sum", onDevice, adscodec.CmdReadWrite, sum, false},
		"the client of a device":                 {"request", onDevice, adscodec.CmdRead, read, true},
		"a request for a program":                {"program", onProgram, adscodec.CmdRead, read, true},
		"a request for a device elsewhere":       {"forward", onFarDevice, adscodec.CmdRead, read, true},
		"the end of a connection, with a client": {"end", onDevice, 0, nil, true},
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
				r.FailAt(x.place)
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
				if accepted := r.Stats().Accepted; closed != accepted || (!x.whole && byFault != 1) {
					t.Errorf("%d connections, %d ended with an event, %d of them by the fault", accepted, closed, byFault)
				}
			})
		})
	}
}
