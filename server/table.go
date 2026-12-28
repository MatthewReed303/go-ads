// SPDX-License-Identifier: MIT

package server

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/otfabric/go-ads/adscodec"
)

// SymbolGroup is the index group of the symbols. They follow each other from
// offset 0, in the order they were added. A single bit has its address in the group
// [adscodec.GroupMemoryBit].
const SymbolGroup = adscodec.GroupMemory

// Symbol is a variable of the device.
type Symbol struct {
	Name    string // such as "Main.counter"; not case-sensitive for clients
	Type    string // such as "INT" or "STRING(80)", or one of [Server.AddTypes]
	Comment string
	// Size in bytes. It may be 0 for the types [adscodec.SizeOf] knows and
	// those of [Server.AddTypes].
	Size int
	// Writable lets clients write the symbol, by name and by address.
	Writable bool
	// Persistent tells clients that the value outlives a restart. The server only says so.
	Persistent bool
	// Attributes of the declaration, such as TcEncoding. Clients read them with the
	// symbol; the server does nothing with them.
	Attributes []adscodec.Attribute
	// Data is the first value; zeros when nil.
	Data []byte
}

// supplied is a symbol whose value the application gives.
type supplied struct {
	entry        entry
	read, change Handler
}

func (t *table) application(name string) *supplied {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.supplied[strings.ToLower(name)]
}

// maxMemory is how many bytes the symbols can have: each bit of them has an offset.
const maxMemory = math.MaxUint32 / 8

// table holds the symbols and their memory.
type table struct {
	mu       sync.RWMutex
	frame    int // the limit of the server or its router
	entries  []entry
	byName   map[string]int // lower case
	mem      []byte
	areas    [len(areaKinds)]area // the first is that of the symbols, and not used
	streams  map[string]*stream   // of each VARIANT; by its name in lower case
	supplied map[string]*supplied // symbols of the application; by name in lower case
	utf8     bool                 // every STRING is
	page     adscodec.CodePage
	upload   []byte
	version  uint8

	types      *adscodec.Types
	typeUpload []byte
	methods    map[methodKey]method // with a handler
}

type entry struct {
	adscodec.Symbol
	writable bool
}

func (e entry) same(other entry) bool { return reflect.DeepEqual(e, other) }

// region returns where the bytes of the symbol are.
func (e *entry) region() region {
	if e.Group == adscodec.GroupMemoryBit {
		return region{offset: e.Offset / 8, size: 1, mask: 1 << (e.Offset % 8)}
	}
	return region{offset: e.Offset, size: e.Size}
}

// reserved are the characters that no name may have: one ends a name on the
// wire, the other separates a method from its instance.
const reserved = "#\x00"

// AddSymbol adds a symbol. It may be called while the server runs. A name with
// "#" is refused: that is for methods.
func (s *Server) AddSymbol(sym Symbol) error {
	t := &s.table
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.addLocked(sym); err != nil {
		return err
	}
	t.version++
	return nil
}

// AddSymbols adds the symbols of a description, such as those of a module of
// package tmc or of the symbol table of another device, after their types with
// [Server.AddTypes]. All are added, or none. It takes the name, type, size, comment
// and attributes, and from the flags whether a symbol is persistent. The addresses are
// those of this server, and the values are zeros. A symbol without a size is refused. A
// .tmc file can have one, for a variable of a structure without members: leave it out.
//
// writable lets clients write the symbols that are not read-only in the description. A
// .tmc file does not say which are.
func (s *Server) AddSymbols(list []adscodec.Symbol, writable bool) error {
	t := &s.table
	t.mu.Lock()
	defer t.mu.Unlock()
	entries, upload, mem := t.entries, t.upload, t.mem
	for _, v := range list {
		err := t.addLocked(Symbol{Name: v.Name, Type: v.Type, Comment: v.Comment, Size: int(v.Size), Attributes: v.Attributes,
			Writable: writable && v.Flags&adscodec.SymbolFlagReadOnly == 0, Persistent: v.Flags&adscodec.SymbolFlagPersistent != 0})
		if err != nil {
			for _, e := range t.entries[len(entries):] {
				delete(t.byName, strings.ToLower(e.Name))
				delete(t.streams, strings.ToLower(e.Name))
			}
			t.entries, t.upload, t.mem = entries, upload, mem
			return err
		}
	}
	if len(list) != 0 {
		t.version++
	}
	return nil
}

