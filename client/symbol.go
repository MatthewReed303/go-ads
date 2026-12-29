// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/otfabric/go-ads/adscodec"
)

// Bounds of one entry: of a symbol, with three texts and more, and of a type, with
// all its members and methods.
const (
	maxSymbolEntry = 4096
	maxTypeEntry   = 1 << 16
)

// Symbols reads the symbol table of the device. It can be large: the answer
// has to fit one frame, see [Limits].
func (d *Device) Symbols(ctx context.Context) ([]adscodec.Symbol, error) {
	info, err := d.symbolsInfo(ctx)
	if err != nil {
		return nil, err
	}
	if int64(info.Symbols) > int64(d.c.cfg.limits.Symbols) || int64(info.SymbolBytes) > int64(d.c.cfg.limits.FrameData) {
		return nil, d.over(fmt.Errorf("read symbols %s: %w: the device has %d symbols in %d bytes", d.addr, ErrLimit, info.Symbols, info.SymbolBytes))
	}
	if info.Symbols == 0 {
		return nil, nil
	}
	b, err := d.Read(ctx, adscodec.GroupSymbolUpload, 0, int(info.SymbolBytes))
	if err != nil {
		return nil, err
	}
	symbols, err := info.CodePage.ParseSymbols(b, info.Symbols)
	if err != nil {
		return nil, d.invalid("read symbols", err)
	}
	return symbols, nil
}

// uploadInfo reads the numbers and sizes of the symbols and types.
func (d *Device) uploadInfo(ctx context.Context) (adscodec.UploadInfo, error) {
	b, err := d.Read(ctx, adscodec.GroupUploadInfo2, 0, adscodec.UploadInfoLen)
	if err != nil {
		return adscodec.UploadInfo{}, err
	}
	info, err := adscodec.ParseUploadInfo(b)
	if err != nil {
		return info, d.invalid("read upload information", err)
	}
	return info, nil
}

// room is n, or what fits a frame when that is less: how much to ask for when the length of
// the answer is not known. A device with a longer answer returns an error.
func (d *Device) room(n int) int { return min(n, d.c.cfg.limits.FrameData-8) }

// symbolsInfo is uploadInfo for the symbols only, which older devices give as an answer to
// 0xF00C.
func (d *Device) symbolsInfo(ctx context.Context) (adscodec.UploadInfo, error) {
	info, err := d.uploadInfo(ctx)
	if !noService(err) {
		return info, err
	}
	b, second := d.Read(ctx, adscodec.GroupUploadInfo, 0, 8)
	if second != nil {
		if _, ok := errors.AsType[adscodec.ReturnCode](second); ok {
			return info, err // it has neither
		}
		return info, second
	}
	if info, err = adscodec.ParseUploadInfo(b); err != nil {
		return info, d.invalid("read upload information", err)
	}
	return info, nil
}

// noService reports whether err says that the device does not have what was asked for.
func noService(err error) bool {
	return errors.Is(err, adscodec.CodeServiceNotSupported) || errors.Is(err, adscodec.CodeInvalidIndexGroup)
}

// Symbol reads the entry of one symbol. An unknown name gives
// [adscodec.CodeSymbolNotFound].
//
// A device that has no entry for one symbol (0xF009) can still tell where it is (0xF007).
// The Symbol then has the name that was asked for, the index group and offset, and the
// size, and an empty Type.
func (d *Device) Symbol(ctx context.Context, name string) (adscodec.Symbol, error) {
	request, err := d.nameData(ctx, name)
	if err != nil {
		return adscodec.Symbol{}, err
	}
	b, err := d.ReadWrite(ctx, adscodec.GroupInfoByNameEx, 0, d.room(maxSymbolEntry), request)
	if noService(err) {
		return d.place(ctx, name, request, err)
	}
	if err != nil {
		return adscodec.Symbol{}, fmt.Errorf("symbol %q: %w", name, err)
	}
	return d.parseSymbol(ctx, name, b)
}

