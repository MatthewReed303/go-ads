// SPDX-License-Identifier: MIT

package server

import (
	"fmt"
	"slices"
	"strings"

	"github.com/otfabric/go-ads/adscodec"
)

// stream is the value of a VARIANT, in the form that clients read and write under the name
// of the symbol with a "$". The mutex of the table guards the value.
type stream struct {
	value    []byte
	writable bool
}

// SetVariant sets the value of a symbol that is a VARIANT, writable or not. A symbol is one
// when its type is [adscodec.VariantType], which [Server.AddTypes] has to have. It is empty
// at first. A client reads and writes the value under a name of its own. The bytes of the
// symbol itself would be an address on a PLC: a client cannot write them, and they do not
// change with the value.
func (s *Server) SetVariant(name string, value adscodec.Variant) error {
	t := &s.table
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.streams[strings.ToLower(name)]
	if !ok {
		return fmt.Errorf("%w %q: no VARIANT with that name", ErrSymbol, name)
	}
	b, err := t.types.EncodeVariant(value)
	if err == nil && len(b) > t.frame/2 {
		err = fmt.Errorf("%d bytes are too large for a frame", len(b))
	}
	if err != nil {
		return fmt.Errorf("%w %q: %w", ErrSymbol, name, err)
	}
	v.value = b
	return nil
}

// Variant returns the value of a symbol that is a VARIANT. A client can have written bytes
// that are no value of their type, or more than [adscodec.TypeLimits] allows: then it fails.
func (s *Server) Variant(name string) (adscodec.Variant, error) {
	t := &s.table
	t.mu.RLock()
	defer t.mu.RUnlock()
	v, ok := t.streams[strings.ToLower(name)]
	if !ok {
		return adscodec.Variant{}, fmt.Errorf("%w %q: no VARIANT with that name", ErrSymbol, name)
	}
	return t.types.DecodeVariant(v.value)
}

// stream finds the value of a VARIANT by its name on the wire.
func (t *table) stream(name string) (*stream, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	symbol, ok := strings.CutSuffix(strings.ToLower(name), adscodec.VariantName(""))
	v := t.streams[symbol]
	return v, ok && v != nil
}

func (t *table) readStream(v *stream, length uint32) outcome {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return bytesOutcome(v.value[:min(uint64(len(v.value)), uint64(length))]) // replaced, and never changed
}

// writeStream takes what a client sent, when it has the size of a type that there is. It
// does not convert the value, which can take many times the memory.
func (t *table) writeStream(v *stream, data []byte) adscodec.ReturnCode {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !v.writable {
		return adscodec.CodeInvalidAccess
	}
	if len(data) > t.frame/2 {
		return adscodec.CodeInvalidSize
	}
	if err := t.types.CheckVariant(data); err != nil {
		return adscodec.CodeInvalidData
	}
	v.value = slices.Clone(data)
	return adscodec.CodeOK
}
