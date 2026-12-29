// SPDX-License-Identifier: MIT

package snapshot

import (
	"bytes"
	"context"
	"fmt"
	"iter"
	"strings"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
)

// Options says what [Take] takes.
type Options struct {
	// Patterns name the variables, as [adscodec.Types.Find] has them. Without any, it is
	// every persistent variable.
	Patterns []string
	// Except are patterns of variables to leave out. They are in the snapshot without a
	// value, so it is not complete. One that matches a part leaves out that part only.
	Except []string
	// By names the program that takes the snapshot, for the file.
	By string
	// ReadTwice reads everything a second time, and compares. What differs is in
	// [Taken].Changing. That says which values changed, and not that the others belong
	// together.
	ReadTwice bool
}

// typePersistent is the flag of a persistent member of a structure. The enumeration of
// ads-client names it; see docs/STANDARDS.md.
const typePersistent = 1 << 8

// Take reads variables of a device. It writes nothing.
//
// The values are not from one moment: they are read with one request after the other,
// and nobody has published that a PLC answers even one of them in one cycle. The program
// must not change while they are read: then the error matches [client.ErrStaleTypes].
//
// A variable that cannot be read is in the snapshot with the reason and without a value, and
// so are addresses, which mean nothing after a restart: see [Snapshot.Complete].
func Take(ctx context.Context, d *client.Device, o Options) (*Snapshot, error) {
	types, err := d.Types(ctx)
	if err != nil {
		return nil, err
	}
	info, err := d.Info(ctx)
	if err != nil {
		return nil, err
	}
	list, err := d.Symbols(ctx)
	if err != nil {
		return nil, err
	}
	p := newPicker(ctx, types.Table())
	variables, table, err := p.pick(list, o)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{
		Device: device(d, info), Program: program(types.Revision()),
		Types: table, Variables: variables, Taken: Taken{By: o.By, Begin: time.Now().UTC()},
	}
	if s.Taken.Commands, err = read(ctx, d, s.Variables); err != nil {
		return nil, err
	}
	if o.ReadTwice {
		if err := s.again(ctx, d); err != nil {
			return nil, err
		}
	}
	s.Taken.End = time.Now().UTC()
	if err := types.Check(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func program(r client.Revision) Program {
	p := Program{SymbolVersion: r.SymbolVersion}
	if r.HasOnlineChanges {
		p.OnlineChanges = &r.OnlineChanges
	}
	if r.HasTimestamp {
		p.Compiled = &r.Timestamp
	}
	return p
}

// again reads the variables a second time.
func (s *Snapshot) again(ctx context.Context, d *client.Device) error {
	second := make([]Variable, len(s.Variables))
	for i, v := range s.Variables {
		second[i] = Variable{Symbol: v.Symbol, Missing: v.Missing}
	}
	n, err := read(ctx, d, second)
	if err != nil {
		return err
	}
	s.Taken.Commands += n
	for i, v := range second {
		if !bytes.Equal(v.Data, s.Variables[i].Data) {
			s.Taken.Changing = append(s.Taken.Changing, v.Symbol.Name)
		}
	}
	return nil
}

// read fills in the values of the variables that are not missing, and returns the number of
// requests for them.
func read(ctx context.Context, d *client.Device, list []Variable) (int, error) {
	var items []adscodec.ReadRequest
	var of []int
	for i, v := range list {
		if v.Missing == "" {
			items = append(items, adscodec.ReadRequest{Group: v.Symbol.Group, Offset: v.Symbol.Offset, Length: v.Symbol.Size})
			of = append(of, i)
		}
	}
	parts, err := d.SumReadParts(items)
	if err != nil {
		return 0, err
	}
	for _, n := range parts {
		results, err := d.SumRead(ctx, items[:n])
		if err != nil {
			return 0, err
		}
		for i, r := range results {
			list[of[i]] = answer(list[of[i]].Symbol, r)
		}
		items, of = items[n:], of[n:]
	}
	return len(parts), nil
}

// answer returns the variable with what the device had for it. A device can answer a single
// read with fewer bytes than were asked for, and a part of a value is no value.
func answer(s adscodec.Symbol, r adscodec.SumResult) Variable {
	if err := r.Err(); err != nil {
		return Variable{Symbol: s, Missing: "the device refused it: " + err.Error()}
	}
	if uint64(len(r.Data)) != uint64(s.Size) {
		return Variable{Symbol: s, Missing: fmt.Sprintf("the device gave %d bytes of %d", len(r.Data), s.Size)}
	}
	return Variable{Symbol: s, Data: r.Data}
}

// picker finds the variables of a snapshot.
type picker struct {
	ctx    context.Context
	types  *adscodec.Types
	except map[string]bool // names in lower case
	inside map[string]bool // of except, all that has one of them inside
	// persists remembers, for the name of a type, whether there is a persistent member
	// anywhere in it, and parts what apart says.
	persists, parts map[string]bool
	out             []Variable
	looked          int
	bytes           uint64 // of the values in out
}

func newPicker(ctx context.Context, types *adscodec.Types) *picker {
	return &picker{ctx: ctx, types: types, except: map[string]bool{}, inside: map[string]bool{}, persists: map[string]bool{}, parts: map[string]bool{}}
}

func (p *picker) pick(symbols []adscodec.Symbol, o Options) ([]Variable, *adscodec.Types, error) {
	var chosen []adscodec.Symbol
	for _, pattern := range o.Patterns {
		found := false
		for s, err := range p.types.Find(symbols, pattern) {
			if err != nil {
				return nil, nil, fmt.Errorf("find %q: %w", pattern, err)
			}
			if found = true; len(chosen) >= MaxVariables {
				return nil, nil, fmt.Errorf("%w: more than %d variables", ErrLimit, MaxVariables)
			}
			chosen = append(chosen, s)
		}
		if !found {
			return nil, nil, fmt.Errorf("%w: %q", ErrNotFound, pattern)
		}
	}
	if len(o.Patterns) == 0 {
		for _, s := range symbols {
			var err error
			if chosen, err = p.persistent(chosen, s); err != nil {
				return nil, nil, err
			}
		}
	}
	for _, pattern := range o.Except {
		found := false
		for s, err := range p.types.Find(symbols, pattern) {
			if err != nil {
				return nil, nil, fmt.Errorf("find %q: %w", pattern, err)
			}
			found = true
			name := strings.ToLower(s.Name)
			p.except[name] = true
			for whole := range wholes(name) {
				p.inside[whole] = true
			}
		}
		if !found {
			return nil, nil, fmt.Errorf("%w: %q", ErrNotFound, pattern)
		}
	}
	names := make(map[string]bool, len(chosen))
	for _, s := range chosen {
		names[strings.ToLower(s.Name)] = true
	}
	done := make(map[string]bool, len(chosen))
	for _, s := range chosen {
		name := strings.ToLower(s.Name)
		if done[name] || within(names, name) {
			continue // it is there twice, or its bytes are in another one
		}
		done[name] = true
		if err := p.add(s); err != nil {
			return nil, nil, err
		}
	}
	types, err := used(p.types, p.out)
	return p.out, types, err
}

// wholes returns what a name is a part of, the longest first: "a.b" and "a" for "a.b[1]".
func wholes(name string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for {
			i := strings.LastIndexAny(name, ".[")
			if i <= 0 || !yield(name[:i]) {
				return
			}
			name = name[:i]
		}
	}
}

// within reports whether a name is a part of one of the names.
func within(names map[string]bool, name string) bool {
	for whole := range wholes(name) {
		if names[whole] {
			return true
		}
	}
	return false
}

// look counts what was looked at: an array of structures can have very many parts.
func (p *picker) look() error {
	if p.looked++; p.looked > maxLooked {
		return fmt.Errorf("%w: more than %d variables, members and elements to look at", ErrLimit, maxLooked)
	}
	if p.looked%1024 == 0 {
		return p.ctx.Err()
	}
	return nil
}

// persistent appends a symbol, or the persistent parts of one that is not.
func (p *picker) persistent(chosen []adscodec.Symbol, s adscodec.Symbol) ([]adscodec.Symbol, error) {
	if s.Flags&adscodec.SymbolFlagPersistent != 0 {
		if len(chosen) >= MaxVariables {
			return nil, fmt.Errorf("%w: more than %d variables", ErrLimit, MaxVariables)
		}
		return append(chosen, s), nil
	}
	typ, ok := p.types.Composed(adscodec.DataType{Type: s.Type})
	if !ok || !p.persistsIn(s.Type) {
		return chosen, nil
	}
	flags := map[string]uint32{}
	for _, m := range typ.Members {
		flags[strings.ToLower(m.Name)] = m.Flags
	}
	var err error
	for part := range p.types.Children(s) {
		if err = p.look(); err != nil {
			break
		}
		if name := part.Name[len(s.Name):]; name[0] == '.' && flags[strings.ToLower(name[1:])]&typePersistent != 0 {
			part.Flags |= adscodec.SymbolFlagPersistent
		}
		if chosen, err = p.persistent(chosen, part); err != nil {
			break
		}
	}
	return chosen, err
}

// address reports whether a value is an address.
func address(types *adscodec.Types, m adscodec.DataType) bool {
	if types.AddressFlags(m) != 0 {
		return true
	}
	name := m.Type
	for range maxDepth { // aliases, and a type that stands for itself
		upper := strings.ToUpper(strings.TrimSpace(name))
		if strings.HasPrefix(upper, "POINTER TO ") || strings.HasPrefix(upper, "REFERENCE TO ") || upper == "PVOID" || strings.HasSuffix(upper, ".PVOID") {
			return true
		}
		e, ok := types.Lookup(name)
		if !ok || len(e.Dimensions)+len(e.Members) > 0 {
			return false
		}
		name = e.Type
	}
	return false
}

// persistsIn reports whether there is a persistent member anywhere in a type. No table has
// a type that contains itself, so it ends.
func (p *picker) persistsIn(name string) bool {
	key := strings.ToLower(name)
	found, ok := p.persists[key]
	if ok {
		return found
	}
	if typ, ok := p.types.Composed(adscodec.DataType{Type: name}); ok {
		found = len(typ.Dimensions) > 0 && p.persistsIn(typ.Type)
		for _, m := range typ.Members {
			found = found || m.Flags&typePersistent != 0 || p.persistsIn(m.Type)
		}
	}
	p.persists[key] = found
	return found
}

// apart reports whether the parts of a symbol have to be taken one by one: its bytes could
// not be written again as a whole. That holds for a function block, which starts with a
// hidden address, and for a structure with an address in it.
func (p *picker) apart(s adscodec.Symbol) bool {
	if _, ok := p.types.Composed(adscodec.DataType{Type: s.Type}); !ok {
		return false
	}
	key := strings.ToLower(s.Type)
	out, ok := p.parts[key]
	if !ok {
		out = p.types.CheckBytes(s) != nil
		p.parts[key] = out
	}
	return out
}

// add adds a symbol as one variable, or its parts when it cannot be restored as a whole.
func (p *picker) add(s adscodec.Symbol) error {
	if err := p.look(); err != nil {
		return err
	}
	name := strings.ToLower(s.Name)
	v := Variable{Symbol: s}
	switch {
	case p.except[name] || within(p.except, name):
		v.Missing = string(LeftOut)
	case s.Flags&(adscodec.SymbolFlagReference|adscodec.SymbolFlagInterfacePointer|adscodec.SymbolFlagMethodDeref) != 0 ||
		address(p.types, adscodec.DataType{Type: s.Type}):
		v.Missing = "an address, which means nothing after a restart"
	case s.Size == 0:
		v.Missing = "it has no bytes that can be read on their own"
	case p.inside[name] || p.apart(s):
		parts := 0
		for part := range p.types.Children(s) {
			if err := p.add(part); err != nil {
				return err
			}
			parts++
		}
		if parts > 0 {
			return nil
		}
		v.Missing = "its type is not described"
	}
	if size, err := p.types.SizeOfSymbol(s); v.Missing == "" && err == nil && uint64(size) != uint64(s.Size) {
		// Its bytes would not be a value of the type, and a file with them is refused.
		v.Missing = fmt.Sprintf("it has %d bytes, and its type %s has %d", s.Size, s.Type, size)
	}
	if len(p.out) >= MaxVariables {
		return fmt.Errorf("%w: more than %d variables", ErrLimit, MaxVariables)
	}
	if v.Missing == "" {
		// Before anything is read, so that a large program does not fill the memory.
		if p.bytes += uint64(s.Size); p.bytes > maxBytes {
			return fmt.Errorf("%w: more than %d bytes of values", ErrLimit, maxBytes)
		}
	}
	p.out = append(p.out, v)
	return nil
}

// used returns a table with the types of the variables, and with all that these are made of.
func used(types *adscodec.Types, list []Variable) (*adscodec.Types, error) {
	var out []adscodec.DataType
	seen := map[string]bool{}
	var use func(name string)
	use = func(name string) {
		if key := strings.ToLower(name); name != "" && !seen[key] {
			seen[key] = true
			t, ok := types.Lookup(name)
			if !ok {
				return
			}
			t.Methods, t.GUID, t.Targets, t.Comment = nil, adscodec.GUID{}, nil, ""
			out = append(out, t)
			use(t.Type)
			for _, m := range t.Members {
				use(m.Type)
			}
		}
	}
	for _, v := range list {
		use(v.Symbol.Type)
	}
	table, err := adscodec.NewTypes(out, adscodec.TypeLimits{Depth: maxDepth, Bytes: maxBytes})
	if err != nil {
		return nil, fmt.Errorf("snapshot: the types of the device: %w", err)
	}
	switch types.StringEncoding() {
	case "UTF-8":
		return table.WithUTF8Strings(), nil
	case "":
		return table.WithUnknownStrings(), nil
	}
	return table, nil
}
