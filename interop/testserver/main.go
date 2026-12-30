// SPDX-License-Identifier: MIT

// Command testserver serves a fixture with package server, for the
// interoperability tests: every symbol whose name has "scratch" or "watched"
// in it is writable, and so are those of the fixture "types". It takes the state
// that a WriteControl asks for. A method answers the calls that the fixture lists, and any
// other with 0x706. There is a second device
// on the next port, behind the same [server.Router]. With -udp it also identifies itself and answers route
// requests: it accepts the user Administrator with the password 1. With -files it has
// a system service for the files in a directory, and with -services the others that a
// computer with TwinCAT has.
//
// With -local it is also the router of its machine, with -login it adds a peer that
// knows a password, and with -register it is a program at another router. With -probe it
// serves nothing: it is a client at the router of its machine. With -forward it has no
// device, but forwards to the machine that has.
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/discovery"
	"github.com/otfabric/go-ads/internal/interop"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/tmc"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "testserver:", err)
		os.Exit(1)
	}
}

func run() error {
	fixture := flag.String("fixture", "", "fixture file")
	listen := flag.String("listen", "", "TCP address")
	var peers []ams.NetID
	var opts, device []server.Option // of the router, and of the device
	flag.Func("route", "NETID=IP of a client, repeatable", func(s string) error {
		id, ip, _ := strings.Cut(s, "=")
		netID, err := ams.ParseNetID(id)
		if err != nil {
			return err
		}
		addr, err := netip.ParseAddr(ip)
		opts, peers = append(opts, server.WithRoute(netID, addr)), append(peers, netID)
		return err
	})
	flag.BoolFunc("dotnet", "accept what the .NET client sends", func(string) error {
		device = append(device, server.WithCompatibility(server.DotNetAddNotification))
		return nil
	})
	declared := flag.Bool("declarations", false, "add symbols whose value depends on more than their type")
	utf8 := flag.Bool("utf8", false, "say that every STRING and every name is UTF-8, and add symbols with such text")
	project := flag.String("tmc", "", ".tmc file whose types and symbols to add")
	udp := flag.String("udp", "", "UDP address")
	services := flag.Bool("services", false, "with -files: serve the registry, licences, EtherCAT and the other services of a computer with TwinCAT")
	files := flag.String("files", "", "directory for the file service")
	cert := flag.String("tls", "", "PEM file with a certificate and its key: serve Secure ADS. Every client with a route is a peer")
	ca := flag.String("tls-ca", "", "PEM file of the CA that signed the certificates of the peers, which have the name client")
	pin := flag.String("tls-fingerprint", "", "fingerprint of the certificate of the peers")
	login := flag.String("login", "", "USER:PASSWORD that adds a peer, with -tls and without -tls-ca and -tls-fingerprint")
	local := flag.String("local", "", "address for the programs of this machine: IP:PORT, or unix: and a path")
	register := flag.String("register", "", "address of a router of this machine: serve there")
	probe := flag.String("probe", "", "address of a router of this machine: be a client there")
	forward := flag.String("forward", "", "address of the machine that has the device of the fixture: forward to it, and have no device. Every client with a route may do everything there")
	source := flag.String("source", "", "with -forward the NetID to have there")
	outgoing := flag.String("tls-client", "", "with -forward PEM file with a certificate and its key: use Secure ADS there, with the CA of -tls-ca")
	port := flag.Uint("port", 0, "with -register the port of the device, and with -probe that of the target")
	flag.Parse()
	if *cert != "" {
		s, err := settings(*cert, *ca, *pin, *login, peers)
		if err != nil {
			return err
		}
		opts = append(opts, server.WithTLS(s))
	}
	b, err := os.ReadFile(*fixture)
	if err != nil {
		return err
	}
	f, err := interop.ParseFixture(b)
	if err != nil {
		return err
	}
	addr, err := f.Addr()
	if err != nil {
		return err
	}
	if *port > math.MaxUint16 {
		return fmt.Errorf("port %d", *port)
	}
	if *probe != "" {
		return ask(*probe, ams.Addr{NetID: addr.NetID, Port: uint16(*port)})
	}
	if *register != "" {
		addr.Port = uint16(*port)
	}
	if *utf8 {
		device = append(device, server.WithUTF8Strings(), server.WithUTF8Names())
	}
	v := f.DeviceVersion
	router, err := server.NewRouter(append(opts, server.WithEvents(func(e server.Event) { fmt.Printf("%+v\n", e) }))...)
	if err != nil {
		return err
	}
	if *forward != "" {
		if err := forwardTo(router, *forward, *source, *outgoing, *ca, addr, peers); err != nil {
			return err
		}
		ln, err := net.Listen("tcp", *listen)
		if err != nil {
			return err
		}
		fmt.Println("listening")
		return router.Serve(ln)
	}
	s, err := server.New(addr, append(device, server.WithInfo(adscodec.DeviceInfo{Name: f.DeviceName, Major: v.Major, Minor: v.Minor, Build: v.Build}))...)
	if err != nil {
		return err
	}
	if *register == "" {
		if err := errors.Join(router.Add(s), addSecond(router, addr, device)); err != nil {
			return err
		}
	}
	s.SetState(adscodec.DeviceState{ADS: adscodec.State(f.ADSState), Device: f.DeviceState})
	if err := s.AddTypes(f.DataTypes...); err != nil {
		return err
	}
	for _, sym := range f.Symbols {
		if v, ok := sym.Value.(adscodec.Variant); ok {
			if err := errors.Join(s.AddSymbol(server.Symbol{Name: sym.Name, Type: sym.Type, Writable: true}), s.SetVariant(sym.Name, v)); err != nil {
				return err
			}
			continue
		}
		data, err := f.Data(sym)
		if err != nil {
			return err
		}
		name := strings.ToLower(sym.Name)
		if err := s.AddSymbol(server.Symbol{Name: sym.Name, Type: sym.Type, Data: data, Writable: strings.Contains(name, "scratch") || strings.Contains(name, "watched") || strings.HasPrefix(name, "types.") || strings.HasPrefix(name, "shapes.")}); err != nil {
			return err
		}
	}
	for _, p := range f.Properties {
		data, err := f.Data(p)
		if err != nil {
			return err
		}
		if err := s.HandleSymbol(p.Name, p.Type, func(context.Context, server.Request) ([]byte, error) { return data, nil },
			func(_ context.Context, r server.Request) ([]byte, error) { data = r.Data; return nil, nil }); err != nil {
			return err
		}
	}
	s.HandleControl(func(_ context.Context, r server.Request) ([]byte, error) {
		s.SetState(adscodec.DeviceState{ADS: r.ADSState, Device: r.DeviceState})
		return nil, nil
	})
	if err := s.HandleRead(statsGroup, func(_ context.Context, r server.Request) ([]byte, error) {
		if r.Offset != subscribedOffset {
			return json.Marshal(router.Stats())
		}
		n := 0
		for _, c := range router.Clients() {
			n += c.Subscriptions
		}
		return json.Marshal(n)
	}); err != nil {
		return err
	}
	if err := addMethods(s, f); err != nil {
		return err
	}
	if *declared {
		if err := addDeclarations(s); err != nil {
			return err
		}
	}
	if *utf8 {
		if err := addTexts(s); err != nil {
			return err
		}
	}
	if *project != "" {
		if err := addProject(s, *project); err != nil {
			return err
		}
	}
	if *udp != "" {
		r, err := discovery.NewResponder(discovery.Info{NetID: addr.NetID, Name: f.DeviceName, Version: discovery.Version{Major: v.Major, Minor: v.Minor, Build: v.Build}}, addRoute)
		if err != nil {
			return err
		}
		go func() { fmt.Fprintln(os.Stderr, "testserver:", r.ListenAndServe(*udp)) }()
	}
	if *files != "" {
		if err := addFiles(router, addr.NetID, *files, *services); err != nil {
			return err
		}
	}
	if *register != "" {
		r, err := s.Register(context.Background(), *register)
		if err != nil {
			return err
		}
		fmt.Println("registered")
		<-r.Done()
		return r.Err()
	}
	if *local != "" {
		network, address := "tcp", *local
		if path, ok := strings.CutPrefix(*local, "unix:"); ok {
			network, address = "unix", path
		}
		ln, err := net.Listen(network, address)
		if err != nil {
			return err
		}
		go func() { fmt.Fprintln(os.Stderr, "testserver:", router.ServeLocal(ln, addr.NetID)) }()
	}
	return router.ListenAndServe(*listen)
}

