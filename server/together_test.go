// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

func TestSetValues(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		plant(t, b)
		speed := binary.LittleEndian.AppendUint32(nil, 0x3f800000)
		whole := slices.Concat([]byte{1, 0, 9, 9}, speed, []byte("abcdefg\x00"))
		if err := b.SetValues(server.Value{Name: "p.A", Data: whole}, server.Value{Name: "P.a.state", Data: []byte{0, 0}}, server.Value{Name: "Main.ro", Data: []byte{5, 0}}); err != nil {
			t.Fatal(err)
		}
		want := slices.Concat([]byte{0, 0, 9, 9}, speed, []byte("abcdefg\x00")) // the later one counts
		check := func() {
			t.Helper()
			a, _ := b.Value("P.a")
			ro, _ := b.Value("Main.ro")
			if !slices.Equal(a, want) || ro[0] != 5 {
				t.Errorf("% x, % x", a, ro)
			}
		}
		check()
		for _, last := range []server.Value{{Name: "P.gone", Data: []byte{1}}, {Name: "P.b", Data: []byte{1}}, {Name: "P.b"}} {
			if err := b.SetValues(server.Value{Name: "Main.ro", Data: []byte{6, 0}}, last); !errors.Is(err, server.ErrSymbol) {
				t.Errorf("%s: %v", last.Name, err)
			}
			check()
		}
		if err := b.SetValues(); err != nil {
			t.Error(err)
		}
		if s, ok := b.Lookup("p.a.SPEED"); !ok || s.Type != "REAL" || s.Size != 4 {
			t.Errorf("%+v", s)
		}
		if _, ok := b.Lookup("P.a.gone"); ok {
			t.Error("found")
		}
		if _, ok := b.Types().Lookup("ST_Motor"); !ok {
			t.Error("no type")
		}
	})
}

// While values change together as fast as they can, a sum of reads, a structure and the
// samples of one moment have all of them or none.
func TestValuesChangeTogether(t *testing.T) {
	leakcheck.Check(t)
	const variables = 200
	s, err := server.New(plc, server.WithRoute(clientID, netip.MustParseAddr("192.0.2.20")), server.WithMinCycle(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, variables)
	for i := range names {
		names[i] = fmt.Sprintf("Main.v%d", i)
		if err := s.AddSymbol(server.Symbol{Name: names[i], Type: "UDINT"}); err != nil {
			t.Fatal(err)
		}
	}
	ln := pipe.Listen("192.0.2.10:48898")
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		values := make([]server.Value, variables)
		for n := uint32(1); ; n++ {
			select {
			case <-stop:
				return
			default:
			}
			for i, name := range names {
				values[i] = server.Value{Name: name, Data: binary.LittleEndian.AppendUint32(nil, n)}
			}
			if err := s.SetValues(values...); err != nil {
				t.Error(err)
			}
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c, err := client.Dial(ctx, "plc", client.WithDialer(ln.Dialer("192.0.2.20:5000")))
	if err != nil {
		t.Fatal(err)
	}
	d := c.Device(plc)

	reads := make([]adscodec.ReadRequest, variables)
	subs := make([]client.SubscribeItem, 0, variables)
	var mu sync.Mutex
	moments := map[time.Time][]uint32{}
	for i, name := range names {
		v, ok := s.Lookup(name)
		if !ok {
			t.Fatal(name)
		}
		reads[i] = adscodec.ReadRequest{Group: v.Group, Offset: v.Offset, Length: 4}
		subs = append(subs, client.SubscribeItem{SubscribeRequest: client.SubscribeRequest{Group: v.Group, Offset: v.Offset, Length: 4, Mode: adscodec.TransCyclic, Cycle: 5 * time.Millisecond}, Handler: func(x client.Sample) {
			mu.Lock()
			defer mu.Unlock()
			moments[x.Time] = append(moments[x.Time], binary.LittleEndian.Uint32(x.Data))
		}})
	}
	if _, err := d.SumSubscribe(ctx, subs); err != nil {
		t.Fatal(err)
	}
	seen := map[uint32]bool{}
	for range 300 {
		got, err := d.SumRead(ctx, reads)
		if err != nil {
			t.Fatal(err)
		}
		first := binary.LittleEndian.Uint32(got[0].Data)
		seen[first] = true
		for i, v := range got {
			if n := binary.LittleEndian.Uint32(v.Data); n != first {
				t.Errorf("variable 0 is %d and %d is %d", first, i, n)
				break
			}
		}
	}
	close(stop)
	<-stopped
	if err := errors.Join(c.Close(), s.Close(), s.Wait(ctx)); err != nil {
		t.Error(err)
	}
	<-served
	<-c.Done()
	mu.Lock()
	defer mu.Unlock()
	together := 0
	for at, values := range moments {
		slices.Sort(values)
		if len(values) > 1 {
			together++
		}
		if values[0] != values[len(values)-1] {
			t.Errorf("at %v: %d and %d", at, values[0], values[len(values)-1])
		}
	}
	if len(seen) < 2 || together < 2 {
		t.Errorf("%d values in sums, %d moments with several samples: nothing was tested", len(seen), together)
	}
}
