// SPDX-License-Identifier: MIT

package client

import (
	"context"

	"github.com/otfabric/go-ads/adscodec"
)

// Symbol is the name of a variable with the Go type of its values, so that a program says
// both once:
//
//	var MainMotor = client.NewSymbol[Motor]("Main.motor", "STRUCT")
//
//	motor, err := MainMotor.Read(ctx, types)
//
// Package tmcgen writes them for a TwinCAT project. It is a value without a connection:
// any number of devices and goroutines may use it. The type is compared with the one of
// the device each time that the variable is opened, before a value is read or written:
// [adscodec.ErrMapping] when it is another one. That says that the type fits, and not
// that the device runs the same program.
type Symbol[T any] struct{ name, typ string }

// NewSymbol makes a [Symbol]. typ is the type of the variable as
// [adscodec.Types.TypeText] has it, such as "STRING(80)" or "INT (0..100)", or empty when
// the Go type says enough.
func NewSymbol[T any](name, typ string) Symbol[T] { return Symbol[T]{name, typ} }

// Name returns the name of the variable.
func (s Symbol[T]) Name() string { return s.name }

// Read reads the variable once; see [Read].
func (s Symbol[T]) Read(ctx context.Context, from Source) (T, error) {
	return readOnce[T](ctx, from, s.name, s.typ)
}

// Write writes the variable once; see [Write].
func (s Symbol[T]) Write(ctx context.Context, from Source, value T) error {
	return writeOnce(ctx, from, s.name, s.typ, value)
}

// Open opens the variable for repeated access; see [Open].
func (s Symbol[T]) Open(ctx context.Context, from Source) (*Variable[T], error) {
	return openOnce[T](ctx, from, s.name, s.typ)
}

// ReadOnly returns the same variable without Write.
func (s Symbol[T]) ReadOnly() ReadOnlySymbol[T] { return ReadOnlySymbol[T](s) }

// ReadOnlySymbol is a [Symbol] that cannot be written, which the compiler checks. It is
// for what the PLC alone may change, and for types whose bytes cannot be written as a
// whole, such as function blocks.
type ReadOnlySymbol[T any] struct{ name, typ string }

// NewReadOnlySymbol makes a [ReadOnlySymbol]; see [NewSymbol].
func NewReadOnlySymbol[T any](name, typ string) ReadOnlySymbol[T] {
	return ReadOnlySymbol[T]{name, typ}
}

// Name returns the name of the variable.
func (s ReadOnlySymbol[T]) Name() string { return s.name }

// Read reads the variable once; see [Read].
func (s ReadOnlySymbol[T]) Read(ctx context.Context, from Source) (T, error) {
	return readOnce[T](ctx, from, s.name, s.typ)
}

// Open opens the variable for repeated reads; see [Open].
func (s ReadOnlySymbol[T]) Open(ctx context.Context, from Source) (*ReadOnlyVariable[T], error) {
	v, err := openOnce[T](ctx, from, s.name, s.typ)
	if err != nil {
		return nil, err
	}
	return &ReadOnlyVariable[T]{v}, nil
}

// ReadOnlyVariable is an open variable that cannot be written; see [Variable].
type ReadOnlyVariable[T any] struct{ v *Variable[T] }

// Symbol is [Variable.Symbol].
func (r *ReadOnlyVariable[T]) Symbol() adscodec.Symbol { return r.v.Symbol() }

// Types is [Variable.Types].
func (r *ReadOnlyVariable[T]) Types() *Types { return r.v.Types() }

// Check is [Variable.Check].
func (r *ReadOnlyVariable[T]) Check(ctx context.Context) error { return r.v.Check(ctx) }

// Read is [Variable.Read].
func (r *ReadOnlyVariable[T]) Read(ctx context.Context) (T, error) { return r.v.Read(ctx) }

// ReadInto is [Variable.ReadInto].
func (r *ReadOnlyVariable[T]) ReadInto(ctx context.Context, dst *T) error {
	return r.v.ReadInto(ctx, dst)
}

// Into is [Variable.Into], for [ReadAll].
func (r *ReadOnlyVariable[T]) Into(dst *T) ReadItem { return r.v.Into(dst) }

// Subscribe is [Variable.Subscribe].
func (r *ReadOnlyVariable[T]) Subscribe(ctx context.Context, q SubscribeRequest, handler func(TypedSample[T])) (*Subscription, error) {
	return r.v.Subscribe(ctx, q, handler)
}

// Close is [Variable.Close].
func (r *ReadOnlyVariable[T]) Close(ctx context.Context) error { return r.v.Close(ctx) }