// forwardTo lets the peers reach the device on another machine, with its second device and
// its files.
func forwardTo(router *server.Router, address, source, cert, ca string, target ams.Addr, peers []ams.NetID) error {
	id, err := ams.ParseNetID(source)
	if err != nil {
		return err
	}
	f := server.Forwarding{Target: target.NetID, Address: address, Source: id,
		Rules: []server.ForwardRule{{Clients: peers, Ports: []uint16{target.Port, target.Port + 1, adscodec.PortSystemService}, Access: server.Full}}}
	if cert != "" {
		c, err := tls.LoadX509KeyPair(cert, cert)
		if err != nil {
			return err
		}
		pem, err := os.ReadFile(ca)
		if err != nil {
			return err
		}
		f.TLS = &secure.Client{Certificate: c, Roots: x509.NewCertPool()}
		if !f.TLS.Roots.AppendCertsFromPEM(pem) {
			return errors.New("no certificate in " + ca)
		}
	}
	return router.Forward(f)
}

// ask is a client at the router of its machine. It reads, writes and subscribes, and
// prints its address.
func ask(router string, target ams.Addr) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, router, client.WithRegistration(0), client.WithCompatibility(client.DotNetNotificationLength))
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	d := c.Device(target)
	state, err := d.State(ctx)
	if err != nil {
		return err
	}
	if err := client.Write[int16](ctx, d, "Main.watched", 7); err != nil {
		return err
	}
	h, err := d.Open(ctx, "Main.watched")
	if err != nil {
		return err
	}
	samples := make(chan []byte, 10)
	s, err := h.Subscribe(ctx, client.SubscribeRequest{Length: 2, Cycle: 20 * time.Millisecond}, func(v client.Sample) { samples <- bytes.Clone(v.Data) })
	if err != nil {
		return err
	}
	for _, want := range []int16{7, 8} { // Main.watched is an INT
		select {
		case got := <-samples:
			var v int16
			if err := binary.Read(bytes.NewReader(got), binary.LittleEndian, &v); err != nil || len(got) != 2 || v != want {
				return fmt.Errorf("sample %x, want %d", got, want)
			}
		case <-ctx.Done():
			return errors.New("no sample")
		}
		if err := client.Write(ctx, d, "Main.watched", want+1); err != nil {
			return err
		}
	}
	v, err := client.Read[int16](ctx, d, "Main.watched")
	if err != nil || v != 9 {
		return fmt.Errorf("read %d, %w", v, err)
	}
	if err := errors.Join(s.Unsubscribe(ctx), h.Close(ctx)); err != nil {
		return err
	}
	fmt.Printf("ok as %s, state %d\n", c.LocalAddr(), state.ADS)
	return nil
}

