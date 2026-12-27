// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"

	"github.com/otfabric/go-ads/adscodec"
)

// WithSingleRequests is for devices without sum commands, such as some small
// controllers: every function that takes a sum command, also [Device.SumOpen], [ReadMany]
// and [WriteAll], sends a request for each item instead, one after the other. Without the
// option such a device answers with an error, usually [adscodec.CodeServiceNotSupported],
// and the client does not change over by itself.
//
// It takes as many round trips as there are items, and the values are from different
// moments. An item that the device refuses does not stop the others, as in a sum command.
// Anything else does, for example a timeout or a lost connection. For what can change the
// device, that includes a code by which a router says that the device did not answer it:
//
//   - Functions that only read then fail as a whole.
//   - Functions that can change the device return an [*ItemsError]: nil for what is done,
//     the code for what the device refused, [ErrOutcomeUnknown] for the item it stopped at,
//     and [ErrSkipped] for those after it. No item is sent twice. When it stops before the
//     first item was sent, the error is for all and matches [ErrNotSent].
//
// Functions that write also stop when the device refuses an item because the PLC program
// changed ([adscodec.CodeSymbolVersionInvalid]). The rest is [ErrSkipped]. Only when
// there is nothing but handles to release do they go on.
//
// [Limits].SumItems applies too.
func WithSingleRequests() Option { return func(c *config) { c.single = true } }

// skipped is the error of an item that was not sent because of err. It does not match
// [ErrNotSent]: others of the same call were sent, and an [*ItemsError] matches what its
// items do.
type skipped struct{ err error }

func (e *skipped) Error() string { return fmt.Sprintf("%v: %v", ErrSkipped, e.err) }

func (e *skipped) Is(target error) bool {
	return target == ErrSkipped || target != ErrNotSent && target != ErrOutcomeUnknown && errors.Is(e.err, target)
}

// one is the single request for an item.
type one func(ctx context.Context, i int) ([]byte, error)

// each sends n requests one after the other. Those from the first error that is no answer
// of the device on are not in the results; stop is that error, or nil.
func (d *Device) each(ctx context.Context, op string, n int, send one) (results []adscodec.SumResult, stop error) {
	if limit := d.c.cfg.limits.SumItems; n > limit {
		return nil, fmt.Errorf("%s %s: %w: %w: %d items, at most %d", op, d.addr, ErrNotSent, ErrLimit, n, limit)
	}
	for i := range n {
		b, err := send(ctx, i)
		code := adscodec.CodeOK
		if err != nil && (!errors.As(err, &code) || errors.Is(err, ErrOutcomeUnknown)) {
			return results, fmt.Errorf("%s: item %d: %w", op, i, err)
		}
		results = append(results, adscodec.SumResult{Code: code, Data: b})
	}
	return results, nil
}

// unanswered are the codes that say that no answer came. They come from a router, or from
// the network below it, and the request can have reached the device.
var unanswered = map[adscodec.ReturnCode]bool{
	adscodec.CodeDeviceTimeout: true, adscodec.CodeClientTimeoutElapsed: true,
	10053: true, 10054: true, 10060: true, // connection aborted, reset, timed out
}

// noAnswer adds [ErrOutcomeUnknown] to an error with such a code, for a request that may have
// changed the device.
func noAnswer(err error) error {
	if code, ok := errors.AsType[adscodec.ReturnCode](err); ok && unanswered[code] && !errors.Is(err, ErrOutcomeUnknown) {
		return fmt.Errorf("%w: %w", ErrOutcomeUnknown, err)
	}
	return err
}

// untilUnanswered ends a series of changes at such a code.
func untilUnanswered(send one) one {
	return func(ctx context.Context, i int) ([]byte, error) {
		b, err := send(ctx, i)
		return b, noAnswer(err)
	}
}

// untilChanged ends a series of writes at the answer that the PLC program changed: the
// bytes of the others can be for an old layout.
func untilChanged(send one) one {
	changed := false
	return func(ctx context.Context, i int) ([]byte, error) {
		if changed { // not %w: it is no answer to this item
			return nil, fmt.Errorf("%w: an item before it was refused: %s", ErrNotSent, adscodec.CodeSymbolVersionInvalid.Error())
		}
		b, err := send(ctx, i)
		changed = errors.Is(err, adscodec.CodeSymbolVersionInvalid)
		return b, err
	}
}

// eachRead is each for items that change nothing: they succeed or fail together.
func (d *Device) eachRead(ctx context.Context, op string, n int, send one) ([]adscodec.SumResult, error) {
	results, stop := d.each(ctx, op, n, send)
	if stop != nil {
		return nil, stop
	}
	return results, nil
}

// eachChange is each for items that may change the device. With an [*ItemsError], the
// results have the data of the items that are done.
func (d *Device) eachChange(ctx context.Context, op string, n int, send one) ([]adscodec.SumResult, error) {
	results, stop := d.each(ctx, op, n, untilUnanswered(send))
	at := len(results)
	switch {
	case stop == nil:
		return results, nil
	case at == 0 && (n == 1 || errors.Is(stop, ErrNotSent)):
		return nil, stop
	}
	errs := make([]error, n)
	for i, r := range results {
		errs[i] = r.Err()
	}
	for i := at; i < n; i++ {
		errs[i] = &skipped{stop}
	}
	if !errors.Is(stop, ErrNotSent) {
		errs[at] = stop
	}
	return results, &ItemsError{errs}
}

// whole returns err as one for all: no part of it matches [*ItemsError].
func whole(err error) error {
	if items, ok := errors.AsType[*ItemsError](err); ok {
		return &itemsCause{*items}
	}
	return err
}

// itemsAt moves the errors of items to their places in a list of n, of which the others
// have none.
func itemsAt(err error, at []int, n int) error {
	items, ok := errors.AsType[*ItemsError](err)
	if !ok {
		return err
	}
	errs := make([]error, n)
	for i, place := range at {
		errs[place] = items.Errors[i]
	}
	return &ItemsError{errs}
}
