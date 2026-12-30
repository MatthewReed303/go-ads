// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/otfabric/go-ads/adscodec"
)

// Source has the types for [Read], [Write], [Open] and the functions for several
// variables. It is one of these:
//
//   - a [*Types], which was read once and serves any number of variables
//   - a [*Device], for a single access: nothing has to be read before. The function
//     reads the revision of the program, and the whole type table when the variable has
//     no elementary type, each time. For a member of a structure, it cannot see when
//     only the structure says that the member is an address, or how its text is
//     encoded: text that is not ASCII is then an error
type Source interface {
	// typesOf returns the types, and whether their revision was read just now.
	typesOf(ctx context.Context, whole bool) (types *Types, fresh bool, err error)
}

func (t *Types) typesOf(context.Context, bool) (*Types, bool, error) {
	if t.codec() == nil {
		return nil, false, fmt.Errorf("%w: %w: no table", ErrNotSent, ErrStaleTypes)
	}
	return t, false, nil
}

func (d *Device) typesOf(ctx context.Context, whole bool) (*Types, bool, error) {
	read := d.ElementaryTypes
	if whole {
		read = d.Types
	}
	t, err := read(ctx)
	return t, true, err
}

// Read reads a variable of the PLC once:
//
//	speed, err := client.Read[float64](ctx, plc, "Main.speed")
//	motor, err := client.Read[Motor](ctx, types, "Main.motor")
//
// [adscodec.Bind] says which T fits: a struct for a structure, a slice for an array, and
// any for everything. A T that does not fit is an error before the variable is read:
// [adscodec.ErrMapping].
//
// It opens the variable as [Open] does and reads it as [Variable.Read] does: the check
// after the read is also the one after opening.
func Read[T any](ctx context.Context, from Source, name string) (T, error) {
	return readOnce[T](ctx, from, name, "")
}

// readOnce is Read of a variable whose type has the text typ, or any when that is empty.
func readOnce[T any](ctx context.Context, from Source, name, typ string) (T, error) {
	v, err := open[T](ctx, from, name, typ)
	if err != nil {
		var none T
		return none, err
	}
	defer v.b.release(ctx)
	return v.Read(ctx)
}

// Write writes a variable of the PLC once. It opens it as [Open] does and writes it as
// [Variable.Write] does: the check before the write is also the one after opening. When
// the variable cannot be opened, the error matches [ErrNotSent] and the cause.
func Write[T any](ctx context.Context, from Source, name string, value T) error {
	return writeOnce(ctx, from, name, "", value)
}

func writeOnce[T any](ctx context.Context, from Source, name, typ string, value T) error {
	v, err := open[T](ctx, from, name, typ)
	if err != nil {
		return &notDone{writes(name), "open the symbol", err}
	}
	defer v.b.release(ctx)
	return v.Write(ctx, value)
}

// Variable is an open variable of the PLC, with the Go type T for its values and the
// type table that describes it, both from one [Revision] of the PLC program as far as
// the device tells. [Open] makes one. [Handle] is the one for bytes, without checks.
//
// When an operation finds that the program changed, its [Types] are stale, and every
// Variable with them is of no use any more: Read and Write fail with [ErrStaleTypes]
// from then on. Nothing reads the types again, opens the variable again or repeats a
// write. Close it, read the types again, and open the variable with them.
//
// It does not make a check and a write one step: see [Variable.Write]. Any number of
// goroutines may use a Variable.
type Variable[T any] struct {
	b       *bound
	binding *adscodec.Binding[T]
}

// Open opens a variable for repeated access; T is as for [Read]. It compares the revision
// of the device with that of the types before it opens the variable and after it has read
// its entries, and fails with [ErrStaleTypes] when one differs, also if the variable has
// the same name and size as before. When it fails, it has released the handle.
//
// A device without [Revision.HasOnlineChanges] does not tell about online changes, and
// Open does not fail for that: ask [Variable.Revision].
//
// For a member or an element it also asks for the structure or the array around it, up to
// two requests more; see [adscodec.Types.Declaration].
func Open[T any](ctx context.Context, from Source, name string) (*Variable[T], error) {
	return openOnce[T](ctx, from, name, "")
}

func openOnce[T any](ctx context.Context, from Source, name, typ string) (*Variable[T], error) {
	v, err := open[T](ctx, from, name, typ)
	if err != nil {
		return nil, err
	}
	if err := v.Check(ctx); err != nil {
		v.b.release(ctx)
		return nil, fmt.Errorf("symbol %q: after it was opened: %w", name, err)
	}
	return v, nil
}