func (t *table) addLocked(sym Symbol) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("%w %q: %s", ErrSymbol, sym.Name, fmt.Sprintf(format, args...))
	}
	size, id, flags, err := describe(t.types, sym.Type)
	switch {
	case sym.Name == "" || strings.ContainsAny(sym.Name, reserved):
		return fail("invalid name")
	case err == nil && sym.Size != 0 && sym.Size != size:
		return fail("size %d, but %s has %d", sym.Size, sym.Type, size)
	case err != nil:
		size = sym.Size
	}
	if size <= 0 || size > t.frame/2 {
		return fail("size %d", size)
	}
	if sym.Data != nil && len(sym.Data) != size {
		return fail("%d bytes of data, want %d", len(sym.Data), size)
	}

	key := strings.ToLower(sym.Name)
	if _, ok := t.byName[key]; ok || t.supplied[key] != nil {
		return fail("exists")
	}
	if uint64(len(t.mem))+uint64(size) > maxMemory {
		return fail("the symbols are too large")
	}
	e := entry{adscodec.Symbol{Name: sym.Name, Type: sym.Type, Comment: sym.Comment, Group: SymbolGroup, Offset: uint32(len(t.mem)), Size: uint32(size), DataType: id, Attributes: slices.Clone(sym.Attributes)}, sym.Writable}
	e.Flags = flags
	if !sym.Writable {
		e.Flags |= adscodec.SymbolFlagReadOnly
	}
	if sym.Persistent {
		e.Flags |= adscodec.SymbolFlagPersistent
	}
	upload, err := t.page.AppendSymbol(t.upload, e.Symbol)
	if err != nil {
		return fail("%v", err)
	}
	if len(upload) > t.frame/2 {
		return fail("the symbol table is too large for a frame")
	}
	if t.byName == nil {
		t.byName = map[string]int{}
	}
	t.byName[key] = len(t.entries)
	t.entries = append(t.entries, e)
	if err := t.methodsHoldLocked(); err != nil {
		delete(t.byName, key)
		t.entries = t.entries[:len(t.entries)-1]
		return fail("%v", err)
	}
	t.upload = upload
	if t.types.IsVariant(sym.Type) {
		if t.streams == nil {
			t.streams = map[string]*stream{}
		}
		empty, _ := t.types.EncodeVariant(adscodec.Variant{})
		t.streams[key] = &stream{value: empty, writable: sym.Writable}
		t.entries[len(t.entries)-1].writable = false // the address, not the value
	}
	if sym.Data != nil {
		t.mem = append(t.mem, sym.Data...)
	} else {
		t.mem = append(t.mem, make([]byte, size)...)
	}
	return nil
}

// describe returns what a symbol says about its type. Clients that do not read
// the type table have nothing else to go by.
func describe(types *adscodec.Types, typ string) (size int, id, flags uint32, err error) {
	size, err = types.SizeOf(typ)
	id, _ = adscodec.DataTypeID(typ)
	if e, ok := types.Lookup(typ); ok && id == 0 && len(e.Dimensions) == 0 {
		id = e.DataType
	}
	if id == 0 {
		id = 65 // a type without an ID of its own
	}
	return size, id, types.AddressFlags(adscodec.DataType{Type: typ}), err
}

// symbolsHoldLocked reports a symbol that says something else about its type than
// the type table does.
func (t *table) symbolsHoldLocked() error {
	all := slices.Clone(t.entries)
	for _, v := range t.supplied {
		all = append(all, v.entry)
	}
	for _, e := range all {
		size, id, flags, err := describe(t.types, e.Type)
		if err != nil {
			size = int(e.Size) // the table does not describe the type
		}
		if uint64(size) != uint64(e.Size) || id != e.DataType || flags != e.Flags&^(adscodec.SymbolFlagReadOnly|adscodec.SymbolFlagPersistent) {
			return fmt.Errorf("it changes the type %s of the symbol %s: add types before their symbols", e.Type, e.Name)
		}
	}
	return nil
}

