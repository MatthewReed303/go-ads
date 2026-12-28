// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/otfabric/go-ads/adscodec"
)

// variantLength is what the packages of Beckhoff ask for. Most values have less.
const variantLength = 4096

// ReadVariant reads the value of a VARIANT of the PLC, and its type; see
// [adscodec.Types.DecodeVariant].
//
// It checks the revision of the program as [Read] does. A value of more than 4 KiB takes a
// second request, and a value that grows in between gives an error.
func ReadVariant(ctx context.Context, from Source, name string) (adscodec.Variant, error) {
	b, table, err := readVariant(ctx, from, name)
	if err != nil {
		return adscodec.Variant{}, err
	}
	v, err := table.DecodeVariant(b)
	if err != nil {
		return adscodec.Variant{}, fmt.Errorf("symbol %q: %w", name, limit(err))
	}
	return v, nil
}

// readVariant returns the bytes of a VARIANT, and the types to convert them with.
func readVariant(ctx context.Context, from Source, name string) ([]byte, *adscodec.Types, error) {
	types, table, err := variantTypes(ctx, from, name)
	if err != nil {
		return nil, nil, err
	}
	d, ctx := types.d, types.of.in(ctx)
	b, err := d.ReadByName(ctx, adscodec.VariantName(name), min(variantLength, d.c.cfg.limits.FrameData-8))
	if err == nil && len(b) >= 24 {
		// The header has the length of all of it.
		if want := uint64(binary.LittleEndian.Uint32(b[16:])) + 24; want > uint64(len(b)) && len(b) >= variantLength {
			if want > uint64(d.c.cfg.limits.FrameData-8) {
				return nil, nil, fmt.Errorf("symbol %q: %w: a VARIANT of %d bytes", name, ErrLimit, want)
			}
			b, err = d.ReadByName(ctx, adscodec.VariantName(name), int(want))
		}
	}
	if err != nil {
		return nil, nil, types.seen(err)
	}
	if err := types.Check(ctx); err != nil {
		return nil, nil, fmt.Errorf("symbol %q: after it was read: %w", name, err)
	}
	return b, table, nil
}

// WriteVariant writes a value to a VARIANT of the PLC, with the type that the variant then
// has; see [adscodec.Types.EncodeVariant]. The zero value empties it. It checks the program
// and sends the value once, as [Write] does.
func WriteVariant(ctx context.Context, from Source, name string, value adscodec.Variant) error {
	types, table, err := variantTypes(ctx, from, name)
	if err != nil {
		return &notDone{writes(name), "find its type", err}
	}
	data, err := table.EncodeVariant(value)
	if err != nil {
		return fmt.Errorf("symbol %q: %w: %w", name, ErrNotSent, limit(err))
	}
	h, err := types.d.getHandle(types.of.in(ctx), adscodec.VariantName(name))
	if err != nil {
		return &notDone{writes(name), "open the symbol", types.seen(err)}
	}
	b := &bound{h: h, types: types}
	defer b.release(ctx)
	return b.write(ctx, data)
}

// variantTypes returns the types for a symbol that has to be a VARIANT.
func variantTypes(ctx context.Context, from Source, name string) (*Types, *adscodec.Types, error) {
	types, fresh, err := from.typesOf(ctx, true)
	if err == nil && !fresh {
		err = types.Check(ctx)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("symbol %q: before it is opened: %w", name, err)
	}
	s, err := types.d.Symbol(types.of.in(ctx), name)
	if err != nil {
		return nil, nil, types.seen(err)
	}
	if !types.table.IsVariant(s.Type) {
		return nil, nil, fmt.Errorf("symbol %q: %w: %w: %s is no VARIANT", name, ErrNotSent, adscodec.ErrMapping, s.Type)
	}
	s.Type = "STRING" // any value can be one
	table, err := types.forSymbol(ctx, s)
	if err != nil {
		return nil, nil, types.seen(err)
	}
	return types, table, nil
}
