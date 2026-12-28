// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/otfabric/go-ads/adscodec"
)

// A sum command is one request with several items. Each item has a result of
// its own: the error of the methods below is for the command as a whole, and
// the caller has to look at [adscodec.SumResult.Err] of every item as well.
//
// The command is never divided or sent again, except by [Device.SumReadAll] and
// [Device.SumWriteAll]: more items than [Limits].SumItems give [ErrLimit], and a device
// without sum commands answers with an error, usually [adscodec.CodeServiceNotSupported].

// SumRead reads several index groups and offsets with one command (0xF080).
// The results are in the order of the items. No items give no results, and
// nothing is sent.
//
// The answer does not say how many bytes the device had for an item: Data
// always has the length asked for, also when [Device.Read] would give fewer.
// [Device.SumReadEx] tells it.
//
// With [WithSingleRequests] each item is a [Device.Read], and Data can be shorter.
func (d *Device) SumRead(ctx context.Context, items []adscodec.ReadRequest) ([]adscodec.SumResult, error) {
	if d.c.cfg.single {
		return d.readEach(ctx, "sum read", items)
	}
	return d.sum(ctx, "sum read", adscodec.GroupSumRead, len(items), 12*uint64(len(items)), func(b []byte) ([]byte, error) {
		return adscodec.AppendSumReadRequest(b, items), nil
	}, adscodec.SumReadAnswerLen(items), func(b []byte) ([]adscodec.SumResult, error) {
		return adscodec.ParseSumReadAnswer(b, items)
	})
}

// SumReadAll is [Device.SumRead] for any number of items: it sends as many commands
// as [Limits] ask for, one after the other. The values of different commands are
// from different moments, so they need not belong together.
//
// When a command fails, there are no results. An item too long for any command
// gives [ErrLimit] before the first one is sent.
func (d *Device) SumReadAll(ctx context.Context, items []adscodec.ReadRequest) ([]adscodec.SumResult, error) {
	parts, err := d.SumReadParts(items)
	if err != nil {
		return nil, err
	}
	results := make([]adscodec.SumResult, 0, len(items))
	for _, n := range parts {
		part, err := d.SumRead(ctx, items[:n])
		if err != nil {
			return nil, err
		}
		results, items = append(results, part...), items[n:]
	}
	return results, nil
}

// SumReadParts returns how many of the items [Device.SumReadAll] puts in each command, in
// their order. It sends nothing. It is for a caller that has something to do between two of
// them, and sends each with [Device.SumRead]. With [WithSingleRequests] each part is one
// item, because each is a request of its own.
func (d *Device) SumReadParts(items []adscodec.ReadRequest) ([]int, error) {
	return d.parts("sum read", len(items), func(i int) (uint64, uint64) { return 12, 4 + uint64(items[i].Length) })
}

// SumWriteParts is [Device.SumReadParts] for [Device.SumWriteAll] and [Device.SumWrite].
func (d *Device) SumWriteParts(items []adscodec.WriteRequest) ([]int, error) {
	return d.parts("sum write", len(items), func(i int) (uint64, uint64) { return 12 + uint64(len(items[i].Data)), 4 })
}

// parts returns how many of n items each command has within [Limits], in their order. size
// gives the bytes of an item in the request and in the answer.
func (d *Device) parts(op string, n int, size func(i int) (request, answer uint64)) ([]int, error) {
	limit := d.c.cfg.limits
	frame := uint64(limit.frame())
	var parts []int
	var request, answer uint64
	for i := range n {
		q, a := size(i)
		// 16 and 8 bytes go in front of the items and of their answers.
		if 16+q > frame || 8+a > frame {
			return nil, fmt.Errorf("%s %s: %w: %w: item %d takes %d bytes to send and %d to receive, a frame has %d", op, d.addr, ErrNotSent, ErrLimit, i, 16+q, 8+a, frame)
		}
		request, answer = request+q, answer+a
		if len(parts) == 0 || d.c.cfg.single || parts[len(parts)-1] == limit.SumItems || 16+request > frame || 8+answer > frame {
			parts = append(parts, 0)
			request, answer = q, a
		}
		parts[len(parts)-1]++
	}
	return parts, nil
}

