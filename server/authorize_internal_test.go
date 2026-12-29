// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// What a request to a device is asked as is what carries it out, at every AMS port: a
// request that the table of the device gives to the routes is a route change, and one
// that it gives to the files is one to the files. The table says both, so an index group
// that a service gets later is asked as what the service does.
func TestOperationIsOfWhatCarriesOut(t *testing.T) {
	const application, later = 0x4040, 0x4141
	for _, port := range []uint16{adscodec.PortSystemService, 851, 25000} {
		s, err := New(ams.Addr{Port: port})
		if err != nil {
			t.Fatal(err)
		}
		routes := 0
		change := func(context.Context, Request) ([]byte, error) { routes++; return nil, nil }
		files, err := OpenFiles(t.TempDir(), FileOptions{Write: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = files.Close() })
		registry, err := NewRegistry(RegistryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for what, err := range map[string]error{
			"routes": s.ServeRoutes(RouteService{
				List:   func(context.Context) ([]adscodec.RouteEntry, error) { return nil, nil },
				Add:    func(context.Context, adscodec.RouteEntry) error { routes++; return nil },
				Remove: func(context.Context, string) error { routes++; return nil },
				Switch: func(context.Context, string, adscodec.RouteSwitch) error { routes++; return nil },
			}),
			"files":    s.ServeFiles(files),
			"registry": s.ServeRegistry(registry),
			"change":   s.HandleChange(application, func(context.Context, Request) ([]byte, error) { return nil, nil }),
		} {
			if err != nil {
				t.Fatal(what, err)
			}
		}
		// A group that the routes get beside those with a number of their own.
		s.deviceMu.Lock()
		s.groups[later] = group{change: change, service: "routes"}
		s.deviceMu.Unlock()
		c := newConn(&link{h: s.host, frame: s.cfg.limits.FrameData, ctx: t.Context()}, s, ams.Addr{})
		entry, err := adscodec.RouteEntry{Name: "r", Address: "192.0.2.1", NetID: ams.NetID{1, 2, 3, 4, 1, 1}}.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		name, _ := adscodec.AppendRouteName(nil, "r")
		groups := slices.Collect(maps.Keys(s.groups))
		for id := uint32(adscodec.GroupFileOpen); id <= adscodec.GroupFileFind; id++ {
			groups = append(groups, id)
		}
		groups = append(groups, 0x4242, SymbolGroup)
		seen := map[Operation]int{}
		for _, id := range groups {
			for _, data := range [][]byte{entry, name} {
				for offset := range uint32(4) {
					for _, command := range []uint16{adscodec.CmdWrite, adscodec.CmdReadWrite} {
						body, err := adscodec.WriteRequest{Group: id, Offset: offset, Data: data}.Append(nil)
						if command == adscodec.CmdReadWrite {
							body, err = adscodec.ReadWriteRequest{Group: id, Offset: offset, Data: data}.Append(nil)
						}
						if err != nil {
							t.Fatal(err)
						}
						qs := c.questions(ams.Header{Target: s.addr, Command: command}, body)
						if len(qs.asked) != 1 {
							t.Fatalf("port %d, group %#x: %+v", port, id, qs)
						}
						asked := qs.asked[0].Operation
						seen[asked]++
						// What carries it out, as the connection finds it.
						before := routes
						toFiles := c.s.filesOf(id) != nil
						if fn, _ := c.external(command, id, offset, data); fn != nil && !toFiles {
							_, _ = fn(t.Context(), Request{Command: command, Group: id, Offset: offset, Data: data})
						}
						switch byRoutes := routes > before; {
						case toFiles != (asked == OperationFile):
							t.Errorf("port %d, command %d, group %#x: to the files is %t, asked as %v", port, command, id, toFiles, asked)
						case byRoutes && asked != OperationRoute:
							t.Errorf("port %d, command %d, group %#x, offset %d: the routes carried it out, asked as %v", port, command, id, offset, asked)
						case asked == OperationRoute && !routeGroup(id) && id != later:
							t.Errorf("port %d, command %d, group %#x: asked as a route change", port, command, id)
						}
					}
				}
			}
		}
		if routes == 0 || seen[OperationRoute] == 0 || seen[OperationFile] == 0 || seen[OperationWrite] == 0 {
			t.Errorf("port %d: the routes carried out %d, asked %v", port, routes, seen)
		}
	}
}
