// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"unicode/utf8"

	"github.com/otfabric/go-ads/adscodec"
)

// programState is what a client has seen of the PLC program of one device. All type
// tables of the device share it, so that a change found with one of them counts for
// every table that was read before.
type programState struct {
	mu    sync.Mutex
	state uint64 // one more with each change that was seen
	news  uint64 // one more with each record below
	last  Revision
	known bool // last is from this state

	// text is how the device writes text, asked for in the state textState - 1 while
	// last was known. Without a revision, nothing would notice that it is old.
	text      encodings
	textState uint64
}

func (d *Device) program() *programState {
	p, ok := d.c.programs.Load(d.addr)
	if !ok {
		p, _ = d.c.programs.LoadOrStore(d.addr, new(programState))
	}
	return p.(*programState)
}

func (p *programState) now() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state
}

// changed records that something from this state is of no use any more. It does
// nothing when a later state is known.
func (p *programState) changed(state uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == state {
		p.state, p.news, p.known = p.state+1, p.news+1, false
	}
}

// begin is called before a revision is asked for. saw wants what it returns.
func (p *programState) begin() (state, news uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state, p.news
}

// saw records a revision and returns the state that it is from. When it differs
// from one that was recorded since begin, nothing tells which of them is the later
// one: ok is false, and the caller has to ask again. With force it is a change.
func (p *programState) saw(news uint64, r Revision, force bool) (state uint64, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.known && p.last == r:
		return p.state, true
	case p.news != news && !force:
		return 0, false
	case p.known:
		p.state++
	}
	p.last, p.known, p.news = r, true, p.news+1
	return p.state, true
}

// observe reads the revision and records it.
func (d *Device) observe(ctx context.Context) (Revision, uint64, error) {
	ctx, _ = d.hold(ctx)
	p := d.program()
	for try := 1; ; try++ {
		state, news := p.begin()
		r, err := d.revision(ctx)
		if err != nil {
			if err := stale(err); errors.Is(err, ErrStaleTypes) {
				p.changed(state)
			}
			return Revision{}, 0, err
		}
		if state, ok := p.saw(news, r, try == 3); ok {
			return r, state, nil
		}
	}
}

// stringEncoding is that of a STRING without an attribute.
type stringEncoding uint8

const (
	stringsLatin1 stringEncoding = iota
	stringsUTF8
	stringsUnknown // the device does not let anyone ask
)

// encodings are how a device writes text.
type encodings struct {
	strings stringEncoding
	names   adscodec.CodePage
}

// names returns the code page of names.
func (d *Device) names(ctx context.Context) (adscodec.CodePage, error) {
	e, err := d.encodings(ctx)
	if err != nil {
		return 0, fmt.Errorf("the code page of names: %w", err)
	}
	return e.names, nil
}

// parseText parses an entry with names. Only when one is not ASCII, it asks for the
// code page.
func parseText[T any](ctx context.Context, d *Device, b []byte, parse func(adscodec.CodePage) (T, error)) (T, error) {
	v, err := parse(adscodec.CodePageASCII)
	if err == nil {
		return v, nil
	}
	if !ascii(b) {
		page, unknown := d.names(ctx)
		if unknown != nil {
			return v, unknown
		}
		if v, err = parse(page); err == nil {
			return v, nil
		}
	}
	return v, d.invalid("read an entry", err)
}

func ascii(b []byte) bool {
	return !slices.ContainsFunc(b, func(c byte) bool { return c >= utf8.RuneSelf })
}

// encodings asks once for each state of the program with a known revision, and
// otherwise each time.
func (d *Device) encodings(ctx context.Context) (encodings, error) {
	p := d.program()
	text, state, seen, cached := p.encodings()
	if cached {
		return text, nil
	}
	text, err := d.askEncodings(ctx)
	if err != nil {
		return encodings{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if seen && p.state == state {
		p.text, p.textState = text, state+1
	}
	return text, nil
}

// encodings returns what is known of the texts of a program, and for which state.
func (p *programState) encodings() (text encodings, state uint64, seen, cached bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.text, p.state, p.known, p.textState == p.state+1
}

func (d *Device) askEncodings(ctx context.Context) (encodings, error) {
	info, err := d.uploadInfo(ctx)
	switch {
	case errors.Is(err, adscodec.CodeServiceNotSupported) || errors.Is(err, adscodec.CodeInvalidIndexGroup):
		return encodings{}, nil // it is older than what it would say
	case errors.Is(err, adscodec.CodeInvalidAccess):
		return encodings{stringsUnknown, adscodec.CodePageUnknown}, nil
	}
	return encodings{encodingIn(info), info.CodePage}, err
}

func encodingIn(info adscodec.UploadInfo) stringEncoding {
	if info.Flags&adscodec.UploadFlagUTF8Strings != 0 {
		return stringsUTF8
	}
	return stringsLatin1
}

// table gives a type table the encoding.
func (e stringEncoding) table(t *adscodec.Types) *adscodec.Types {
	switch e {
	case stringsUTF8:
		return t.WithUTF8Strings()
	case stringsUnknown:
		return t.WithUnknownStrings()
	}
	return t
}