// place is Symbol for a device that answered the request for the entry with refused.
func (d *Device) place(ctx context.Context, name string, request []byte, refused error) (adscodec.Symbol, error) {
	b, err := d.ReadWrite(ctx, adscodec.GroupInfoByName, 0, symbolPlace, request)
	if noService(err) {
		err = refused // it has neither
	}
	return d.parsePlace(name, b, err)
}

// symbolPlace is the length of the answer to 0xF007: index group, index offset and size.
const symbolPlace = 12

// parsePlace returns the symbol for the answer to 0xF007, or for its error.
func (d *Device) parsePlace(name string, b []byte, err error) (adscodec.Symbol, error) {
	if err != nil {
		return adscodec.Symbol{}, fmt.Errorf("symbol %q: %w", name, err)
	}
	if len(b) != symbolPlace {
		return adscodec.Symbol{}, d.invalid("read symbol", fmt.Errorf("symbol %q: a place of %d bytes, want %d", name, len(b), symbolPlace))
	}
	le := binary.LittleEndian
	return adscodec.Symbol{Name: name, Group: le.Uint32(b), Offset: le.Uint32(b[4:]), Size: le.Uint32(b[8:])}, nil
}

func (d *Device) parseSymbol(ctx context.Context, name string, b []byte) (adscodec.Symbol, error) {
	s, err := parseText(ctx, d, b, func(page adscodec.CodePage) (adscodec.Symbol, error) {
		s, _, err := page.ParseSymbol(b)
		return s, err
	})
	if err != nil {
		return s, fmt.Errorf("symbol %q: %w", name, err)
	}
	return s, nil
}

// ReadByName reads the value of a symbol with one request (0xF004): at most length
// bytes. The device may send fewer. For repeated access, [Device.Open] costs less.
//
// Nothing tells the type of the bytes, or that the symbol has the size that the
// caller expects. An unknown name gives [adscodec.CodeSymbolNotFound].
func (d *Device) ReadByName(ctx context.Context, name string, length int) ([]byte, error) {
	request, err := d.nameData(ctx, name)
	if err != nil {
		return nil, err
	}
	b, err := d.ReadWrite(ctx, adscodec.GroupValueByName, 0, length, request)
	if err != nil {
		return nil, fmt.Errorf("symbol %q: %w", name, err)
	}
	return b, nil
}

// Type reads the entry of one type (0xF011). That is less than [Device.Types] on a
// slow link, but not enough to convert a value that has other types in it. The
// entry can have 64 KiB, or as much as fits [Limits].FrameData.
//
// Not every device has the command: this index group is not published.
func (d *Device) Type(ctx context.Context, name string) (adscodec.DataType, error) {
	t, _, err := d.typeEntry(ctx, name, false)
	return t, err
}

// typeEntry is Type that also says how many bytes the entry has. With layout it makes
// nothing of what says nothing about the bytes of a value: the comments and the methods.
func (d *Device) typeEntry(ctx context.Context, name string, layout bool) (adscodec.DataType, int, error) {
	request, err := d.nameData(ctx, name)
	if err != nil {
		return adscodec.DataType{}, 0, err
	}
	b, err := d.ReadWrite(ctx, adscodec.GroupTypeByName, 0, d.room(maxTypeEntry), request)
	if err != nil {
		return adscodec.DataType{}, 0, fmt.Errorf("type %q: %w", name, err)
	}
	t, err := parseText(ctx, d, b, func(page adscodec.CodePage) (adscodec.DataType, error) {
		if layout {
			t, _, err := page.ParseDataTypeLayout(b)
			return t, err
		}
		t, _, err := page.ParseDataType(b)
		return t, err
	})
	if err != nil {
		return t, 0, fmt.Errorf("type %q: %w", name, err)
	}
	return t, len(b), nil
}

