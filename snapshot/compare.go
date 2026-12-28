// SPDX-License-Identifier: MIT

package snapshot

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/otfabric/go-ads/adscodec"
)

// TypeDifference returns the first thing in which the types of two variables differ, or ""
// when a value of one means the same in the other. It compares the whole layout and what it
// stands for: members with their names, order, places, sizes, types and flags, the bounds of
// arrays and subranges, the names and values of enumerations, how a text is encoded, and all
// of that in every type inside. Comments make no difference. What a table does not describe
// is another type: nobody knows whether it is the same.
func TypeDifference(a *adscodec.Types, x adscodec.Symbol, b *adscodec.Types, y adscodec.Symbol) string {
	detail, _ := (&tables{a: a, b: b}).difference(x, y)
	return detail
}

// tables are two type tables whose variables are compared. What was found for a type holds
// for every variable that has it: a type is walked once.
type tables struct {
	a, b  *adscodec.Types
	known map[string]verdict // by the name of the type in lower case
}

// verdict is what named found for a type: the difference without the place of the variable.
type verdict struct {
	rest    string
	unknown bool
}

// difference also says whether the types are not different, but unknown.
func (t *tables) difference(x, y adscodec.Symbol) (detail string, unknown bool) {
	if t.known == nil {
		t.known = map[string]verdict{}
	}
	c := comparison{tables: t, seen: map[string]bool{}}
	detail = c.item(x.Name, item(x), item(y))
	return detail, c.unknown
}

// item returns a symbol as the member that it could be.
func item(s adscodec.Symbol) adscodec.DataType {
	t := adscodec.DataType{Type: s.Type, Size: s.Size, DataType: s.DataType, Attributes: s.Attributes}
	if s.Flags&adscodec.SymbolFlagAttributes != 0 {
		t.Flags = adscodec.TypeFlagAttributes
	}
	return t
}

type comparison struct {
	*tables
	seen map[string]bool // types that were compared for this variable, or are being compared
	// unknown is set when the difference is that nobody describes a type.
	unknown bool
}

// announced are the flags of a type that say nothing about a value, or that are compared
// by what they announce.
const announced = untold | adscodec.TypeFlagMethods | adscodec.TypeFlagAttributes | adscodec.TypeFlagEnum | adscodec.TypeFlagDataType | adscodec.TypeFlagDataItem

const stringID = 30 // the ADS data type of STRING

func differs(at, what string, x, y any) string {
	return fmt.Sprintf("%s: %s %v, and %v there", at, what, x, y)
}

// item compares two members, or two entries of a type table. It ends: no table has a type
// that contains itself.
func (c *comparison) item(at string, x, y adscodec.DataType) string {
	switch {
	case !strings.EqualFold(x.Type, y.Type):
		return differs(at, "type", strconv.Quote(x.Type), strconv.Quote(y.Type))
	case x.Size != y.Size:
		return differs(at, "size", x.Size, y.Size)
	case x.DataType != y.DataType:
		return differs(at, "data type", x.DataType, y.DataType)
	case x.Flags&^announced != y.Flags&^announced:
		return differs(at, "flags", fmt.Sprintf("%#x", x.Flags&^announced), fmt.Sprintf("%#x", y.Flags&^announced))
	case !slices.Equal(x.Dimensions, y.Dimensions):
		return differs(at, "bounds", bounds(x.Dimensions), bounds(y.Dimensions))
	}
	if x, y := meaning(x), meaning(y); x != y {
		return differs(at, "attributes", x, y)
	}
	if x.DataType == stringID && !strings.Contains(meaning(x), "tcencoding") && c.a.StringEncoding() != c.b.StringEncoding() {
		return differs(at, "the program stores text as", quoted(c.a.StringEncoding()), quoted(c.b.StringEncoding()))
	}
	if d := enums(at, x, y); d != "" {
		return d
	}
	for i := range max(len(x.Members), len(y.Members)) {
		switch {
		case i >= len(x.Members):
			return fmt.Sprintf("%s: there is a member %s there", at, y.Members[i].Name)
		case i >= len(y.Members):
			return fmt.Sprintf("%s: there is no member %s there", at, x.Members[i].Name)
		}
		m, n := x.Members[i], y.Members[i]
		name := at + "." + m.Name
		if !strings.EqualFold(m.Name, n.Name) {
			return differs(at, fmt.Sprintf("member %d is", i+1), m.Name, n.Name)
		}
		if m.Offset != n.Offset {
			return differs(name, "offset", m.Offset, n.Offset)
		}
		if d := c.item(name, m, n); d != "" {
			return d
		}
	}
	return c.named(at, x.Type)
}

// named compares what the two tables say about a type with the same name.
func (c *comparison) named(at, name string) string {
	key := strings.ToLower(name)
	if name == "" || c.seen[key] {
		return ""
	}
	c.seen[key] = true
	v, ok := c.known[key]
	if !ok {
		v.rest, v.unknown = c.describe(name)
		c.known[key] = v
	}
	if c.unknown = c.unknown || v.unknown; v.rest == "" {
		return ""
	}
	return at + v.rest
}

