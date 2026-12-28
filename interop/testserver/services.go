// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/server"
)

func yields[T any](v T) func(context.Context) (T, error) {
	return func(context.Context) (T, error) { return v, nil }
}

// changed prints what a client changed, for the test to read.
func changed(format string, args ...any) error {
	fmt.Printf("changed: "+format+"\n", args...)
	return nil
}

// addServices adds the services of a computer with TwinCAT besides the PLC. Its EtherCAT
// master has a NetID of its own, the next one.
func addServices(r *server.Router, id ams.NetID, system *server.Server) error {
	master := id
	master[4]++
	at := func(id ams.NetID, port uint16) *server.Server {
		s, err := server.New(ams.Addr{NetID: id, Port: port})
		if err == nil {
			err = r.Add(s)
		}
		if err != nil {
			panic(err)
		}
		return s
	}
	registry, err := server.NewRegistry(server.RegistryOptions{Write: true, Delete: true})
	if err != nil {
		return err
	}
	const key = `SOFTWARE\Beckhoff\TwinCAT3`
	number := binary.LittleEndian.AppendUint32
	for _, v := range []adscodec.RegistryValue{
		{Type: adscodec.RegistryString, Data: []byte("default\x00")},
		{Name: `a "quoted" \ name`, Type: adscodec.RegistryString, Data: []byte(`C:\TwinCAT` + "\x00")},
		{Name: "number", Type: adscodec.RegistryDWord, Data: number(nil, 0x12345678)},
		{Name: "bytes", Type: adscodec.RegistryBinary, Data: []byte{1, 2, 0xFF}},
		{Name: "list", Type: adscodec.RegistryMultiString, Data: []byte("a\x00b\x00\x00")},
	} {
		if err := registry.SetValue(adscodec.RegistryLocalMachine, key, v); err != nil {
			return err
		}
	}
	if err := registry.SetValue(adscodec.RegistryLocalMachine, key+`\3.1`, adscodec.RegistryValue{Name: "build", Type: adscodec.RegistryQWord, Data: []byte{1, 2, 3, 4, 5, 6, 7, 8}}); err != nil {
		return err
	}

	routes := server.RouteService{Switch: func(_ context.Context, route string, to adscodec.RouteSwitch) error {
		if route == "MQTT:Unknown" {
			return adscodec.CodeNotFound
		}
		return changed("route %q to %d", route, to)
	}}
	if err := system.ServeRoutes(routes); err != nil {
		return err
	}
	licenses := []adscodec.License{{ID: adscodec.GUID{1}}, {ID: adscodec.GUID{2}, Instances: 4, Status: 596}, {ID: adscodec.GUID{3}, Status: 0x1234}}
	latency := func(maximum uint32) func(context.Context, uint32) (adscodec.Latency, error) {
		return func(_ context.Context, processor uint32) (adscodec.Latency, error) {
			return adscodec.Latency{Current: 1 + processor, Maximum: maximum + processor, Limit: 50}, nil
		}
	}
	clocks := adscodec.ClockStatistics{Count: 7, Positive: 4, Negative: 3, MaxDifference: 9}
	for i := range clocks.PositiveClasses {
		clocks.PositiveClasses[i], clocks.NegativeClasses[i] = uint32(10+i), uint32(20+i)
	}
	slaves := []server.EtherCATSlave{
		{Address: 1001, SlaveState: adscodec.SlaveState{State: adscodec.EtherCATOp}},
		{Address: 1002, SlaveState: adscodec.SlaveState{State: adscodec.EtherCATInit, Link: adscodec.LinkNotPresent}},
	}
	does := func(what string) func(context.Context) error {
		return func(context.Context) error { return changed("%s", what) }
	}
	logger := at(id, adscodec.PortLog)
	if err := errors.Join(
		system.ServeRegistry(registry),
		system.ServeComputer(server.ComputerService{
			StartProgram: func(_ context.Context, p server.ProgramStart) error {
				return changed("start %q in %q with %q, hidden %v", p.Path, p.Directory, p.Arguments, p.Hidden)
			},
			SetSharedCores: func(_ context.Context, c server.SharedCoresRequest) error { return changed("cores %+v", c) },
		}),
		at(id, adscodec.PortRealtime).ServeRealtime(server.RealtimeService{
			Settings: yields(adscodec.ProcessorSettings{Shared: 3, Isolated: 1, Affinity: 0b1010, Realtime: 2, Type: 0x24A, Family: 6, Clock: 2400}),
			Latency:  latency(10),
			ResetLatency: func(ctx context.Context, processor uint32) (adscodec.Latency, error) {
				_ = changed("latency of %d", processor)
				return latency(10)(ctx, processor)
			},
		}),
		at(id, adscodec.PortRouter).ServeRouterInfo(server.RouterInfo{SearchPCI: func(_ context.Context, id adscodec.PCIID) ([]adscodec.PCIDevice, error) {
			if id != (adscodec.PCIID{Vendor: 0x15EC, Device: 0x5000}) {
				return nil, nil
			}
			return []adscodec.PCIDevice{{Addresses: [6]uint32{0xF0000004, 1}, Bus: 3}, {Addresses: [6]uint32{0xE0000000}, Bus: 7, Slot: 2}}, nil
		}}),
		at(id, adscodec.PortLicense).ServeLicenses(server.LicenseService{
			SystemID: yields(adscodec.GUID{0x33, 0x22, 0x11, 0x00, 0x55, 0x44, 0x77, 0x66, 0x88, 0x99, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF}),
			Platform: yields(uint16(50)), Volume: yields(uint32(123456)), List: yields(licenses),
			Product: func(_ context.Context, id adscodec.GUID) (server.Product, error) {
				return server.Product{Name: fmt.Sprint("Licence ", id[0]), OrderNumber: fmt.Sprintf("TC%d000", id[0])}, nil
			},
		}),
		at(id, adscodec.PortIO).ServeIO(server.IODevice{ID: 1, Type: 94, Name: "Device 1 (EtherCAT)", NetID: master}),
		at(master, adscodec.PortEtherCATMaster).ServeEtherCAT(server.EtherCATService{
			Slaves: yields(slaves), Clocks: yields(clocks),
			StartClocks: does("start clocks"), StopClocks: does("stop clocks"), ClearClocks: does("clear clocks"),
			Command: func(_ context.Context, c adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error) {
				c.Position += uint16(len(slaves))
				return c, nil
			},
		}),
		logger.ServeLog(server.LogService{Subscribe: true}),
	); err != nil {
		return err
	}
	go func() {
		for n := uint32(1); ; n++ {
			time.Sleep(200 * time.Millisecond)
			entry := adscodec.LogEntry{Time: time.Date(2026, 12, 28, 12, 0, 0, 500_000_000, time.UTC), Kind: adscodec.LogHint, Port: 851, Sender: []byte("PLC"), Text: fmt.Appendf(nil, "message %d", n)}
			if err := logger.Log(entry); err != nil {
				fmt.Println("log:", err)
			}
		}
	}()
	return nil
}
