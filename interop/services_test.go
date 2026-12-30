//go:build interop

// SPDX-License-Identifier: MIT

package interop

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/interop"
)

// testServices has adstool, the program of AdsLib as Beckhoff has it, and ads-async use the
// services of the system in package server. It compares what adstool prints with what the
// test server has, and looks for each change at the server.
func testServices(t *testing.T, net lan, raw []byte, target ams.Addr) {
	const system, router, license, realtime, io, master = adscodec.PortSystemService, adscodec.PortRouter, adscodec.PortLicense, adscodec.PortRealtime, adscodec.PortIO, adscodec.PortEtherCATMaster
	host, local, own := net.subnet+"124", "192.0.2.135.1.1", ams.NetID{192, 0, 2, 35, 1, 1}
	args := slices.Concat([]string{"--ip", host, "--tmpfs", "/data:mode=1777", "-p", "127.0.0.1::" + net.port()}, serverArgs(t, net, raw),
		[]string{"-files", "/data", "-route", local + "=" + net.subnet + "135", "-route", "192.0.2.138.1.1=" + net.subnet + "138", "-route", "192.0.2.136.1.1=" + net.subnet + "136", "-route", own.String() + "=" + net.subnet + "1"})
	id := container(t, append(args, "-services")...)
	bus := target.NetID
	bus[4]++
	p := newPeer(t, net, "adslib", 135, local, host, interop.Fixture{})
	tool := func(at ams.NetID, port uint16, input string, command ...string) (exit int, output, messages string) {
		t.Helper()
		flags := []string{"--target-netid", at.String(), "--target-port", fmt.Sprint(port)}
		if input != "" {
			flags = append(flags, "--data", hex.EncodeToString([]byte(input)))
		}
		var r struct {
			ExitCode         int
			Output, Messages string
		}
		a := p.run(t, "tool", slices.Concat(flags, []string{"--"}, command)...)
		if !a.OK || json.Unmarshal(a.Result, &r) != nil {
			t.Fatalf("%q: %v", command, a)
		}
		b, err := hex.DecodeString(r.Output)
		if err != nil {
			t.Fatal(err)
		}
		return r.ExitCode, string(b), r.Messages
	}
	prints := func(want string, at ams.NetID, port uint16, command ...string) {
		t.Helper()
		if exit, got, messages := tool(at, port, "", command...); exit != 0 || got != want {
			t.Errorf("%q: exit code %d, %s\n%s\nwant\n%s", command, exit, messages, got, want)
		}
	}
	changes := 0
	changed := func(want ...string) {
		t.Helper()
		var all []string
		enough := func(log string) bool { return strings.Count(log, "changed: ") >= changes+len(want) }
		for line := range strings.Lines(logged(t, id, enough)) {
			if c, ok := strings.CutPrefix(strings.TrimSpace(line), "changed: "); ok {
				all = append(all, c)
			}
		}
		if got := all[min(changes, len(all)):]; !slices.Equal(got, want) {
			t.Errorf("changed %q, want %q", got, want)
		}
		changes = len(all)
	}

	const processors = "RTimeCpuSettings:\nnWinCPUs: 3\nnNonWinCPUs: 1\ndwAffinityMask: 0xa\nnRtCpus: 2\nnCpuType: 0x24a\nnCpuFamily: 0x6\nnCpuFreq: 2400\n1: 2 11 50\n3: 4 13 50\n"
	prints("OrderNo.;Instances;Status;License\nTC1000;CPU;Valid;Licence 1\nTC2000;4;Valid (Trial);Licence 2\nTC3000;CPU;0x1234;Licence 3\n", target.NetID, license, "license", "onlineinfo")
	prints("50\n", target.NetID, license, "license", "platformid")
	prints("00112233-4455-6677-8899-AABBCCDDEEFF\n", target.NetID, license, "license", "systemid")
	prints("123456\n", target.NetID, license, "license", "volumeno")
	prints(processors, target.NetID, realtime, "rtime", "read-latency")
	prints("PCI devices found: 2\n3:0 @ 0x00000001f0000004\n7:2 @ 0x00000000e0000000\n", target.NetID, router, "pciscan", "0x15EC5000")
	prints("PCI devices found: 0\n", target.NetID, router, "pciscan", "0x15EC5001")
	prints("1 | 94 | Device 1 (EtherCAT) | "+bus.String()+" | 2\n", target.NetID, io, "ecat", "list-masters")
	prints("1001 | OP\n1002 | INIT NO_COMM\n", bus, master, "ecat", "list-slaves")
	prints("Deviation < | Count (neg) | Count (pos)\n1 | 20 | 10\n2 | 21 | 11\n5 | 22 | 12\n10 | 23 | 13\n20 | 24 | 14\n50 | 25 | 15\n100 | 26 | 16\n200 | 27 | 17\n500 | 28 | 18\n∞ | 29 | 19\nSum | 3 | 4\n", bus, master, "dc-diag", "print")
	changed() // by none of them

	prints(processors, target.NetID, realtime, "rtime", "reset-latency")
	changed("latency of 1", "latency of 3")
	prints("", target.NetID, realtime, "rtime", "set-shared-cores", "2")
	prints("", target.NetID, realtime, "rtime", "set-shared-cores", "0xffffffff")
	changed("cores {Count:2 Reset:false}", "cores {Count:0 Reset:true}")
	for _, c := range [][2]string{{"activate", "start clocks"}, {"clear", "clear clocks"}, {"deactivate", "stop clocks"}} {
		prints("", bus, master, "dc-diag", c[0])
		changed(c[1])
	}
	prints("", target.NetID, system, "startprocess", "--directory=/var/log", "--hidden", "/usr/bin/ls", "-l --all")
	prints("", target.NetID, system, "startprocess", "a.exe")
	changed(`start "/usr/bin/ls" in "/var/log" with "-l --all", hidden true`, `start "a.exe" in "" with "", hidden false`)

	// The registry: what adstool reads, what it writes, and what package client then has.
	const header, key = "Windows Registry Editor Version 5.00\n", `HKEY_LOCAL_MACHINE\SOFTWARE\Beckhoff\TwinCAT3`
	prints(header+"\n["+key+"]\n@=\"default\"\n\"a \\\"quoted\\\" \\\\ name\"=\"C:\\\\TwinCAT\"\n"+
		// adstool prints a DWORD with its bytes the other way round. It is not so on the wire:
		// its import below sends the first byte of 0x12345678 last.
		"\"number\"=dword:78563412\n\"bytes\"=hex:01,02,ff\n\"list\"=hex(7):61,00,62,00,00\n"+
		"\n["+key+`\3.1]`+"\n\"build\"=hex(b):01,02,03,04,05,06,07,08\n\n", target.NetID, system, "registry", "export", key)
	registry := dial(t, net, id, own).SystemService(target.NetID).Registry()
	const path, below = `SOFTWARE\Beckhoff\TwinCAT3`, `SOFTWARE\Beckhoff\TwinCAT3\new\key`
	file := header + "\n[" + key + `\new\key]` + "\n@=\"d\"\n\"text\"=\"a \\\\ b\"\n\"number\"=dword:12345678\n\"large\"=hex(b):08,07,06,05,04,03,02,01\n\"list\"=hex(7):78,00,00\n\"bytes\"=hex:00,ff\n"
	if exit, _, messages := tool(target.NetID, system, file, "registry", "import"); exit != 0 {
		t.Error(exit, messages)
	}
	values, err := registry.Values(t.Context(), adscodec.RegistryLocalMachine, below)
	want := []adscodec.RegistryValue{
		{Type: adscodec.RegistryString, Data: []byte("d\x00")}, {Name: "text", Type: adscodec.RegistryString, Data: []byte("a \\ b\x00")},
		{Name: "number", Type: adscodec.RegistryDWord, Data: []byte{0x78, 0x56, 0x34, 0x12}}, {Name: "large", Type: adscodec.RegistryQWord, Data: []byte{8, 7, 6, 5, 4, 3, 2, 1}},
		{Name: "list", Type: adscodec.RegistryMultiString, Data: []byte("x\x00\x00")}, {Name: "bytes", Type: adscodec.RegistryBinary, Data: []byte{0, 0xFF}},
	}
	same := func(a, b adscodec.RegistryValue) bool {
		return a.Name == b.Name && a.Type == b.Type && bytes.Equal(a.Data, b.Data)
	}
	if err != nil || !slices.EqualFunc(values, want, same) {
		t.Errorf("%+v, %v", values, err)
	}
	if exit, _, messages := tool(target.NetID, system, header+"\n[-"+key+"\\new]\n", "registry", "import"); exit != 0 {
		t.Error(exit, messages)
	}
	if keys, err := registry.Keys(t.Context(), adscodec.RegistryLocalMachine, path); err != nil || !slices.Equal(keys, []string{"3.1"}) {
		t.Errorf("%q, %v", keys, err)
	}
	// A key that is not there has the same answer as an empty one.
	if left, err := registry.Values(t.Context(), adscodec.RegistryLocalMachine, below); err != nil || len(left) != 0 {
		t.Error("the key that was deleted:", left, err)
	}

	if net.tls != nil {
		return // ads-async has no Secure ADS
	}
	testRoutes(t, net, host, target.NetID, changed)

	// The messages are numbered, so that one that is lost or comes twice is seen.
	q := newPeer(t, net, "ads-async", 136, "192.0.2.136.1.1", host, interop.Fixture{NetID: target.NetID.String(), Port: adscodec.PortLog})
	var log struct {
		Messages []struct {
			Timestamp, Sender, Text string
			Port                    int
		}
	}
	a := q.run(t, "log-messages", "--count", "3")
	if !a.OK || json.Unmarshal(a.Result, &log) != nil || len(log.Messages) != 3 {
		t.Fatal(a)
	}
	first := 0
	if _, err := fmt.Sscanf(log.Messages[0].Text, "message %d", &first); err != nil {
		t.Error(a)
	}
	for i, m := range log.Messages {
		if m.Timestamp != "2026-12-28T12:00:00.500000Z" || m.Sender != "PLC" || m.Port != 851 || m.Text != fmt.Sprint("message ", first+i) {
			t.Errorf("%+v", m)
		}
	}
}

