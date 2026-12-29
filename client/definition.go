// SPDX-License-Identifier: MIT

package client

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/otfabric/go-ads/adscodec"
)

// definition is what the bytes of a symbol mean: its entry, and every type in it.
// Two that are equal describe the same bytes, whatever the revisions of the
// programs say.
type definition struct {
	symbol adscodec.Symbol // without what does not describe the bytes
	types  map[string]adscodec.DataType
	text   stringEncoding // of the program, when it has a STRING
	asked  bool           // text is known
	gap    string         // what the device does not describe; then nothing can be compared
}

// sameBytes says why a subscription to a symbol cannot go on with another
// definition. What is not known counts as a change.
func (d definition) sameBytes(now definition) error {
	was := d.symbol
	switch {
	case was.Type == now.symbol.Type && was.Size == now.symbol.Size && !reflect.DeepEqual(was, now.symbol):
		return fmt.Errorf("%w: the symbol of type %s has another declaration", ErrStaleTypes, was.Type)
	case !reflect.DeepEqual(was, now.symbol):
		return fmt.Errorf("%w: the symbol was %s with %d bytes, and is %s with %d", ErrStaleTypes, was.Type, was.Size, now.symbol.Type, now.symbol.Size)
	case d.gap != "" || now.gap != "":
		return fmt.Errorf("%w: whether type %s is the same is not known: the device does not describe %s", ErrStaleTypes, was.Type, max(d.gap, now.gap))
	case d.text != now.text:
		return fmt.Errorf("%w: the program has another encoding for STRING", ErrStaleTypes)
	case !reflect.DeepEqual(d.types, now.types):
		return fmt.Errorf("%w: type %s has another definition", ErrStaleTypes, was.Type)
	}
	return nil
}

// definitionMemory is the estimated memory that the types of one symbol may take
// together when they are read one by one, without Limits.TypeMemory.
const definitionMemory = 4 << 20

// definitionEntry is what the place of an entry among the types of a definition takes
// at most, in bytes: the entry and its name in a map that is less than half full after
// it has grown, and the name rounded up.
var definitionEntry = 3*(int(reflect.TypeFor[adscodec.DataType]().Size())+16) + 32

// define reads the definition of a symbol. An elementary type other than STRING needs no
// request.
func (d *Device) define(ctx context.Context, s adscodec.Symbol) (definition, error) {
	s.Comment, s.Group, s.Offset = "", 0, 0
	s.Flags &^= adscodec.SymbolFlagPersistent | adscodec.SymbolFlagReadOnly
	def := definition{symbol: s}
	text := strings.HasPrefix(strings.ToUpper(s.Type), "STRING")
	if elementary(s.Type) && !text {
		return def, nil
	}
	ask := func() error {
		if d.c.cfg.utf8 {
			def.text, def.asked = stringsUTF8, true
		}
		if def.asked {
			return nil
		}
		e, err := d.askEncodings(ctx)
		if err != nil {
			return fmt.Errorf("type %s: %w", s.Type, err)
		}
		def.text, def.asked = e.strings, true
		if e.strings == stringsUnknown {
			def.gap = "how the device encodes a STRING"
		}
		return nil
	}
	if text {
		if err := ask(); err != nil {
			return def, err
		}
		if s.Flags&adscodec.SymbolFlagAttributes != 0 && s.Attributes == nil {
			def.gap = "its attributes, which can say how the text is encoded"
		}
		return def, nil
	}
	before, err := d.Revision(ctx)
	if err != nil {
		return def, fmt.Errorf("type %s: %w", s.Type, err)
	}
	def.types = map[string]adscodec.DataType{}
	// The entries of one symbol have no more bytes together than the type table of the
	// device may have.
	lookup, room := func(ctx context.Context, name string) (adscodec.DataType, int, error) {
		return d.typeEntry(ctx, name, true)
	}, int(d.c.cfg.limits.FrameData)
	// And they take no more memory together than one type table may: an entry can be
	// many times larger here than in its answer.
	memory := cmp.Or(d.c.cfg.limits.TypeMemory, definitionMemory)
	for todo := []adscodec.DataType{{Type: s.Type, DataType: s.DataType, Size: s.Size}}; len(todo) > 0 && def.gap == ""; {
		use := todo[0]
		todo = todo[1:]
		if hasString(use.Type) && elementary(use.Type) {
			if err := ask(); err != nil {
				return def, err
			}
		}
		key := strings.ToUpper(use.Type)
		if _, known := def.types[key]; known || elementary(use.Type) {
			continue
		}
		if len(def.types) >= d.c.cfg.limits.Types {
			return def, fmt.Errorf("type %s: %w: more than %d types", s.Type, ErrLimit, len(def.types))
		}
		e, size, err := lookup(ctx, use.Type)
		if room -= size; room < 0 {
			return def, d.over(fmt.Errorf("type %s: %w: its types have more than %d bytes", s.Type, ErrLimit, d.c.cfg.limits.FrameData))
		}
		if code, ok := errors.AsType[adscodec.ReturnCode](err); ok {
			switch code {
			case adscodec.CodeServiceNotSupported, adscodec.CodeInvalidIndexGroup: // no single types: read them all
				table, err := d.typeTable(ctx)
				if err != nil {
					return def, err
				}
				lookup = func(_ context.Context, name string) (adscodec.DataType, int, error) {
					if e, ok := table.Lookup(name); ok {
						return e, 0, nil // the table had its limit
					}
					return adscodec.DataType{}, 0, adscodec.CodeSymbolNotFound
				}
				todo = append(todo, use)
				continue
			case adscodec.CodeSymbolNotFound:
				if whole := new(adscodec.Types); whole.TypeOf(adscodec.Symbol{Type: use.Type, DataType: use.DataType, Size: elementSize(use)}) != use.Type {
					continue // INT, as TwinCAT 2 names it
				}
				// The data type ID says how a value is stored, not what it means: the
				// names of an enumeration can have changed.
				def.gap = "type " + use.Type
				continue
			}
		}
		if err != nil {
			return def, err
		}
		// Counted as what is kept of it: the entry without what says nothing about the
		// bytes, its name, and its place among the others.
		kept := meaning(e)
		if memory -= definitionEntry + len(key) + kept.Memory(); memory < 0 {
			return def, d.over(fmt.Errorf("type %s: %w: its types take more than %d bytes of memory", s.Type, ErrLimit, cmp.Or(d.c.cfg.limits.TypeMemory, definitionMemory)))
		}
		def.gap = cmp.Or(def.gap, undescribed(e))
		def.types[key] = kept
		todo = append(todo, e)
		todo = append(todo, e.Members...)
	}
	after, err := d.Revision(ctx)
	if err != nil {
		return def, fmt.Errorf("type %s: %w", s.Type, err)
	}
	if before != after {
		return def, fmt.Errorf("type %s: %w: it had %v, and has %v", s.Type, ErrProgramChanged, before, after)
	}
	return def, nil
}

