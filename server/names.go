// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/otfabric/go-ads/adscodec"
)

// named is a name from a request: decoded once and put in lower case once, whatever is
// looked up with it.
type named struct{ name, lower string }

// lengths are the characters of the longest names that a table has had. A character stays
// one in lower case, and so a name with more than the longest is not there: that is seen
// from the bytes of the request, before anything is made of them.
type lengths struct{ symbol, supplied, typ, method int }

func longer(most *int, name string) { *most = max(*most, utf8.RuneCountInString(name)) }

// singles returns the characters from 0x80 of a code page with one byte for each.
var singles = func() func(page adscodec.CodePage) *[128]string {
	var mu sync.Mutex
	known := map[adscodec.CodePage]*[128]string{} // two at most: those of a table
	return func(page adscodec.CodePage) *[128]string {
		mu.Lock()
		defer mu.Unlock()
		if known[page] == nil {
			all := new([128]string)
			for i := range all {
				all[i], _ = page.DecodeName([]byte{0x80 | byte(i&0x7F)}) // empty where the page has none
			}
			known[page] = all
		}
		return known[page]
	}
}()

// rawName is a name as a request has it.
type rawName struct {
	page       adscodec.CodePage
	raw        []byte
	characters int
	bytes      int // when it is decoded
}

// wireName cuts a name at its zero byte and measures it. It reports false for bytes that
// are no text in the code page of the table.
func (t *table) wireName(raw []byte) (rawName, bool) {
	raw, _, _ = bytes.Cut(raw, []byte{0})
	w := rawName{t.page, raw, len(raw), len(raw)}
	if t.page == adscodec.CodePageUTF8 {
		if !utf8.Valid(raw) {
			return w, false
		}
		for _, c := range raw { // utf8.RuneCount copies them
			if !utf8.RuneStart(c) {
				w.characters--
			}
		}
		return w, true
	}
	var single *[128]string
	for _, c := range raw {
		if c < utf8.RuneSelf {
			continue
		}
		if single == nil {
			single = singles(t.page)
		}
		n := len(single[c&0x7F])
		if n == 0 {
			return w, false
		}
		w.bytes += n - 1
	}
	return w, true
}

// decode makes the text, in one string of the length that it has.
func (w rawName) decode() string {
	if w.bytes == len(w.raw) {
		return string(w.raw)
	}
	single := singles(w.page)
	var b strings.Builder
	b.Grow(w.bytes)
	for _, c := range w.raw {
		if c < utf8.RuneSelf {
			b.WriteByte(c)
		} else {
			b.WriteString(single[c&0x7F])
		}
	}
	return b.String()
}

// nameOf decodes the name of a symbol or of a part of one, or with ofMethod the address of a
// method. It reports false for one that is longer than any that can be found.
func (t *table) nameOf(raw []byte, ofMethod bool) (named, bool) {
	w, ok := t.wireName(raw)
	most := t.longestNames()
	switch at := bytes.IndexByte(w.raw, '#'); {
	case !ok:
		return named{}, false
	case at < 0:
		ok = w.bytes <= maxMemberName || w.characters <= most.symbol
	case ofMethod:
		instance, _ := t.wireName(w.raw[:at]) // a part of what is text
		ok = (instance.bytes <= maxMemberName || instance.characters <= most.symbol) && w.characters-instance.characters-1 <= most.method
	default:
		return named{}, false // no symbol has it: see reserved
	}
	if !ok {
		return named{}, false
	}
	name := w.decode()
	return named{name, strings.ToLower(name)}, true
}

// typeNameOf decodes the name of a type.
func (t *table) typeNameOf(raw []byte) (string, bool) {
	w, ok := t.wireName(raw)
	if !ok || w.bytes > maxMemberName && w.characters > t.longestNames().typ {
		return "", false
	}
	return w.decode(), true
}

func (t *table) longestNames() lengths {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.longest
}
