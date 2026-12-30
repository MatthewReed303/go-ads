// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"fmt"

	"github.com/otfabric/go-ads/adscodec"
)

// WriteMembers writes some members of a structure or a function block, each by its own
// name, with one sum command:
//
//	err := client.WriteMembers(ctx, types, "Main.motor", map[string]any{
//		"speed": 1.5, "limits": map[string]any{"upper": 100},
//	})
//
// Members that are not in the map keep their values, and the PLC may change them meanwhile.
// So it also works where [Write] refuses, as for a function block, whose bytes have more
// than its members. A map inside stands for a structure, and a slice of maps for an array
// of them; see [adscodec.Types.Parts]. value can be such a slice too.
//
// Everything else is as for [WriteMany]: nothing is written when a member does not exist or
// a value does not fit, the write is not atomic, and nothing is sent again.
func WriteMembers(ctx context.Context, from Source, name string, value any) error {
	fail := func(err error) error { return &notDone{writes(name), "find its members", err} }
	types, _, err := from.typesOf(ctx, true)
	if err != nil {
		return fail(err)
	}
	s, err := types.d.Symbol(types.of.in(ctx), name)
	if err != nil {
		return fail(types.seen(err))
	}
	if err := types.describes(s); err != nil {
		return fail(err)
	}
	parts, err := types.table.Parts(adscodec.Symbol{Name: name, Type: s.Type}, value)
	if err != nil {
		return fail(limit(err))
	}
	names, values := make([]string, len(parts)), make([]any, len(parts))
	for i, p := range parts {
		names[i], values[i] = p.Name, p.Value
	}
	return WriteMany(ctx, types, names, values)
}

// ReadMembers reads a variable with everything in it, also where [Read] refuses because there
// is a VARIANT in it: that is an [adscodec.Variant] in the result. The rest is as [Read] gives
// it for any.
//
// It is not one moment: each VARIANT takes a request of its own, after that for the bytes of
// the variable, and the program goes on in between. When the program was changed, it fails.
//
// Limits.TypeValues and Limits.FrameData are for all of it together, with what is in the
// VARIANTs: a structure of many large ones fails with [ErrLimit].
func ReadMembers(ctx context.Context, from Source, name string) (any, error) {
	types, _, err := from.typesOf(ctx, true)
	if err != nil {
		return nil, fmt.Errorf("symbol %q: before it is opened: %w", name, err)
	}
	b, err := types.d.bind(ctx, types, name)
	if err != nil {
		return nil, err
	}
	defer b.release(ctx)
	data, err := b.read(ctx)
	if err != nil {
		return nil, err
	}
	s := b.declared
	s.Name = name
	v, err := b.table.DecodeParts(s, data, func(part string) ([]byte, error) {
		b, _, err := readVariant(ctx, types, part)
		return b, err
	})
	if err != nil {
		return nil, fmt.Errorf("symbol %q: %w", name, limit(err))
	}
	return v, nil
}

// WritePointer writes the address in a variable that is a pointer, a PVOID or an interface.
// Every other function here refuses that: a wrong address stops the PLC, or makes it change
// memory of anything else. Only the PLC program knows the right ones, and an online change
// can move what they point to. 0 is the pointer to nothing.
//
// It is [Write] in everything else, with its checks. What is behind a pointer has a name of
// its own, such as "Main.p^", and a reference has the name of the variable: use [Read] and
// [Write] for these.
func WritePointer(ctx context.Context, from Source, name string, address uint64) error {
	v, err := open[any](ctx, from, name, "")
	if err != nil {
		return &notDone{writes(name), "open the symbol", err}
	}
	defer v.b.release(ctx)
	b, err := v.b.table.EncodePointer(v.b.declared, address)
	if err != nil {
		return fmt.Errorf("symbol %q: %w: %w", name, ErrNotSent, err)
	}
	return v.b.write(ctx, b)
}
