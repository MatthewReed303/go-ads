// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"

	"github.com/otfabric/go-ads/adscodec"
)

// ItemsError is the error of a function for several variables when some of them failed.
// The function did what it is for with the others.
type ItemsError struct {
	// Errors has an entry for each variable, in their order: nil when it is done.
	Errors []error
}

func (e *ItemsError) Error() string {
	n, first := 0, error(nil)
	for _, err := range e.Errors {
		if err != nil {
			if n++; first == nil {
				first = err
			}
		}
	}
	return fmt.Sprintf("%d of %d variables failed, the first with: %v", n, len(e.Errors), first)
}

// Unwrap returns the errors that are not nil.
func (e *ItemsError) Unwrap() []error {
	var out []error
	for _, err := range e.Errors {
		if err != nil {
			out = append(out, err)
		}
	}
	return out
}

// itemErrors collects the errors of n variables.
type itemErrors struct {
	list []error
	n    int
}

func (e *itemErrors) set(i int, err error) {
	if err == nil {
		return
	}
	if e.list == nil {
		e.list = make([]error, e.n)
	}
	e.list[i] = err
}

func (e *itemErrors) err() error {
	if e.list == nil {
		return nil
	}
	return &ItemsError{e.list}
}

// cause returns the errors as a part of the error for all variables. It must not match
// *ItemsError: the caller would take the others for done.
func (e *itemErrors) cause() error {
	if e.list == nil {
		return nil
	}
	return &itemsCause{ItemsError{e.list}}
}

type itemsCause struct{ items ItemsError }

func (e *itemsCause) Error() string   { return e.items.Error() }
func (e *itemsCause) Unwrap() []error { return e.items.Unwrap() }

// Elements returns the names of the elements of an array from first to last, both
// included: Elements("Main.a", 1, 3) is Main.a[1], Main.a[2] and Main.a[3]. It is for
// [ReadMany] and [WriteMany], to access a part of an array.
func Elements(array string, first, last int32) []string {
	var out []string
	for i := int64(first); i <= int64(last); i++ {
		out = append(out, fmt.Sprintf("%s[%d]", array, i))
	}
	return out
}

// ReadMany reads several variables with the same T once, in the order of the names:
//
//	speeds, err := client.ReadMany[float64](ctx, types, []string{"Main.a.speed", "Main.b.speed"})
//	values, err := client.ReadMany[any](ctx, types, names)
//
// It takes a few sum commands and not a few requests for each name. When some variables
// cannot be read, the error is an [*ItemsError] with one error for each, and their values
// are zero. Any other error is for all, and there are no values.
//
// The values need not be from the same cycle of the PLC: see [ReadAll]. For variables with
// different types, and to read them again and again, open them and use ReadAll.
func ReadMany[T any](ctx context.Context, from Source, names []string) ([]T, error) {
	vars, errs, err := openMany[T](ctx, from, names)
	if err != nil {
		return nil, err
	}
	defer releaseMany(ctx, vars)
	out := make([]T, len(names))
	items := make([]ReadItem, 0, len(names))
	at := make([]int, 0, len(names))
	for i, v := range vars {
		if v != nil {
			items, at = append(items, v.Into(&out[i])), append(at, i)
		}
	}
	failed, err := readAll(ctx, items)
	if err != nil {
		return nil, err
	}
	for i, err := range failed.list {
		if errs.set(at[i], err); err != nil {
			var none T
			out[at[i]] = none
		}
	}
	return out, errs.err()
}

// WriteMany writes several variables with the same T once: values[i] to names[i]. With T
// any, they can have different types.
//
//	err := client.WriteMany(ctx, types, []string{"Main.motor.speed", "Main.motor.on"}, []any{1.5, true})
//
// When a variable cannot be opened or a value does not fit, nothing is written: the error
// matches [ErrNotSent] and is no [*ItemsError]. See [WriteAll] for the write itself.
func WriteMany[T any](ctx context.Context, from Source, names []string, values []T) error {
	if len(names) != len(values) {
		return fmt.Errorf("write %d symbols: %w: %d values", len(names), ErrNotSent, len(values))
	}
	vars, errs, err := openMany[T](ctx, from, names)
	defer releaseMany(ctx, vars)
	if err == nil {
		err = errs.cause()
	}
	if err != nil {
		return &notDone{fmt.Sprintf("write %d symbols", len(names)), "open the symbols", err}
	}
	items := make([]WriteItem, len(vars))
	for i, v := range vars {
		items[i] = v.With(values[i])
	}
	return WriteAll(ctx, items...)
}

