// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// RouterService is the AMS router of a TwinCAT device, on AMS port
// [adscodec.PortRouter]. This is experimental: no device was tested. Beckhoff's
// .NET packages have the layouts of the status and the ports, and AdsLib has the
// search for PCI devices.
type RouterService struct{ d *Device }

// RouterService returns the router of the device with a NetID. It sends nothing.
// The routes are with the system service: see [Device.Routes].
func (c *Client) RouterService(id ams.NetID) *RouterService {
	return &RouterService{c.Device(ams.Addr{NetID: id, Port: adscodec.PortRouter})}
}

// Status reads the memory of the router, and how much is registered at it.
func (r *RouterService) Status(ctx context.Context) (adscodec.RouterStatus, error) {
	return readAs(ctx, r.d, "router status", adscodec.GroupRouterSystem, adscodec.OffsetRouterStatus, adscodec.RouterStatus64Len, adscodec.ParseRouterStatus)
}

// Ports reads the ports that are registered at the router.
func (r *RouterService) Ports(ctx context.Context) ([]adscodec.RouterPort, error) {
	return readAs(ctx, r.d, "router ports", adscodec.GroupRouterPorts, adscodec.OffsetRouterPorts, 1<<16*adscodec.RouterPortLen, adscodec.ParseRouterPorts)
}

// SearchPCI searches for the PCI devices of a kind. The device reports
// [adscodec.MaxPCIDevices] at most; found is the number that it gives.
func (r *RouterService) SearchPCI(ctx context.Context, id adscodec.PCIID) (all []adscodec.PCIDevice, found uint32, err error) {
	const op = "PCI search"
	b, err := r.d.ReadWrite(ctx, adscodec.GroupRouterHardware, adscodec.OffsetSearchPCI, adscodec.PCIDevicesLen, id.Append(nil))
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", op, err)
	}
	if all, found, err = adscodec.ParsePCIDevices(b); err != nil {
		return nil, 0, r.d.invalid(op, err)
	}
	return all, found, nil
}

// Licenses is the licence server of a TwinCAT device, on AMS port
// [adscodec.PortLicense]. This is experimental: the requests come from the source
// of AdsLib, and no device was tested. The IDs identify the device, so treat them
// as private.
type Licenses struct{ d *Device }

// Licenses returns the licence server of the device with a NetID. It sends nothing.
func (c *Client) Licenses(id ams.NetID) *Licenses {
	return &Licenses{c.Device(ams.Addr{NetID: id, Port: adscodec.PortLicense})}
}

// SystemID reads the ID that licences of the device are made for.
func (l *Licenses) SystemID(ctx context.Context) (adscodec.GUID, error) {
	return readAs(ctx, l.d, "system ID", adscodec.GroupLicenseSystem, adscodec.OffsetSystemID, len(adscodec.GUID{}), func(b []byte) (adscodec.GUID, error) {
		if len(b) < len(adscodec.GUID{}) {
			return adscodec.GUID{}, fmt.Errorf("%w: a system ID of %d bytes", adscodec.ErrMalformed, len(b))
		}
		return adscodec.GUID(b[:len(adscodec.GUID{})]), nil
	})
}

// Platform reads the number of the platform level of the device.
func (l *Licenses) Platform(ctx context.Context) (uint16, error) {
	return readAs(ctx, l.d, "platform", adscodec.GroupLicenseSystem, adscodec.OffsetPlatformID, 2, func(b []byte) (uint16, error) {
		if len(b) < 2 {
			return 0, fmt.Errorf("%w: a platform of %d bytes", adscodec.ErrMalformed, len(b))
		}
		return binary.LittleEndian.Uint16(b), nil
	})
}

// Volume reads the number of the volume licence of the device.
func (l *Licenses) Volume(ctx context.Context) (uint32, error) {
	return readAs(ctx, l.d, "volume licence", adscodec.GroupLicenseSystem, adscodec.OffsetVolumeLicense, 4, parseUint32)
}

// maxLicenses is the most that is read; it takes less than 1 MiB.
const maxLicenses = 20000

// List reads the licences of the device.
func (l *Licenses) List(ctx context.Context) ([]adscodec.License, error) {
	const op = "licences"
	n, err := readAs(ctx, l.d, op, adscodec.GroupLicenses, 0, 4, parseUint32)
	if err != nil || n == 0 {
		return nil, err
	}
	if n > maxLicenses {
		return nil, l.d.over(fmt.Errorf("%s: %w: %d, at most %d", op, ErrLimit, n, maxLicenses))
	}
	return readAs(ctx, l.d, op, adscodec.GroupLicenses, 0, int(n)*adscodec.LicenseLen, func(b []byte) ([]adscodec.License, error) {
		all, err := adscodec.ParseLicenses(b)
		if err == nil && len(all) != int(n) {
			err = fmt.Errorf("%w: %d licences, and the device said %d", adscodec.ErrMalformed, len(all), n)
		}
		return all, err
	})
}

// Name reads the name of the product that a licence is for.
func (l *Licenses) Name(ctx context.Context, license adscodec.GUID) (string, error) {
	return l.text(ctx, "licence name", adscodec.GroupLicenseName, adscodec.LicenseNameLen, license)
}

// OrderNumber reads the order number of the product that a licence is for.
func (l *Licenses) OrderNumber(ctx context.Context, license adscodec.GUID) (string, error) {
	return l.text(ctx, "order number", adscodec.GroupLicenseOrder, adscodec.LicenseOrderLen, license)
}

func (l *Licenses) text(ctx context.Context, op string, group uint32, length int, license adscodec.GUID) (string, error) {
	b, err := l.d.ReadWrite(ctx, group, 0, length, license[:])
	if err != nil {
		return "", fmt.Errorf("%s: %w", op, err)
	}
	b, _, _ = bytes.Cut(b, []byte{0})
	return string(b), nil
}
