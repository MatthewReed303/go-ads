// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"sync/atomic"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/events"
)

// Call is a method call of a client.
type Call struct {
	Symbol, Method string         // of the instance and the method, as they were added
	Inputs         map[string]any // by name, as [adscodec.Types.Decode] gives them
	Request        Request
}

// Result is what a method returns.
type Result struct {
	Return  any            // nil for a method without a return value
	Outputs map[string]any // by name; each is needed
}

// MethodHandler carries out a method call. An error that wraps an
// [adscodec.ReturnCode] is sent to the client, any other becomes
// [adscodec.CodeDeviceError]. No code tells a client that nothing happened.
type MethodHandler func(ctx context.Context, c Call) (Result, error)

// callee is a method of one symbol, or of a part of one. A handle and a handler belong
// together only when the instance is the same: its name, type and bytes. It has no more of
// the instance, as every handle keeps one.
type callee struct {
	name, typ string // of the instance
	dataType  uint32
	at        region
	method    string // as the type lists it
}

// memory is what a handle for it takes of [Limits].Memory: the name, and what is kept
// beside it.
func (c *callee) memory() int64 { return int64(len(c.name)) + 256 }

// keepsMethod takes n bytes for the handle of a method from the shares of the connection and
// its source. A handle keeps the name that the client chose until it is released, so one
// source (see events.Source) has a quarter of [Limits].Memory for them and one connection an
// eighth, at least one handle each. The memory itself is reserved by the caller.
func (c *link) keepsMethod(n int64) bool {
	if n == 0 {
		return true
	}
	return c.keeps(c.h.methods, &c.methods, 8, n)
}

// keeps takes n bytes of what a client can keep as long as it likes, when its connection has
// no more than one of parts of [Limits].Memory then, and its source no more than two. The
// first of each is always taken. sources has what every source has, and own what this
// connection has.
func (c *link) keeps(sources map[netip.Addr]int64, own *int64, parts, n int64) bool {
	from, limit := events.Source(c.remote.Addr()), int64(c.h.cfg.limits.Memory)
	c.h.shareMu.Lock()
	defer c.h.shareMu.Unlock()
	over := func(kept, most int64) bool { return kept > 0 && kept+n > most }
	if over(sources[from], 2*limit/parts) || over(*own, limit/parts) {
		return false
	}
	sources[from] += n
	*own += n
	return true
}

// releases gives back what keeps took.
func (c *link) releases(sources map[netip.Addr]int64, own *int64, n int64) {
	from := events.Source(c.remote.Addr())
	c.h.shareMu.Lock()
	defer c.h.shareMu.Unlock()
	*own -= n
	if sources[from] -= n; sources[from] == 0 {
		delete(sources, from)
	}
}

// releasesMethod gives back what keepsMethod took.
func (c *link) releasesMethod(n int64) {
	if n == 0 {
		return
	}
	c.releases(c.h.methods, &c.methods, n)
}

type methodKey struct{ instance, method string }

func (c callee) same(other callee) bool {
	return c.method == other.method && c.typ == other.typ && c.dataType == other.dataType && c.at == other.at
}

func (c callee) key() methodKey { return methodKey{strings.ToLower(c.name), c.method} }

// method is a method with a handler.
type method struct {
	callee callee
	codec  *adscodec.MethodCodec
	fn     MethodHandler
}