// elementSize returns the size of what the type of an entry names: one element of
// an array, or all of it. It is 0 when the size does not fit the dimensions.
func elementSize(e adscodec.DataType) uint32 {
	size := e.Size
	for _, d := range e.Dimensions {
		if d.Length == 0 || size%d.Length != 0 {
			return 0
		}
		size /= d.Length
	}
	return size
}

// elementary reports whether the name alone says what the bytes are. No type at all
// is the end of a chain, and what a pointer points to is not in the bytes.
func elementary(typ string) bool {
	upper := strings.ToUpper(typ)
	_, err := adscodec.SizeOf(typ)
	return err == nil || typ == "" || strings.HasPrefix(upper, "POINTER TO ") || strings.HasPrefix(upper, "REFERENCE TO ")
}

// undescribed says what is missing in the entry of a type.
func undescribed(e adscodec.DataType) string {
	unread := func(e *adscodec.DataType) bool {
		return e.Flags&adscodec.TypeFlagAttributes != 0 && e.Attributes == nil || e.Flags&adscodec.TypeFlagEnum != 0 && e.Enum == nil ||
			e.Flags&adscodec.TypeFlagTargets != 0 && e.Targets == nil || e.ExtendedFlags == adscodec.ExtendedFlagsUnknown
	}
	// Only a size and a data type ID: no other type, no members and no names of values.
	opaque := e.Size > 0 && (e.Type == "" || strings.EqualFold(e.Type, e.Name)) && len(e.Members) == 0 && len(e.Enum) == 0
	missing := opaque || unread(&e) || undecoded(&e)
	for i := range e.Members {
		missing = missing || unread(&e.Members[i]) || undecoded(&e.Members[i])
	}
	if missing {
		return "all of type " + e.Name
	}
	return ""
}

// undecoded reports whether an entry has a name with a character that the code page did
// not tell: another name can look the same.
func undecoded(e *adscodec.DataType) bool {
	lost := func(name string) bool { return strings.ContainsRune(name, utf8.RuneError) }
	return lost(e.Name) || lost(e.Type) || slices.ContainsFunc(e.Enum, func(v adscodec.EnumValue) bool { return lost(v.Name) })
}

// meaning leaves out of an entry what says nothing about the bytes.
func meaning(e adscodec.DataType) adscodec.DataType {
	e.Comment, e.Methods = "", nil
	e.Enum = slices.Clone(e.Enum)
	for i := range e.Enum {
		e.Enum[i].Comment = ""
	}
	members := make([]adscodec.DataType, len(e.Members))
	for i, m := range e.Members {
		members[i] = meaning(m)
	}
	e.Members = members
	return e
}
