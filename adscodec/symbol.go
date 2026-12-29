// SPDX-License-Identifier: MIT

package adscodec

import (
	"fmt"
	"math"
)

// Symbol flags; a device may set others. The names of those that Beckhoff's header
// AdsDef.h does not have come from its .NET packages, by way of ads-client.
const (
	SymbolFlagPersistent       uint32 = 1 << 0
	SymbolFlagBitValue         uint32 = 1 << 1
	SymbolFlagReference        uint32 = 1 << 2
	SymbolFlagTypeGUID         uint32 = 1 << 3
	SymbolFlagInterfacePointer uint32 = 1 << 4 // the address of a TcCOM interface
	SymbolFlagReadOnly         uint32 = 1 << 5
	SymbolFlagMethodAccess     uint32 = 1 << 6  // ADSSYMBOLFLAG_ITFMETHODACCESS
	SymbolFlagMethodDeref      uint32 = 1 << 7  // ADSSYMBOLFLAG_METHODDEREF
	SymbolFlagsContext         uint32 = 0xF00   // four bits; see [Symbol.Context]
	SymbolFlagAttributes       uint32 = 1 << 12 // the entry has attributes
	SymbolFlagStatic           uint32 = 1 << 13
	SymbolFlagInitOnReset      uint32 = 1 << 14 // a persistent value that a reset does not restore
	SymbolFlagExtended         uint32 = 1 << 15 // the entry has ExtendedFlags
)

// Flags in [Symbol].ExtendedFlags; a device may set others.
const (
	SymbolExtendedPointer             uint32 = 1 << 0 // a pointer of the PLC
	SymbolExtendedRedundancyIgnore    uint32 = 1 << 1 // not compared between redundant controllers
	SymbolExtendedRefactorInfo        uint32 = 1 << 2 // the entry has earlier names, which this package does not read
	SymbolExtendedOnlineChangePointer uint32 = 1 << 3 // a pointer or reference that an online change adapts
	SymbolExtendedVariant             uint32 = 1 << 4 // a VARIANT
)

// ExtendedFlagsUnknown is in the ExtendedFlags of a [Symbol] or a [DataType] when the
// device says that there are some, and they could not be read. All the bits are set, so
// a test for one that matters finds it.
const ExtendedFlagsUnknown uint32 = math.MaxUint32

// Symbol is an entry of the symbol table of a device.
type Symbol struct {
	Name     string // such as "Main.counter"
	Type     string // such as "INT" or "STRING(80)"
	Comment  string
	Group    uint32 // index group
	Offset   uint32 // index offset
	Size     uint32 // in bytes
	DataType uint32 // ADS data type ID; see [DataTypeID]
	Flags    uint32 // SymbolFlag bits
	TypeGUID GUID   // of the type; zero when the device does not send one
	// Attributes of the declaration. It is nil when a device sends them in a form
	// that this package cannot read, although SymbolFlagAttributes is set.
	Attributes []Attribute
	// ExtendedFlags are SymbolExtended bits. They are there with SymbolFlagExtended.
	ExtendedFlags uint32
}

// Context returns the number of the task context of a symbol, which is in its flags. In
// Beckhoff's .NET packages, 0 is the default task, and a notification of any other context
// uses a mode "in context", such as [TransCyclicInContext].
func (s Symbol) Context() int { return int(s.Flags & SymbolFlagsContext >> 8) }

// address reports whether a flag says that the value is an address.
func (s Symbol) address() error {
	if f := s.Flags & symbolFlagsAddress; f != 0 {
		return unsupported("%s is flagged as an address: %#x", s.Name, f)
	}
	switch f := s.ExtendedFlags & (SymbolExtendedPointer | SymbolExtendedOnlineChangePointer); {
	case s.ExtendedFlags == ExtendedFlagsUnknown:
		return unsupported("%s can be an address: its extended flags could not be read", s.Name)
	case f != 0:
		return unsupported("%s is flagged as an address: extended flags %#x", s.Name, f)
	}
	return nil
}

// symbolFlagsData are the bits that announce data behind the texts: a GUID,
// attributes, more flags, and in the upper half the number of dimensions of an
// array.
const symbolFlagsData = SymbolFlagTypeGUID | SymbolFlagAttributes | SymbolFlagExtended | 0xFFFF<<16