// OpenMany opens several variables with the same T, with a few sum commands. When some
// cannot be opened, the error is an [*ItemsError], and these are nil: the caller closes the
// others, for example with [CloseMany]. Any other error is for all, and none is open.
//
// It checks the revision of the program as [Open] does, once before and once after.
func OpenMany[T any](ctx context.Context, from Source, names []string) ([]*Variable[T], error) {
	vars, errs, err := openMany[T](ctx, from, names)
	if err != nil {
		return nil, err
	}
	for _, v := range vars {
		if v == nil {
			continue
		}
		if stale := v.Check(ctx); stale != nil {
			releaseMany(ctx, vars)
			return nil, fmt.Errorf("open %d symbols: after they were opened: %w", len(names), stale)
		}
		break
	}
	return vars, errs.err()
}

// CloseMany closes several variables with a few sum commands; see [Handle.Close]. One that
// is nil or closed is left out. An [*ItemsError] has the errors of those that the device did
// not release.
func CloseMany[T any](ctx context.Context, vars []*Variable[T]) error {
	errs := itemErrors{n: len(vars)}
	list := make([]*bound, len(vars))
	for i, v := range vars {
		if v != nil {
			list[i] = v.b
		}
	}
	closeAll(ctx, list, errs.set)
	return errs.err()
}

func releaseMany[T any](ctx context.Context, vars []*Variable[T]) {
	if err := CloseMany(context.WithoutCancel(ctx), vars); err != nil {
		for _, v := range vars {
			if v != nil {
				v.b.h.d.c.logRelease(err)
				return
			}
		}
	}
}

func closeAll(ctx context.Context, list []*bound, failed func(i int, err error)) {
	for first := 0; first < len(list); {
		// The variables of one device, up to what a command holds.
		var d *Device
		var handles []*Handle
		last := first
		for ; last < len(list); last++ {
			b := list[last]
			if b == nil {
				handles = append(handles, nil)
				continue
			}
			if d == nil {
				d = b.h.d
			}
			if *d != *b.h.d || last-first >= d.c.cfg.limits.SumItems {
				break
			}
			handles = append(handles, b.h)
		}
		if d == nil {
			return
		}
		results, err := d.SumClose(ctx, handles[:last-first])
		some, _ := errors.AsType[*ItemsError](err)
		for i := first; i < last; i++ {
			if b := list[i]; b != nil {
				one := err
				switch {
				case some != nil:
					one = some.Errors[i-first]
				case err == nil:
					one = results[i-first].Err()
				}
				if one != nil {
					failed(i, fmt.Errorf("symbol %q: %w", b.h.symbol.Name, b.types.seen(one)))
				}
			}
		}
		first = last
	}
}

// openMany leaves the check after opening to its caller. The variables with an error of
// their own are nil. An error for all is the last result, and then nothing is open.
func openMany[T any](ctx context.Context, from Source, names []string) ([]*Variable[T], itemErrors, error) {
	errs := itemErrors{n: len(names)}
	if len(names) == 0 {
		return nil, errs, nil
	}
	fail := func(err error) ([]*Variable[T], itemErrors, error) {
		return nil, itemErrors{}, fmt.Errorf("open %d symbols: %w", len(names), err)
	}
	types, fresh, err := from.typesOf(ctx, false)
	if err == nil && !fresh {
		err = types.Check(ctx)
	}
	if err != nil {
		return fail(err)
	}
	list, err := types.d.bindMany(ctx, types, names, errs.set)
	if err != nil {
		return fail(err)
	}
	if fresh && errors.Is(errs.cause(), errNoType) {
		types.d.releaseBound(ctx, list)
		if types, _, err = from.typesOf(ctx, true); err != nil {
			return fail(err)
		}
		errs = itemErrors{n: len(names)}
		if list, err = types.d.bindMany(ctx, types, names, errs.set); err != nil {
			return fail(err)
		}
	}
	out := make([]*Variable[T], len(names))
	var useless []*bound
	for i, b := range list {
		if b == nil {
			continue
		}
		if out[i], err = variable[T](b); err != nil {
			errs.set(i, err)
			useless = append(useless, b)
		}
	}
	types.d.releaseBound(ctx, useless)
	return out, errs, nil
}

func (d *Device) releaseBound(ctx context.Context, list []*bound) {
	closeAll(context.WithoutCancel(ctx), list, func(_ int, err error) { d.c.logRelease(err) })
}

