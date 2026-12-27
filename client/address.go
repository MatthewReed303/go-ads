// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/otfabric/go-ads/adscodec"
)

// ReadAddress reads the bytes at an address as a PLC program has it, such as "%MW10",
// "%IX2.7" or "%QD0"; see [adscodec.ParseAddress]. A bit is one byte, 0 or 1. The process
// image, with I and Q, is that of the PLC program. [Types.Decode] converts the bytes.
//
// An address has no type and no name, so nothing notices that the program uses it for
// something else now. Prefer the name of a variable. For a subscription, parse the address
// and give its group, offset and size to [Device.Subscribe].
func (d *Device) ReadAddress(ctx context.Context, address string) ([]byte, error) {
	a, err := adscodec.ParseAddress(address)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	b, err := d.Read(ctx, a.Group, a.Offset, a.Size)
	if err == nil && len(b) != a.Size {
		err = d.invalid("read "+address, fmt.Errorf("%d bytes, want %d", len(b), a.Size))
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

// WriteAddress writes the bytes at an address, as many as it stands for; see
// [Device.ReadAddress].
func (d *Device) WriteAddress(ctx context.Context, address string, data []byte) error {
	a, err := adscodec.ParseAddress(address)
	if err == nil && len(data) != a.Size {
		err = fmt.Errorf("%w: address %q has %d bytes, not %d", adscodec.ErrValue, address, a.Size, len(data))
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	return d.Write(ctx, a.Group, a.Offset, data)
}

// AreaSize returns how many bytes a part of the memory has. group is one of
// [adscodec.GroupMemorySize], [adscodec.GroupRetainSize], [adscodec.GroupDataSize],
// [adscodec.GroupInputSize] and [adscodec.GroupOutputSize].
func (d *Device) AreaSize(ctx context.Context, group uint32) (uint32, error) {
	switch group {
	case adscodec.GroupMemorySize, adscodec.GroupRetainSize, adscodec.GroupDataSize, adscodec.GroupInputSize, adscodec.GroupOutputSize:
	default:
		return 0, fmt.Errorf("%w: index group %#x is not that of a size", ErrNotSent, group)
	}
	b, err := d.Read(ctx, group, 0, 4)
	if err == nil && len(b) != 4 {
		err = d.invalid("size of an area", fmt.Errorf("%d bytes, want 4", len(b)))
	}
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b), nil
}
