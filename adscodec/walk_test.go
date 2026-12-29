package adscodec

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
)

// built makes of the parts of a walk the value that Decode returns, and keeps their order.
type built struct {
	stack  []any
	names  []string
	order  []string // the members, as they came
	stopAt int      // the walk is stopped after so many values, if not 0
	values int
	out    any
}

func (w *built) put(v any) {
	if len(w.stack) == 0 {
		w.out = v
		return
	}
	switch top := w.stack[len(w.stack)-1].(type) {
	case map[string]any:
		top[w.names[len(w.names)-1]] = v
		w.names = w.names[:len(w.names)-1]
	case *[]any:
		*top = append(*top, v)
	}
}
func (w *built) BeginStruct()       { w.stack = append(w.stack, map[string]any{}) }
func (w *built) Member(name string) { w.names, w.order = append(w.names, name), append(w.order, name) }
func (w *built) BeginArray()        { w.stack = append(w.stack, &[]any{}) }
func (w *built) Stopped() bool      { return w.stopAt > 0 && w.values >= w.stopAt }
func (w *built) EndStruct() {
	v := w.stack[len(w.stack)-1]
	w.stack = w.stack[:len(w.stack)-1]
	w.put(v)
}
func (w *built) EndArray() {
	v := w.stack[len(w.stack)-1].(*[]any)
	w.stack = w.stack[:len(w.stack)-1]
	w.put(*v)
}
func (w *built) Value(v any) {
	if b, ok := v.([]byte); ok {
		v = bytes.Clone(b) // they are for the time of the call
	}
	w.values++
	w.put(v)
}

// walked compares a walk of a value with its conversion: the same value, from as many
// parts, or both refused.
func walkedAs(t *testing.T, types *Types, s Symbol, b []byte) *built {
	t.Helper()
	const room = 1 << 20
	parts, walk := room, room
	want, err := types.DecodeSymbolWithin(s, b, &parts)
	w := &built{}
	failed := types.WalkSymbol(s, b, &walk, w)
	switch {
	case (err == nil) != (failed == nil):
		t.Fatalf("%s: converted with %v, walked with %v", s.Type, err, failed)
	case err != nil:
		if (errors.Is(err, ErrTypeLimit) || errors.Is(failed, ErrTypeLimit)) && parts != walk {
			t.Fatalf("%s: %d parts converted and %d walked", s.Type, room-parts, room-walk)
		}
	case !reflect.DeepEqual(w.out, want) || parts != walk || len(w.stack) != 0:
		t.Fatalf("%s: walked %#v with %d parts, converted %#v with %d", s.Type, w.out, room-walk, want, room-parts)
	}
	return w
}

