// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// logRequest subscribes to the log.
func logRequest(length, delay uint32) []byte {
	var b []byte
	for _, v := range []uint32{adscodec.GroupLog, adscodec.OffsetLog, length, uint32(adscodec.TransCyclic), delay, 0} {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	return append(b, make([]byte, 16)...)
}

// A subscription asks for samples of more than a megabyte, and to collect them as long as
// possible. The messages are short, and take no more memory than they need.
func TestLogMemory(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		works(t, "serve", b.ServeLog(server.LogService{Subscribe: true}))
		r := rawDial(t, b)
		works(t, "send", r.send(adscodec.CmdAddNotification, 4, logRequest(1300<<10, 0xFFFFFFFF)))
		if c := r.code(); c != 0 {
			t.Fatal(c)
		}
		time.Sleep(time.Second)
		for i := range 49 {
			works(t, "log", b.Log(adscodec.LogEntry{Text: fmt.Appendf(nil, "m%d", i)}))
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if n := b.Stats().Memory; n > 64<<10 {
			t.Errorf("%d bytes for 49 short messages", n)
		}
	})
}

// All that the server keeps arrives at a client that reads, also when it is more than the
// frames that can wait.
func TestLogBurst(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		works(t, "serve", b.ServeLog(server.LogService{Subscribe: true}))
		n := 0
		r := client.SubscribeRequest{Group: adscodec.GroupLog, Offset: adscodec.OffsetLog, Length: 1024, Cycle: time.Second, QueueSamples: 1000}
		if _, err := dial(t, b).Subscribe(t.Context(), r, func(client.Sample) { n++ }); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		for range 256 {
			works(t, "log", b.Log(adscodec.LogEntry{Text: bytes.Repeat([]byte("x"), 900)}))
		}
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if d := b.Stats().Delayed; n != 256 || d != 0 {
			t.Errorf("%d messages of 256, %d lost", n, d)
		}
	})
}

// The application takes the log away, and gives it back, while a client subscribes. What it
// subscribed to is the log, and never the memory of the symbols.
func TestLogTakenAway(t *testing.T) {
	run(t, []server.Option{server.WithLimits(server.Limits{Subscriptions: 2000})}, func(t *testing.T, b *bench) {
		r := rawDial(t, b)
		for range 20 {
			var all sync.WaitGroup
			ctx, cancel := context.WithCancel(t.Context())
			for range 2 {
				all.Go(func() {
					for ctx.Err() == nil {
						works(t, "serve", b.ServeLog(server.LogService{Subscribe: true}))
						works(t, "take away", b.ServeLog(server.LogService{}))
					}
				})
			}
			for range 100 {
				works(t, "send", r.send(adscodec.CmdAddNotification, 4, logRequest(1024, 0)))
				if c := r.code(); c != 0 && c != adscodec.CodeInvalidIndexGroup {
					t.Error(c)
				}
			}
			cancel()
			all.Wait()
			time.Sleep(time.Second) // the first samples are due
			synctest.Wait()
		}
	})
}

func TestLogLineHasNoAnswer(t *testing.T) {
	line, _ := adscodec.LogLine{Text: "x"}.Append(nil)
	// The answer is that to the request after the lines.
	next := func(t *testing.T, r raw) {
		t.Helper()
		works(t, "send", r.send(adscodec.CmdReadState, 4, nil))
		if h, err := r.Next(); err != nil || h.Command != adscodec.CmdReadState {
			t.Errorf("%+v, %v", h, err)
		}
	}
	run(t, []server.Option{server.WithLimits(server.Limits{Handlers: 1})}, func(t *testing.T, b *bench) {
		gate := make(chan struct{})
		works(t, "serve", b.ServeLog(server.LogService{Receive: func(context.Context, server.LogLine) { <-gate }}))
		r := rawDial(t, b)
		works(t, "line", r.send(adscodec.CmdNotification, 4, line))
		works(t, "line, busy", r.send(adscodec.CmdNotification, 4, line))
		next(t, r)
		if n := b.Stats().HandlersBusy; n != 1 {
			t.Errorf("%d busy", n)
		}
		close(gate)
	})
	run(t, []server.Option{server.WithLimits(server.Limits{FrameData: 1 << 16, Memory: 1 << 17})}, func(t *testing.T, b *bench) {
		gate, held := make(chan struct{}), make(chan struct{}, 2)
		works(t, "serve", b.ServeLog(server.LogService{Receive: func(context.Context, server.LogLine) {}}))
		works(t, "handler", b.HandleChange(0x9000, func(context.Context, server.Request) ([]byte, error) { held <- struct{}{}; <-gate; return nil, nil }))
		for range 2 {
			q := rawDial(t, b)
			works(t, "fill", q.send(adscodec.CmdWrite, 4, append(adscodec.ReadRequest{Group: 0x9000, Length: 65500}.Append(nil), make([]byte, 65500)...)))
			<-held
		}
		r := rawDial(t, b)
		works(t, "line, no memory", r.send(adscodec.CmdNotification, 4, line))
		next(t, r)
		close(gate)
	})
}

