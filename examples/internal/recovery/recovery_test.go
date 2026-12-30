// SPDX-License-Identifier: MIT

package recovery

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/tmc"
	"github.com/otfabric/go-ads/twin"
)

// simulate serves the tank until the end of the test, and connects to it.
func simulate(t *testing.T) (*twin.Twin, *client.Session) {
	t.Helper()
	b, err := os.ReadFile("../../twin/Tank.tmc")
	if err != nil {
		t.Fatal(err)
	}
	project, err := tmc.Parse(b, tmc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	plc, err := twin.New(project, twin.Options{
		Writable:  true,
		Simulated: true, // nothing changes but by the test
		Server:    []server.Option{server.InsecureAllowAnyClient()},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := plc.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = plc.Server().Serve(ln) }()

	session, err := client.DialSession(t.Context(), ln.Addr().String(),
		client.Reconnect{MinWait: 10 * time.Millisecond},
		client.WithLocalAddr(ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}),
		client.WithRequestTimeout(200*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return plc, session
}

func inPLC(t *testing.T, plc *twin.Twin) (n uint32) {
	t.Helper()
	err := plc.Do(t.Context(), func(s *twin.Step) error {
		n = twin.Get[uint32](s, batches)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSetBatches(t *testing.T) {
	writes := []server.Operation{server.OperationWrite}
	faults := []twin.Fault{
		{Name: "busy", Kind: server.FaultRefuse, Code: adscodec.CodeBusy, Times: 2},
		{Name: "no answer", Kind: server.FaultSilence, Operations: writes, Times: 1},
		{Name: "answer lost", Kind: server.FaultLoseAnswer, Operations: writes, Times: 1},
		{Name: "answer late", Kind: server.FaultDelay, Delay: time.Second, Operations: writes, Times: 1},
		{Name: "connection lost", Kind: server.FaultDisconnect, Operations: writes, Times: 1},
		{Name: "connection lost in the answer", Kind: server.FaultCutAnswer, Operations: writes, Times: 1},
	}
	for _, f := range faults {
		t.Run(f.Name, func(t *testing.T) {
			leakcheck.Check(t)
			plc, session := simulate(t)
			f.Symbols = []string{batches}
			if err := plc.SetFault(f); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := SetBatches(ctx, session, twin.DefaultAddr, 7); err != nil {
				t.Fatal(err)
			}
			if n := inPLC(t, plc); n != 7 {
				t.Errorf("the PLC has %d", n)
			}
			if n := plc.FaultCount(f.Name); n != uint64(f.Times) {
				t.Errorf("the fault happened %d times", n) // or the test shows nothing
			}
		})
	}
}

func TestRestart(t *testing.T) {
	leakcheck.Check(t)
	plc, session := simulate(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for range 2 {
		if err := SetBatches(ctx, session, twin.DefaultAddr, 7); err != nil {
			t.Fatal(err)
		}
		if n := inPLC(t, plc); n != 7 {
			t.Errorf("the PLC has %d", n)
		}
		if _, err := plc.Restart(); err != nil { // the start value is back
			t.Fatal(err)
		}
	}
}

// What the PLC refuses for good is not tried again.
func TestRefused(t *testing.T) {
	leakcheck.Check(t)
	plc, session := simulate(t)
	if err := plc.SetFault(twin.Fault{Name: "denied", Kind: server.FaultRefuse, Code: adscodec.CodeAccessDenied, Symbols: []string{batches}}); err != nil {
		t.Fatal(err)
	}
	if err := SetBatches(t.Context(), session, twin.DefaultAddr, 7); !errors.Is(err, adscodec.CodeAccessDenied) {
		t.Error(err)
	}
	if n := plc.FaultCount("denied"); n != 1 {
		t.Errorf("tried %d times", n)
	}
}