// nameData encodes the name of a symbol or a type with its terminator.
func (d *Device) nameData(ctx context.Context, name string) ([]byte, error) {
	if name == "" {
		return nil, fmt.Errorf("%w: empty name", ErrNotSent)
	}
	page := adscodec.CodePageASCII
	if !ascii([]byte(name)) {
		var err error
		if page, err = d.names(ctx); err != nil {
			return nil, fmt.Errorf("symbol %q: %w: %w", name, ErrNotSent, err)
		}
	}
	b, err := page.EncodeName(name)
	if err != nil {
		return nil, fmt.Errorf("%w: name: %w", ErrNotSent, err)
	}
	return b, nil
}

// Handle is a symbol opened for repeated access to its bytes. It does not convert
// values and does not check whether the PLC program changed: [Variable] does. The device keeps it until
// Close or, on most devices, the end of the connection. It belongs to the
// connection of its client and cannot be used on another.
//
// After an online change of a PLC program, the device can refuse a handle with
// [adscodec.CodeSymbolVersionInvalid]: close it and open the symbol again.
type Handle struct {
	d      *Device
	symbol adscodec.Symbol
	handle uint32
	of     generation

	mu     sync.Mutex
	closed bool
	active int           // operations that use the handle now
	idle   chan struct{} // closed when active is 0 after Close; nil when Close need not wait
}

// Open gets a handle for a symbol, and then reads its entry, so that the entry
// is never older than the handle. When the entry cannot be read, it releases the
// handle. An error with [ErrNoHandle] is from the request for the handle.
func (d *Device) Open(ctx context.Context, name string) (*Handle, error) {
	ctx, _ = d.hold(ctx)
	h, err := d.getHandle(ctx, name)
	if err != nil {
		return nil, err
	}
	if h.symbol, err = d.Symbol(ctx, name); err != nil {
		h.release(ctx)
		return nil, err
	}
	return h, nil
}

// OpenHandle is [Device.Open] with one request: the entry of the symbol then has only
// its name, its size and its type. A device that answers with the handle alone gives
// [ErrInvalidAnswer], and the handle is released: use Open there.
func (d *Device) OpenHandle(ctx context.Context, name string) (*Handle, error) {
	ctx, _ = d.hold(ctx)
	h, b, err := d.askHandle(ctx, name, d.room(maxSymbolEntry))
	if err != nil {
		return nil, err
	}
	info, err := parseText(ctx, d, b, func(p adscodec.CodePage) (adscodec.HandleInfo, error) { return p.ParseHandleInfo(b) })
	if err != nil {
		h.release(ctx)
		return nil, err
	}
	h.symbol.Size, h.symbol.Type = info.Size, info.Type
	return h, nil
}

// getHandle returns a handle without the entry of its symbol.
func (d *Device) getHandle(ctx context.Context, name string) (*Handle, error) {
	h, _, err := d.askHandle(ctx, name, 4)
	return h, err
}

// askHandle also returns the answer, which has at least the handle.
func (d *Device) askHandle(ctx context.Context, name string, length int) (*Handle, []byte, error) {
	ctx, of := d.hold(ctx)
	request, err := d.nameData(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	if !d.c.takeHandles(1) {
		return nil, nil, fmt.Errorf("symbol %q: %w: %w: open handles", name, ErrNotSent, ErrLimit)
	}
	b, err := d.ReadWrite(ctx, adscodec.GroupHandleByName, 0, length, request)
	if err != nil {
		d.c.releaseHandles(1)
		return nil, nil, fmt.Errorf("symbol %q: %w", name, noHandle(err))
	}
	number, err := adscodec.ParseHandle(b[:min(4, len(b))])
	if err != nil {
		d.c.releaseHandles(1)
		return nil, nil, d.invalid("open symbol", err)
	}
	return &Handle{d: d, of: of, handle: number, symbol: adscodec.Symbol{Name: name}}, b, nil
}

// noHandle adds ErrNoHandle to an error that the device answered with. With an outcome
// that is unknown, the code is that of another item of the same call.
func noHandle(err error) error {
	err = noAnswer(err)
	if _, ok := errors.AsType[adscodec.ReturnCode](err); ok && !errors.Is(err, ErrOutcomeUnknown) {
		return fmt.Errorf("%w: %w", ErrNoHandle, err)
	}
	return err
}

func (c *Client) takeHandles(n int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n > c.cfg.limits.Handles-c.handles {
		return false
	}
	c.handles += n
	return true
}

func (c *Client) releaseHandles(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handles -= n
}

// Symbol returns the entry of the symbol, as it was when it was opened.
func (h *Handle) Symbol() adscodec.Symbol {
	s := h.symbol
	s.Attributes = slices.Clone(s.Attributes)
	return s
}

// use starts an operation with the handle. Close releases the handle after
// done: the device may give a released number to another symbol.
func (h *Handle) use() (done func(), err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, fmt.Errorf("symbol %q: %w: %w", h.symbol.Name, ErrNotSent, ErrHandleClosed)
	}
	if err := h.of.over(); err != nil {
		return nil, fmt.Errorf("symbol %q: %w", h.symbol.Name, err)
	}
	h.active++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.active--; h.active == 0 && h.idle != nil {
			close(h.idle)
		}
	}, nil
}