// AddTypes adds entries to the type table, for symbols with structures, arrays
// and enumerations. Offsets and sizes are the caller's: the server checks only
// that members are in their type, that no type contains itself, that an elementary
// type is not described as another one, and that no two methods of a type have the
// same name. It may be called while the server runs; a type cannot be changed.
//
// Add the types before their symbols. A type is refused when a symbol that exists
// already would get another size, data type or flag with it: clients may have read
// that symbol. The same holds for a type that would change or contradict the
// values of a method with a handler.
func (s *Server) AddTypes(types ...adscodec.DataType) error {
	t := &s.table
	t.mu.Lock()
	defer t.mu.Unlock()
	upload := t.typeUpload
	for _, e := range types {
		fail := func(format string, args ...any) error {
			return fmt.Errorf("%w %q: %s", ErrType, e.Name, fmt.Sprintf(format, args...))
		}
		if e.Name == "" || strings.ContainsRune(e.Name, 0) {
			return fail("invalid name")
		}
		methods := map[string]bool{}
		for _, m := range e.Methods {
			if _, err := adscodec.MethodAddress("instance", m.Name); err != nil {
				return fail("%v", err)
			}
			if key := strings.ToUpper(m.Name); methods[key] {
				return fail("two methods %s", m.Name)
			} else {
				methods[key] = true
			}
		}
		for _, m := range e.Members {
			if strings.ContainsAny(m.Name, reserved) {
				return fail("the member %q has an invalid name", m.Name)
			}
			size := uint64(e.Size)
			if m.Flags&adscodec.TypeFlagBitValues != 0 {
				size *= 8
			}
			if m.Offset != adscodec.OffsetNone && uint64(m.Offset)+uint64(m.Size) > size {
				return fail("%s ends after its %d bytes", m.Name, e.Size)
			}
		}
		var err error
		if upload, err = t.page.AppendDataType(upload, e); err != nil {
			return fmt.Errorf("%w %q: %w", ErrType, e.Name, err)
		}
	}
	if len(upload) > t.frame/2 {
		return fmt.Errorf("%w: the type table is too large for a frame", ErrType)
	}
	list, err := t.page.ParseDataTypes(upload, uint32(len(t.types.List())+len(types)))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrType, err)
	}
	names := map[string]bool{}
	for _, e := range list {
		key := strings.ToLower(e.Name)
		if names[key] {
			return fmt.Errorf("%w %q: exists", ErrType, e.Name)
		}
		names[key] = true
	}
	all, err := adscodec.NewTypes(list, adscodec.TypeLimits{})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrType, err)
	}
	if err := all.CheckElementary(); err != nil {
		return fmt.Errorf("%w: %w", ErrType, err)
	}
	if t.utf8 {
		all = all.WithUTF8Strings()
	}
	before := t.types
	t.types = all
	err = t.symbolsHoldLocked()
	if err == nil {
		err = t.methodsHoldLocked()
	}
	if err != nil {
		t.types = before
		return fmt.Errorf("%w: %w", ErrType, err)
	}
	t.typeUpload = upload
	t.version++
	return nil
}

// Value returns a copy of the bytes of a symbol, or of a part of one, such as
// "Main.motors[1].speed". A bit is a byte with 0 or 1.
func (s *Server) Value(name string) ([]byte, error) {
	e, ok := s.table.find(name)
	if !ok {
		return nil, fmt.Errorf("%w %q: not found", ErrSymbol, name)
	}
	return s.table.appendTo(nil, e.region()), nil
}

// SetValue sets the bytes of a symbol or of a part of one, Writable or not.
// Subscribed clients get the change with their next cycle.
func (s *Server) SetValue(name string, data []byte) error {
	e, ok := s.table.find(name)
	if !ok {
		return fmt.Errorf("%w %q: not found", ErrSymbol, name)
	}
	if uint64(len(data)) != uint64(e.Size) {
		return fmt.Errorf("%w %q: %d bytes, want %d", ErrSymbol, name, len(data), e.Size)
	}
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	s.table.setLocked(e.region(), data)
	return nil
}

func (t *table) find(name string) (entry, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.findLocked(name)
}

func (t *table) findLocked(name string) (entry, bool) {
	if i, ok := t.byName[strings.ToLower(name)]; ok {
		return t.entries[i], true
	}
	return t.member(name)
}

// write is the only way a client changes the memory: every path ends here. All
// symbols the bytes touch must be writable, or nothing is written. r exists, and data has
// at most its size.
func (t *table) write(r region, data []byte) adscodec.ReturnCode {
	if len(data) == 0 {
		return adscodec.CodeInvalidSize
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if r.area != 0 {
		if !t.areas[r.area].writable {
			return adscodec.CodeInvalidAccess
		}
		t.setLocked(r, data)
		return adscodec.CodeOK
	}
	end := uint64(r.offset) + uint64(len(data))
	first := sort.Search(len(t.entries), func(i int) bool { return t.entries[i].Offset > r.offset }) - 1
	for _, e := range t.entries[first:] {
		if uint64(e.Offset) >= end {
			break
		}
		if !e.writable {
			return adscodec.CodeInvalidAccess
		}
	}
	t.setLocked(r, data)
	return adscodec.CodeOK
}

func (t *table) uploadInfo() adscodec.UploadInfo {
	t.mu.RLock()
	defer t.mu.RUnlock()
	flags := uint32(0)
	if t.utf8 {
		flags = adscodec.UploadFlagUTF8Strings
	}
	return adscodec.UploadInfo{CodePage: t.page, Flags: flags, Symbols: uint32(len(t.entries)), SymbolBytes: uint32(len(t.upload)),
		Types: uint32(len(t.types.List())), TypeBytes: uint32(len(t.typeUpload))}
}

// uploadBytes returns the encoded symbols. They are only ever appended to, so
// the bytes of the result do not change.
func (t *table) uploadBytes() []byte {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.upload
}

// typeBytes returns the encoded types; they do not change.
func (t *table) typeBytes() []byte {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.typeUpload
}

func (t *table) typeByName(name string) (adscodec.DataType, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.types.Lookup(name)
}

func (t *table) currentVersion() uint8 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.version
}