const symbolFixed = 30

// Append appends the encoded entry to b. Of the data that flags can announce
// behind the texts, it writes the GUID of the type, the attributes and the extended
// flags, and clears the flags of the rest. It fails with [ErrUnsupportedType] for
// attributes or extended flags that could not be read.
func (s Symbol) Append(b []byte) ([]byte, error) { return s.append(b, 0) }

// known reports why the entry cannot be written, whatever its texts are.
func (s Symbol) known() error {
	if s.Flags&SymbolFlagAttributes != 0 && s.Attributes == nil {
		return fmt.Errorf("%s: %w", s.Name, unsupported("its attributes could not be read"))
	}
	if s.ExtendedFlags == ExtendedFlagsUnknown {
		return fmt.Errorf("%s: %w", s.Name, unsupported("its extended flags could not be read"))
	}
	return nil
}

func (s Symbol) append(b []byte, page CodePage) ([]byte, error) {
	if err := s.known(); err != nil {
		return nil, err
	}
	flags := s.Flags &^ symbolFlagsData
	var guid, attributes, extended []byte
	if s.Flags&SymbolFlagExtended != 0 || s.ExtendedFlags != 0 {
		flags |= SymbolFlagExtended
		extended = le.AppendUint32(nil, s.ExtendedFlags&^SymbolExtendedRefactorInfo)
	}
	if s.TypeGUID != (GUID{}) {
		flags |= SymbolFlagTypeGUID
		guid = s.TypeGUID[:]
	}
	if len(s.Attributes) > 0 {
		flags |= SymbolFlagAttributes
		var err error
		if attributes, err = appendAttributes(nil, s.Attributes, page); err != nil {
			return nil, err
		}
	}
	var texts [3][]byte
	var lengths [3]uint16
	total := symbolFixed + len(guid) + len(attributes) + len(extended)
	for i, t := range []string{s.Name, s.Type, s.Comment} {
		enc, err := page.encode(t)
		if err != nil {
			return nil, err
		}
		n := len(enc)
		if n > 0xFFFF {
			return nil, malformed("symbol text of %d bytes, want 65535 or less", n)
		}
		texts[i], lengths[i] = enc, uint16(n)
		total += n + 1
	}
	for _, v := range []uint32{uint32(total), s.Group, s.Offset, s.Size, s.DataType, flags} {
		b = le.AppendUint32(b, v)
	}
	for _, n := range lengths {
		b = le.AppendUint16(b, n)
	}
	for _, t := range texts {
		b = append(append(b, t...), 0)
	}
	return append(append(append(b, guid...), attributes...), extended...), nil
}

// ParseSymbol decodes the entry at the start of b and returns the bytes after
// it. Fields a device adds at the end of an entry are skipped.
func ParseSymbol(b []byte) (Symbol, []byte, error) { return CodePage(0).ParseSymbol(b) }

// ParseSymbol is the function [ParseSymbol] with this code page.
func (p CodePage) ParseSymbol(b []byte) (Symbol, []byte, error) {
	if len(b) < symbolFixed {
		return Symbol{}, nil, malformed("symbol entry of %d bytes, want %d or more", len(b), symbolFixed)
	}
	n := le.Uint32(b)
	if n < symbolFixed || uint64(n) > uint64(len(b)) {
		return Symbol{}, nil, malformed("symbol entry announces %d bytes, %d are left", n, len(b))
	}
	entry, rest := b[:n], b[n:]
	s := Symbol{Group: le.Uint32(entry[4:]), Offset: le.Uint32(entry[8:]), Size: le.Uint32(entry[12:]),
		DataType: le.Uint32(entry[16:]), Flags: le.Uint32(entry[20:])}
	texts := entry[symbolFixed:]
	for i, dst := range []*string{&s.Name, &s.Type, &s.Comment} {
		l := int(le.Uint16(entry[24+2*i:]))
		if len(texts) < l+1 || texts[l] != 0 {
			return Symbol{}, nil, malformed("symbol text %d of %d bytes does not end in the entry", i+1, l)
		}
		var err error
		if *dst, err = p.decode(texts[:l]); err != nil {
			return Symbol{}, nil, err
		}
		texts = texts[l+1:]
	}
	c := &cursor{b: texts, page: p}
	c.take(8 * uint64(s.Flags>>16))
	if s.Flags&SymbolFlagTypeGUID != 0 {
		copy(s.TypeGUID[:], c.take(16))
	}
	if s.Flags&SymbolFlagAttributes != 0 {
		s.Attributes = c.attributes()
	}
	if s.Flags&SymbolFlagExtended != 0 {
		s.ExtendedFlags = c.extended()
	}
	return s, rest, nil
}

