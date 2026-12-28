// SPDX-License-Identifier: MIT

// Command mqtt talks to a device over an MQTT broker, as TwinCAT does with "ADS over
// MQTT". It needs a broker:
//
//	mqtt -broker broker.example -ca ca.pem -network Line1 -device 192.0.2.10.1.1:851
//
// With -simulate it also puts a simulated device on the network, to try it with
// nothing but a broker, such as Mosquitto on this computer:
//
//	mqtt -broker localhost:1883 -plain -simulate
//
// A broker does not say who published a message. Everybody who may publish to the
// topic of a device can speak there in the name of every client that the device lets
// in: the rights at the broker are the access control, and the broker reads every
// value. ADS over MQTT is experimental here.
package main

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/otfabric/go-ads/adsmqtt"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

func main() {
	if err := start(); err != nil {
		fmt.Fprintln(os.Stderr, "mqtt:", err)
		os.Exit(1)
	}
}

func start() error {
	broker := flag.String("broker", "", "address of the broker: a host, with a port if it is not 8883, or 1883 with -plain")
	network := flag.String("network", "Line1", "name of the network, with which every topic begins")
	ca := flag.String("ca", "", "file with the certificate authorities of the broker, PEM")
	plain := flag.Bool("plain", false, "no TLS: the login and every value are readable on the way")
	user := flag.String("user", "", "user at the broker; the password is in MQTT_PASSWORD")
	deviceFlag := flag.String("device", "192.0.2.10.1.1:851", "AMS address of the device")
	localFlag := flag.String("local", "192.0.2.20.1.1", "AMS NetID of this program; nobody else on the network may have it")
	simulate := flag.Bool("simulate", false, "also put a simulated device with the address of -device on the network")
	flag.Parse()

	if *broker == "" {
		return errors.New("-broker is required: this program starts none")
	}
	device, err := ams.ParseAddr(*deviceFlag)
	if err != nil {
		return fmt.Errorf("-device: %w", err)
	}
	local, err := ams.ParseNetID(*localFlag)
	if err != nil {
		return fmt.Errorf("-local: %w", err)
	}
	cfg := adsmqtt.Config{Address: *broker, Network: *network, NetID: local, InsecurePlain: *plain, Name: "go-ads example"}
	if *ca != "" {
		// The authorities of the operating system are never used: a broker of a
		// plant has its own.
		pem, err := os.ReadFile(*ca)
		if err != nil {
			return err
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return fmt.Errorf("%s has no certificate", *ca)
		}
		cfg.TLS = &adsmqtt.TLS{Roots: roots}
	}
	if *user != "" {
		// Not a flag: the arguments of a process are visible to others.
		cfg.Login = secure.NewLogin(*user, os.Getenv("MQTT_PASSWORD"))
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return run(ctx, os.Stdout, cfg, device, *simulate)
}

func run(ctx context.Context, w io.Writer, cfg adsmqtt.Config, device ams.Addr, simulated bool) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// Output that cannot be written, as to a closed pipe, is the error of run.
	var printed error
	printf := func(format string, args ...any) {
		if printed == nil {
			_, printed = fmt.Fprintf(w, format, args...)
		}
	}

	if simulated {
		stop, err := simulate(ctx, cfg, device)
		if err != nil {
			return fmt.Errorf("simulated device: %w", err)
		}
		defer func() { err = errors.Join(err, stop()) }()
	}

	// What the stations of the network say about themselves. Nothing proves it:
	// whoever may publish there can claim to be any of them.
	stations, err := adsmqtt.Discover(ctx, cfg, 300*time.Millisecond)
	if err != nil {
		return fmt.Errorf("search on %s: %w", cfg.Network, err)
	}
	for _, s := range stations {
		printf("station %v %q, online: %v\n", s.NetID, s.Name, s.Online)
	}

	c, err := adsmqtt.Dial(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect to the broker %s: %w", cfg.Address, err)
	}
	defer func() { _ = c.Close() }()
	plc := c.Device(device)

	// A broker keeps no request for a device that is not there, and a device that
	// does not let this NetID in does not answer: both look the same from here.
	state, err := plc.State(ctx)
	if err != nil {
		return fmt.Errorf("no answer from %v (is it on %s, and does it let %v in?): %w", device, cfg.Network, cfg.NetID, err)
	}
	printf("state: %v\n", state.ADS)

	level, err := client.Read[int16](ctx, plc, "Main.level")
	if err != nil {
		return fmt.Errorf("read Main.level: %w", err)
	}
	printf("Main.level: %d\n", level)

	// Messages have quality of service 0: a request that the broker took can be
	// lost. Then nothing says whether the device has written, and the client does
	// not send it again. Read the value, and decide.
	err = client.Write[int16](ctx, plc, "Main.level", level+1)
	switch {
	case errors.Is(err, client.ErrOutcomeUnknown):
		now, readErr := client.Read[int16](ctx, plc, "Main.level")
		if readErr != nil {
			return fmt.Errorf("write Main.level: outcome unknown, and no answer to a read: %w", errors.Join(err, readErr))
		}
		printf("write Main.level: no answer; the device has %d\n", now)
	case err != nil:
		return fmt.Errorf("write Main.level: %w", err)
	}
	if level, err = client.Read[int16](ctx, plc, "Main.level"); err != nil {
		return fmt.Errorf("read Main.level: %w", err)
	}
	printf("Main.level after the write: %d\n", level)

	// Close says to the network that this station goes. Without it, the broker
	// says so with the last will, when it notices.
	if err := c.Close(); err != nil {
		return fmt.Errorf("close: %w", err)
	}
	return printed
}

// simulate serves a device on the network that lets the NetID of cfg in. It returns
// when the device has subscribed at the broker: a request before that gets no answer.
func simulate(ctx context.Context, cfg adsmqtt.Config, device ams.Addr) (stop func() error, err error) {
	// WithPeer is whom the device answers. It is a protection only when the broker
	// lets nobody else publish to the topic of the device.
	s, err := server.New(device, server.WithPeer(cfg.NetID))
	if err != nil {
		return nil, err
	}
	if err := s.AddSymbol(server.Symbol{Name: "Main.level", Type: "INT", Writable: true, Data: []byte{41, 0}}); err != nil {
		return nil, err
	}
	cfg.NetID, cfg.Name = device.NetID, "simulated device"
	ready := make(chan struct{}, 1)
	cfg.Events = func(e adsmqtt.Event) {
		if e.Kind == adsmqtt.Connected {
			select {
			case ready <- struct{}{}:
			default: // connected again, later
			}
		}
	}
	served := make(chan error, 1)
	// Serve connects again when the broker is lost, until the server is closed.
	go func() { served <- adsmqtt.Serve(context.WithoutCancel(ctx), cfg, s) }()
	stop = func() error {
		err := s.Close()
		if serveErr := <-served; !errors.Is(serveErr, server.ErrClosed) {
			err = errors.Join(err, serveErr)
		}
		<-s.Done()
		return err
	}
	select {
	case <-ready:
		return stop, nil
	case err := <-served:
		served <- err
		return nil, errors.Join(err, stop())
	case <-ctx.Done():
		return nil, errors.Join(ctx.Err(), stop())
	}
}
