// SPDX-License-Identifier: MIT

// Command access is a device that keeps an audit trail and has one rule of its own
// about who may change what. It shows what an application can do about access with
// plain ADS, and it is careful about what that is worth.
//
// What plain ADS knows about a client is the IP address that it connects from and the
// AMS NetID that it claims. A route names both, and that is the whole check: no user,
// no password, no key, nothing that a program at that address could not claim. A
// client with a route has full access to the device unless the application decides
// otherwise: it reads everything, and writes every symbol that is writable. Writable
// is the same for all clients.
//
// So this program does three things and no more:
//
//   - It gives routes to two clients, and nobody else gets a connection.
//   - It keeps a trail of who was let in, who was not, and every change that was
//     asked for, with the connection and the number of the request.
//   - It decides for each request whether its client may do that: the viewer reads
//     and subscribes, and only the operator changes anything. That rule goes by the
//     claimed NetID: it keeps a panel that only shows values from changing one by
//     mistake. It does not stop anybody who can send from the address of the
//     operator, or who sits on the network between them.
//
// On standard input, "clients" lists what each client holds, and "release <connection>
// <client>" ends that: its handles, subscriptions and files. The client keeps its
// route and can go on. A route cannot be taken away while the server runs.
//
// Secure ADS (examples/secure) adds a certificate to the route, so that the NetID is
// proved and the traffic is private. It adds no rights either: the same rule then
// goes by a NetID that is worth more, which the request says with its Identity.
package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/server"
)

// errOperatorOnly is the reason in the trail for a request that the rule refused.
var errOperatorOnly = errors.New("only the operator changes the device")

// groupRecipe is an index group of this application: offset 0 is the number of the
// recipe, a UDINT.
const groupRecipe = 0x8000

// party is a client with a route: its NetID, and where it connects from.
type party struct {
	NetID ams.NetID
	From  netip.Addr
}

type config struct {
	Device   ams.Addr
	Operator party // may change the recipe
	Viewer   party // has a route, and so everything else
}

func main() {
	listen := flag.String("listen", server.DefaultAddress, "TCP address to serve on")
	device := flag.String("device", "192.0.2.10.1.1:851", "AMS address of this device")
	operator := flag.String("operator", "192.0.2.20.1.1@127.0.0.1", "client that may change the recipe: NetID@IP address")
	viewer := flag.String("viewer", "192.0.2.30.1.1@127.0.0.1", "second client with a route: NetID@IP address")
	flag.Parse()

	cfg, err := parse(*device, *operator, *viewer)
	if err != nil {
		fmt.Fprintln(os.Stderr, "access:", err)
		os.Exit(2)
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "access:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err = run(ctx, os.Stdout, os.Stdin, ln, cfg)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "access:", err)
		os.Exit(1)
	}
}

func parse(device, operator, viewer string) (cfg config, err error) {
	if cfg.Device, err = ams.ParseAddr(device); err != nil {
		return cfg, fmt.Errorf("-device: %w", err)
	}
	for _, p := range []struct {
		flag, text string
		to         *party
	}{{"-operator", operator, &cfg.Operator}, {"-viewer", viewer, &cfg.Viewer}} {
		id, from, ok := strings.Cut(p.text, "@")
		if !ok {
			return cfg, fmt.Errorf("%s: want NetID@IP address", p.flag)
		}
		if p.to.NetID, err = ams.ParseNetID(id); err != nil {
			return cfg, fmt.Errorf("%s: %w", p.flag, err)
		}
		if p.to.From, err = netip.ParseAddr(from); err != nil {
			return cfg, fmt.Errorf("%s: %w", p.flag, err)
		}
	}
	return cfg, nil
}

// run serves the device on ln until ctx ends, and reads commands from in. It closes
// ln.
func run(ctx context.Context, w io.Writer, in io.Reader, ln net.Listener, cfg config) error {
	out := cli.NewPrinter(w)
	trail := newAudit(out, 1024)
	var recipe atomic.Uint32
	recipe.Store(7)

	s, err := server.New(cfg.Device,
		// The admission: these two, from these addresses. It is fixed for as long
		// as the server runs.
		server.WithRoute(cfg.Operator.NetID, cfg.Operator.From),
		server.WithRoute(cfg.Viewer.NetID, cfg.Viewer.From),
		// The one decision that the application makes itself, for every request
		// before it has any effect. It can only refuse: who has no route stays
		// out, and a symbol that is not writable stays so for the operator.
		//
		// Source is what the client claims; the server has checked only that this
		// NetID has a route from the address of the connection, and Identity says
		// so. The rule fails closed: a class of requests that it does not name is
		// for the operator only, and so is everything when it panics or is late.
		server.WithAuthorizer(func(_ context.Context, r server.AccessRequest) error {
			switch {
			case r.Source.NetID == cfg.Operator.NetID:
				return nil
			case r.Operation == server.OperationRead || r.Operation == server.OperationSubscribe:
				return nil
			}
			return errOperatorOnly
		}),
		// The server calls this for one event at a time, in order, and drops
		// events when it is slow. It only tells.
		server.WithEvents(trail.event))
	if err != nil {
		_ = ln.Close()
		return err
	}
	defer func() { _ = s.Close() }()

	// Writable or not is the same for every client with a route.
	for _, sym := range []server.Symbol{
		{Name: "Main.pressure", Type: "INT", Data: binary.LittleEndian.AppendUint16(nil, 180)},
		{Name: "Main.limit", Type: "INT", Writable: true, Data: binary.LittleEndian.AppendUint16(nil, 200)},
	} {
		if err := s.AddSymbol(sym); err != nil {
			_ = ln.Close()
			return err
		}
	}
	err = s.HandleRead(groupRecipe, func(_ context.Context, r server.Request) ([]byte, error) {
		if r.Offset != 0 {
			return nil, adscodec.CodeInvalidIndexOffset
		}
		return binary.LittleEndian.AppendUint32(nil, recipe.Load()), nil
	})
	if err != nil {
		_ = ln.Close()
		return err
	}
	// Who may change the recipe was decided before this is called. Every request
	// that is not exactly what is expected is refused, and is in the trail as a
	// refused change, with this code.
	err = s.HandleChange(groupRecipe, func(_ context.Context, r server.Request) ([]byte, error) {
		if r.Offset != 0 {
			return nil, adscodec.CodeInvalidIndexOffset
		}
		if len(r.Data) != 4 {
			return nil, adscodec.CodeInvalidSize
		}
		recipe.Store(binary.LittleEndian.Uint32(r.Data))
		return nil, nil
	})
	if err != nil {
		_ = ln.Close()
		return err
	}

	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	// The reader of the commands ends with its input. A terminal has no end, so
	// nothing waits for it when the program stops.
	go console(in, out, s)

	select {
	case err = <-served:
	case <-ctx.Done():
		_ = s.Close()
		err = <-served
	}
	if errors.Is(err, server.ErrClosed) {
		err = nil
	}
	wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if e := s.Wait(wait); e != nil {
		return errors.Join(err, e)
	}
	// After Wait the server calls trail.event no more: the trail can end.
	written, dropped := trail.close()
	// A trail with holes has to say so.
	out.Printf("audit: %d entries, %d lost by the server, %d lost by this program\n", written, s.Stats().EventsDropped, dropped)
	return errors.Join(err, out.Err())
}