// HandleMethod sets the handler for a method of a symbol. The type of the symbol
// has to list it, see [Server.AddTypes] and [adscodec.DataType]. Without a
// handler, a call is refused with [adscodec.CodeServiceNotSupported]; nil takes
// the handler away. It may be called while the server runs.
//
// It fails for a method that [adscodec.Types.MethodCodec] refuses: add every type
// of its values first. As long as the method has a handler, [Server.AddTypes]
// and [Server.AddSymbol] refuse what would change its address or its values.
//
// Every call counts as a change, also one without inputs and outputs. Before the
// handler runs, the server checks that the inputs have the declared size, and
// that the client asked for the whole result: [adscodec.CodeInvalidSize]
// otherwise. What the handler returns can only be checked after it ran. When that
// does not fit the declaration, the client gets [adscodec.CodeDeviceError] and
// the event has a Reason.
//
// The handler runs as those of [Server.HandleChange] do: outside the locks of
// the server, and in one of [Limits].Handlers. The inputs are converted in there
// too, and what that takes counts against [Limits].Memory until the handler
// returns. It changes symbols with [Server.SetValue]. Two calls can run at the same time.
func (s *Server) HandleMethod(symbol, name string, fn MethodHandler) error {
	t := &s.table
	fail := func(err error) error { return fmt.Errorf("%w %q: %w", ErrSymbol, symbol+"#"+name, err) }
	address, err := adscodec.MethodAddress(symbol, name)
	if err != nil {
		return fail(err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.handleLocked(address, fn, s.cfg.limits); err != nil {
		return fail(err)
	}
	return nil
}

func (t *table) handleLocked(address string, fn MethodHandler, limits Limits) error {
	to, m, err := t.calleeLocked(address)
	if err != nil {
		return err
	}
	if fn == nil {
		delete(t.methods, to.key())
		return nil
	}
	codec, err := t.types.MethodCodec(m)
	if err != nil {
		return err
	}
	if n := limits.FrameData / 2; codec.InputSize() > n || codec.ResultSize() > n {
		return fmt.Errorf("%w: the values are too large for a frame", adscodec.ErrTypeLimit)
	}
	if need := codec.Memory() + 2*int64(codec.InputSize()+codec.ResultSize()); need > int64(limits.Memory) {
		return fmt.Errorf("%w: a call can take %d bytes of memory, the limit is %d", adscodec.ErrTypeLimit, need, limits.Memory)
	}
	if t.methods == nil {
		t.methods = map[methodKey]method{}
	}
	t.methods[to.key()] = method{to, codec, fn}
	return nil
}

// calleeLocked finds a method that a type lists by its address. The caller
// holds the lock.
func (t *table) calleeLocked(address string) (callee, adscodec.Method, error) {
	instance, name, err := adscodec.SplitMethodAddress(address)
	if err != nil {
		return callee{}, adscodec.Method{}, err
	}
	e, ok := t.findLocked(instance)
	if !ok {
		return callee{}, adscodec.Method{}, adscodec.ErrNoMethod
	}
	m, err := t.types.Method(e.Type, name)
	return callee{e.Name, e.Type, e.DataType, e.region(), m.Name}, m, err
}

func (t *table) callee(address string) (*callee, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	c, _, err := t.calleeLocked(address)
	return &c, err == nil
}

func (t *table) handler(c *callee) method {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.methods[c.key()]
}

// methodsHoldLocked checks that every method with a handler is still found by its
// address, and that its values are what they were.
func (t *table) methodsHoldLocked() error {
	for key, m := range t.methods {
		to, described, err := t.calleeLocked(key.instance + "#" + key.method)
		if err == nil && (!to.same(m.callee) || !reflect.DeepEqual(described, m.codec.Method())) {
			err = errors.New("it would be another one")
		}
		if err == nil {
			_, err = t.types.MethodCodec(described)
		}
		if err != nil {
			return fmt.Errorf("the method %s#%s has a handler: %w", key.instance, key.method, err)
		}
	}
	return nil
}

// call converts the inputs, runs the handler, and converts its result. why is for
// the event, when the code does not tell it.
func (m method) call(ctx context.Context, call Call) (code adscodec.ReturnCode, data []byte, why string) {
	var err error
	if call.Inputs, err = m.codec.DecodeInputs(call.Request.Data); err != nil {
		return adscodec.CodeInvalidData, nil, ""
	}
	if ctx.Err() != nil { // the client has its answer already, or is gone
		return adscodec.CodeDeviceTimeout, nil, ""
	}
	out, err := m.fn(ctx, call)
	if err != nil {
		code, data = result(nil, err, 0)
		return code, data, ""
	}
	if data, err = m.codec.EncodeResult(call.Request.Data, out.Return, out.Outputs); err != nil {
		return adscodec.CodeDeviceError, nil, "the handler returned a result that does not fit: " + err.Error()
	}
	return adscodec.CodeOK, data, ""
}

// fits reports whether data has the inputs, and nothing else. The .NET client sends zeros
// behind them when an input is the length of a pointer (observed, see docs/STANDARDS.md): it
// reserves the size of a pointer for each byte.
func fits(codec *adscodec.MethodCodec, data []byte, in int) bool {
	return len(data) == in || codec.Counted() && len(bytes.Trim(data[in:], "\x00")) == 0
}

// call carries out a call of the method of a handle. It returns true when a
// handler took over the body.
func (c *conn) call(h ams.Header, r adscodec.ReadWriteRequest, to *callee) bool {
	var reason atomic.Value // why the result was not sent
	event := func(code adscodec.ReturnCode, why string) {
		if text, ok := reason.Load().(string); ok && why == "" {
			why = text
		}
		c.changeEvent(h, r.Group, r.Offset, code, why)
	}
	refuse := func(code adscodec.ReturnCode) bool {
		event(code, "")
		c.answer(h, code, nil)
		return false
	}
	m := c.s.table.handler(to)
	if m.fn == nil { // the name still stands for the same instance: see [Server.AddSymbol]
		return refuse(adscodec.CodeServiceNotSupported)
	}
	in, out, err := m.codec.Sizes(r.Data)
	if most := min(c.h.cfg.limits.FrameData/2, c.frame-8); err != nil || !fits(m.codec, r.Data, in) || int64(r.ReadLength) < int64(out) || in > most || out > most {
		return refuse(adscodec.CodeInvalidSize)
	}
	r.Data = r.Data[:in]
	// The request itself has its memory already.
	memory := m.codec.Memory() + 2*int64(in-m.codec.InputSize()+out-m.codec.ResultSize())
	more, ok := c.h.held(memory)
	if !ok {
		return refuse(adscodec.CodeNoMemory)
	}
	defer more.free()
	call := Call{Symbol: to.name, Method: to.method, Request: c.requestOf(h, r.Group, r.Offset, r.ReadLength, r.Data)}
	held := int64(h.Length) + memory
	taken := c.run(h, call.Request.ReadLength, &held, event, func(ctx context.Context) (adscodec.ReturnCode, []byte) {
		code, data, why := m.call(ctx, call)
		if why != "" {
			reason.Store(why)
		}
		return code, data
	})
	if taken {
		more.pass() // the handler gives it back
	}
	return taken
}