// testRoutes has aioads disable and enable routes over MQTT: each of the four switches, a route
// by its broker and topic, and one by its name.
func testRoutes(t *testing.T, net lan, host string, id ams.NetID, changed func(...string)) {
	p := newPeer(t, net, "aioads", 138, "192.0.2.138.1.1", host, interop.Fixture{NetID: id.String(), Port: adscodec.PortSystemService})
	for to, route := range []string{"MQTT:broker.example:Line1", "MQTT:broker.example:Line1", "MQTT:MyBroker", "MQTT:MyBroker"} {
		if a := p.run(t, "switch-route", "--route", route, "--switch", fmt.Sprint(to+1)); !a.OK {
			t.Errorf("switch %d of %s: %s", to+1, route, a)
		}
		changed(fmt.Sprintf("route %q to %d", route, to+1))
	}
	if a := p.run(t, "switch-route", "--route", "MQTT:Unknown", "--switch", "1"); a.String() != fmt.Sprint("ads-error ", int(adscodec.CodeNotFound)) {
		t.Errorf("an unknown route: %s", a)
	}
	changed()
}

// testNoServices shows that a server has none of them by itself.
func testNoServices(t *testing.T, net lan, raw []byte, target ams.Addr) {
	host, local := net.subnet+"125", "192.0.2.137.1.1"
	id := container(t, slices.Concat([]string{"--ip", host, "--tmpfs", "/data:mode=1777"}, serverArgs(t, net, raw), []string{"-files", "/data", "-route", local + "=" + net.subnet + "137"})...)
	p := newPeer(t, net, "adslib", 137, local, host, interop.Fixture{NetID: target.NetID.String()})
	for _, command := range []string{"license systemid", "rtime read-latency", "pciscan 1", "ecat list-masters", "startprocess a.exe", `registry export HKEY_LOCAL_MACHINE\A`} {
		port := map[string]uint16{"l": adscodec.PortLicense, "r": adscodec.PortRealtime, "p": adscodec.PortRouter, "e": adscodec.PortIO}[command[:1]]
		if port == 0 || strings.HasPrefix(command, "registry") {
			port = adscodec.PortSystemService
		}
		var r struct {
			ExitCode int
			Messages string
		}
		a := p.run(t, "tool", append([]string{"--target-port", fmt.Sprint(port), "--"}, strings.Fields(command)...)...)
		if !a.OK || json.Unmarshal(a.Result, &r) != nil || r.ExitCode == 0 && !strings.Contains(r.Messages, "failed with") { // pciscan ends with 0 all the same
			t.Errorf("%s: %v", command, a)
		}
	}
	if log := logged(t, id, has("")); strings.Contains(log, "ChangeDone") || strings.Contains(log, "changed:") {
		t.Error(log)
	}
}