// ParseSymbols decodes a whole symbol table, which must hold exactly count
// entries.
func ParseSymbols(b []byte, count uint32) ([]Symbol, error) {
	return CodePage(0).ParseSymbols(b, count)
}

// ParseSymbols is the function [ParseSymbols] with this code page.
func (p CodePage) ParseSymbols(b []byte, count uint32) ([]Symbol, error) {
	if uint64(count)*symbolFixed > uint64(len(b)) {
		return nil, malformed("%d symbols do not fit %d bytes", count, len(b))
	}
	out := make([]Symbol, 0, count)
	for ; count > 0; count-- {
		s, rest, err := p.ParseSymbol(b)
		if err != nil {
			return nil, err
		}
		out, b = append(out, s), rest
	}
	if len(b) > 0 {
		return nil, malformed("%d bytes after the last symbol", len(b))
	}
	return out, nil
}

// UploadInfo is the size of the symbol and type tables of a device.
type UploadInfo struct {
	Symbols, SymbolBytes uint32
	Types, TypeBytes     uint32
	MaxDynamicSymbols    uint32
	UsedDynamicSymbols   uint32

	// What follows is 0 when the device sends less than 64 bytes, as TwinCAT 2 does.

	InvalidDynamicSymbols uint32
	CodePage              CodePage // such as 1252
	Flags                 uint32   // UploadFlag bits
}

// Flags of [UploadInfo]. Beckhoff documents them without numbers in its .NET packages
// (SymbolUploadFlags); the numbers are those that TwinCAT 3 sends (observed) and that
// other clients use.
const (
	UploadFlag64Bit       uint32 = 1 << 0 // the addresses of the device have 8 bytes
	UploadFlagBaseTypes   uint32 = 1 << 1 // the type table has the elementary types
	UploadFlagUTF8Strings uint32 = 1 << 2 // every STRING is UTF-8; from TwinCAT 3.1.4026 on
)

// UploadInfoLen is the length of the longest upload information known. The
// server of Beckhoff's .NET packages refuses a Read of [GroupUploadInfo2] that
// asks for less (observed). The last 28 bytes are reserved.
const UploadInfoLen = 64

// Append appends the encoded information to b, [UploadInfoLen] bytes. Older devices
// send the first 24 of them, and the first 8 answer [GroupUploadInfo].
func (u UploadInfo) Append(b []byte) []byte {
	for _, v := range []uint32{u.Symbols, u.SymbolBytes, u.Types, u.TypeBytes, u.MaxDynamicSymbols, u.UsedDynamicSymbols, u.InvalidDynamicSymbols, uint32(u.CodePage), u.Flags} {
		b = le.AppendUint32(b, v)
	}
	return append(b, make([]byte, UploadInfoLen-36)...)
}

// ParseUploadInfo decodes the answer of [GroupUploadInfo] (8 bytes) or
// [GroupUploadInfo2] (24 bytes or, from TwinCAT 3, 64). Fields that are not there are 0.
func ParseUploadInfo(b []byte) (UploadInfo, error) {
	if len(b) != 8 && len(b) < 24 {
		return UploadInfo{}, malformed("upload information of %d bytes, want 8, 24 or more", len(b))
	}
	var f [9]uint32
	for i := range min(len(f), len(b)/4) {
		f[i] = le.Uint32(b[4*i:])
	}
	return UploadInfo{f[0], f[1], f[2], f[3], f[4], f[5], f[6], CodePage(f[7]), f[8]}, nil
}
