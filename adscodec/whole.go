// SPDX-License-Identifier: MIT

package adscodec

// CheckBytes reports whether bytes that were read of a symbol can be written to it again as
// they are, as far as the table tells. The error says why not: there is an address in it, a
// function block, a part that nothing describes, or a byte that no member explains. It is
// the check of [Types.Encode], without a value. The type has to be the same when the bytes
// are written: that is for the caller to check.
func (t *Types) CheckBytes(s Symbol) error {
	if f := s.Flags & symbolFlagsAddress; f != 0 {
		return unsupported("%s is flagged as an address: %#x", s.Name, f)
	}
	if t == nil {
		t = new(Types)
	}
	return t.checkBytes(s.Type, s.DataType, s.Size, map[int]bool{})
}

func (t *Types) checkBytes(typ string, id, size uint32, seen map[int]bool) error {
	r := t.resolve(typ)
	switch {
	case r.pointer:
		return unsupported("%s is an address", typ)
	case r.elementary:
		return nil
	case r.entry < 0:
		if _, ok := native(r.platform, id, int(size)); ok {
			return nil // a number of a type that has no entry, as Encode takes it
		}
		return unsupported("nothing describes %s", typ)
	case seen[r.entry]:
		return nil
	}
	seen[r.entry] = true
	e := &t.list[r.entry]
	if f := e.Flags & typeFlagsAddress; f != 0 {
		return unsupported("%s is flagged as an address: %#x", typ, f)
	}
	if e.Flags&TypeFlagMethods != 0 {
		return unsupported("%s is a function block: it has methods", e.Name)
	}
	if len(e.Members) > 0 && len(e.Dimensions) == 0 {
		if err := t.complete(r.entry); err != nil {
			return err
		}
		if err := t.conversion().covered(r.entry, int(e.Size)); err != nil {
			return err
		}
		for i := range e.Members {
			m := &e.Members[i]
			if f := m.Flags & typeFlagsAddress; f != 0 {
				return unsupported("%s.%s is flagged as an address: %#x", e.Name, m.Name, f)
			}
			if m.Flags&TypeFlagBitValues != 0 {
				continue // whatever its type is: a bit is a bit
			}
			if err := t.checkBytes(m.Type, m.DataType, m.Size, seen); err != nil {
				return err
			}
		}
		return nil
	}
	if e.Type == "" || e.Type == e.Name {
		if _, ok := native(r.platform, e.DataType, int(e.Size)); ok && len(e.Dimensions) == 0 {
			return nil // as above
		}
		return unsupported("nothing describes the %d bytes of %s", e.Size, e.Name)
	}
	size = e.Size
	for _, d := range e.Dimensions {
		size /= max(d.Length, 1)
	}
	return t.checkBytes(e.Type, e.DataType, size, seen)
}
