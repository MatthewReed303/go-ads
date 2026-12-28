// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"

	"github.com/otfabric/go-ads/adscodec"
)

// OpenResult is the result of [Device.SumOpen] for one symbol: a handle, or the
// reason why there is none.
type OpenResult struct {
	Handle *Handle
	Err    error
}

// HandleWrite is what [Device.SumWriteHandles] writes to one symbol.
type HandleWrite struct {
	Handle *Handle
	Data   []byte
}

// SumOpen gets handles for several symbols with two sum commands, one for the
// handles and one for the entries of the symbols. The results are in the order
// of the names. The caller closes the handles, with [Device.SumClose] or one by
// one.
//
// A symbol that cannot be opened has an error of its own, for example
// [adscodec.CodeSymbolNotFound]. [ErrNoHandle] tells an error of the request for
// the handle from one of the request for the entry. An error of SumOpen is for all: it then has
// released the handles it got. When it does not know what the device did
// ([ErrOutcomeUnknown]), the device may keep some until the connection ends.
//
// The entries are read after the handles, so that the entry of a symbol is
// never older than its handle.
func (d *Device) SumOpen(ctx context.Context, names []string) ([]OpenResult, error) {
	return d.sumOpen(ctx, names, func(err error) error { return err })
}

// sumOpen calls seen with an error of the device when it releases a handle: no result has
// it, and it can say that the program changed.
func (d *Device) sumOpen(ctx context.Context, names []string, seen func(error) error) ([]OpenResult, error) {
	ctx, of := d.hold(ctx)
	get := make([]adscodec.ReadWriteRequest, len(names))
	for i, name := range names {
		data, err := d.nameData(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("symbol %d: %w", i, err)
		}
		get[i] = adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: data}
	}
	if !d.c.takeHandles(len(names)) {
		return nil, fmt.Errorf("open %d symbols: %w: %w: open handles", len(names), ErrNotSent, ErrLimit)
	}
	got, err := d.SumReadWrite(ctx, get)
	if err != nil {
		d.c.releaseHandles(len(names))
		d.releaseGot(ctx, got)
		return nil, noHandle(whole(err))
	}
	out := make([]OpenResult, len(names))
	var opened []*Handle
	var at []int // the place of each opened handle in names
	for i, r := range got {
		handle, err := uint32(0), noHandle(r.Err())
		if err == nil {
			if handle, err = adscodec.ParseHandle(r.Data); err != nil {
				err = d.invalid("open symbol", err)
			}
		}
		if err != nil {
			d.c.releaseHandles(1)
			out[i].Err = fmt.Errorf("symbol %q: %w", names[i], err)
			continue
		}
		out[i].Handle = &Handle{d: d, of: of, handle: handle}
		opened, at = append(opened, out[i].Handle), append(at, i)
	}
	named := make([]namedSymbol, len(at))
	for i, place := range at {
		named[i] = namedSymbol{name: names[place], request: get[place].Data}
	}
	if err := d.sumSymbols(ctx, named); err != nil {
		d.sumRelease(ctx, opened, seen)
		return nil, err
	}
	var failed []*Handle
	for i, s := range named {
		if s.err != nil {
			failed = append(failed, opened[i])
			out[at[i]] = OpenResult{Err: s.err}
			continue
		}
		opened[i].symbol = s.symbol
	}
	d.sumRelease(ctx, failed, seen)
	return out, nil
}

// namedSymbol is a name, encoded for a request too, and what [Device.Symbol] returns for it.
type namedSymbol struct {
	name    string
	request []byte
	symbol  adscodec.Symbol
	err     error
}

// sumSymbols is [Device.Symbol] for all of list, also for those of which the device tells
// only the place. An error is for all of them.
func (d *Device) sumSymbols(ctx context.Context, list []namedSymbol) error {
	ask := func(group, length uint32, at []int) ([]adscodec.SumResult, error) {
		items := make([]adscodec.ReadWriteRequest, len(at))
		for i, place := range at {
			items[i] = adscodec.ReadWriteRequest{Group: group, ReadLength: length, Data: list[place].request}
		}
		got, err := d.SumReadWrite(ctx, items)
		return got, whole(err)
	}
	all := make([]int, len(list))
	for i := range all {
		all[i] = i
	}
	got, err := ask(adscodec.GroupInfoByNameEx, min(maxSymbolEntry, d.c.cfg.limits.frame()-16), all)
	if err != nil {
		return err
	}
	var places []int
	for i, r := range got {
		s := &list[i]
		if s.err = r.Err(); s.err == nil {
			s.symbol, s.err = d.parseSymbol(ctx, s.name, r.Data)
			continue
		}
		if noService(s.err) {
			places = append(places, i)
		}
		s.err = fmt.Errorf("symbol %q: %w", s.name, s.err)
	}
	if got, err = ask(adscodec.GroupInfoByName, symbolPlace, places); err != nil {
		return err
	}
	for i, r := range got {
		s := &list[places[i]]
		if err := r.Err(); !noService(err) { // else it has neither
			s.symbol, s.err = d.parsePlace(s.name, r.Data, err)
		}
	}
	return nil
}

// SumReadHandles reads several open symbols with one command; see
// [Device.SumRead]. The handles have to be from the same device and client.
func (d *Device) SumReadHandles(ctx context.Context, handles []*Handle) ([]adscodec.SumResult, error) {
	done, err := d.useAll("sum read", len(handles), func(i int) *Handle { return handles[i] })
	if err != nil {
		return nil, err
	}
	defer done()
	ctx = d.inGeneration(ctx, handles)
	items := make([]adscodec.ReadRequest, len(handles))
	for i, h := range handles {
		items[i] = adscodec.ReadRequest{Group: adscodec.GroupValueByHandle, Offset: h.handle, Length: h.symbol.Size}
	}
	return d.SumRead(ctx, items)
}