// SumReadEx is [Device.SumRead] with a command whose answer has a length for
// each item (0xF083): Data has that length. An item can ask for more than
// there is.
//
// What the length says depends on the device: Beckhoff describes an answer in
// which each item has the bytes that were asked for, and one with only the bytes
// that were read, and the client reads both (docs/STANDARDS.md). A device of the
// first kind can give the length asked for, with zeros behind the value, and
// the server of this module does. [Device.SumReadEx2] tells how many bytes there
// were. Not every device with sum commands has this one. The client does not
// fall back to another.
func (d *Device) SumReadEx(ctx context.Context, items []adscodec.ReadRequest) ([]adscodec.SumResult, error) {
	return d.sumReadEx(ctx, "sum read with lengths", adscodec.GroupSumReadEx, items, adscodec.ParseSumReadExAnswer)
}

// SumReadEx2 is [Device.SumReadEx] with the command 0xF084, whose answer has only
// the bytes that were read. That is less to send when items ask for much more
// than there is.
func (d *Device) SumReadEx2(ctx context.Context, items []adscodec.ReadRequest) ([]adscodec.SumResult, error) {
	return d.sumReadEx(ctx, "sum read of what is there", adscodec.GroupSumReadEx2, items, adscodec.ParseSumReadEx2Answer)
}

func (d *Device) sumReadEx(ctx context.Context, op string, group uint32, items []adscodec.ReadRequest, parse func([]byte, []adscodec.ReadRequest) ([]adscodec.SumResult, error)) ([]adscodec.SumResult, error) {
	if d.c.cfg.single {
		return d.readEach(ctx, op, items)
	}
	return d.sum(ctx, op, group, len(items), 12*uint64(len(items)), func(b []byte) ([]byte, error) {
		return adscodec.AppendSumReadRequest(b, items), nil
	}, adscodec.SumReadExAnswerLen(items), func(b []byte) ([]adscodec.SumResult, error) { return parse(b, items) })
}

func (d *Device) readEach(ctx context.Context, op string, items []adscodec.ReadRequest) ([]adscodec.SumResult, error) {
	return d.eachRead(ctx, op, len(items), func(ctx context.Context, i int) ([]byte, error) {
		return d.Read(ctx, items[i].Group, items[i].Offset, int(items[i].Length))
	})
}

// SumWrite writes to several index groups and offsets with one command
// (0xF081). The results are in the order of the items, without Data.
//
// It is not atomic: the device writes what it can, and an item that fails does
// not undo the others. An error with [ErrOutcomeUnknown] is for every item.
//
// The index group and offset of a symbol can belong to another one after the
// PLC program changed. [Device.SumWriteHandles] writes symbols by handle.
func (d *Device) SumWrite(ctx context.Context, items []adscodec.WriteRequest) ([]adscodec.SumResult, error) {
	if d.c.cfg.single {
		send := func(ctx context.Context, i int) ([]byte, error) {
			return nil, d.Write(ctx, items[i].Group, items[i].Offset, items[i].Data)
		}
		if slices.ContainsFunc(items, func(r adscodec.WriteRequest) bool { return r.Group != adscodec.GroupReleaseHandle }) {
			send = untilChanged(send)
		}
		return d.eachChange(ctx, "sum write", len(items), send)
	}
	size := 12 * uint64(len(items))
	for _, r := range items {
		size += uint64(len(r.Data))
	}
	results, err := d.sum(ctx, "sum write", adscodec.GroupSumWrite, len(items), size, func(b []byte) ([]byte, error) {
		return adscodec.AppendSumWriteRequest(b, items)
	}, 4*uint64(len(items)), func(b []byte) ([]adscodec.SumResult, error) {
		return adscodec.ParseSumWriteAnswer(b, len(items))
	})
	return results, noAnswer(err)
}

