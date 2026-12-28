// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/otfabric/go-ads/adscodec"
)

// service is an index group of a service of the system: what the application enabled.
type service struct {
	id           uint32
	read, change Handler
	looks        func(offset uint32, data []byte) bool // which ReadWrite requests change nothing; nil: none
}

func always(uint32, []byte) bool { return true }

// serve gives the server the index groups of a service in place of those that it had from
// the same service: all, or none with an error.
func (s *Server) serve(name string, services ...service) error {
	return s.serveWith(name, func() {}, services...)
}

// serveWith is serve for a service that has more than its index groups: set changes the rest
// at the same moment.
func (s *Server) serveWith(name string, set func(), services ...service) error {
	s.deviceMu.Lock()
	defer s.deviceMu.Unlock()
	services = slices.DeleteFunc(services, func(v service) bool { return v.read == nil && v.change == nil })
	for _, v := range services {
		if g, ok := s.groups[v.id]; ok && g.service != name && (g.read != nil || g.change != nil) {
			return fmt.Errorf("ads: %s: index group %#x has a handler", name, v.id)
		}
	}
	// A published address cannot be taken away: clients may be subscribed to its value.
	for at := range s.published {
		if slices.ContainsFunc(services, func(v service) bool { return v.id == at[0] }) {
			return fmt.Errorf("ads: %s: index group %#x has published values", name, at[0])
		}
	}
	maps.DeleteFunc(s.groups, func(_ uint32, g group) bool { return g.service == name })
	for _, v := range services {
		s.groups[v.id] = group{read: v.read, change: v.change, service: name, looks: v.looks}
	}
	set()
	return nil
}

// fixed returns an answer that has to fit as a whole in what the client asked for.
func fixed(r Request, b []byte) ([]byte, error) {
	if len(b) > r.ReadLength {
		return nil, adscodec.CodeInvalidSize
	}
	return b, nil
}

func fixedUint32(r Request, v uint32) ([]byte, error) {
	return fixed(r, binary.LittleEndian.AppendUint32(nil, v))
}

// offsets gives each index offset of a group its handler. One that the application did not
// enable is refused as one that is not there.
func offsets(m map[uint32]Handler) Handler {
	any := false
	for _, h := range m {
		any = any || h != nil
	}
	if !any {
		return nil
	}
	return func(ctx context.Context, r Request) ([]byte, error) {
		if h := m[r.Offset]; h != nil {
			return h(ctx, r)
		}
		return nil, adscodec.CodeInvalidIndexOffset
	}
}

// reading makes a handler from a function of the application, or nil from nil.
func reading[T any](get func(context.Context) (T, error), encode func(T) []byte) Handler {
	if get == nil {
		return nil
	}
	return func(ctx context.Context, r Request) ([]byte, error) {
		v, err := get(ctx)
		if err != nil {
			return nil, err
		}
		return fixed(r, encode(v))
	}
}

