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

	// text is how the device writes text, asked for in the state textState - 1.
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
)

// encodings are how a device writes text.
type encodings struct {
	strings stringEncoding
	names   adscodec.CodePage
}

// strings returns how the device stores a STRING.
func (d *Device) strings(ctx context.Context) (stringEncoding, error) {
	if d.c.cfg.utf8 {
		return stringsUTF8, nil
	}
	e, err := d.encodings(ctx)
	return e.strings, err
}

// names returns the code page for names of which text is one, or has some. For ASCII
// it does not matter, and nothing is asked.
func (d *Device) names(ctx context.Context, text []byte) (adscodec.CodePage, error) {
	if !slices.ContainsFunc(text, func(b byte) bool { return b >= utf8.RuneSelf }) {
		return 0, nil
	}
	e, err := d.encodings(ctx)
	if err != nil {
		return 0, fmt.Errorf("the code page of names: %w", err)
	}
	return e.names, nil
}

// encodings asks once for each state of the program.
func (d *Device) encodings(ctx context.Context) (encodings, error) {
	p := d.program()
	p.mu.Lock()
	text, state := p.text, p.state
	known := p.textState == state+1
	p.mu.Unlock()
	if known {
		return text, nil
	}
	text, err := d.askEncodings(ctx)
	if err != nil {
		return encodings{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == state {
		p.text, p.textState = text, state+1
	}
	return text, nil
}

func (d *Device) askEncodings(ctx context.Context) (encodings, error) {
	info, err := d.uploadInfo(ctx)
	if errors.Is(err, adscodec.CodeServiceNotSupported) || errors.Is(err, adscodec.CodeInvalidIndexGroup) || errors.Is(err, adscodec.CodeInvalidAccess) {
		return encodings{}, nil // it is older than what it would say, or does not let anyone ask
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
	if e == stringsUTF8 {
		return t.WithUTF8Strings()
	}
	return t
}