// SumWriteAll is [Device.SumWrite] for any number of items: it sends as many commands as
// [Limits] ask for, one after the other and none of them twice. **Some items can be written
// when others are not**, and the device can run with the first ones before the last are
// there. Use it only for values that do not depend on each other.
//
// An item that the device refuses does not stop the others: its code is in the results. A
// command that fails as a whole does. The error is then an [*ItemsError] with an entry for
// each item: nil for what is written, the code for what was refused, the error of the
// command for all of its items, and [ErrSkipped] for those that were not sent. The results
// are those of the commands before. It also stops after a command in which an item was refused
// because the PLC program changed ([adscodec.CodeSymbolVersionInvalid]).
//
// When nothing was sent, or there was only one command, the error is that of
// [Device.SumWrite]. An item too long for any command gives [ErrLimit] before the first one
// is sent.
func (d *Device) SumWriteAll(ctx context.Context, items []adscodec.WriteRequest) ([]adscodec.SumResult, error) {
	const op = "sum write"
	parts, err := d.SumWriteParts(items)
	if err != nil {
		return nil, err
	}
	results := make([]adscodec.SumResult, 0, len(items))
	for k, n := range parts {
		at := len(results)
		part, err := d.SumWrite(ctx, items[at:at+n])
		if err == nil {
			results = append(results, part...)
			changed := slices.ContainsFunc(part, func(r adscodec.SumResult) bool { return r.Code == adscodec.CodeSymbolVersionInvalid })
			if !changed || k == len(parts)-1 {
				continue
			}
			at, n, part = at+n, 0, nil
			err = fmt.Errorf("%s %s: %w: an item before it was refused: %s", op, d.addr, ErrNotSent, adscodec.CodeSymbolVersionInvalid.Error())
		} else if at == 0 && (len(parts) == 1 || errors.Is(err, ErrNotSent)) {
			return part, err
		}
		errs := make([]error, len(items))
		for i, r := range results {
			errs[i] = r.Err()
		}
		of, some := errors.AsType[*ItemsError](err) // with WithSingleRequests
		for i := at; i < len(items); i++ {
			switch {
			case i < at+n && some:
				errs[i] = of.Errors[i-at]
			case i < at+n && !errors.Is(err, ErrNotSent):
				errs[i] = err
			default:
				errs[i] = &skipped{err}
			}
		}
		return append(results, part...), &ItemsError{errs}
	}
	return results, nil
}

// SumReadWrite carries out several ReadWrite requests with one command
// (0xF082). The results are in the order of the items. Whether an item changes
// the device depends on its index group; see [Device.SumWrite] for what an
// error means then.
//
// It can get symbol handles, but those are not counted against [Limits].Handles
// and the caller has to release them. [Device.SumOpen] does both.
func (d *Device) SumReadWrite(ctx context.Context, items []adscodec.ReadWriteRequest) ([]adscodec.SumResult, error) {
	if d.c.cfg.single {
		return d.eachChange(ctx, "sum read-write", len(items), untilChanged(func(ctx context.Context, i int) ([]byte, error) {
			r := items[i]
			return d.ReadWrite(ctx, r.Group, r.Offset, int(r.ReadLength), r.Data)
		}))
	}
	size := 16 * uint64(len(items))
	for _, r := range items {
		size += uint64(len(r.Data))
	}
	return d.sum(ctx, "sum read-write", adscodec.GroupSumReadWrite, len(items), size, func(b []byte) ([]byte, error) {
		return adscodec.AppendSumReadWriteRequest(b, items)
	}, adscodec.SumReadWriteAnswerLen(items), func(b []byte) ([]adscodec.SumResult, error) {
		return adscodec.ParseSumReadWriteAnswer(b, items)
	})
}

// sum sends a sum command of n items, which take size bytes, and decodes its
// answer of at most length bytes.
func (d *Device) sum(ctx context.Context, op string, group uint32, n int, size uint64, encode func([]byte) ([]byte, error), length uint64, parse func([]byte) ([]adscodec.SumResult, error)) ([]adscodec.SumResult, error) {
	if n == 0 {
		return nil, nil
	}
	b, err := d.sumRequest(ctx, op, group, n, size, encode, length, nil)
	if err != nil {
		return nil, err
	}
	if b, err = d.counted(op, b); err != nil {
		return nil, err
	}
	results, err := parse(b)
	if err != nil {
		return nil, d.invalid(op, err)
	}
	return results, nil
}

// sumRequest sends a sum command that is within the limits. See [call] for confirm.
func (d *Device) sumRequest(ctx context.Context, op string, group uint32, n int, size uint64, encode func([]byte) ([]byte, error), length uint64, confirm func(*call, []byte) error) ([]byte, error) {
	refuse := func(format string, args ...any) ([]byte, error) {
		return nil, fmt.Errorf("%s %s: %w: %w: %s", op, d.addr, ErrNotSent, ErrLimit, fmt.Sprintf(format, args...))
	}
	if limit := d.c.cfg.limits.SumItems; n > limit {
		return refuse("%d items, a sum command has %d", n, limit)
	}
	if limit := uint64(d.c.cfg.limits.frame()); size+16 > limit || length+8 > limit {
		return refuse("%d bytes to send and %d to receive, a frame has %d", size+16, length+8, limit)
	}
	header := adscodec.ReadRequest{Group: group, Offset: uint32(n), Length: uint32(length)}
	b, err := d.c.request(ctx, d.addr, adscodec.CmdReadWrite, payload{16 + int(size), func(b []byte) ([]byte, error) {
		return encode(binary.LittleEndian.AppendUint32(header.Append(b), uint32(size)))
	}}, uint32(length)+4, confirm)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", op, d.addr, err)
	}
	return b, nil
}
