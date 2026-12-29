// SPDX-License-Identifier: MIT

package snapshot

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/otfabric/go-ads/adscodec"
)

// indenter makes the text of a file, as json.MarshalIndent writes it with one space, of
// JSON that comes in parts. It has at most so many bytes: after more there is an error,
// and nothing is added.
type indenter struct {
	out   []byte
	most  int
	err   error
	depth int
	empty bool // nothing is in the last structure or list yet
}

func (o *indenter) add(p ...byte) {
	if len(p) > o.most-len(o.out) {
		o.over()
	}
	if o.err != nil {
		return
	}
	o.out = append(o.out, p...)
}

func (o *indenter) over() {
	if o.err == nil {
		o.err = fmt.Errorf("%w: a file of more than %d bytes", ErrLimit, o.most)
	}
}

func (o *indenter) line() {
	const spaces = "                                                                "
	o.add('\n')
	for n := o.depth; n > 0; n -= len(spaces) {
		o.add([]byte(spaces[:min(n, len(spaces))])...)
	}
}

func (o *indenter) begin(c byte) {
	o.add(c)
	o.depth++
	o.empty = true
}

func (o *indenter) end(c byte) {
	o.depth--
	if !o.empty {
		o.line()
	}
	o.add(c)
	o.empty = false
}

// next is before every member of a structure and every element of a list.
func (o *indenter) next() {
	if !o.empty {
		o.add(',')
	}
	o.line()
	o.empty = false
}

func (o *indenter) name(name string) {
	o.next()
	o.add(appendText(nil, name)...)
	o.add(':', ' ')
}

// compact adds JSON without white space.
func (o *indenter) compact(b []byte) {
	for i := 0; i < len(b) && o.err == nil; {
		switch c := b[i]; c {
		case '{', '[':
			o.begin(c)
			if i+1 < len(b) && b[i+1] != c+2 { // the end of either is two after its begin
				o.line()
				o.empty = false
			}
		case '}', ']':
			o.end(c)
		case ',':
			o.add(c)
			o.line()
		case ':':
			o.add(c, ' ')
		default: // a text, a number or a word
			n := bytes.IndexAny(b[i:], ",:]}")
			if c == '"' {
				n = 1
				for b[i+n] != '"' {
					if b[i+n] == '\\' {
						n++
					}
					n++
				}
				n++
			}
			if n < 0 {
				n = len(b) - i
			}
			o.add(b[i : i+n]...)
			i += n
			continue
		}
		i++
	}
}

// json adds a value of a few bytes: it is made apart.
func (o *indenter) json(v any) {
	b, err := json.Marshal(v)
	if err != nil && o.err == nil {
		o.err = fmt.Errorf("%w: %w", ErrFile, err)
	}
	o.compact(b)
}

// object adds a structure without the members at its end that have nothing in them, and
// has the rest added after it.
func (o *indenter) object(v any, rest func()) {
	b, err := json.Marshal(v)
	if err != nil {
		o.err = fmt.Errorf("%w: %w", ErrFile, err)
		return
	}
	for _, none := range []string{`}`, `,"content":null`, `,"variables":null`, `,"types":null`} {
		b = bytes.TrimSuffix(b, []byte(none))
	}
	o.compact(b)
	rest()
	o.end('}')
}

// array adds a list, or null for none.
func array[T any](o *indenter, of []T, each func(T)) {
	if len(of) == 0 {
		o.add([]byte("null")...)
		return
	}
	o.begin('[')
	for _, v := range of {
		if o.err != nil {
			return
		}
		o.next()
		each(v)
	}
	o.end(']')
}

// hex adds bytes as text, and makes no text of them apart.
func (o *indenter) hex(b []byte) {
	const digits = "0123456789abcdef"
	o.add('"')
	if len(b) > (o.most-len(o.out))/2 {
		o.over()
		return
	}
	o.out = slices.Grow(o.out, 2*len(b)+1)
	for _, c := range b {
		o.out = append(o.out, digits[c>>4], digits[c&15])
	}
	o.add('"')
}

// valueWriter adds the parts of a value as they come, as matcher compares them.
type valueWriter struct {
	to      *indenter
	member  bool // the name of a member is before the next part
	noForm  bool // JSON has none for a part
	inside  int
	scratch []byte
}

var _ adscodec.ValueWalker = (*valueWriter)(nil)

func (w *valueWriter) next() {
	if w.inside > 0 && !w.member {
		w.to.next()
	}
	w.member = false
}

func (w *valueWriter) begin(c byte) {
	w.next()
	w.to.begin(c)
	w.inside++
}

func (w *valueWriter) end(c byte) {
	w.to.end(c)
	w.inside--
}

func (w *valueWriter) BeginStruct() { w.begin('{') }
func (w *valueWriter) EndStruct()   { w.end('}') }
func (w *valueWriter) BeginArray()  { w.begin('[') }
func (w *valueWriter) EndArray()    { w.end(']') }

func (w *valueWriter) Member(name string) {
	w.to.name(name)
	w.member = true
}

// Stopped ends the walk when the file has too many bytes, or no text for the value.
func (w *valueWriter) Stopped() bool { return w.noForm || w.to.err != nil }

func (w *valueWriter) Value(v any) {
	w.next()
	if b, ok := v.([]byte); ok {
		w.to.begin('{')
		w.to.name("hex")
		w.to.hex(b)
		w.to.end('}')
		return
	}
	var ok bool
	w.scratch, ok = appendScalar(w.scratch[:0], v)
	w.noForm = !ok
	w.to.add(w.scratch...)
}