// describe compares the entries of a type, and returns the difference as it follows the
// place of a variable that has the type.
func (c *comparison) describe(name string) (rest string, unknown bool) {
	x, inA := c.a.Lookup(name)
	y, inB := c.b.Lookup(name)
	switch {
	case inA && inB:
		inner := comparison{tables: c.tables, seen: c.seen}
		rest = inner.item(" ("+name+")", x, y)
		return rest, inner.unknown
	case inA != inB && !elementary(name):
		return ": only one of the devices describes the type " + name, false
	case !inA && !elementary(name):
		return ": no device describes the type " + name, true
	}
	return "", false
}

// elementary reports whether a type needs no description. Some devices have an entry for it.
func elementary(name string) bool {
	if base, limits, ok := strings.Cut(name, " ("); ok && strings.Contains(limits, "..") {
		name = base // the name has the bounds, and the names were compared
	}
	_, err := adscodec.SizeOf(name)
	return err == nil || strings.EqualFold(name, "BIT")
}

func quoted(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func bounds(list []adscodec.Dimension) string {
	out := make([]string, len(list))
	for i, d := range list {
		out[i] = fmt.Sprintf("%d..%d", d.Lower, int64(d.Lower)+int64(d.Length)-1)
	}
	return "[" + strings.Join(out, ",") + "]"
}

// meaning returns the attributes that change what the bytes stand for.
func meaning(t adscodec.DataType) string {
	if t.Flags&adscodec.TypeFlagAttributes != 0 && t.Attributes == nil {
		return "unreadable"
	}
	var out []string
	for _, a := range t.Attributes {
		if strings.EqualFold(a.Name, "TcEncoding") || strings.EqualFold(a.Name, adscodec.AttributeArrayLength) {
			out = append(out, strings.ToLower(a.Name)+"="+strings.ToUpper(a.Value))
		}
	}
	if slices.Sort(out); out == nil {
		return "none"
	}
	return strings.Join(out, " ")
}

func enums(at string, x, y adscodec.DataType) string {
	if x, y := x.Flags&adscodec.TypeFlagEnum != 0 && x.Enum == nil, y.Flags&adscodec.TypeFlagEnum != 0 && y.Enum == nil; x || y {
		return at + ": the names of the enumeration could not be read"
	}
	list := func(t adscodec.DataType) []string {
		var out []string
		for _, e := range t.Enum {
			out = append(out, fmt.Sprintf("%s=%v", strings.ToLower(e.Name), e.Value))
		}
		slices.Sort(out) // the order has no meaning
		return out
	}
	p, q := list(x), list(y)
	for _, e := range p {
		if _, ok := slices.BinarySearch(q, e); !ok {
			return fmt.Sprintf("%s: there is no %s there", at, e)
		}
	}
	for _, e := range q {
		if _, ok := slices.BinarySearch(p, e); !ok {
			return fmt.Sprintf("%s: there is a new %s there", at, e)
		}
	}
	return ""
}

// Status says how a variable of a snapshot compares with another snapshot or a device.
type Status string

// The states of a variable.
const (
	Same        Status = "same"
	Differs     Status = "differs"
	Missing     Status = "missing" // the other side does not have it
	TypeChanged Status = "type changed"
	TypeUnknown Status = "type unknown" // neither side describes it
	ReadOnly    Status = "read-only"
	NoValue     Status = "not in the snapshot" // it is listed there as missing
	Extra       Status = "only there"          // the snapshot does not have it
	LeftOut     Status = "left out"            // by the caller
	// NoHandle is for a variable that a restore cannot open by its name: see
	// [RestoreOptions].ByAddress.
	NoHandle Status = "no handle"
)

// Difference is what [Diff] says about one variable.
type Difference struct {
	Name   string
	Status Status
	// Detail has in words what else there is to say. In the plan of a [Result], a variable that
	// was read or written has one only when it was reached by its address.
	Detail string
	// Old and New are the bytes of both, when there are any.
	Old, New []byte
}

// Diff compares two snapshots by the names of their variables, without a device. The result
// has every variable of both, sorted by name.
func Diff(old, now *Snapshot) []Difference {
	other := make(map[string]Variable, len(now.Variables))
	for _, v := range now.Variables {
		other[strings.ToLower(v.Symbol.Name)] = v
	}
	var out []Difference
	both := &tables{a: old.Types, b: now.Types}
	for _, v := range old.Variables {
		key := strings.ToLower(v.Symbol.Name)
		n, ok := other[key]
		delete(other, key)
		d := Difference{Name: v.Symbol.Name, Status: Same, Old: v.Data, New: n.Data}
		switch {
		case !ok:
			d.Status = Missing
		case v.Missing != "":
			d.Status, d.Detail = NoValue, v.Missing
		case n.Missing != "":
			d.Status, d.Detail = Missing, n.Missing
		default:
			unknown := false
			if d.Detail, unknown = both.difference(v.Symbol, n.Symbol); unknown {
				d.Status = TypeUnknown
			} else if d.Detail != "" {
				d.Status = TypeChanged
			} else if !bytes.Equal(v.Data, n.Data) {
				d.Status = Differs
			}
		}
		out = append(out, d)
	}
	for _, v := range now.Variables {
		if _, ok := other[strings.ToLower(v.Symbol.Name)]; ok {
			out = append(out, Difference{Name: v.Symbol.Name, Status: Extra, Detail: v.Missing, New: v.Data})
		}
	}
	slices.SortFunc(out, func(a, b Difference) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out
}