// A walk gives the parts of the value that a conversion makes, for every kind of type:
// structures with bits, with members without bytes and with a name twice, arrays of
// several dimensions and without elements, types that the table does not describe, with
// and without bytes, aliases, pointers, texts and what a value is refused for.
func TestWalkSymbol(t *testing.T) {
	inner := DataType{Name: "INNER", Size: 6, DataType: 65, Members: []DataType{
		{Name: "word", Type: "UINT", Size: 2, DataType: 18},
		{Name: "Bits", Type: "BIT", Size: 1, Offset: 16, DataType: 33, Flags: TypeFlagBitValues},
		{Name: "bits2", Type: "BIT", Size: 1, Offset: 17, DataType: 33, Flags: TypeFlagBitValues},
		{Name: "grid", Type: "USINT", Size: 2, Offset: 3, DataType: 17, Dimensions: []Dimension{{Lower: 1, Length: 2}}},
		{Name: "Static", Type: "DINT", Size: 4, DataType: 3, Flags: TypeFlagStatic},
		{Name: "a", Type: "NOTHING", Size: 0, Offset: 5, DataType: 65},
		{Name: "raw", Type: "UNKNOWN", Size: 1, Offset: 5, DataType: 65},
	}}
	list := []DataType{
		inner,
		{Name: "ARRAY [0..1,0..2] OF INNER", Type: "INNER", Size: 36, DataType: 65, Dimensions: []Dimension{{Length: 2}, {Length: 3}}},
		{Name: "ARRAY [0..-1] OF INNER", Type: "INNER", Size: 0, DataType: 65, Dimensions: []Dimension{{Length: 0}}},
		{Name: "ALIAS", Type: "ARRAY [0..1,0..2] OF INNER", Size: 36, DataType: 65},
		{Name: "OUTER", Size: 60, DataType: 65, Members: []DataType{
			{Name: "z", Type: "ALIAS", Size: 36, DataType: 65},
			{Name: "none", Type: "ARRAY [0..-1] OF INNER", Size: 0, Offset: 36, DataType: 65},
			{Name: "text", Type: "STRING(7)", Size: 8, Offset: 36, DataType: 30},
			{Name: "wide", Type: "WSTRING(1)", Size: 4, Offset: 44, DataType: 31},
			{Name: "p", Type: "POINTER TO INNER", Size: 8, Offset: 48, DataType: 21},
			{Name: "B", Type: "REAL", Size: 4, Offset: 56, DataType: 4},
		}},
		{Name: "TWICE", Size: 2, DataType: 65, Members: []DataType{
			{Name: "x", Type: "USINT", Size: 1, DataType: 17}, {Name: "a", Type: "USINT", Size: 1, DataType: 17}, {Name: "x", Type: "USINT", Size: 1, Offset: 1, DataType: 17},
		}},
		{Name: "OUTSIDE", Size: 1, DataType: 65, Members: []DataType{{Name: "x", Type: "UINT", Size: 2, DataType: 18}}},
		{Name: "BITOUT", Size: 1, DataType: 65, Members: []DataType{{Name: "x", Type: "BIT", Size: 1, Offset: 8, DataType: 33, Flags: TypeFlagBitValues}}},
		{Name: "ARRAY [0..2] OF OUTSIDE", Type: "OUTSIDE", Size: 3, DataType: 65, Dimensions: []Dimension{{Length: 3}}},
		{Name: "ARRAY [0..1,0..1] OF OUTSIDE", Type: "OUTSIDE", Size: 4, DataType: 65, Dimensions: []Dimension{{Length: 2}, {Length: 2}}},
		{Name: "EXTENDS", Type: "GONE", Size: 1, DataType: 65, Members: []DataType{{Name: "x", Type: "USINT", Size: 1, DataType: 17}}},
	}
	types, err := NewTypes(list, TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 64)
	for i := range data {
		data[i] = byte(3*i + 1)
	}
	copy(data[36:], "caf\xe9\x00")
	copy(data[44:], []byte{0x61, 0, 0, 0})
	for _, e := range list {
		for _, size := range []int{int(e.Size), int(e.Size) + 1} {
			walkedAs(t, types, Symbol{Name: "v", Type: e.Name, Size: uint32(size)}, data[:size])
		}
	}
	for _, typ := range []string{"UDINT", "STRING(3)", "POINTER TO INNER", "UNKNOWN", "REFERENCE TO X"} {
		for size := range 9 {
			walkedAs(t, types, Symbol{Name: "v", Type: typ, Size: uint32(size)}, data[:size])
		}
	}
	// The members come in the order of their names as bytes, whatever the table has.
	w := walkedAs(t, types, Symbol{Name: "v", Type: "OUTER", Size: 60}, data[:60])
	if want := []string{"B", "none", "p", "text", "wide", "z"}; !slices.Equal(w.order[:6], want) || !slices.IsSorted(w.order[6:12]) {
		t.Errorf("members in the order %q", w.order)
	}
	// A walker that stops gets no more values, only the ends of what was begun, and that
	// is no error.
	for stop := 1; stop < 40; stop++ {
		w, parts := &built{stopAt: stop}, 1000
		if err := types.WalkSymbol(Symbol{Name: "v", Type: "OUTER", Size: 60}, data[:60], &parts, w); err != nil || w.values != stop {
			t.Fatalf("stopped after %d parts: %d values, %v", stop, w.values, err)
		}
	}
	// The parts are counted as those of a conversion, and the limit is the same.
	for room := range 80 {
		parts, walk := room, room
		_, err := types.DecodeSymbolWithin(Symbol{Type: "OUTER"}, data[:60], &parts)
		failed := types.WalkSymbol(Symbol{Type: "OUTER"}, data[:60], &walk, &built{})
		if (err == nil) != (failed == nil) || err != nil && (!errors.Is(err, ErrTypeLimit) || !errors.Is(failed, ErrTypeLimit)) || parts != walk {
			t.Fatalf("room for %d parts: %v with %d left, walked: %v with %d left", room, err, parts, failed, walk)
		}
	}
	if err := (*Types)(nil).WalkSymbol(Symbol{Type: "UDINT"}, data[:4], new(1), &built{}); err != nil {
		t.Error(err)
	}
}