// Read reads the bytes of the symbol.
func (h *Handle) Read(ctx context.Context) ([]byte, error) {
	done, err := h.use()
	if err != nil {
		return nil, err
	}
	defer done()
	return h.d.Read(h.of.in(ctx), adscodec.GroupValueByHandle, h.handle, int(h.symbol.Size))
}

// Write writes the bytes of the symbol.
func (h *Handle) Write(ctx context.Context, data []byte) error {
	done, err := h.use()
	if err != nil {
		return err
	}
	defer done()
	return h.d.Write(h.of.in(ctx), adscodec.GroupValueByHandle, h.handle, data)
}

// Subscribe subscribes to the symbol; see [Device.Subscribe]. Group, Offset
// and Length of the request are set by the handle. The subscription ends on
// its own, not with Close of the handle.
func (h *Handle) Subscribe(ctx context.Context, r SubscribeRequest, handler func(Sample)) (*Subscription, error) {
	done, err := h.use()
	if err != nil {
		return nil, err
	}
	defer done()
	r.Group, r.Offset, r.Length = adscodec.GroupValueByHandle, h.handle, int(h.symbol.Size)
	return h.d.Subscribe(h.of.in(ctx), r, handler)
}

// Close releases the handle on the device. The handle cannot be used after
// that, whatever the result. Operations that already use it go on, and Close
// waits for them first: when ctx ends before they do, Close fails with
// [ErrNotSent] and the device keeps the handle.
//
// Close is safe to call more than once and from multiple goroutines; only the
// first call sends something. After a restart of the device it sends nothing.
func (h *Handle) Close(ctx context.Context) error {
	first, idle := h.end()
	if !first {
		return nil
	}
	defer h.d.c.releaseHandles(1)
	if h.of.over() != nil {
		return nil
	}
	if idle != nil {
		if err := wait(ctx, idle); err != nil {
			return fmt.Errorf("close symbol %q: %w: %w", h.symbol.Name, ErrNotSent, err)
		}
	}
	err := h.d.Write(h.of.in(ctx), adscodec.GroupReleaseHandle, 0, adscodec.AppendHandle(nil, h.handle))
	if errors.Is(err, ErrRestarted) {
		return nil // the device has it no more
	}
	return err
}

// end makes sure that no operation starts with the handle any more. first is
// false when that was already so. idle is closed when the operations that use
// the handle have ended; it is nil when there are none.
func (h *Handle) end() (first bool, idle <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false, nil
	}
	h.closed = true
	if h.active > 0 {
		h.idle = make(chan struct{})
		return true, h.idle
	}
	return true, nil
}

// forget closes the handle without a word to the device, which has it no more. A
// device that numbers its handles anew could have given the number to another one.
func (h *Handle) forget() {
	if first, _ := h.end(); first {
		h.d.c.releaseHandles(1)
	}
}

// release closes the handle even when ctx ended. Its error does not change the
// result of the operation before it; the device is left with one handle more.
func (h *Handle) release(ctx context.Context) {
	if err := h.Close(context.WithoutCancel(ctx)); err != nil {
		h.d.c.logRelease(err)
	}
}
