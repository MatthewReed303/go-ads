// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"time"
)

// Index groups of the system service (AMS port [PortSystemService]). Beckhoff
// publishes the numbers and what they do, but not the bytes: those are in the
// source of AdsLib and ads-rs, see ADR 0009. Those of a file are ReadWrite
// requests.
const (
	GroupFileOpen          uint32 = 120 // offset: a [FileMode]; data: the path; answer: a handle
	GroupFileClose         uint32 = 121 // offset: the handle
	GroupFileRead          uint32 = 122 // offset: the handle; answer: the next bytes, none at the end
	GroupFileWrite         uint32 = 123 // offset: the handle; data: the bytes
	GroupFileDelete        uint32 = 131 // offset: a [FileMode]; data: the path
	GroupFileRename        uint32 = 132 // offset: a [FileMode]; data: see [AppendFileRename]
	GroupFileFind          uint32 = 133 // offset: a [FileRoot] and data: a pattern, then the handle and no data; answer: a [FileEntry]
	GroupSystemState       uint32 = 240 // Read: a [SystemState]
	GroupTargetDescription uint32 = 700 // Read, offset 1: XML text, and the offsets below; seen, not published

	OffsetTargetPlatform uint32 = 4 // text; from ads-rs, as the next one
	OffsetTargetProject  uint32 = 7 // text, the name of the project that is active
)

// FileRoot says what a path is relative to.
type FileRoot uint32

// File roots. Beckhoff has more, which are reserved or add an extension.
const (
	FileRootGeneric FileRoot = 1 // the path as it is
	FileRootBoot    FileRoot = 4 // the boot directory of TwinCAT
)

// FileMode is how a file is opened, with its [FileRoot] in the upper half.
type FileMode uint32

// File modes. One of the first three, FileModePlus or not, and FileModeBinary or
// FileModeText.
const (
	FileModeRead   FileMode = 1 << 0
	FileModeWrite  FileMode = 1 << 1 // empties a file that exists
	FileModeAppend FileMode = 1 << 2
	FileModePlus   FileMode = 1 << 3 // read and write
	FileModeBinary FileMode = 1 << 4
	FileModeText   FileMode = 1 << 5

	// These have names in AdsLib and no published meaning.
	FileModeEnsureDir FileMode = 1 << 6
	FileModeEnableDir FileMode = 1 << 7 // sent to delete and to rename
	FileModeOverwrite FileMode = 1 << 8 // of a rename: replace a file that exists
)

// WithRoot returns m for a path that is relative to r.
func (m FileMode) WithRoot(r FileRoot) FileMode { return m&0xFFFF | FileMode(r)<<16 }

// Root returns the root in m. It is 0 when there is none, as in what AdsLib and
// ads-rs send.
func (m FileMode) Root() FileRoot { return FileRoot(m >> 16) }

// MaxFilePath is the most bytes of a path, the length that Beckhoff gives for a
// T_MaxString.
const MaxFilePath = 255

// CheckFilePath reports a path that is not sent: an empty or too long one, or
// one with anything but printable ASCII, since no source gives the encoding.
// The characters * and ? are for a pattern only.
func CheckFilePath(path string, pattern bool) error {
	switch {
	case path == "":
		return fmt.Errorf("%w: no path", ErrValue)
	case len(path) > MaxFilePath:
		return fmt.Errorf("%w: a path of %d bytes, want %d or fewer", ErrValue, len(path), MaxFilePath)
	case !pattern && strings.ContainsAny(path, "*?"):
		return fmt.Errorf("%w: a path with * or ?", ErrValue)
	}
	for i := range len(path) {
		if path[i] < 0x20 || path[i] > 0x7E {
			return fmt.Errorf("%w: byte %d of the path is not printable ASCII", ErrValue, i)
		}
	}
	return nil
}

// AppendFileRename appends the data of a rename: both paths, each with a zero
// byte.
func AppendFileRename(b []byte, from, to string) []byte {
	b = append(append(b, from...), 0)
	return append(append(b, to...), 0)
}