// statsGroup answers with the counters of the router, as JSON. At subscribedOffset it
// answers with the number of subscriptions that all connections have together.
const (
	statsGroup       = 0x7E01
	subscribedOffset = 1
)

// settings returns those of Secure ADS. The Net ID of the router is not that of the
// device.
func settings(cert, ca, pin, login string, peers []ams.NetID) (s secure.Server, err error) {
	if s.Certificate, err = tls.LoadX509KeyPair(cert, cert); err != nil {
		return s, err
	}
	s.NetID = ams.NetID{192, 0, 2, 9, 1, 1}
	if login != "" {
		// With a login it is that of the device of the fixture, as at a controller: a client that
		// asks for a route compares the two.
		s.NetID = ams.NetID{192, 0, 2, 10, 1, 1}
		user, password, _ := strings.Cut(login, ":")
		s.Login = func(_ context.Context, r secure.LoginRequest) bool {
			return r.Login.Is(user, password)
		}
		return s, nil
	}
	peer := secure.Peer{Name: "client"}
	if ca != "" {
		b, err := os.ReadFile(ca)
		if err != nil {
			return s, err
		}
		if s.Roots = x509.NewCertPool(); !s.Roots.AppendCertsFromPEM(b) {
			return s, errors.New("no CA in " + ca)
		}
	} else {
		f, err := secure.ParseFingerprint(pin)
		if err != nil {
			return s, err
		}
		peer = secure.Peer{Fingerprints: []secure.Fingerprint{f}}
	}
	for _, id := range peers {
		peer.NetID = id
		s.Peers = append(s.Peers, peer)
	}
	return s, nil
}

