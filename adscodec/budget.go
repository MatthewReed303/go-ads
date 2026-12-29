// SPDX-License-Identifier: MIT

package adscodec

import (
	"fmt"
	"reflect"
)

// A device chooses what its type table holds, and a few bytes of it can stand for much
// more memory here: a name of an enumeration can take three bytes there, and an entry
// that extends another one has all its members again. So what a table takes is
// estimated while it is decoded and while NewTypes prepares it, and bounded by what the
// table itself has.

// What a thing of a table takes in memory, without what it points to. They are
// estimates for a 64-bit machine, a little above the sizes of the structures.
const (
	entryMemory     = 256 // DataType
	enumMemory      = 96  // EnumValue, with the value in it
	attributeMemory = 32  // Attribute
	methodMemory    = 96  // Method
	parameterMemory = 96  // Parameter
	nameMemory      = 128 // a name in the index: the key, what it stands for, and the room in the map
	placeMemory     = 32  // a name of an enumeration in its three orders
)

const (
	// parseMemoryBase and parseMemoryFactor bound what ParseDataTypes makes of a table of
	// n bytes: parseMemoryBase + parseMemoryFactor*n.
	// The table that a TwinCAT 3 device sent in testdata/captures takes 3.4 times its bytes.
	parseMemoryBase   = 1 << 20
	parseMemoryFactor = 8
	// typesMemoryBase and typesMemoryFactor are the default of TypeLimits.Memory, for
	// entries that take m bytes: typesMemoryBase + typesMemoryFactor*m.
	// That table and those of the .tmc files in tmc/testdata take 1.5 to 1.8 times m.
	typesMemoryBase   = 4 << 20
	typesMemoryFactor = 4
)

func attributesMemory(list []Attribute) (n int) {
	for _, a := range list {
		n += attributeMemory + len(a.Name) + len(a.Value)
	}
	return n
}

// own estimates what an entry takes without its members.
func (t *DataType) own() int {
	n := entryMemory + len(t.Name) + len(t.Type) + len(t.Comment) + 8*len(t.Dimensions) + 16*len(t.Targets) + attributesMemory(t.Attributes)
	for i := range t.Methods {
		m := &t.Methods[i]
		n += methodMemory + len(m.Name) + len(m.Comment) + len(m.ReturnType)
		for _, p := range m.Parameters {
			n += parameterMemory + len(p.Name) + len(p.Type) + len(p.Comment) + attributesMemory(p.Attributes)
		}
	}
	for _, e := range t.Enum {
		n += enumMemory + len(e.Name) + len(e.Comment) + attributesMemory(e.Attributes)
	}
	return n
}

// Memory is an upper bound of what the entry keeps of memory, in bytes, with all that
// it points to: its members, its texts and its lists, each with the room that it has
// and with what the allocator rounds it up to, as it does the entry itself when that is
// kept alone. A caller that keeps entries from several
// answers of a device can bound them together with it. It is more than the estimate
// that [TypeLimits].Memory goes by, which is for the entries of one table.
func (t DataType) Memory() int { return pieceRoom(sizeOf[DataType]()) + t.kept() }

// sizeOf is the size of a T, without what it points to.
func sizeOf[T any]() int { return int(reflect.TypeFor[T]().Size()) }

// textRoom is what a text keeps at most, and listRoom a list with room for n things
// of size bytes: a piece of memory is rounded up by an eighth at most, and by 16 bytes
// when it is small.
func textRoom(s string) int { return pieceRoom(len(s)) }

func listRoom(n, size int) int { return pieceRoom(n * size) }

func pieceRoom(n int) int {
	if n == 0 {
		return 0
	}
	return n + n/8 + 16
}

func attributesRoom(list []Attribute) int {
	n := listRoom(cap(list), sizeOf[Attribute]())
	for _, a := range list {
		n += textRoom(a.Name) + textRoom(a.Value)
	}
	return n
}

// kept is what an entry points to.
func (t *DataType) kept() int {
	n := textRoom(t.Name) + textRoom(t.Type) + textRoom(t.Comment) + attributesRoom(t.Attributes) +
		listRoom(cap(t.Dimensions), sizeOf[Dimension]()) + listRoom(cap(t.Targets), sizeOf[GUID]()) +
		listRoom(cap(t.Methods), sizeOf[Method]()) + listRoom(cap(t.Enum), sizeOf[EnumValue]()) +
		listRoom(cap(t.Members), sizeOf[DataType]())
	for i := range t.Methods {
		m := &t.Methods[i]
		n += textRoom(m.Name) + textRoom(m.Comment) + textRoom(m.ReturnType) + listRoom(cap(m.Parameters), sizeOf[Parameter]())
		for _, p := range m.Parameters {
			n += textRoom(p.Name) + textRoom(p.Type) + textRoom(p.Comment) + attributesRoom(p.Attributes)
		}
	}
	for _, e := range t.Enum {
		n += 16 + textRoom(e.Name) + textRoom(e.Comment) + attributesRoom(e.Attributes) // 16: the value, which is a number behind a pointer
	}
	for i := range t.Members {
		n += t.Members[i].kept()
	}
	return n
}

// memory estimates what an entry takes with its members.
func (t *DataType) memory() int {
	n := t.own()
	for i := range t.Members {
		n += t.Members[i].memory()
	}
	return n
}

// budget is memory that may still be taken.
type budget struct {
	left  int
	limit int
}

// take counts n bytes, and reports whether there was room for them.
func (b *budget) take(n int) bool {
	b.left -= n
	return b.left >= 0
}

func (b *budget) over(what string) error {
	return fmt.Errorf("%w: %s takes more than %d bytes of memory", ErrTypeLimit, what, b.limit)
}