// What only looks is no change, also as an item of a sum command.
func TestLooksAreNoChange(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		registry, err := server.NewRegistry(server.RegistryOptions{})
		works(t, "registry", err)
		works(t, "serve", b.ServeRegistry(registry))
		works(t, "serve", b.ServeEtherCAT(server.EtherCATService{
			Command:       func(_ context.Context, c adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error) { return c, nil },
			ChangeCommand: func(_ context.Context, c adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error) { return c, nil },
		}))
		d, ctx := dial(t, b), t.Context()
		changes := func() int {
			synctest.Wait()
			return len(slices.DeleteFunc(b.kinds(), func(k string) bool { return !strings.HasPrefix(k, "Change") }))
		}
		before := changes()
		reads := []adscodec.ReadWriteRequest{
			{Group: adscodec.GroupRegistry, ReadLength: 10, Data: []byte{0}},
			{Group: adscodec.GroupEtherCATCommand, ReadLength: 16, Data: adscodec.EtherCATCommand{Type: adscodec.EtherCATBRD}.Append(nil)},
		}
		for _, i := range reads {
			_, _ = d.ReadWrite(ctx, i.Group, i.Offset, int(i.ReadLength), i.Data)
		}
		if _, err := d.SumReadWrite(ctx, reads); err != nil {
			t.Fatal(err)
		}
		if n := changes() - before; n != 0 {
			t.Errorf("%d changes: %q", n, b.kinds())
		}
		if _, err := d.ReadWrite(ctx, adscodec.GroupEtherCATCommand, 0, 16, adscodec.EtherCATCommand{Type: adscodec.EtherCATBWR}.Append(nil)); err != nil {
			t.Error(err)
		}
		if n := changes() - before; n == 0 {
			t.Error("a command that writes is no change")
		}
	})
}

// A long request is refused before anything is made from its parts.
func TestLongRequestsAreCheap(t *testing.T) {
	r, err := server.NewRegistry(server.RegistryOptions{Write: true})
	works(t, "registry", err)
	key, texts := strings.Repeat(`\`, 1<<20), bytes.Repeat([]byte("a\x00"), 1<<19)
	zeros := make([]byte, 1<<20)
	for name, f := range map[string]func() error{
		"key": func() error { _, err := r.Keys(adscodec.RegistryLocalMachine, key); return err },
		"value": func() error {
			return r.SetValue(0, "A", adscodec.RegistryValue{Name: "v", Type: adscodec.RegistryMultiString, Data: texts})
		},
		"name":    func() error { return r.SetValue(0, "A", adscodec.RegistryValue{Name: "\x00"}) },
		"program": func() error { _, err := adscodec.ParseProgramStart(zeros); return err },
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if err := f(); !errors.Is(err, server.ErrRegistry) && !errors.Is(err, adscodec.ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
		runtime.ReadMemStats(&after)
		if n := after.TotalAlloc - before.TotalAlloc; n > 1<<18 {
			t.Errorf("%s: %d bytes for a request that is refused", name, n)
		}
	}
}

func TestRegistryManyValues(t *testing.T) {
	r, err := server.NewRegistry(server.RegistryOptions{})
	works(t, "registry", err)
	const n = 20_000
	name := func(i int) string { return fmt.Sprintf("%s%06d", strings.Repeat("a", 600), i) }
	start := time.Now()
	for i := range n {
		works(t, "set", r.SetValue(0, "A", adscodec.RegistryValue{Name: name(i), Type: adscodec.RegistryBinary}))
	}
	// Each one looked at all others before, which took a minute.
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("%d values took %v", n, d)
	}
	works(t, "again", r.SetValue(0, "A", adscodec.RegistryValue{Name: strings.ToUpper(name(7)), Type: adscodec.RegistryBinary, Data: []byte{1}}))
	all, err := r.Values(0, "A")
	if err != nil || len(all) != n || all[7].Name != name(7) || len(all[7].Data) != 1 {
		t.Error(len(all), err)
	}
}