// addFiles adds a system service, and the services that belong to it.
func addFiles(r *server.Router, id ams.NetID, dir string, services bool) error {
	s, err := server.New(ams.Addr{NetID: id, Port: adscodec.PortSystemService})
	if err != nil {
		return err
	}
	f, err := server.OpenFiles(dir, server.FileOptions{Write: true, Delete: true})
	if err != nil {
		return err
	}
	if services {
		if err := addServices(r, id, s); err != nil {
			return err
		}
	}
	return errors.Join(s.ServeFiles(f), r.Add(s), s.ServeSystemState(func(context.Context) (adscodec.SystemState, error) {
		return adscodec.SystemState{DeviceState: s.State(), RestartIndex: 7, Version: 3, Revision: 1, Build: 4026}, nil
	}))
}

// addSecond adds a device with the same NetID on the next port. It has another
// state and one symbol of its own.
func addSecond(r *server.Router, first ams.Addr, opts []server.Option) error {
	s, err := server.New(ams.Addr{NetID: first.NetID, Port: first.Port + 1}, append(slices.Clone(opts), server.WithInfo(adscodec.DeviceInfo{Name: "Second", Major: 1, Minor: 2, Build: 3}))...)
	if err != nil {
		return err
	}
	s.SetState(adscodec.DeviceState{ADS: adscodec.StateStop, Device: 9})
	return errors.Join(r.Add(s), s.AddSymbol(server.Symbol{Name: "Second.value", Type: "INT", Writable: true, Data: []byte{0xD2, 0x04}}))
}

