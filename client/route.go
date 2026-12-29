// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"

	"github.com/otfabric/go-ads/adscodec"
)

const (
	maxRoutes    = 4096
	routeReadLen = 4096
)

// Routes lists the routes of a TwinCAT device. d must be its system service,
// AMS port [adscodec.PortSystemService]. Each route is a request of its own,
// so a table that changes meanwhile can give a route twice or not at all.
func (d *Device) Routes(ctx context.Context) ([]adscodec.RouteEntry, error) {
	var routes []adscodec.RouteEntry
	for i := range uint32(maxRoutes + 1) {
		b, err := d.Read(ctx, adscodec.GroupListRoutes, i, d.room(routeReadLen))
		if errors.Is(err, adscodec.CodeNoMoreHandles) || errors.Is(err, adscodec.CodeNotFound) {
			return routes, nil
		}
		if err != nil {
			return nil, fmt.Errorf("list routes: %w", err)
		}
		if i == maxRoutes {
			break
		}
		r, err := adscodec.ParseRouteEntry(b)
		if err != nil {
			return nil, d.invalid("list routes", err)
		}
		routes = append(routes, r)
	}
	return nil, d.over(fmt.Errorf("list routes %s: %w: more than %d routes", d.addr, ErrLimit, maxRoutes))
}

// AddRoute adds a route to a TwinCAT device that already has one for this
// client. No password is sent: package discovery adds the first route, which
// needs one. d must be the system service, as for [Device.Routes].
//
// Name and Address must be ASCII and not empty. A Transport of 0 means
// [adscodec.RouteTransportTCP].
func (d *Device) AddRoute(ctx context.Context, r adscodec.RouteEntry) error {
	if r.Name == "" || r.Address == "" {
		return fmt.Errorf("add route: %w: %w: no name or address", ErrNotSent, adscodec.ErrValue)
	}
	if r.Transport == 0 {
		r.Transport = adscodec.RouteTransportTCP
	}
	b, err := r.Append(nil)
	if err != nil {
		return fmt.Errorf("add route: %w: %w", ErrNotSent, err)
	}
	if err := d.Write(ctx, adscodec.GroupAddRoute, 0, b); err != nil {
		return fmt.Errorf("add route: %w", err)
	}
	return nil
}

// RemoveRoute removes the route with a name from a TwinCAT device. d must be
// the system service, as for [Device.Routes].
//
// Without its own route the client loses the device. Some firmware was seen to
// report success without removing anything, so list the routes afterwards.
func (d *Device) RemoveRoute(ctx context.Context, name string) error {
	if name == "" {
		return fmt.Errorf("remove route: %w: %w: no name", ErrNotSent, adscodec.ErrValue)
	}
	b, err := adscodec.AppendRouteName(nil, name)
	if err != nil {
		return fmt.Errorf("remove route: %w: %w", ErrNotSent, err)
	}
	if err := d.Write(ctx, adscodec.GroupRemoveRoute, 0, b); err != nil {
		return fmt.Errorf("remove route: %w", err)
	}
	return nil
}

// SwitchRoute enables or disables a route over MQTT that a TwinCAT device has in its
// configuration, for good or until TwinCAT starts again. [adscodec.MQTTRoute] makes the text
// for route. d must be the system service, as for [Device.Routes].
//
// A client that disables the route that it uses itself loses the device, and may get no answer:
// the error is then [ErrOutcomeUnknown].
func (d *Device) SwitchRoute(ctx context.Context, route string, to adscodec.RouteSwitch) error {
	if route == "" || to < adscodec.RouteDisable || to > adscodec.RouteEnableTemporary {
		return fmt.Errorf("switch route: %w: %w: no route, or an unknown switch %d", ErrNotSent, adscodec.ErrValue, to)
	}
	b, err := adscodec.AppendRouteSwitch(nil, route)
	if err != nil {
		return fmt.Errorf("switch route: %w: %w", ErrNotSent, err)
	}
	if err := d.Write(ctx, adscodec.GroupSwitchRoute, uint32(to), b); err != nil {
		return fmt.Errorf("switch route: %w", err)
	}
	return nil
}