func encodeUint32(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
func encodeUint16(v uint16) []byte { return binary.LittleEndian.AppendUint16(nil, v) }

// encodeTime gives no bytes for a time that has none.
func encodeTime(t time.Time) []byte { b, _ := adscodec.AppendFileTime(nil, t); return b }

func encodeText(v string) []byte { return append([]byte(v), 0) }

// described gives the target description, as a TwinCAT device was seen to do: a request for
// 4 bytes gives its length, and the text has no zero byte.
func described(text func(context.Context) (string, error)) Handler {
	if text == nil {
		return nil
	}
	return func(ctx context.Context, r Request) ([]byte, error) {
		s, err := text(ctx)
		if err != nil {
			return nil, err
		}
		if r.ReadLength == 4 {
			return encodeUint32(count32(len(s))), nil
		}
		return fixed(r, []byte(s))
	}
}

// written makes a handler for a Write without data that matter.
func written(do func(context.Context) error, size int) Handler {
	if do == nil {
		return nil
	}
	return func(ctx context.Context, r Request) ([]byte, error) {
		if r.Command != adscodec.CmdWrite || len(r.Data) != size {
			return nil, adscodec.CodeInvalidSize
		}
		return nil, do(ctx)
	}
}

// RealtimeService is what clients see of the real-time system. TwinCAT has it at AMS port
// [adscodec.PortRealtime]. A function that is nil is not there for clients. An
// [adscodec.ReturnCode] that a function returns goes to the client; see [Handler].
//
// The services of the system in this package are experimental: Beckhoff documents few of
// the requests. None reaches the operating system of this computer: a server knows
// what the application tells it.
type RealtimeService struct {
	Load      func(context.Context) (percent uint32, err error)
	LoadLimit func(context.Context) (percent uint32, err error)
	Settings  func(context.Context) (adscodec.ProcessorSettings, error)
	Latency   func(ctx context.Context, processor uint32) (adscodec.Latency, error)

	// ResetLatency lets clients start the maximum anew.
	ResetLatency func(ctx context.Context, processor uint32) (adscodec.Latency, error)
}

// ServeRealtime gives clients the real-time system, or takes it away with a zero r.
func (s *Server) ServeRealtime(r RealtimeService) error {
	latency := func(get func(context.Context, uint32) (adscodec.Latency, error)) Handler {
		if get == nil {
			return nil
		}
		return func(ctx context.Context, q Request) ([]byte, error) {
			if q.Command != adscodec.CmdReadWrite || len(q.Data) != 4 || q.ReadLength < adscodec.LatencyLen {
				return nil, adscodec.CodeInvalidSize
			}
			l, err := get(ctx, binary.LittleEndian.Uint32(q.Data))
			if err != nil {
				return nil, err
			}
			return l.Append(nil), nil
		}
	}
	return s.serve("real-time system", service{adscodec.GroupRealtime, offsets(map[uint32]Handler{
		adscodec.OffsetRealtimeLoad:      reading(r.Load, encodeUint32),
		adscodec.OffsetRealtimeLoadLimit: reading(r.LoadLimit, encodeUint32),
		adscodec.OffsetRealtimeSettings:  reading(r.Settings, func(v adscodec.ProcessorSettings) []byte { return v.Append(nil) }),
	}), offsets(map[uint32]Handler{
		adscodec.OffsetRealtimeLatency:      latency(r.Latency),
		adscodec.OffsetRealtimeLatencyReset: latency(r.ResetLatency),
	}), func(offset uint32, _ []byte) bool { return offset == adscodec.OffsetRealtimeLatency }})
}

// TaskService is what clients see of a task, at the AMS port of the task. See
// [RealtimeService] for functions that are nil.
type TaskService struct {
	Counters func(context.Context) (adscodec.TaskCounters, error)
	Exceeded func(context.Context) (uint32, error)

	// ResetExceeded lets clients set the counter to 0.
	ResetExceeded func(context.Context) error
}

// ServeTask gives clients a task, or takes it away with a zero t.
func (s *Server) ServeTask(t TaskService) error {
	return s.serve("task", service{adscodec.GroupTask, offsets(map[uint32]Handler{
		adscodec.OffsetTaskCounters: reading(t.Counters, func(v adscodec.TaskCounters) []byte { return v.Append(nil) }),
		adscodec.OffsetTaskExceeded: reading(t.Exceeded, encodeUint32),
	}), offsets(map[uint32]Handler{adscodec.OffsetTaskExceeded: written(t.ResetExceeded, 4)}), nil})
}

// ServeSystemState gives clients the state of the system service of a device, at AMS port
// [adscodec.PortSystemService], or takes it away with nil. get is called for each request.
// Clients see from its RestartIndex that TwinCAT started again, and end what they had: see
// [adscodec.SystemState.RestartedSince].
func (s *Server) ServeSystemState(get func(context.Context) (adscodec.SystemState, error)) error {
	return s.serve("system state", service{adscodec.GroupSystemState, offsets(map[uint32]Handler{0: reading(get, func(v adscodec.SystemState) []byte { return v.Append(nil) })}), nil, nil})
}

// RouterInfo is what clients see of the router of a device, at AMS port
// [adscodec.PortRouter]. It says nothing of the [Router] by itself. See
// [RealtimeService] for functions that are nil.
type RouterInfo struct {
	Status func(context.Context) (adscodec.RouterStatus, error)
	Ports  func(context.Context) ([]adscodec.RouterPort, error)

	// SearchPCI finds devices; clients get [adscodec.MaxPCIDevices] at most.
	SearchPCI func(context.Context, adscodec.PCIID) ([]adscodec.PCIDevice, error)
}

// ServeRouterInfo gives clients the state of a router, or takes it away with a zero i.
func (s *Server) ServeRouterInfo(i RouterInfo) error {
	var search Handler
	if i.SearchPCI != nil {
		search = func(ctx context.Context, r Request) ([]byte, error) {
			id, err := adscodec.ParsePCIID(r.Data)
			if err != nil || r.Command != adscodec.CmdReadWrite || r.ReadLength < adscodec.PCIDevicesLen {
				return nil, adscodec.CodeInvalidSize
			}
			all, err := i.SearchPCI(ctx, id)
			if err != nil {
				return nil, err
			}
			// Clients expect the places of all devices, also those that are empty.
			return append(adscodec.AppendPCIDevices(nil, all), make([]byte, adscodec.PCIDevicesLen)...)[:adscodec.PCIDevicesLen], nil
		}
	}
	return s.serve("router",
		service{adscodec.GroupRouterSystem, offsets(map[uint32]Handler{adscodec.OffsetRouterStatus: reading(i.Status, func(v adscodec.RouterStatus) []byte { return v.Append(nil) })}), nil, nil},
		service{adscodec.GroupRouterPorts, offsets(map[uint32]Handler{adscodec.OffsetRouterPorts: reading(i.Ports, func(all []adscodec.RouterPort) (b []byte) {
			for _, p := range all {
				b = p.Append(b)
			}
			return b
		})}), nil, nil},
		service{adscodec.GroupRouterHardware, nil, offsets(map[uint32]Handler{adscodec.OffsetSearchPCI: search}), always},
	)
}

// Product is what a licence is for.
type Product struct{ Name, OrderNumber string }

// LicenseService is what clients see of a licence server, at AMS port
// [adscodec.PortLicense]. See [RealtimeService] for functions that are nil.
type LicenseService struct {
	SystemID func(context.Context) (adscodec.GUID, error)
	Platform func(context.Context) (uint16, error)
	Volume   func(context.Context) (uint32, error)
	List     func(context.Context) ([]adscodec.License, error)
	Product  func(ctx context.Context, license adscodec.GUID) (Product, error)
}

// ServeLicenses gives clients the licences of a device, or takes them away with a zero l.
func (s *Server) ServeLicenses(l LicenseService) error {
	var list Handler
	if l.List != nil {
		list = func(ctx context.Context, r Request) ([]byte, error) {
			all, err := l.List(ctx)
			if err != nil {
				return nil, err
			}
			if r.ReadLength == 4 {
				return fixedUint32(r, count32(len(all)))
			}
			var b []byte
			for _, one := range all {
				b = one.Append(b)
			}
			return fixed(r, b)
		}
	}
	product := func(length int, text func(Product) string) Handler {
		if l.Product == nil {
			return nil
		}
		return func(ctx context.Context, r Request) ([]byte, error) {
			if r.Command != adscodec.CmdReadWrite || len(r.Data) != len(adscodec.GUID{}) || r.ReadLength < length {
				return nil, adscodec.CodeInvalidSize
			}
			p, err := l.Product(ctx, adscodec.GUID(r.Data))
			if err != nil {
				return nil, err
			}
			b := make([]byte, length)
			copy(b[:length-1], text(p))
			return b, nil
		}
	}
	return s.serve("licences",
		service{adscodec.GroupLicenseSystem, offsets(map[uint32]Handler{
			adscodec.OffsetSystemID:      reading(l.SystemID, func(v adscodec.GUID) []byte { return v[:] }),
			adscodec.OffsetPlatformID:    reading(l.Platform, encodeUint16),
			adscodec.OffsetVolumeLicense: reading(l.Volume, encodeUint32),
		}), nil, nil},
		service{adscodec.GroupLicenses, list, nil, nil},
		service{adscodec.GroupLicenseName, nil, product(adscodec.LicenseNameLen, func(p Product) string { return p.Name }), always},
		service{adscodec.GroupLicenseOrder, nil, product(adscodec.LicenseOrderLen, func(p Product) string { return p.OrderNumber }), always},
	)
}

// RouteService is what clients see of the route table of a device, at AMS port
// [adscodec.PortSystemService]. See [RealtimeService] for functions that are nil.
//
// It is the table of the application. It does not change who may send requests to this
// server: that is [WithRoute]. Without Add and Remove, clients can only look.
type RouteService struct {
	List func(context.Context) ([]adscodec.RouteEntry, error)
	// Add gets a route that a client wants to add, with a name and an address.
	Add func(context.Context, adscodec.RouteEntry) error
	// Remove gets the name of a route. For one that is not there, return
	// [adscodec.CodeNotFound].
	Remove func(ctx context.Context, name string) error
	// Switch gets a route over MQTT that a client wants to enable or disable, in the form of
	// [adscodec.MQTTRoute]. For one that is not there, return [adscodec.CodeNotFound].
	Switch func(ctx context.Context, route string, to adscodec.RouteSwitch) error
}

// ServeRoutes gives clients the route table of a device, or takes it away with a zero v.
func (s *Server) ServeRoutes(v RouteService) error {
	var list, add, remove Handler
	if v.List != nil {
		list = func(ctx context.Context, r Request) ([]byte, error) {
			all, err := v.List(ctx)
			if err != nil {
				return nil, err
			}
			if uint64(r.Offset) >= uint64(len(all)) {
				return nil, adscodec.CodeNoMoreHandles // the end of the list
			}
			b, err := all[r.Offset].Append(nil)
			if err != nil {
				return nil, err
			}
			return fixed(r, b)
		}
	}
	if v.Add != nil {
		add = func(ctx context.Context, r Request) ([]byte, error) {
			e, err := adscodec.ParseRouteEntry(r.Data)
			if r.Command != adscodec.CmdWrite || err != nil || e.Name == "" || e.Address == "" {
				return nil, adscodec.CodeInvalidData
			}
			return nil, v.Add(ctx, e)
		}
	}
	if v.Remove != nil {
		remove = func(ctx context.Context, r Request) ([]byte, error) {
			name, err := adscodec.ParseRouteName(r.Data)
			if r.Command != adscodec.CmdWrite || err != nil {
				return nil, adscodec.CodeInvalidData
			}
			return nil, v.Remove(ctx, name)
		}
	}
	var switches map[uint32]Handler
	if v.Switch != nil {
		one := func(ctx context.Context, r Request) ([]byte, error) {
			route, err := adscodec.ParseRouteName(r.Data) // with or without a zero byte
			if r.Command != adscodec.CmdWrite || err != nil {
				return nil, adscodec.CodeInvalidData
			}
			return nil, v.Switch(ctx, route, adscodec.RouteSwitch(r.Offset))
		}
		switches = map[uint32]Handler{}
		for to := adscodec.RouteDisable; to <= adscodec.RouteEnableTemporary; to++ {
			switches[uint32(to)] = one
		}
	}
	return s.serve("routes",
		service{adscodec.GroupListRoutes, list, nil, nil},
		service{adscodec.GroupAddRoute, nil, offsets(map[uint32]Handler{0: add}), nil},
		service{adscodec.GroupRemoveRoute, nil, offsets(map[uint32]Handler{0: remove}), nil},
		service{adscodec.GroupSwitchRoute, nil, offsets(switches), nil},
	)
}

// ProgramStart is what a client asks for with [ComputerService].StartProgram.
type ProgramStart struct {
	adscodec.ProgramStart
	Hidden bool
}

// ShutDownRequest is what a client asks for with [ComputerService].ShutDown.
type ShutDownRequest struct {
	Restart bool
	After   time.Duration
}

// SharedCoresRequest is what a client asks for with [ComputerService].SetSharedCores.
type SharedCoresRequest struct {
	Count uint32
	Reset bool // Count is 0 then
}

// SetTimeRequest is what a client asks for with [ComputerService].SetTime.
type SetTimeRequest struct {
	Time  time.Time // in UTC, or with Local what the clock is to show, with UTC as its time zone
	Local bool
}

// ComputerService is what clients see of the computer of a device, at AMS port
// [adscodec.PortSystemService]. See [RealtimeService] for functions that are nil.
//
// go-ads starts no program, shuts nothing down and changes no setting: a request only
// calls the function here. Take care what that does, since any client with a route can send
// it.
type ComputerService struct {
	HostName       func(context.Context) (string, error)
	ProductVersion func(context.Context) (adscodec.ProductVersion, error)
	// TargetDescription is an XML text about the hardware and the system.
	TargetDescription func(context.Context) (string, error)
	Platform          func(context.Context) (string, error)
	Project           func(context.Context) (string, error) // the name of the one that is active

	Time      func(context.Context) (time.Time, error)
	LocalTime func(context.Context) (time.Time, error) // sent as it shows, without its time zone

	StartProgram   func(context.Context, ProgramStart) error
	SetTime        func(context.Context, SetTimeRequest) error
	SetSharedCores func(context.Context, SharedCoresRequest) error
	// ShutDown gets the control commands with [adscodec.StateShutdown], in place of the
	// handler of [Server.HandleControl].
	ShutDown func(context.Context, ShutDownRequest) error
}

// ServeComputer gives clients the computer of a device, or takes it away with a zero v.
func (s *Server) ServeComputer(v ComputerService) error {
	var start, cores, down Handler
	if v.StartProgram != nil {
		start = func(ctx context.Context, r Request) ([]byte, error) {
			if r.Offset != 0 && r.Offset != adscodec.OffsetStartHidden {
				return nil, adscodec.CodeInvalidIndexOffset
			}
			p, err := adscodec.ParseProgramStart(r.Data)
			if err != nil || r.Command != adscodec.CmdWrite {
				return nil, adscodec.CodeInvalidSize
			}
			return nil, v.StartProgram(ctx, ProgramStart{p, r.Offset != 0})
		}
	}
	if v.SetSharedCores != nil {
		cores = func(ctx context.Context, r Request) ([]byte, error) {
			if len(r.Data) != 4 { // tcads-rs sends a ReadWrite, and AdsLib a Write
				return nil, adscodec.CodeInvalidSize
			}
			q := SharedCoresRequest{Count: binary.LittleEndian.Uint32(r.Data)}
			if q.Count == math.MaxUint32 {
				q = SharedCoresRequest{Reset: true}
			}
			return nil, v.SetSharedCores(ctx, q)
		}
	}
	if v.ShutDown != nil {
		down = func(ctx context.Context, r Request) ([]byte, error) {
			if len(r.Data) != 4 {
				return nil, adscodec.CodeInvalidSize
			}
			if r.DeviceState > adscodec.DeviceStateRestart {
				return nil, adscodec.CodeInvalidState
			}
			return nil, v.ShutDown(ctx, ShutDownRequest{r.DeviceState == adscodec.DeviceStateRestart, time.Duration(binary.LittleEndian.Uint32(r.Data)) * time.Second})
		}
	}
	clock := func(local bool) Handler {
		if v.SetTime == nil {
			return nil
		}
		return func(ctx context.Context, r Request) ([]byte, error) {
			t, err := adscodec.ParseFileTime(r.Data)
			if err != nil || len(r.Data) != adscodec.FileTimeLen || r.Command != adscodec.CmdWrite {
				return nil, adscodec.CodeInvalidSize
			}
			return nil, v.SetTime(ctx, SetTimeRequest{t, local})
		}
	}
	return s.serveWith("computer", func() { s.shutDown = down },
		service{adscodec.GroupHostName, offsets(map[uint32]Handler{0: reading(v.HostName, encodeText)}), nil, nil},
		service{adscodec.GroupTargetDescription, offsets(map[uint32]Handler{
			1:                             described(v.TargetDescription),
			adscodec.OffsetTargetPlatform: reading(v.Platform, encodeText),
			adscodec.OffsetTargetProject:  reading(v.Project, encodeText),
		}), nil, nil},
		service{adscodec.GroupProductVersion, offsets(map[uint32]Handler{0: reading(v.ProductVersion, func(v adscodec.ProductVersion) []byte { return v.Append(nil) })}), nil, nil},
		service{adscodec.GroupTime, offsets(map[uint32]Handler{
			adscodec.OffsetTimeUTC: reading(v.Time, encodeTime),
			adscodec.OffsetTimeLocal: reading(v.LocalTime, func(t time.Time) []byte {
				return encodeTime(time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC))
			}),
		}), offsets(map[uint32]Handler{adscodec.OffsetTimeUTC: clock(false), adscodec.OffsetTimeLocal: clock(true)}), nil},
		service{adscodec.GroupStartProgram, nil, start, nil},
		service{adscodec.GroupSharedCores, nil, offsets(map[uint32]Handler{0: cores}), nil},
	)
}

func (g group) onlyLooks(offset uint32, data []byte) bool {
	return g.looks != nil && g.looks(offset, data)
}