// audit is the trail of the application: a queue between the server, which must not
// wait, and the place where the entries go, which can be slow. An entry that does
// not fit is counted and gone. An application that must not lose one has to stop
// serving instead, which this one does not.
type audit struct {
	queue   chan string
	done    sync.WaitGroup
	written int
	dropped atomic.Uint64
}

func newAudit(out *cli.Printer, size int) *audit {
	a := &audit{queue: make(chan string, size)}
	a.done.Go(func() {
		for line := range a.queue {
			out.Printf("%s\n", line)
			a.written++
		}
	})
	return a
}

// event makes an entry of what the server tells. Reads are no events: who read what
// is not in the trail.
func (a *audit) event(e server.Event) {
	var line string
	// Remote is the address that the connection really comes from. Source is the
	// AMS address in the request, which the client wrote there.
	switch e.Kind {
	case server.ConnectionAccepted:
		line = fmt.Sprintf("connection %d from %v: accepted", e.ConnID, e.Remote.Addr())
	case server.ConnectionRefused:
		line = fmt.Sprintf("connection from %v: refused: %s", e.Remote.Addr(), e.Reason)
	case server.ConnectionClosed:
		line = fmt.Sprintf("connection %d from %v: closed: %s", e.ConnID, e.Remote.Addr(), e.Reason)
	case server.ChangeDone:
		line = fmt.Sprintf("connection %d, request %d of %v: changed %s", e.ConnID, e.InvokeID, e.Source, what(e))
	case server.RequestRefused:
		// Reason is the error of the rule. The client got "access denied".
		line = fmt.Sprintf("connection %d, request %d of %v: may not %s: %s", e.ConnID, e.InvokeID, e.Source, e.Operation, e.Reason)
	case server.ChangeRefused:
		line = fmt.Sprintf("connection %d, request %d of %v: refused to change %s: %v", e.ConnID, e.InvokeID, e.Source, what(e), e.Code)
	case server.ClientEnded:
		line = fmt.Sprintf("connection %d, %v: released: %s", e.ConnID, e.Source, e.Reason)
	default:
		return
	}
	select {
	case a.queue <- line:
	default:
		a.dropped.Add(1)
	}
}

// close ends the trail when everything in the queue is written. Nothing may call
// event after it.
func (a *audit) close() (written int, dropped uint64) {
	close(a.queue)
	a.done.Wait()
	return a.written, a.dropped.Load()
}

// what names the target of a request that changes the device.
func what(e server.Event) string {
	switch {
	case e.Command == adscodec.CmdWriteControl:
		return "the state"
	case e.Group == groupRecipe:
		return "the recipe"
	case e.Group == adscodec.GroupValueByHandle:
		// An event has the handle and not the name of the symbol.
		return "a symbol"
	default:
		return fmt.Sprintf("group %#x offset %#x", e.Group, e.Offset)
	}
}

// console carries out the commands of the person at the device, one in each line.
func console(in io.Reader, out *cli.Printer, s *server.Server) {
	lines := bufio.NewScanner(in)
	for lines.Scan() {
		switch f := strings.Fields(lines.Text()); {
		case len(f) == 1 && f[0] == "clients":
			for _, c := range s.Clients() {
				out.Printf("connection %d from %v, %v: %d handles, %d subscriptions\n", c.ConnID, c.Remote.Addr(), c.Client, c.Handles, c.Subscriptions)
			}
		case len(f) == 3 && f[0] == "release":
			conn, err := strconv.ParseUint(f[1], 10, 64)
			if err != nil {
				out.Printf("release: connection %q: not a number\n", f[1])
				continue
			}
			client, err := ams.ParseAddr(f[2])
			if err != nil {
				out.Printf("release: %v\n", err)
				continue
			}
			// This ends what the client holds, and not the client: it is not
			// told, keeps its route, and can open everything again.
			if !s.ReleaseClient(conn, client) {
				out.Printf("release: connection %d has nothing of %v\n", conn, client)
			}
		case len(f) > 0:
			out.Printf("commands: clients, release <connection> <client NetID:port>\n")
		}
	}
}