// ParseFileRename decodes the data of a rename.
func ParseFileRename(b []byte) (from, to string, err error) {
	first, rest, one := bytes.Cut(b, []byte{0})
	second, rest, two := bytes.Cut(rest, []byte{0})
	if !one || !two || len(rest) > 0 {
		return "", "", malformed("rename without two paths that each end with a zero byte")
	}
	return string(first), string(second), nil
}

// FileEntryLen is the length of an encoded [FileEntry], with two bytes of
// padding at the end that a device may leave out.
const FileEntryLen = 324

const (
	fileNameAt  = 48
	fileNameLen = 260

	attributeReadOnly  = 0x01
	attributeDirectory = 0x10
)

// FileEntry is a file or directory that a search found: a handle for the next
// one, and the fields of a WIN32_FIND_DATA.
type FileEntry struct {
	Handle     uint32
	Attributes uint32 // as in Windows; see IsDir
	Created    time.Time
	Accessed   time.Time
	Modified   time.Time
	Size       uint64

	// Name has the bytes of the device. Their encoding is not published.
	Name []byte
}

// IsDir reports whether the entry is a directory.
func (e FileEntry) IsDir() bool { return e.Attributes&attributeDirectory != 0 }

// FileAttributes returns the attributes for a file.
func FileAttributes(directory, readOnly bool) uint32 {
	var a uint32
	if directory {
		a |= attributeDirectory
	}
	if readOnly {
		a |= attributeReadOnly
	}
	return a
}

// Append appends the encoded entry to b.
func (e FileEntry) Append(b []byte) ([]byte, error) {
	if len(e.Name) == 0 || len(e.Name) >= fileNameLen || bytes.IndexByte(e.Name, 0) >= 0 {
		return nil, fmt.Errorf("%w: file name of %d bytes, or with a zero byte", ErrValue, len(e.Name))
	}
	start := len(b)
	b = le.AppendUint32(b, e.Handle)
	b = le.AppendUint32(b, e.Attributes)
	for _, t := range []time.Time{e.Created, e.Accessed, e.Modified} {
		b = le.AppendUint64(b, fileTime(t))
	}
	b = le.AppendUint32(b, uint32(e.Size>>32))
	b = le.AppendUint32(b, uint32(e.Size&math.MaxUint32))
	b = le.AppendUint64(b, 0) // reserved
	b = append(b, e.Name...)
	return append(b, make([]byte, start+FileEntryLen-len(b))...), nil
}

// ParseFileEntry decodes an entry.
func ParseFileEntry(b []byte) (FileEntry, error) {
	if len(b) < FileEntryLen-2 || len(b) > FileEntryLen {
		return FileEntry{}, malformed("file entry of %d bytes, want %d", len(b), FileEntryLen)
	}
	name, _, _ := bytes.Cut(b[fileNameAt:fileNameAt+fileNameLen], []byte{0})
	if len(name) == 0 {
		return FileEntry{}, malformed("file entry without a name")
	}
	return FileEntry{
		Handle:     le.Uint32(b),
		Attributes: le.Uint32(b[4:]),
		Created:    timeOfFile(le.Uint64(b[8:])),
		Accessed:   timeOfFile(le.Uint64(b[16:])),
		Modified:   timeOfFile(le.Uint64(b[24:])),
		Size:       uint64(le.Uint32(b[32:]))<<32 | uint64(le.Uint32(b[36:])),
		Name:       bytes.Clone(name),
	}, nil
}

// A FILETIME counts 100 ns since 1601. 0 stands for no time.
const (
	fileTicks    = int64(time.Second / 100) // of 100 ns in a second
	fileTimeUnix = 11_644_473_600           // seconds from 1601 to 1970
)

func fileTime(t time.Time) uint64 {
	s := t.Unix() + fileTimeUnix
	if t.IsZero() || s < 0 || s >= math.MaxInt64/fileTicks {
		return 0
	}
	return uint64(s*fileTicks + int64(t.Nanosecond())/100)
}

func timeOfFile(n uint64) time.Time {
	if n == 0 || n > math.MaxInt64 {
		return time.Time{}
	}
	return time.Unix(int64(n)/fileTicks-fileTimeUnix, int64(n)%fileTicks*100).UTC()
}

