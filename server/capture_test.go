// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/capture"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

const captures = "../testdata/captures"

var cx1020 = ams.NetID{5, 13, 117, 96, 1, 1}

// description is what the CX1020 says about itself, with the length that it
// gives for a read of four bytes.
const description = "<TcTargetDesc><TargetType>CX1020-CE</TargetType><TargetVersion><Version>2</Version><Revision>11</Revision><Build>2228</Build></TargetVersion>" +
	"<TargetFeatures><Level>PLC</Level><Drivers><Driver>TcRTime</Driver><Driver>TcIo</Driver><Driver>TcPlc</Driver><Driver>TcCam</Driver></Drivers><NetId>5.13.117.96.1.1</NetId></TargetFeatures>" +
	"<Hardware><Model>1020</Model><SerialNo>63667</SerialNo><CPUVersion>6.9</CPUVersion><Date>21.9.12</Date><CPUArchitecture>0</CPUArchitecture></Hardware>" +
	"<OsImage><ImageDevice>CX1020</ImageDevice><ImageVersion>3.52</ImageVersion><ImageLevel>HPS</ImageLevel><OsName>Windows CE</OsName><OsVersion>6.0</OsVersion></OsImage></TcTargetDesc>\x00"

// recordedState makes the services that the tool asked, in the state that the
// device had. It is written by hand. phase is what the read of the I/O service
// at port 200 gives, which changes between recordings, and connections the list
// of the router, whose layout is not published.
func recordedState(t *testing.T, r *server.Router, phase *uint32, connections []byte) {
	t.Helper()
	number := func(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
	services := map[uint16]struct {
		info  adscodec.DeviceInfo
		group map[uint32]func(offset uint32, length int, data []byte) ([]byte, error)
	}{
		1: {group: map[uint32]func(uint32, int, []byte) ([]byte, error){
			3: func(offset uint32, _ int, _ []byte) ([]byte, error) {
				if offset == 2 {
					return number(4), nil
				}
				return connections, nil
			}}},
		100: {}, // the log
		200: {group: map[uint32]func(uint32, int, []byte) ([]byte, error){
			1: func(uint32, int, []byte) ([]byte, error) { return number(*phase), nil }}},
		300: {info: adscodec.DeviceInfo{Name: "I/O Server", Major: 2, Minor: 11, Build: 2100}},
		800: {info: adscodec.DeviceInfo{Name: "PLC Server", Major: 2, Minor: 11, Build: 2103}},
		10000: {info: adscodec.DeviceInfo{Name: "TwinCAT CE", Major: 2, Minor: 11, Build: 2228}, group: map[uint32]func(uint32, int, []byte) ([]byte, error){
			// The registry. A value that is not there gives 2, the code of Windows for
			// a file that is not found.
			200: func(_ uint32, _ int, data []byte) ([]byte, error) {
				key, value, _ := strings.Cut(strings.TrimSuffix(string(data), "\x00"), "\x00")
				switch {
				case key == `Software\Beckhoff\TwinCAT\Drivers` && strings.Contains(" TcRTime TCRTIME TCPLC TCCAM ", " "+value+" "):
					return []byte{0}, nil
				case key == `Software\Microsoft\Windows NT\CurrentVersion\WinLogon` && value == "AutoAdminLogon":
					return []byte("0\x00"), nil
				}
				return nil, adscodec.ReturnCode(2)
			},
			220: func(offset uint32, _ int, _ []byte) ([]byte, error) {
				switch offset {
				case 1:
					return number(5), nil
				case 6:
					return number(2), nil
				}
				return nil, adscodec.CodeInvalidIndexOffset
			},
			700: func(_ uint32, length int, _ []byte) ([]byte, error) {
				if length == 4 {
					return number(uint32(len(description))), nil
				}
				return []byte(description), nil
			},
			702: func(uint32, int, []byte) ([]byte, error) { return []byte("CX_0D7560\x00"), nil },
			703: func(uint32, int, []byte) ([]byte, error) {
				var b []byte
				for _, n := range []uint32{0, 0, 14, 12, 14, 1, 12, 8} {
					b = append(b, number(n)...)
				}
				return append(b, "PCI\\TCI8255X2\x00192.168.1.8\x00255.255.255.0\x00\x0010.1.176.15\x000.0.0.5\x00"...), nil
			},
			900: func(uint32, int, []byte) ([]byte, error) {
				return append(append(number(16), number(11)...), "640 480 60\x00"...), nil
			},
		}},
	}
	for port, service := range services {
		s, err := server.New(ams.Addr{NetID: cx1020, Port: port}, server.WithInfo(service.info))
		if err != nil {
			t.Fatal(err)
		}
		s.SetState(adscodec.DeviceState{ADS: adscodec.StateRun, Device: 2})
		for group, f := range service.group {
			h := func(_ context.Context, r server.Request) ([]byte, error) { return f(r.Offset, r.ReadLength, r.Data) }
			handle := s.HandleRead
			if group == 200 {
				handle = s.HandleChange // a ReadWrite can change something
			}
			if err := handle(group, h); err != nil {
				t.Fatal(err)
			}
		}
		if port == 100 {
			if err := s.AddSymbol(server.Symbol{Name: "log", Type: "BYTE", Data: []byte{0}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.Add(s); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCaptureServer sends every recorded request to a server, and compares the
// answers with those of the CX1020 byte for byte.
func TestCaptureServer(t *testing.T) {
	m, err := capture.Load(captures)
	if err != nil {
		t.Fatal(err)
	}
	total := map[string]int{}
	for _, c := range m.Captures {
		f, err := capture.Open(filepath.Join(captures, c.File))
		if err != nil {
			t.Fatal(err)
		}
		all, _ := f.Exchanges()
		if !strings.HasPrefix(c.File, "iti/") {
			continue // TestCapturePLC and TestCaptureTwinCAT3 have these
		}
		synctest.Test(t, func(t *testing.T) { replay(t, c.File, all, total) })
	}
	want := map[string]int{"same": 2371, "device name with bytes behind the zero": 6, "notification handle": 12, "no answer recorded": 9, "subscription to an index group refused": 12}
	if fmt.Sprint(total) != fmt.Sprint(want) {
		t.Errorf("%v, want %v", total, want)
	}
}

func replay(t *testing.T, name string, all []capture.Exchange, total map[string]int) {
	t.Helper()
	phase, connections := uint32(0), []byte(nil)
	for _, x := range all { // what is not published comes from the recording
		if x.Response != nil && len(x.Response.Data) == 278 {
			connections = x.Response.Data[46:]
		}
	}
	router, err := server.NewRouter(server.WithRoute(ams.NetID{192, 168, 1, 99, 1, 1}, netip.MustParseAddr("192.168.1.99")), server.WithRoute(ams.NetID{192, 168, 1, 199, 1, 1}, netip.MustParseAddr("192.168.1.99")))
	if err != nil {
		t.Fatal(err)
	}
	recordedState(t, router, &phase, connections)
	ln := pipe.Listen("192.168.1.8:48898")
	served := make(chan error, 1)
	go func() { served <- router.Serve(ln) }()
	conns := map[int]net.Conn{}
	type handle struct {
		device capture.Addr
		number uint32
	}
	handles := map[handle]uint32{} // of the device, to those of the server
	for _, x := range all {
		if x.Request == nil {
			continue
		}
		conn := conns[x.Request.Stream]
		if conn == nil {
			if conn, err = ln.Dialer("192.168.1.99:49179")(t.Context(), "", ""); err != nil {
				t.Fatal(err)
			}
			conns[x.Request.Stream] = conn
		}
		request := bytes.Clone(x.Request.Data)
		command := binary.LittleEndian.Uint16(request[22:])
		if command == adscodec.CmdDeleteNotification {
			h, ok := handles[handle{x.Request.Target(), binary.LittleEndian.Uint32(request[capture.HeaderLen:])}]
			if !ok {
				t.Fatalf("%s: frame %d deletes an unknown handle", name, x.Request.Frame)
			}
			binary.LittleEndian.PutUint32(request[capture.HeaderLen:], h)
		}
		if command == adscodec.CmdAddNotification {
			// This server has subscriptions to symbols, and not to the index groups of
			// a handler. The recorded one is for the messages of the log.
			if got := exchange(t, conn, request); binary.LittleEndian.Uint32(got[capture.HeaderLen:]) != uint32(adscodec.CodeInvalidIndexGroup) || len(got) != capture.HeaderLen+8 {
				t.Errorf("%s: frame %d: %x", name, x.Request.Frame, got)
			}
			total["subscription to an index group refused"]++
			// The same request for one byte of a symbol.
			for i, v := range []uint32{server.SymbolGroup, 0, 1} {
				binary.LittleEndian.PutUint32(request[capture.HeaderLen+4*i:], v)
			}
		}
		var want []byte
		if x.Response != nil {
			want = bytes.Clone(x.Response.Data)
		}
		if binary.LittleEndian.Uint16(request[12:]) == 200 && want != nil {
			phase = binary.LittleEndian.Uint32(want[46:])
		}
		got := exchange(t, conn, request)
		if want == nil {
			total["no answer recorded"]++
			continue
		}
		kind := "same"
		switch {
		case command == adscodec.CmdAddNotification && len(got) == len(want):
			// The server chooses its own handles.
			const at = capture.HeaderLen + 4
			handles[handle{x.Request.Target(), binary.LittleEndian.Uint32(want[at:])}] = binary.LittleEndian.Uint32(got[at:])
			copy(want[at:], got[at:])
			kind = "notification handle"
		case bytes.HasSuffix(want, []byte("I/O Server\x00\x00COM%")):
			clear(want[len(want)-4:])
			kind = "device name with bytes behind the zero"
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: frame %d %x is answered\n%x, want\n%x", name, x.Request.Frame, request, got, want)
			kind = "different"
		}
		total[kind]++
	}
	for _, c := range conns {
		_ = c.Close()
	}
	_ = router.Close()
	<-served
	<-router.Done()
}

// exchange sends a request, and returns the next frame that is no notification.
func exchange(t *testing.T, conn net.Conn, request []byte) []byte {
	t.Helper()
	sent := make(chan error, 1)
	go func() { _, err := conn.Write(request); sent <- err }() // a notification can come first
	defer func() {
		if err := <-sent; err != nil {
			t.Error(err)
		}
	}()
	for {
		head := make([]byte, 6)
		if _, err := io.ReadFull(conn, head); err != nil {
			t.Fatal(err)
		}
		b := append(head, make([]byte, binary.LittleEndian.Uint32(head[2:]))...)
		if _, err := io.ReadFull(conn, b[6:]); err != nil {
			t.Fatal(err)
		}
		if binary.LittleEndian.Uint16(b[22:]) != adscodec.CmdNotification {
			return b
		}
	}
}

// plcSymbols are the variables of the PLC of the recordings of PLC4X, as its
// program declares them, with their values in the bytes of IEC 61131-3 and
// TwinCAT. ManualAdsDriverTest.java of PLC4X has the program.
var plcSymbols = []struct {
	name, typ string
	value     []byte
}{
	{"BOOL", "BOOL", []byte{1}}, {"BYTE", "BYTE", []byte{42}}, {"SINT", "SINT", []byte{0x100 - 42}}, {"USINT", "USINT", []byte{42}},
	{"WORD", "WORD", little(2, 42424)}, {"UINT", "UINT", little(2, 42424)}, {"INT", "INT", little(2, 0x10000-2424)},
	{"DWORD", "DWORD", little(4, 4242442424)}, {"UDINT", "UDINT", little(4, 4242442424)}, {"DINT", "DINT", little(4, 0x1_0000_0000-242442424)},
	{"LINT", "LINT", little(8, 1<<64-4242442424242424242)}, {"ULINT", "ULINT", little(8, 4242442424242424242)},
	{"REAL", "REAL", little(4, 0x40490FDB)}, {"LREAL", "LREAL", little(8, 0x4005BF0A8B145FCF)},
	{"TIME", "TIME", little(4, 1234)}, {"LTIME", "LTIME", little(8, 86_455_392_034_002_044)},
	{"DATE", "DATE", little(4, 259_891_200)}, {"DT", "DT", little(4, 70_675_200)}, {"DATE_AND_TIME", "DATE_AND_TIME", little(4, 831_396_990)},
	{"TIME_OF_DAY", "TIME_OF_DAY", little(4, 56_190_123)}, {"TOD", "TOD", little(4, 58_638_123)},
	{"STRING", "STRING(80)", append([]byte("hurz"), make([]byte, 77)...)},
	{"WSTRING", "WSTRING(80)", append([]byte("w\x00o\x00l\x00f\x00\x00\x00o\x00l\x00f\x00l\x00a\x00m\x00m\x00"), make([]byte, 138)...)}, // with the rest of an earlier, longer text
}

func little(n int, v uint64) []byte { return binary.LittleEndian.AppendUint64(nil, v)[:n] }

// TestCapturePLC sends the requests of PLC4X to a server that has the variables
// of the recorded PLC, and compares the answers.
func TestCapturePLC(t *testing.T) {
	total := map[string]int{}
	for _, name := range []string{"plc4x_twincat3_iec-types.pcap", "plc4x_twincat3_read-wstring.pcap"} {
		f, err := capture.Open(filepath.Join(captures, "plc4x", name))
		if err != nil {
			t.Fatal(err)
		}
		all, _ := f.Exchanges()
		synctest.Test(t, func(t *testing.T) { replayPLC(t, all, total) })
	}
	if want := (map[string]int{"same": 124, "handle": 24, "sum with zeros behind the texts": 100}); fmt.Sprint(total) != fmt.Sprint(want) {
		t.Errorf("%v, want %v", total, want)
	}
}

func replayPLC(t *testing.T, all []capture.Exchange, total map[string]int) {
	t.Helper()
	first, err := ams.ParseHeader(all[0].Request.Data[6:])
	if err != nil {
		t.Fatal(err)
	}
	s, err := server.New(first.Target, server.WithRoute(first.Source.NetID, netip.MustParseAddr("192.168.23.200")))
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range plcSymbols {
		if err := s.AddSymbol(server.Symbol{Name: "MAIN.hurz_" + x.name, Type: x.typ, Data: x.value}); err != nil {
			t.Fatal(err)
		}
	}
	ln := pipe.Listen("192.168.23.20:48898")
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	conn, err := ln.Dialer("192.168.23.200:50000")(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	handles := map[uint32]uint32{}
	swap := func(b []byte) {
		h, ok := handles[binary.LittleEndian.Uint32(b)]
		if !ok {
			t.Fatalf("unknown handle %x", b[:4])
		}
		binary.LittleEndian.PutUint32(b, h)
	}
	const data = capture.HeaderLen
	for _, x := range all {
		request, want := bytes.Clone(x.Request.Data), bytes.Clone(x.Response.Data)
		group := binary.LittleEndian.Uint32(request[data:])
		var items []adscodec.ReadRequest
		switch group {
		case adscodec.GroupValueByHandle:
			swap(request[data+4:])
		case adscodec.GroupSumRead:
			if items, err = adscodec.ParseSumReadRequest(request[data+16:], binary.LittleEndian.Uint32(request[data+4:])); err != nil {
				t.Fatal(err)
			}
			for i := range items {
				swap(request[data+16+12*i+4:])
			}
		}
		got := exchange(t, conn, request)
		kind := "same"
		switch {
		case group == adscodec.GroupHandleByName && len(got) == len(want):
			handles[binary.LittleEndian.Uint32(want[data+8:])] = binary.LittleEndian.Uint32(got[data+8:])
			copy(want[data+8:], got[data+8:])
			kind = "handle"
		case group == adscodec.GroupSumRead && len(got) == len(want):
			// PLC4X asks for 256 and 512 bytes of the texts. The PLC gives that, with
			// what is in its buffer behind the 81 and 162 bytes. The server gives
			// zeros there.
			at := data + 8 + 4*len(items)
			for _, item := range items {
				if size := map[uint32]int{256: 81, 512: 162}[item.Length]; size != 0 {
					clear(want[at+size : at+int(item.Length)])
				}
				at += int(item.Length)
			}
			kind = "sum with zeros behind the texts"
		}
		if !bytes.Equal(got, want) {
			total["different"]++
			if total["different"] < 5 {
				t.Errorf("frame %d %x is answered\n%x, want\n%x", x.Request.Frame, request, got, want)
			}
			continue
		}
		total[kind]++
	}
	_ = conn.Close()
	_ = s.Close()
	<-served
	<-s.Done()
}

// TestCaptureTwinCAT3 sends the requests that the ADS Monitor of TwinCAT 3.1.4024
// recorded to a server, and compares the answers.
//
// The fourth recording from there, with the symbols of a PLC, is not here: it is
// mostly of a group that is not published (0x850000E). TestTables of
// internal/capture and TestCaptureClient have it.
func TestCaptureTwinCAT3(t *testing.T) {
	version := []byte("V\x00S\x00_\x00V\x00E\x00R\x00S\x00I\x00O\x00N\x00") // of a program for Windows
	for name, want := range map[string]int{"device-info": 1, "system-version": 1, "write-control": 80} {
		f, err := capture.Open(filepath.Join(captures, "dsian", "unknown_twincat3_"+name+".pcap"))
		if err != nil {
			t.Fatal(err)
		}
		all, _ := f.Exchanges()
		first, err := ams.ParseHeader(all[0].Request.Data[6:])
		if err != nil {
			t.Fatal(err)
		}
		synctest.Test(t, func(t *testing.T) {
			router, err := server.NewRouter(server.WithRoute(first.Source.NetID, netip.MustParseAddr("192.168.3.1")))
			if err != nil {
				t.Fatal(err)
			}
			var controls []string
			var text []byte                          // the version of the system service
			system := map[ams.NetID]*server.Server{} // a tool asks its own TwinCAT and another one
			for _, port := range []uint16{200, 300, 10000, 10000} {
				address := ams.Addr{NetID: first.Source.NetID, Port: port}
				if port == 10000 && system[address.NetID] != nil {
					address.NetID = first.Target.NetID
				}
				if port == 10000 && system[address.NetID] != nil {
					continue // it asks its own only
				}
				s, err := server.New(address, server.WithInfo(adscodec.DeviceInfo{Name: "TwinCAT System", Major: 3, Minor: 1, Build: 4024}))
				if err != nil {
					t.Fatal(err)
				}
				s.HandleControl(func(_ context.Context, r server.Request) ([]byte, error) {
					controls = append(controls, fmt.Sprintf("%d to %d", port, r.ADSState))
					return nil, nil
				})
				if err := router.Add(s); err != nil {
					t.Fatal(err)
				}
				if port == 10000 {
					system[address.NetID] = s
				}
				if err := s.HandleRead(700, func(context.Context, server.Request) ([]byte, error) { return text, nil }); err != nil {
					t.Fatal(err)
				}
			}
			ln := pipe.Listen("192.168.3.1:48898")
			served := make(chan error, 1)
			go func() { served <- router.Serve(ln) }()
			conn, err := ln.Dialer("192.168.3.1:50000")(t.Context(), "", "")
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, x := range all {
				if x.Response == nil {
					continue
				}
				recorded := x.Response.Data[capture.HeaderLen:]
				switch x.Request.Data[22] {
				case byte(adscodec.CmdRead):
					text = recorded[8:]
					if !bytes.Contains(text[:40], version) {
						t.Errorf("%q", text)
					}
				case byte(adscodec.CmdReadState): // the state changes during the recording
					system[ams.NetID(x.Request.Data[6:12])].SetState(adscodec.DeviceState{ADS: adscodec.State(recorded[4]), Device: binary.LittleEndian.Uint16(recorded[6:])})
				}
				if got := exchange(t, conn, x.Request.Data); !bytes.Equal(got, x.Response.Data) {
					t.Errorf("%s: frame %d is answered\n%x, want\n%x", name, x.Request.Frame, got, x.Response.Data)
				}
				n++
			}
			if n != want {
				t.Errorf("%s: %d answers, want %d", name, n, want)
			}
			if got := fmt.Sprint(controls); name == "write-control" && got != "[300 to 6 200 to 6 300 to 15 200 to 15]" {
				t.Error(got)
			}
			_ = conn.Close()
			_ = router.Close()
			<-served
			<-router.Done()
		})
	}
}

// TestCaptureRefusals has requests like those that a CX9000 with TwinCAT 2.11
// and a CX8190 with TwinCAT 3.1 refused, with their answer: 0x705 and a length
// of 0. The captures are not in the repository, see extended.json.
func TestCaptureRefusals(t *testing.T) {
	number := func(all ...uint32) (b []byte) {
		for _, v := range all {
			b = binary.LittleEndian.AppendUint32(b, v)
		}
		return b
	}
	route(t, nil, func(t *testing.T, r *routed) {
		join(t, r, device(t, plc, 1))
		conn, err := r.ln.Dialer(clientIP.String()+":50000")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		for name, c := range map[string]struct {
			command uint16
			data    []byte
		}{
			// The upload information has 24 bytes or more.
			"one byte of 0xF00F": {adscodec.CmdRead, number(adscodec.GroupUploadInfo2, 0, 1)},
			// Two items that announce 128 bytes each, with 4 bytes of data.
			"sum write without all data": {adscodec.CmdReadWrite, number(adscodec.GroupSumWrite, 2, 8, 28, server.SymbolGroup, 0, 128, server.SymbolGroup, 0, 128, 7)},
		} {
			h := ams.Header{Target: plc, Source: ams.Addr{NetID: clientID, Port: 40000}, Command: c.command, StateFlags: adscodec.FlagCommand, Length: uint32(len(c.data)), InvokeID: 1}
			got := exchange(t, conn, append(h.Append(append([]byte{0, 0}, number(uint32(ams.HeaderLen+len(c.data)))...)), c.data...))
			if want := number(uint32(adscodec.CodeInvalidSize), 0); !bytes.Equal(got[capture.HeaderLen:], want) {
				t.Errorf("%s: %x, want %x", name, got[capture.HeaderLen:], want)
			}
		}
		_ = conn.Close()
	})
}