// addDeclarations adds strings with an encoding, and a structure that extends
// another one: once with all members in its entry, and once with its own only. An array of
// samples has an element that stands for all of them.
func addDeclarations(s *server.Server) error {
	utf8 := []adscodec.Attribute{{Name: "TcEncoding", Value: "UTF-8"}}
	number := func(name string, offset uint32) adscodec.DataType {
		return adscodec.DataType{Name: name, Type: "INT", DataType: 2, Offset: offset, Size: 2}
	}
	structure := func(name, base string, size uint32, members ...adscodec.DataType) adscodec.DataType {
		return adscodec.DataType{Name: name, Type: base, DataType: 65, Size: size, Members: members}
	}
	text := adscodec.DataType{Name: "text", Type: "STRING(7)", DataType: 30, Size: 8, Attributes: utf8}
	plain := adscodec.DataType{Name: "plain", Type: "STRING(7)", DataType: 30, Offset: 8, Size: 8}
	list := adscodec.DataType{Name: "ARRAY [0..1] OF STRING(7)", Type: "STRING(7)", DataType: 30, Size: 16, Dimensions: []adscodec.Dimension{{Lower: 0, Length: 2}}}
	samples := adscodec.DataType{Name: "ARRAY [0..3] OF INT", Type: "INT", DataType: 2, Size: 8, Flags: adscodec.TypeFlagOversampling, Dimensions: []adscodec.Dimension{{Lower: 0, Length: 4}}}
	if err := s.AddTypes(samples, adscodec.DataType{Name: "INT", DataType: 2, Size: 2}, adscodec.DataType{Name: "STRING(7)", DataType: 30, Size: 8},
		list,
		adscodec.DataType{Name: "T_Text", Type: "STRING(7)", DataType: 30, Size: 8, Attributes: utf8},
		structure("ST_Texts", "", 16, text, plain), structure("ST_Holder", "", 16, adscodec.DataType{Name: "list", Type: list.Name, DataType: 30, Size: 16, Attributes: utf8}), structure("ST_Base", "", 2, number("a", 0)),
		adscodec.DataType{Name: "POINTER TO ST_All", DataType: 65, Size: 8, Flags: 1 << 23}, adscodec.DataType{Name: "REFERENCE TO ST_All", DataType: 65, Size: 8, Flags: 1 << 2},
		adscodec.DataType{Name: "INT (1..5)", Type: "INT", DataType: 2, Size: 2},
		structure("ST_Links", "", 16, adscodec.DataType{Name: "p", Type: "POINTER TO ST_All", DataType: 65, Size: 8}, adscodec.DataType{Name: "r", Type: "REFERENCE TO ST_All", DataType: 65, Offset: 8, Size: 8}),
		adscodec.DataType{Name: "FB_Base", DataType: 65, Size: 16, Flags: adscodec.TypeFlagMethods, Methods: []adscodec.Method{}, Members: []adscodec.DataType{number("a", 8)}},
		adscodec.DataType{Name: "FB_Drive", Type: "FB_Base", DataType: 65, Size: 16, Flags: adscodec.TypeFlagMethods, Methods: []adscodec.Method{}, Members: []adscodec.DataType{number("a", 8), number("b", 10)}},
		adscodec.DataType{Name: adscodec.VariantType, DataType: 65, Size: 24}, structure("ST_Variant", "", 32, number("n", 0), adscodec.DataType{Name: "v", Type: adscodec.VariantType, DataType: 65, Offset: 8, Size: 24}),
		structure("ST_Own", "ST_Base", 4, number("b", 2)), structure("ST_All", "ST_Base", 4, number("a", 0), number("b", 2))); err != nil {
		return err
	}
	euro, e := []byte("\u20ac\x00\x00\x00\x00\x00"), []byte("\xe9\x00\x00\x00\x00\x00\x00\x00")
	for _, sym := range []server.Symbol{
		{Name: "Declared.text", Type: "STRING(7)", Attributes: utf8, Data: euro}, {Name: "Declared.plain", Type: "STRING(7)", Data: e},
		{Name: "Declared.texts", Type: "ST_Texts", Data: append(append([]byte{}, euro...), e...)},
		{Name: "Declared.list", Type: "ARRAY [0..1] OF STRING(7)", Attributes: utf8, Data: append(append([]byte{}, euro...), euro...)},
		{Name: "Declared.alias", Type: "T_Text", Data: euro},
		{Name: "Declared.holder", Type: "ST_Holder", Data: append(append([]byte{}, euro...), euro...)},
		{Name: "Declared.own", Type: "ST_Own", Data: []byte{1, 0, 2, 0}}, {Name: "Declared.all", Type: "ST_All", Data: []byte{1, 0, 2, 0}},
		{Name: "Declared.samples", Type: samples.Name, Data: []byte{1, 0, 2, 0, 3, 0, 4, 0}},
		{Name: "Declared.moved", Type: "ST_All", Writable: true, Data: []byte{3, 0, 4, 0}},
		{Name: "Declared.holds", Type: "ST_Variant", Writable: true, Data: append([]byte{7}, make([]byte, 31)...)},
		{Name: "Declared.links", Type: "ST_Links"}, {Name: "Declared.p", Type: "POINTER TO ST_All"}, {Name: "Declared.r", Type: "REFERENCE TO ST_All"},
		{Name: "Declared.range", Type: "INT (1..5)", Writable: true, Data: []byte{3, 0}},
		{Name: "Declared.block", Type: "FB_Drive", Writable: true, Data: []byte{0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 2, 0, 0, 0, 0, 0}},
	} {
		if err := s.AddSymbol(sym); err != nil {
			return err
		}
	}
	for name, target := range map[string]string{"links.p": "moved", "links.r": "moved", "p": "moved", "r": "moved"} {
		if err := s.SetPointer("Declared."+name, "Declared."+target); err != nil {
			return err
		}
	}
	if err := s.SetVariant("Declared.holds.v", adscodec.Variant{Type: "STRING(7)", Value: "abc"}); err != nil {
		return err
	}
	return s.HandleSymbol("Declared.samples[T4]", "INT", func(context.Context, server.Request) ([]byte, error) { return []byte{9, 0}, nil }, nil)
}