// SystemStateLen is the length of an encoded [SystemState].
const SystemStateLen = 16

// SystemState is the state of the system service. The fields are those of
// AdsLib, which calls it AdsSysServState; ads-client saw it with TwinCAT
// 3.1.4022 and later.
type SystemState struct {
	DeviceState
	RestartIndex uint16 // another one after each start; see [SystemState.RestartedSince]
	Version      uint8  // of TwinCAT
	Revision     uint8
	Build        uint16
	Platform     uint8
	OS           uint8
	Flags        SystemFlags
}

// SystemFlags are the flags of a [SystemState]. Their meaning is from the source of
// ads-client and AdsLib, and not published. A flag without a name keeps its number.
type SystemFlags uint16

// System flags.
const (
	SystemRouterOnly  SystemFlags = 1 << 0 // the router runs, and TwinCAT does not
	SystemRedundant   SystemFlags = 1 << 1 // one of two controllers
	SystemPrimary     SystemFlags = 1 << 2 // the first of them
	SystemActive      SystemFlags = 1 << 4 // the one that controls
	SystemDataFolder  SystemFlags = 1 << 5
	SystemInOperation SystemFlags = 1 << 6
	SystemSuspended   SystemFlags = 1 << 7
	systemStarts      SystemFlags = 0xF << 8
	systemStartsAt                = 8
)

// Starts returns the number of starts that newer versions count in four of the flags,
// from 1 to 15 and then from 1 again, as AdsLib reads them. 0 means that the device does
// not have it. ads-client takes the lowest of the four for something else.
func (f SystemFlags) Starts() int { return int(f & systemStarts >> systemStartsAt) }

// Names returns the names of the flags that are set, for people. One without a name is
// a number such as "0x1000". The number of starts is not in it.
func (f SystemFlags) Names() []string {
	return flagNames(uint32(f&^systemStarts), []string{"router-only", "redundant", "primary", "", "active", "data-folder", "in-operation", "suspended"})
}

// flagNames returns a name for each bit, from the lowest one on.
func flagNames(v uint32, names []string) []string {
	var out []string
	for i := range 32 {
		bit := uint32(1) << i
		switch {
		case v&bit == 0:
		case i < len(names) && names[i] != "":
			out = append(out, names[i])
		default:
			out = append(out, fmt.Sprintf("%#x", bit))
		}
	}
	return out
}

// CountsStarts reports whether the device tells about its starts at all. Some do with
// the index and others with the flags.
func (s SystemState) CountsStarts() bool { return s.RestartIndex != 0 || s.Flags.Starts() != 0 }

// RestartedSince reports whether TwinCAT started between an earlier state and s: the
// index is another one, or the number in the flags is, when both have one.
func (s SystemState) RestartedSince(earlier SystemState) bool {
	a, b := s.Flags.Starts(), earlier.Flags.Starts()
	return s.RestartIndex != earlier.RestartIndex || a != 0 && b != 0 && a != b
}

// Append appends the encoded state to b.
func (s SystemState) Append(b []byte) []byte {
	b = s.DeviceState.Append(b)
	b = le.AppendUint16(b, s.RestartIndex)
	b = append(b, s.Version, s.Revision)
	b = le.AppendUint16(b, s.Build)
	b = append(b, s.Platform, s.OS)
	b = le.AppendUint16(b, uint16(s.Flags))
	return append(b, 0, 0)
}

// ParseSystemState decodes a state.
func ParseSystemState(b []byte) (SystemState, error) {
	if len(b) != SystemStateLen {
		return SystemState{}, malformed("system state of %d bytes, want %d", len(b), SystemStateLen)
	}
	d, err := ParseDeviceState(b[:4])
	return SystemState{DeviceState: d, RestartIndex: le.Uint16(b[4:]), Version: b[6], Revision: b[7], Build: le.Uint16(b[8:]),
		Platform: b[10], OS: b[11], Flags: SystemFlags(le.Uint16(b[12:]))}, err
}