// SumWriteHandles writes several open symbols with one command, in the order of
// the items; see [Device.SumWrite]. It is not atomic. The handles have to be
// from the same device and client; when one is not, or is closed, nothing is
// written and the error matches [ErrNotSent].
//
// The device finds each symbol by its handle. An index group and offset can
// belong to another symbol after an online change of the PLC program; for a
// handle that became invalid, the item has
// [adscodec.CodeSymbolVersionInvalid]. The others are written all the same.
//
// The bytes come from [adscodec.EncodeValue] or [Types.Encode], for the type in
// [Handle.Symbol]. An online change can change the layout of a structure too:
// run [Types.Check] before you write one.
func (d *Device) SumWriteHandles(ctx context.Context, items []HandleWrite) ([]adscodec.SumResult, error) {
	done, err := d.useAll("sum write", len(items), func(i int) *Handle { return items[i].Handle })
	if err != nil {
		return nil, err
	}
	defer done()
	writes := make([]adscodec.WriteRequest, len(items))
	handles := make([]*Handle, len(items))
	for i, w := range items {
		handles[i] = w.Handle
		writes[i] = adscodec.WriteRequest{Group: adscodec.GroupValueByHandle, Offset: w.Handle.handle, Data: w.Data}
	}
	return d.SumWrite(d.inGeneration(ctx, handles), writes)
}

// inGeneration returns a context for a request about handles that can all be used.
func (d *Device) inGeneration(ctx context.Context, handles []*Handle) context.Context {
	if len(handles) == 0 {
		return ctx
	}
	return handles[0].of.in(ctx)
}

// SumClose releases several handles with one command, as [Handle.Close] does
// for one: it waits for operations that use them, and they cannot be used after
// it, whatever the result. The results are in the order of the handles. One
// that is nil or already closed has no error.
//
// More handles than [Limits].SumItems, or one of another device or client, give
// an error, and nothing is closed.
func (d *Device) SumClose(ctx context.Context, handles []*Handle) ([]adscodec.SumResult, error) {
	if limit := d.c.cfg.limits.SumItems; len(handles) > limit {
		return nil, fmt.Errorf("close %d symbols: %w: %w: a sum command has %d items", len(handles), ErrNotSent, ErrLimit, limit)
	}
	for i, h := range handles {
		if h != nil && *h.d != *d {
			return nil, d.foreign("sum close", i, h)
		}
	}
	var items []adscodec.WriteRequest
	var at []int
	var busy []<-chan struct{}
	for i, h := range handles {
		if h == nil {
			continue
		}
		first, idle := h.end()
		if !first {
			continue
		}
		defer d.c.releaseHandles(1)
		if h.of.over() != nil {
			continue // the device has it no more
		}
		ctx = h.of.in(ctx)
		if idle != nil {
			busy = append(busy, idle)
		}
		items = append(items, adscodec.WriteRequest{Group: adscodec.GroupReleaseHandle, Data: adscodec.AppendHandle(nil, h.handle)})
		at = append(at, i)
	}
	for _, idle := range busy {
		if err := wait(ctx, idle); err != nil {
			return nil, fmt.Errorf("close %d symbols: %w: %w", len(items), ErrNotSent, err)
		}
	}
	out := make([]adscodec.SumResult, len(handles))
	got, err := d.SumWrite(ctx, items)
	if errors.Is(err, ErrRestarted) {
		return out, nil
	}
	if err != nil {
		return nil, itemsAt(err, at, len(handles))
	}
	for i, r := range got {
		out[at[i]] = r
	}
	return out, nil
}

// releaseGot releases the handles in the answers to single requests, after one had none.
func (d *Device) releaseGot(ctx context.Context, got []adscodec.SumResult) {
	var items []adscodec.WriteRequest
	for _, r := range got {
		if len(r.Data) == 4 {
			items = append(items, adscodec.WriteRequest{Group: adscodec.GroupReleaseHandle, Data: r.Data})
		}
	}
	if _, err := d.SumWrite(context.WithoutCancel(ctx), items); err != nil {
		d.c.logRelease(err)
	}
}

// sumRelease closes handles that the caller never saw, even when ctx ended.
func (d *Device) sumRelease(ctx context.Context, handles []*Handle, seen func(error) error) {
	got, err := d.SumClose(context.WithoutCancel(ctx), handles)
	for _, r := range got {
		err = errors.Join(err, r.Err())
	}
	if err != nil {
		d.c.logRelease(seen(err))
	}
}

// useAll starts an operation with n handles, or with none of them.
func (d *Device) useAll(op string, n int, handle func(int) *Handle) (done func(), err error) {
	all := make([]func(), 0, n)
	done = func() {
		for _, f := range all {
			f()
		}
	}
	for i := range n {
		h := handle(i)
		if h == nil {
			err = fmt.Errorf("%s %s: item %d: %w: %w: no handle", op, d.addr, i, ErrNotSent, ErrHandleClosed)
		} else if *h.d != *d {
			err = d.foreign(op, i, h)
		} else {
			var one func()
			if one, err = h.use(); err == nil {
				all = append(all, one)
			}
		}
		if err != nil {
			done()
			return nil, err
		}
	}
	return done, nil
}

func (d *Device) foreign(op string, i int, h *Handle) error {
	return fmt.Errorf("%s %s: item %d: %w: symbol %q was opened on another device or client", op, d.addr, i, ErrNotSent, h.symbol.Name)
}