// bindMany is [Device.bind] for several symbols. Those that failed are nil and have an
// error of their own.
func (d *Device) bindMany(ctx context.Context, types *Types, names []string, failed func(i int, err error)) ([]*bound, error) {
	ctx = types.of.in(ctx)
	list := make([]*bound, len(names))
	// opened has every handle until the end, so that one of a symbol that failed is
	// released too, whatever comes after it.
	opened := make([]*bound, len(names))
	fail := func(err error) ([]*bound, error) {
		d.releaseBound(ctx, opened)
		return nil, types.seen(err)
	}
	for first := 0; first < len(names); {
		last := first + d.entries(names[first:])
		results, err := d.sumOpen(ctx, names[first:last], types.seen)
		if err != nil {
			return fail(err)
		}
		for i, r := range results {
			if r.Err != nil {
				failed(first+i, types.seen(r.Err))
			} else {
				list[first+i] = &bound{h: r.Handle, types: types}
				opened[first+i] = list[first+i]
			}
		}
		first = last
	}
	// The declarations around the symbols: many have the same ones. describe names those
	// that it needs, and they are read together.
	found := map[string]adscodec.SumResult{}
	todo := make([]int, 0, len(names))
	for i, b := range list {
		if b != nil {
			todo = append(todo, i)
		}
	}
	for len(todo) > 0 {
		var again []int
		var missing []string
		asked := map[string]bool{}
		for _, i := range todo {
			waits := false
			err := list[i].describe(ctx, names[i], func(name string) (adscodec.Symbol, bool, error) {
				r, ok := found[name]
				if !ok {
					if waits = true; !asked[name] {
						asked[name] = true
						missing = append(missing, name)
					}
					return adscodec.Symbol{}, false, errWaits
				}
				return around(d.sumSymbol(ctx, name, r))
			})
			switch {
			case waits:
				again = append(again, i)
			case err != nil:
				failed(i, err)
				list[i] = nil
			}
		}
		for len(missing) > 0 {
			n := d.entries(missing)
			items := make([]adscodec.ReadWriteRequest, n)
			for i, name := range missing[:n] {
				data, _ := d.nameData(ctx, name) // a part of a name that was sent already
				items[i] = adscodec.ReadWriteRequest{Group: adscodec.GroupInfoByNameEx, ReadLength: maxSymbolEntry, Data: data}
			}
			results, err := d.SumReadWrite(ctx, items)
			if err != nil {
				return fail(whole(err))
			}
			for i, r := range results {
				found[missing[i]] = r
			}
			missing = missing[n:]
		}
		todo = again
	}
	for i, b := range list {
		if b != nil {
			opened[i] = nil // it is the caller's now
		}
	}
	d.releaseBound(ctx, opened)
	return list, nil
}

// errWaits ends describe for a symbol when something has to be read first.
var errWaits = errors.New("the symbol around it was not read yet")

// entries returns for how many names, one at least, a sum command can read the entries.
func (d *Device) entries(names []string) int {
	l := d.c.cfg.limits
	most := min(len(names), l.SumItems, (l.FrameData-8)/(8+maxSymbolEntry))
	size := 16
	for i, name := range names[:max(most, 0)] {
		if size += 16 + len(name) + 1; size > l.FrameData {
			return max(i, 1)
		}
	}
	return max(most, 1)
}

// ReadItem is a variable and the place for its value, for [ReadAll]. [Variable.Into] makes
// one. It can be used again and again.
type ReadItem struct {
	b      *bound
	decode func(data []byte) error
}

// WriteItem is a variable and a value for it, for [WriteAll]. [Variable.With] makes one.
type WriteItem struct {
	b    *bound
	data []byte
	err  error
}

// Into returns the item that reads v into dst, as [Variable.ReadInto] does.
func (v *Variable[T]) Into(dst *T) ReadItem {
	return ReadItem{v.b, func(data []byte) error { return v.binding.DecodeInto(data, dst) }}
}

// With returns the item that writes value to v. The value is converted now; [WriteAll]
// returns the error.
func (v *Variable[T]) With(value T) WriteItem {
	b, err := v.encode(value)
	return WriteItem{v.b, b, err}
}

