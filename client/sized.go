// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"fmt"
	"strings"

	"github.com/otfabric/go-ads/adscodec"
)

// SizedElements returns the names of the elements of an array whose length another variable
// has, for [ReadMany] and [WriteMany]:
//
//	names, err := client.SizedElements(ctx, types, "Main.list.items")
//	items, err := client.ReadMany[float64](ctx, types, names)
//
// name is a member of a structure, a pointer to an array of one dimension or such an array itself, that
// has the attribute TcArrayLengthIs with the name of the member that has the length. The type of the array
// says less than there is: often one element.
//
// The length is that of the moment: when the program changes it before the elements are
// read, a device can refuse an element, or give one that means nothing any more.
func SizedElements(ctx context.Context, from Source, name string) ([]string, error) {
	fail := func(err error) ([]string, error) { return nil, fmt.Errorf("the elements of %q: %w", name, err) }
	types, _, err := from.typesOf(ctx, true)
	if err != nil {
		return fail(err)
	}
	s, err := types.d.Symbol(types.of.in(ctx), name)
	if err != nil {
		return fail(types.seen(err))
	}
	outer, length := strings.LastIndexByte(name, '.'), ""
	for _, a := range s.Attributes {
		if strings.EqualFold(a.Name, adscodec.AttributeArrayLength) {
			length = strings.TrimSpace(a.Value)
		}
	}
	if outer < 0 || length == "" {
		return fail(fmt.Errorf("%w: %w: no attribute says which variable has the length", ErrNotSent, adscodec.ErrMapping))
	}
	if strings.HasPrefix(strings.ToUpper(s.Type), "POINTER TO ") {
		name += "^"
		if s, err = types.d.Symbol(types.of.in(ctx), name); err != nil {
			return fail(types.seen(err))
		}
	}
	array, ok := types.table.Composed(adscodec.DataType{Type: s.Type, DataType: s.DataType})
	if !ok || len(array.Dimensions) != 1 {
		return fail(fmt.Errorf("%w: %w: %s is no array of one dimension", ErrNotSent, adscodec.ErrMapping, s.Type))
	}
	n, err := Read[int64](ctx, types, name[:outer+1]+length)
	if err != nil {
		return fail(err)
	}
	if most := int64(types.d.c.cfg.limits.TypeValues); n < 0 || n > most {
		return fail(types.d.over(fmt.Errorf("%w: a length of %d, the limit is %d", ErrLimit, n, most)))
	}
	lower := int64(array.Dimensions[0].Lower)
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s[%d]", name, lower+int64(i))
	}
	return out, nil
}
