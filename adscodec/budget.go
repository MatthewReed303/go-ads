// SPDX-License-Identifier: MIT

package adscodec

import "fmt"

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

// Memory estimates what the entry takes in memory with its members, in bytes: the
// measure of [TypeLimits].Memory. A caller that keeps entries from several answers of
// a device can bound them together with it.
func (t DataType) Memory() int { return t.memory() }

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
