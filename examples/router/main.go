// SPDX-License-Identifier: MIT

// Command router is a gateway in front of a PLC on another machine. Two clients get
// to the PLC through it: an operator with every command, and a viewer that may only
// observe. It prints what it refused and what was changed through it.
//
// The rules are by AMS NetID. Plain ADS does not prove a NetID: the router knows a
// client by the IP address it connects from and by the NetID it claims, and whoever
// has both has the rights of that client. The PLC sees the router only, never the
// client behind a request. Forwarding is experimental.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/server"
)

// config says who is where.
type config struct {
	PLC        ams.NetID  // of the device behind the router
	PLCAddress string     // where the router reaches it
	Source     ams.NetID  // of the router at the PLC, which needs a route for it
	Operator   ams.NetID  // may do everything at the PLC
	Viewer     ams.NetID  // may observe
	From       netip.Addr // where both connect from
}

func main() {
	listen := flag.String("listen", server.DefaultAddress, "TCP address to serve on")
	plc := flag.String("plc", "192.0.2.10.1.1", "AMS NetID of the PLC")
	address := flag.String("plc-address", "192.0.2.10", "host of the PLC, with a port if it is not 48898")
	source := flag.String("source", "192.0.2.30.1.1", "AMS NetID of this router at the PLC; the PLC needs a route for it")
	operator := flag.String("operator", "192.0.2.20.1.1", "AMS NetID of the client that may change the PLC")
	viewer := flag.String("viewer", "192.0.2.21.1.1", "AMS NetID of the client that may observe")
	from := flag.String("from", "127.0.0.1", "IP address that the clients connect from")
	flag.Parse()

	cfg := config{PLCAddress: *address}
	var err error
	for _, id := range []struct {
		flag, text string
		to         *ams.NetID
	}{{"-plc", *plc, &cfg.PLC}, {"-source", *source, &cfg.Source}, {"-operator", *operator, &cfg.Operator}, {"-viewer", *viewer, &cfg.Viewer}} {
		if *id.to, err = ams.ParseNetID(id.text); err != nil {
			fmt.Fprintf(os.Stderr, "router: %s: %v\n", id.flag, err)
			os.Exit(2)
		}
	}
	if cfg.From, err = netip.ParseAddr(*from); err != nil {
		fmt.Fprintln(os.Stderr, "router: -from:", err)
		os.Exit(2)
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "router:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err = run(ctx, os.Stdout, ln, cfg)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "router:", err)
		os.Exit(1)
	}
}

// run serves on ln until ctx ends. It closes ln.
func run(ctx context.Context, w io.Writer, ln net.Listener, cfg config) error {
	out := cli.NewPrinter(w)
	var stopping atomic.Bool // the end of the connection to the PLC is then no fault
	r, err := server.NewRouter(
		// Who may connect at all. What they reach is in the rules below.
		server.WithRoute(cfg.Operator, cfg.From),
		server.WithRoute(cfg.Viewer, cfg.From),
		// One event at a time and in order, on a goroutine of the router.
		server.WithEvents(func(e server.Event) { report(out, e, &stopping) }),
	)
	if err != nil {
		_ = ln.Close()
		return err
	}
	defer func() { _ = r.Close() }()

	err = r.Forward(server.Forwarding{
		Target:  cfg.PLC,
		Address: cfg.PLCAddress,
		Source:  cfg.Source,
		// The PLC program only. Port 10000, the system service, would open the
		// files and the registry of the device, and is in no rule.
		Rules: []server.ForwardRule{
			{Clients: []ams.NetID{cfg.Operator}, Ports: []uint16{851}, Access: server.Full},
			// Observe is a set of commands that read. It is no promise that the
			// device stays as it is: handles and subscriptions take up room
			// there, and what a read does is up to the device.
			{Clients: []ams.NetID{cfg.Viewer}, Ports: []uint16{851}, Access: server.Observe},
		},
		// Shorter than the timeout of the clients: a command must not go out
		// after its caller gave up.
		Timeout: 2 * time.Second,
	})
	if err != nil {
		_ = ln.Close()
		return err
	}

	out.Printf("forwarding to %v for %v (full) and %v (observe)\n", cfg.PLC, cfg.Operator, cfg.Viewer)
	served := make(chan error, 1)
	go func() { served <- r.Serve(ln) }()
	select {
	case err = <-served:
	case <-ctx.Done():
		stopping.Store(true)
		_ = r.Close()
		err = <-served
	}
	if errors.Is(err, server.ErrClosed) {
		err = nil
	}
	wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if e := r.Wait(wait); e != nil {
		return errors.Join(err, e)
	}
	stats := r.Stats()
	out.Printf("stopped: %d connections, %d events dropped\n", stats.Accepted, stats.EventsDropped)
	return errors.Join(err, out.Err())
}

// report prints the events that say who changed the PLC and who was stopped. An
// event never has the data of a request.
func report(out *cli.Printer, e server.Event, stopping *atomic.Bool) {
	switch e.Kind {
	case server.DeviceConnected:
		out.Printf("connected to %v\n", e.Target.NetID)
	case server.DeviceLost:
		if stopping.Load() {
			out.Printf("connection to %v closed\n", e.Target.NetID)
			return
		}
		// Every handle of before leads nowhere now, and each subscription of a
		// client got a sample without data. The next request connects again.
		out.Printf("connection to %v lost: %s\n", e.Target.NetID, e.Reason)
	case server.ForwardRefused:
		out.Printf("%v refused at %v: %s, %s (%v)\n", e.Source.NetID, e.Target, command(e.Command), e.Reason, e.Code)
	case server.ChangeDone:
		out.Printf("%v changed %v: %s\n", e.Source.NetID, e.Target, command(e.Command))
	case server.ChangeRefused:
		out.Printf("%v was refused by %v: %s: %v\n", e.Source.NetID, e.Target, command(e.Command), e.Code)
	case server.ConnectionClosed:
		// Also for a client whose IP address has a route and whose NetID has none:
		// the router closes the connection at its first request, without an answer.
		out.Printf("connection %d closed: %s\n", e.ConnID, e.Reason)
	case server.ChangeUnknown:
		// Sent, and no answer: the PLC may have carried it out. The router does
		// not send it again, and the client gets no answer either.
		out.Printf("%v at %v: %s without an answer\n", e.Source.NetID, e.Target, command(e.Command))
	}
}

// command names the commands of the events. The library has no name for them.
func command(c uint16) string {
	switch c {
	case adscodec.CmdReadState:
		return "ReadState"
	case adscodec.CmdRead:
		return "Read"
	case adscodec.CmdWrite:
		return "Write"
	case adscodec.CmdReadWrite:
		return "ReadWrite"
	case adscodec.CmdWriteControl:
		return "WriteControl"
	default:
		return fmt.Sprintf("command %d", c)
	}
}