// addTexts adds strings without an attribute whose text is UTF-8.
func addTexts(s *server.Server) error {
	text := []byte("\u20ac\u00e9\x00\x00\x00")
	member := adscodec.DataType{Name: "text", Type: "STRING(7)", DataType: 30, Size: 8}
	list := adscodec.DataType{Name: "ARRAY [0..1] OF STRING(7)", Type: "STRING(7)", DataType: 30, Size: 16, Dimensions: []adscodec.Dimension{{Lower: 0, Length: 2}}}
	return errors.Join(
		s.AddTypes(adscodec.DataType{Name: "STRING(7)", DataType: 30, Size: 8}, list, adscodec.DataType{Name: "ST_Text", DataType: 65, Size: 8, Members: []adscodec.DataType{member}}),
		s.AddSymbol(server.Symbol{Name: "Text.plain", Type: "STRING(7)", Data: text}),
		s.AddSymbol(server.Symbol{Name: "Text.holder", Type: "ST_Text", Data: text}),
		s.AddSymbol(server.Symbol{Name: "Text.list", Type: list.Name, Data: append(bytes.Clone(text), text...)}),
		s.AddSymbol(server.Symbol{Name: "Text.\u20ac", Type: "STRING(7)", Comment: "\u00e9", Data: bytes.Clone(text)}),
		s.AddSymbol(server.Symbol{Name: "Text.scratch", Type: "STRING(7)", Writable: true}))
}

func addMethods(s *server.Server, f interop.Fixture) error {
	for _, sym := range f.Symbols {
		for _, t := range f.Types {
			if t.Name != sym.Type {
				continue
			}
			for _, m := range t.Methods {
				if err := s.HandleMethod(sym.Name, m.Name, func(_ context.Context, c server.Call) (server.Result, error) {
					for _, known := range m.Calls {
						if bytes.Equal(known.Input, c.Request.Data) {
							return server.Result{Return: known.ReturnValue, Outputs: known.Outputs}, nil
						}
					}
					return server.Result{}, adscodec.CodeInvalidData
				}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// addProject adds what a PLC project declares.
func addProject(s *server.Server, name string) error {
	b, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	f, err := tmc.Parse(b, tmc.Options{})
	if err != nil {
		return err
	}
	if err := s.AddTypes(f.Types...); err != nil {
		return err
	}
	for _, m := range f.Modules {
		sized := slices.DeleteFunc(m.Symbols, func(v adscodec.Symbol) bool { return v.Size == 0 })
		if err := s.AddSymbols(sized, true); err != nil {
			return err
		}
	}
	return nil
}

func addRoute(_ context.Context, r discovery.RouteRequest) error {
	fmt.Println(r)
	if subtle.ConstantTimeCompare([]byte(r.UserName), []byte("Administrator"))&subtle.ConstantTimeCompare([]byte(r.Password), []byte("1")) != 1 {
		return adscodec.CodeInvalidAccess
	}
	return nil
}