// open leaves the check after opening to Read and Write, or to the caller.
func open[T any](ctx context.Context, from Source, name, typ string) (*Variable[T], error) {
	types, fresh, err := from.typesOf(ctx, false)
	if err == nil && !fresh {
		err = types.Check(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("symbol %q: before it is opened: %w", name, err)
	}
	v, err := bindOne[T](ctx, types, name, typ)
	if fresh && errors.Is(err, errNoType) {
		if types, _, err = from.typesOf(ctx, true); err != nil {
			return nil, fmt.Errorf("symbol %q: before it is opened: %w", name, err)
		}
		v, err = bindOne[T](ctx, types, name, typ)
	}
	return v, err
}

func bindOne[T any](ctx context.Context, types *Types, name, typ string) (*Variable[T], error) {
	b, err := types.d.bind(ctx, types, name)
	if err != nil {
		return nil, err
	}
	v, err := variable[T](b)
	if err == nil && typ != "" {
		if err = b.table.CheckType(b.declared, typ); err != nil {
			err = fmt.Errorf("symbol %q: %w: %w", name, ErrNotSent, err)
		}
	}
	if err != nil {
		b.release(ctx)
		return nil, err
	}
	return v, nil
}

func variable[T any](b *bound) (*Variable[T], error) {
	binding, err := adscodec.Bind[T](b.table, b.declared)
	if err != nil {
		return nil, fmt.Errorf("symbol %q: %w: %w", b.h.symbol.Name, ErrNotSent, limit(err))
	}
	return &Variable[T]{b, binding}, nil
}

// Symbol returns the entry of the variable, as it was when it was opened.
func (v *Variable[T]) Symbol() adscodec.Symbol { return v.b.h.Symbol() }

// Raw returns the handle below, for access to the bytes. [Variable.Decode] converts what
// it gives. Nothing checks the revision for it: call [Variable.Check] as often as you
// need. It is closed with v.
func (v *Variable[T]) Raw() *Handle { return v.b.h }

// Types returns the type table that the variable was opened with.
func (v *Variable[T]) Types() *Types { return v.b.types }

// Revision returns the revision of the program that the types and the variable are from.
// Without [Revision.HasOnlineChanges], an online change is not noticed, and they may be
// from different programs.
func (v *Variable[T]) Revision() Revision { return v.b.types.Revision() }

// Check runs [Types.Check].
func (v *Variable[T]) Check(ctx context.Context) error { return v.b.types.Check(ctx) }

// Close releases the handle; see [Handle.Close]. The types stay of use for other
// variables.
func (v *Variable[T]) Close(ctx context.Context) error { return v.b.close(ctx) }

// Writable returns the error that every [Variable.Write] fails with, whatever the value,
// or nil; see [adscodec.Binding.Writable]. It sends nothing. The device can still refuse
// a write.
func (v *Variable[T]) Writable() error {
	if err := v.binding.Writable(); err != nil {
		return fmt.Errorf("symbol %q: %w: %w", v.b.h.symbol.Name, ErrNotSent, err)
	}
	return nil
}

// Decode converts bytes of the variable, such as those of a [Sample] of [Variable.Raw].
// It sends nothing and does not check whether the types are stale.
func (v *Variable[T]) Decode(data []byte) (T, error) { return v.binding.Decode(data) }

// Read reads the variable.
//
// After it has read the bytes and before it converts them, it runs [Variable.Check], and
// returns no value when that fails. That is up to eight requests more for each Read.
// [ReadAll] reads many variables with one check.
func (v *Variable[T]) Read(ctx context.Context) (T, error) {
	var value T
	if err := v.ReadInto(ctx, &value); err != nil {
		var none T
		return none, err
	}
	return value, nil
}

// ReadInto is [Variable.Read] into a value that is there; see
// [adscodec.Binding.DecodeInto] for the memory that it uses again. When the error is one
// of the conversion, dst can have a part of the new value.
func (v *Variable[T]) ReadInto(ctx context.Context, dst *T) error {
	b, err := v.b.read(ctx)
	if err != nil {
		return err
	}
	if err := v.binding.DecodeInto(b, dst); err != nil {
		return fmt.Errorf("symbol %q: %w", v.b.h.symbol.Name, limit(err))
	}
	return nil
}

// Write writes the whole variable with one request. It refuses an address, also when only
// a flag of the symbol, or of the member in the structure around it, tells. An error of
// the conversion comes with [ErrNotSent].
//
// Right before each write it runs [Variable.Check], and writes nothing when that fails:
// the error matches [ErrNotSent] and the cause, such as [ErrStaleTypes]. This is best
// effort and no transaction. An online change after that check and before the device
// carries out the write is not noticed, and neither is any online change of a device
// without [Revision.HasOnlineChanges]. The device may then refuse the handle, which gives
// [ErrStaleTypes] and [adscodec.CodeSymbolVersionInvalid] without [ErrNotSent], but a
// structure that kept its size can also be written with its old layout.
//
// Reading a structure, changing a member and writing it back also writes the other
// members, with values the PLC may have changed in between. To change some members, write
// those: [WriteMany] takes "Main.motor.speed" and "Main.motor.on" together.
func (v *Variable[T]) Write(ctx context.Context, value T) error {
	b, err := v.encode(value)
	if err != nil {
		return err
	}
	return v.b.write(ctx, b)
}

func (v *Variable[T]) encode(value T) ([]byte, error) {
	if err := v.b.types.usable(); err != nil {
		return nil, fmt.Errorf("symbol %q: %w", v.b.h.symbol.Name, err)
	}
	b, err := v.binding.Encode(value)
	if err != nil {
		return nil, fmt.Errorf("symbol %q: %w: %w", v.b.h.symbol.Name, ErrNotSent, limit(err))
	}
	return b, nil
}

// TypedSample is one value of [Variable.Subscribe].
type TypedSample[T any] struct {
	Time  time.Time // set by the device
	Value T         // owned by the handler
	Err   error     // why there is no Value
	Lost  uint64    // samples dropped between the last one and this one
}

// Subscribe subscribes to the variable; see [Device.Subscribe]. Group, Offset and Length
// of the request are set.
//
// A sample that cannot be converted has an error. So has each one after something of the
// client found that the program changed: [ErrStaleTypes]. The subscription itself does
// not look for a change: run [Variable.Check] now and then. The subscription ends on its
// own, not with Close of the variable.
func (v *Variable[T]) Subscribe(ctx context.Context, r SubscribeRequest, handler func(TypedSample[T])) (*Subscription, error) {
	if handler == nil {
		return v.b.h.Subscribe(ctx, r, nil)
	}
	return v.b.h.Subscribe(ctx, r, func(s Sample) {
		out := TypedSample[T]{Time: s.Time, Lost: s.Lost}
		if v.b.types.program.now() != v.b.types.state {
			out.Err = ErrStaleTypes
		} else {
			out.Value, out.Err = v.binding.Decode(s.Data)
		}
		if out.Err != nil {
			var none T
			out.Value, out.Err = none, fmt.Errorf("symbol %q: %w", v.b.h.symbol.Name, limit(out.Err))
		}
		handler(out)
	})
}

// bound is an open symbol with the types that describe it.
type bound struct {
	h     *Handle
	types *Types
	table *adscodec.Types // that of types, with the encoding of a STRING
	// declared is the symbol with what the declarations around it say.
	declared adscodec.Symbol
}

// bind opens a symbol right after the revision of types was read or checked.
func (d *Device) bind(ctx context.Context, types *Types, name string) (*bound, error) {
	ctx = types.of.in(ctx)
	h, err := d.getHandle(ctx, name) // first, as [Device.Open] does
	if err != nil {
		return nil, types.seen(err)
	}
	b := &bound{h: h, types: types}
	if h.symbol, err = d.Symbol(ctx, name); err != nil {
		h.symbol.Name = name
		err = types.seen(err)
	} else {
		err = b.describe(ctx, name, func(name string) (adscodec.Symbol, bool, error) {
			outer, err := d.Symbol(ctx, name)
			return around(outer, err)
		})
	}
	if err != nil {
		b.release(ctx)
		return nil, err
	}
	return b, nil
}

// around is the result of a request for the symbol around another one.
func around(outer adscodec.Symbol, err error) (adscodec.Symbol, bool, error) {
	if errors.Is(err, adscodec.CodeSymbolNotFound) {
		return outer, false, nil // such as the name of a program
	}
	return outer, err == nil, err
}

// describe finds what describes the bytes of a symbol whose entry was read. find returns
// the entries of the symbols around it.
func (b *bound) describe(ctx context.Context, name string, find func(name string) (adscodec.Symbol, bool, error)) error {
	var err error
	if b.declared, err = b.types.identify(ctx, b.h.symbol); err != nil {
		return b.types.seen(err)
	}
	if err = b.types.describes(b.declared); err != nil {
		return err
	}
	if b.declared, err = b.types.table.Declaration(b.declared, name, find); err == nil {
		b.table, err = b.types.forSymbol(ctx, b.declared)
	}
	return b.types.seen(err)
}

// start begins an operation, so that close does not release the handle before its last
// request.
func (b *bound) start() (done func(), err error) {
	if err := b.types.usable(); err != nil {
		return nil, fmt.Errorf("symbol %q: %w", b.h.symbol.Name, err)
	}
	return b.h.use()
}

func (b *bound) read(ctx context.Context) ([]byte, error) {
	done, err := b.start()
	if err != nil {
		return nil, err
	}
	defer done()
	data, err := b.h.d.Read(b.h.of.in(ctx), adscodec.GroupValueByHandle, b.h.handle, int(b.h.symbol.Size))
	if err != nil {
		return nil, b.types.seen(err)
	}
	if err := b.types.Check(ctx); err != nil {
		return nil, fmt.Errorf("symbol %q: after it was read: %w", b.h.symbol.Name, err)
	}
	return data, nil
}

func (b *bound) write(ctx context.Context, data []byte) error {
	done, err := b.start()
	if err != nil {
		return err
	}
	defer done()
	if err := b.types.Check(ctx); err != nil {
		return &notDone{writes(b.h.symbol.Name), "check the types", err}
	}
	return b.types.seen(b.h.d.Write(b.h.of.in(ctx), adscodec.GroupValueByHandle, b.h.handle, data))
}

func (b *bound) close(ctx context.Context) error { return b.types.seen(b.h.Close(ctx)) }

// release closes the handle even when ctx ended. Its error does not change the result of
// the operation before it. It can say that the program changed, and close remembers that.
func (b *bound) release(ctx context.Context) {
	if err := b.close(context.WithoutCancel(ctx)); err != nil {
		b.h.d.c.logRelease(err)
	}
}
