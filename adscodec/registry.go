// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"fmt"
)

// RegistryRoot is a part of the registry of Windows that the system service
// (AMS port [PortSystemService]) reaches. The numbers of the requests are in the
// source of AdsLib.
type RegistryRoot uint8

// Roots of the registry.
const (
	RegistryLocalMachine RegistryRoot = iota
	RegistryCurrentUser
	RegistryClassesRoot
	registryRoots
)

// Index groups of the registry, of [RegistryLocalMachine]. Those of the other
// roots follow them.
const (
	GroupRegistry       uint32 = 200 // see [RegistryRoot.Group]
	GroupRegistryDelete uint32 = 206 // see [RegistryRoot.DeleteGroup]

	// OffsetRegistryKeys and OffsetRegistryValues are the index offsets of the
	// first key or value below a key: a ReadWrite with the path as data. The
	// others follow, up to the answer [CodeNotFound].
	OffsetRegistryKeys   uint32 = 0
	OffsetRegistryValues uint32 = 0xC000_0000
)

func (r RegistryRoot) valid() bool { return r < registryRoots }

// Group returns the index group to read and write below a root.
func (r RegistryRoot) Group() uint32 { return GroupRegistry + uint32(r) }

// DeleteGroup returns the index group to delete a key below a root.
func (r RegistryRoot) DeleteGroup() uint32 { return GroupRegistryDelete + uint32(r) }

func (r RegistryRoot) String() string {
	names := [...]string{"HKEY_LOCAL_MACHINE", "HKEY_CURRENT_USER", "HKEY_CLASSES_ROOT"}
	if r.valid() {
		return names[r]
	}
	return fmt.Sprintf("RegistryRoot(%d)", uint8(r))
}

// RegistryType is the type of a [RegistryValue].
type RegistryType uint32

// Types of the registry of Windows whose data have an established layout.
const (
	RegistryNone         RegistryType = 0
	RegistryString       RegistryType = 1
	RegistryExpandString RegistryType = 2 // with names of environment variables
	RegistryBinary       RegistryType = 3
	RegistryDWord        RegistryType = 4  // 4 bytes, little-endian
	RegistryMultiString  RegistryType = 7  // texts that each end with a zero byte, and one more zero byte
	RegistryQWord        RegistryType = 11 // 8 bytes, little-endian
)

// RegistryValue is a named value below a key.
type RegistryValue struct {
	Name string // empty for the default value of the key
	Type RegistryType
	Data []byte
}

// Uint returns the number of a value of the type [RegistryDWord] or
// [RegistryQWord].
func (v RegistryValue) Uint() (uint64, bool) {
	switch {
	case v.Type == RegistryDWord && len(v.Data) == 4:
		return uint64(le.Uint32(v.Data)), true
	case v.Type == RegistryQWord && len(v.Data) == 8:
		return le.Uint64(v.Data), true
	}
	return 0, false
}

// Texts returns the text of a value of the type [RegistryString] or
// [RegistryExpandString], or the texts of a [RegistryMultiString]. Their encoding
// is not known, other than that ASCII has a byte for each character.
func (v RegistryValue) Texts() ([][]byte, bool) {
	switch v.Type {
	case RegistryString, RegistryExpandString:
		text, _, _ := bytes.Cut(v.Data, []byte{0})
		return [][]byte{bytes.Clone(text)}, true
	case RegistryMultiString:
		var all [][]byte
		for rest := v.Data; len(rest) > 0 && rest[0] != 0; {
			var text []byte
			text, rest, _ = bytes.Cut(rest, []byte{0})
			all = append(all, bytes.Clone(text))
		}
		return all, true
	}
	return nil, false
}

// Check reports whether the data fit the type, for a value that is to be written.
func (v RegistryValue) Check() error {
	ok := false
	switch v.Type {
	case RegistryNone, RegistryBinary:
		ok = true
	case RegistryDWord, RegistryQWord:
		_, ok = v.Uint()
	case RegistryString, RegistryExpandString:
		ok = len(v.Data) > 0 && bytes.IndexByte(v.Data, 0) == len(v.Data)-1 && plainText(string(v.Data[:len(v.Data)-1]))
	case RegistryMultiString:
		texts, _ := v.Texts()
		n := 1
		for _, t := range texts {
			n += len(t) + 1
			if !plainText(string(t)) {
				return fmt.Errorf("%w: registry text with other characters than ASCII", ErrValue)
			}
		}
		ok = n == len(v.Data) && v.Data[n-1] == 0
	default:
		return fmt.Errorf("%w: registry type %d", ErrValue, v.Type)
	}
	if !ok {
		return fmt.Errorf("%w: %d bytes do not fit registry type %d", ErrValue, len(v.Data), v.Type)
	}
	return nil
}

// AppendRegistryName appends the path of a key, or the name of a value, with its
// zero byte. It must be ASCII, because no source tells the encoding.
func AppendRegistryName(b []byte, name string) ([]byte, error) {
	if !plainText(name) {
		return nil, fmt.Errorf("%w: a registry name is ASCII without a zero byte", ErrValue)
	}
	return append(append(b, name...), 0), nil
}

// Append appends the value as the answer to a request for the values of a key.
func (v RegistryValue) Append(b []byte) ([]byte, error) {
	b, err := AppendRegistryName(b, v.Name)
	if err != nil {
		return nil, err
	}
	return append(le.AppendUint32(b, uint32(v.Type)), v.Data...), nil
}

// ParseRegistryValue decodes what [RegistryValue.Append] makes.
func ParseRegistryValue(b []byte) (RegistryValue, error) {
	name, rest, ok := bytes.Cut(b, []byte{0})
	if !ok || len(rest) < 4 {
		return RegistryValue{}, malformed("registry value of %d bytes, without a name, or without a type", len(b))
	}
	return RegistryValue{string(name), RegistryType(le.Uint32(rest)), bytes.Clone(rest[4:])}, nil
}

// AppendRegistryWrite appends the data of a request to write a value below a key.
func AppendRegistryWrite(b []byte, key string, v RegistryValue) ([]byte, error) {
	if err := v.Check(); err != nil {
		return nil, err
	}
	b, err := AppendRegistryName(b, key)
	if err != nil {
		return nil, err
	}
	return v.Append(b)
}

// ParseRegistryWrite decodes the data of such a request.
func ParseRegistryWrite(b []byte) (key string, v RegistryValue, err error) {
	name, rest, ok := bytes.Cut(b, []byte{0})
	if !ok {
		return "", v, malformed("registry write without the end of the key")
	}
	v, err = ParseRegistryValue(rest)
	return string(name), v, err
}