// Nothing is allocated for the structures and the arrays of a value that is walked, however
// many they are: the order of the members of a type is made once, for the types that
// values have.
func TestWalkAllocatesNothingForStructures(t *testing.T) {
	const elements = 10_000
	list := []DataType{
		{Name: "ONE", Size: 1, DataType: 65, Members: []DataType{{Name: "b", Type: "USINT", Size: 1, DataType: 17}}},
		{Name: "ARRAY [0..0] OF ONE", Type: "ONE", Size: 1, DataType: 65, Dimensions: []Dimension{{Length: 1}}},
		{Name: "TWO", Size: 2, DataType: 65, Members: []DataType{
			{Name: "z", Type: "ARRAY [0..0] OF ONE", Size: 1, DataType: 65},
			{Name: "a", Type: "ONE", Size: 1, Offset: 1, DataType: 65},
			{Name: "bit", Type: "BIT", Size: 1, Offset: 8, DataType: 33, Flags: TypeFlagBitValues},
			{Name: "none", Type: "NOTHING", Size: 0, DataType: 65},
		}},
		{Name: "ALL", Type: "TWO", Size: 2 * elements, DataType: 65, Dimensions: []Dimension{{Length: elements / 100}, {Length: 100}}},
	}
	types, err := NewTypes(list, TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	s, data := Symbol{Name: "v", Type: "ALL", Size: 2 * elements}, make([]byte, 2*elements)
	walkedAs(t, types, s, data)
	var w counted
	allocs := testing.AllocsPerRun(10, func() {
		parts := 1 << 20
		w = counted{}
		if err := types.WalkSymbol(s, data, &parts, &w); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 2 || w.values != 3*elements || w.structures != 4*elements || w.arrays != elements+elements/100+1 {
		t.Errorf("%v allocations for %d values, %d structures and %d arrays", allocs, w.values, w.structures, w.arrays)
	}
	if len(types.orders.of) != 2 {
		t.Errorf("the order of the members of %d types, and 2 have members", len(types.orders.of))
	}
	// Many at a time make each order once.
	types, _ = NewTypes(list, TypeLimits{})
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			parts := 1 << 20
			if err := types.WalkSymbol(s, data, &parts, &counted{}); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if len(types.orders.of) != 2 {
		t.Errorf("the order of the members of %d types", len(types.orders.of))
	}
}

type counted struct{ values, structures, arrays int }

func (w *counted) BeginStruct()  { w.structures++ }
func (w *counted) Member(string) {}
func (w *counted) EndStruct()    {}
func (w *counted) BeginArray()   { w.arrays++ }
func (w *counted) EndArray()     {}
func (w *counted) Value(any)     { w.values++ }
func (w *counted) Stopped() bool { return false }

func ExampleTypes_WalkSymbol() {
	types, _ := NewTypes([]DataType{{Name: "ST", Size: 3, DataType: 65, Members: []DataType{
		{Name: "speed", Type: "UINT", Size: 2, DataType: 18}, {Name: "on", Type: "BOOL", Size: 1, Offset: 2, DataType: 33},
	}}}, TypeLimits{})
	parts := 100
	err := types.WalkSymbol(Symbol{Name: "MAIN.st", Type: "ST", Size: 3}, []byte{0x10, 0x27, 1}, &parts, printed{})
	fmt.Println(err, 100-parts)
	// Output:
	// {
	// on: true
	// speed: 10000
	// }
	// <nil> 3
}

type printed struct{}

func (printed) BeginStruct()       { fmt.Println("{") }
func (printed) Member(name string) { fmt.Print(name, ": ") }
func (printed) EndStruct()         { fmt.Println("}") }
func (printed) BeginArray()        { fmt.Println("[") }
func (printed) EndArray()          { fmt.Println("]") }
func (printed) Value(v any)        { fmt.Println(v) }
func (printed) Stopped() bool      { return false }
