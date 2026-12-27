// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"fmt"
	"time"
)

// Index groups of the system service (AMS port [PortSystemService]) that are about
// the computer. The names of the last four are in Beckhoff's documentation, and
// the bytes are from AdsLib, tcads-rs and recordings.
const (
	GroupProductVersion uint32 = 160  // Read: a [ProductVersion]
	GroupStartProgram   uint32 = 500  // Write: a [ProgramStart]; offset 0, or [OffsetStartHidden]
	GroupTime           uint32 = 400  // Read and Write: a time, see [ParseFileTime]; from tcads-rs only
	GroupHostName       uint32 = 702  // Read: text
	GroupSharedCores    uint32 = 1200 // Write: 4 bytes, the number of cores; all bits set give them back

	OffsetStartHidden uint32 = 0x10000

	OffsetTimeLocal uint32 = 5 // what the clock of the device shows
	OffsetTimeUTC   uint32 = 7
)

// Device states of a write control to the system service with [StateShutdown],
// whose data is the time to wait in seconds, in 4 bytes. tcads-rs is the only source.
const (
	DeviceStateShutDown uint16 = 0
	DeviceStateRestart  uint16 = 1
)

// FileTimeLen is the length of an encoded time.
const FileTimeLen = 8

// AppendFileTime appends a time as a FILETIME of Windows: steps of 100 ns since 1601, in UTC.
func AppendFileTime(b []byte, t time.Time) ([]byte, error) {
	n := fileTime(t)
	if n == 0 {
		return nil, fmt.Errorf("%w: %v is before 1601, or too late", ErrValue, t)
	}
	return le.AppendUint64(b, n), nil
}

// ParseFileTime decodes such a time.
func ParseFileTime(b []byte) (time.Time, error) {
	if len(b) < FileTimeLen {
		return time.Time{}, malformed("time of %d bytes, want %d", len(b), FileTimeLen)
	}
	t := timeOfFile(le.Uint64(b))
	if t.IsZero() {
		return t, malformed("time %#x, which is none", le.Uint64(b))
	}
	return t, nil
}

// ProductVersionLen is the length of an encoded [ProductVersion].
const ProductVersionLen = 8

// ProductVersion is a version of TwinCAT, such as 3.1.4024.11.
type ProductVersion struct{ Major, Minor, Build, Revision uint16 }

func (v ProductVersion) String() string {
	return fmt.Sprintf("%d.%d.%d.%d", v.Major, v.Minor, v.Build, v.Revision)
}

// Append appends the encoded version. Each half has its lower part first, as in
// the version resource of a program for Windows.
func (v ProductVersion) Append(b []byte) []byte {
	b = le.AppendUint16(le.AppendUint16(b, v.Minor), v.Major)
	return le.AppendUint16(le.AppendUint16(b, v.Revision), v.Build)
}

// ParseProductVersion decodes a version.
func ParseProductVersion(b []byte) (ProductVersion, error) {
	if len(b) < ProductVersionLen {
		return ProductVersion{}, malformed("product version of %d bytes, want %d", len(b), ProductVersionLen)
	}
	return ProductVersion{Minor: le.Uint16(b), Major: le.Uint16(b[2:]), Revision: le.Uint16(b[4:]), Build: le.Uint16(b[6:])}, nil
}

// ProgramStart is a program to start on a device. AdsLib and tcads-rs send the lengths of the
// three texts, 4 bytes each and without the zero bytes, and then the texts, each with one.
type ProgramStart struct{ Path, Directory, Arguments string }

// MaxProgramStart is the most bytes of the texts of a [ProgramStart] together. It is a
// limit of this package.
const MaxProgramStart = 32 << 10

const programStartLen = 12

// Append appends the encoded request.
func (p ProgramStart) Append(b []byte) ([]byte, error) {
	if p.Path == "" || len(p.Path)+len(p.Directory)+len(p.Arguments) > MaxProgramStart {
		return nil, fmt.Errorf("%w: a program without a path, or with texts of more than %d bytes", ErrValue, MaxProgramStart)
	}
	texts := []string{p.Path, p.Directory, p.Arguments}
	for _, s := range texts {
		if !plainText(s) {
			return nil, fmt.Errorf("%w: a program has ASCII texts without a zero byte", ErrValue)
		}
		b = le.AppendUint32(b, uint32(len(s)))
	}
	for _, s := range texts {
		b = append(append(b, s...), 0)
	}
	return b, nil
}

// ParseProgramStart decodes a request, with the texts as the bytes that were sent. They need not be ASCII, and
// which code page they have is not in the request.
func ParseProgramStart(b []byte) (ProgramStart, error) {
	if len(b) < programStartLen || len(b) > programStartLen+MaxProgramStart+3 {
		return ProgramStart{}, malformed("a program to start of %d bytes", len(b))
	}
	var texts [3]string
	rest := b[programStartLen:]
	for i := range texts {
		n := le.Uint32(b[4*i:])
		if uint64(n) >= uint64(len(rest)) || bytes.IndexByte(rest, 0) != int(n) {
			return ProgramStart{}, malformed("a program to start with a text that does not have its length, or no zero byte behind it")
		}
		texts[i], rest = string(rest[:n]), rest[n+1:]
	}
	if texts[0] == "" || len(rest) > 0 {
		return ProgramStart{}, malformed("a program to start without a path, or with %d bytes behind the texts", len(rest))
	}
	return ProgramStart{texts[0], texts[1], texts[2]}, nil
}