// ReadAll reads open variables, of any types, together:
//
//	err := client.ReadAll(ctx, speed.Into(&status.Speed), motor.Into(&status.Motor))
//
// They have to be opened with the same [Types]. It checks the revision once, after the
// read. Keep the items to read the same variables again.
//
// One sum command has up to [Limits].SumItems of them. More are read with several commands,
// one after the other, and those values can be from different cycles of the PLC. Beckhoff
// does not promise that those of one command are from the same.
//
// When some fail, the error is an [*ItemsError]. Any other error is for all, and no value
// was changed: also when some failed and the check then finds another program.
func ReadAll(ctx context.Context, items ...ReadItem) error {
	errs, err := readAll(ctx, items)
	if err != nil {
		return err
	}
	return errs.err()
}

// readAll returns the errors of some items apart from the one for all.
func readAll(ctx context.Context, items []ReadItem) (itemErrors, error) {
	errs := itemErrors{n: len(items)}
	if len(items) == 0 {
		return errs, nil
	}
	action := fmt.Sprintf("read %d symbols", len(items))
	types, done, err := startAll(action, len(items), func(i int) *bound { return items[i].b })
	if err != nil {
		return errs, err
	}
	defer done()
	requests := make([]adscodec.ReadRequest, len(items))
	for i, r := range items {
		requests[i] = adscodec.ReadRequest{Group: adscodec.GroupValueByHandle, Offset: r.b.h.handle, Length: r.b.h.symbol.Size}
	}
	results, err := types.d.SumReadAll(types.of.in(ctx), requests)
	if err != nil {
		return errs, types.seen(err)
	}
	for i, r := range results {
		if err := r.Err(); err != nil {
			errs.set(i, fmt.Errorf("symbol %q: %w", items[i].b.h.symbol.Name, types.seen(err)))
		}
	}
	if err := types.Check(ctx); err != nil {
		return errs, fmt.Errorf("%s: after they were read: %w", action, errors.Join(err, errs.cause()))
	}
	for i, r := range results {
		if r.Err() != nil {
			continue
		}
		if err := items[i].decode(r.Data); err != nil {
			errs.set(i, fmt.Errorf("symbol %q: %w", items[i].b.h.symbol.Name, limit(err)))
		}
	}
	return errs, nil
}

// WriteAll writes open variables, of any types, with one sum command, in the order of the
// items:
//
//	err := client.WriteAll(ctx, speed.With(1.5), on.With(true))
//
// They have to be opened with the same [Types]. Before the write it converts every value and
// checks the revision once, as [Variable.Write] does; when something of that fails, nothing
// is written, and the error matches [ErrNotSent].
//
// It is not atomic. The device can refuse some and write the others: then the error is an
// [*ItemsError]. One with [ErrOutcomeUnknown] is for all. Nothing is ever sent again.
//
// More items than one command holds give [ErrLimit] and nothing is written: with several
// commands, some could be written and the others not.
func WriteAll(ctx context.Context, items ...WriteItem) error {
	if len(items) == 0 {
		return nil
	}
	action := fmt.Sprintf("write %d symbols", len(items))
	types, done, err := startAll(action, len(items), func(i int) *bound { return items[i].b })
	if err != nil {
		return err
	}
	defer done()
	requests := make([]adscodec.WriteRequest, len(items))
	for i, w := range items {
		if w.err != nil {
			return fmt.Errorf("%s: %w", action, w.err)
		}
		requests[i] = adscodec.WriteRequest{Group: adscodec.GroupValueByHandle, Offset: w.b.h.handle, Data: w.data}
	}
	if err := types.Check(ctx); err != nil {
		return &notDone{action, "check the types", err}
	}
	results, err := types.d.SumWrite(types.of.in(ctx), requests)
	if err != nil {
		return types.seen(err)
	}
	errs := itemErrors{n: len(items)}
	for i, r := range results {
		if err := r.Err(); err != nil {
			errs.set(i, fmt.Errorf("symbol %q: %w", items[i].b.h.symbol.Name, types.seen(err)))
		}
	}
	return errs.err()
}

// startAll begins an operation with several variables, or with none of them.
func startAll(action string, n int, item func(int) *bound) (*Types, func(), error) {
	var types *Types
	for i := range n {
		b := item(i)
		if b == nil {
			return nil, nil, fmt.Errorf("%s: %w: item %d has no variable", action, ErrNotSent, i)
		}
		if types == nil {
			types = b.types
		}
		if b.types != types {
			return nil, nil, fmt.Errorf("%s: %w: %q was opened with other types than %q", action, ErrNotSent, b.h.symbol.Name, item(0).h.symbol.Name)
		}
	}
	if err := types.usable(); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", action, err)
	}
	done, err := types.d.useAll(action, n, func(i int) *Handle { return item(i).h })
	return types, done, err
}
