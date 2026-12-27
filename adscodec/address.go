// SPDX-License-Identifier: MIT

package adscodec

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Index groups of the memory of a PLC runtime and of the process image, for Read, Write
// and notifications. The offset counts bytes, or bits for a group of bits: 8 times the
// number of the byte, and the number of the bit. The inputs start at byte 0x1F400 and the
// outputs at 0x3E800; [ParseAddress] adds that. A group with a size has it at offset 0, as
// a uint32.
const (
	GroupMemory     uint32 = 0x4020 // %M
	GroupMemoryBit  uint32 = 0x4021 // %MX: a byte, 0 or 1
	GroupMemorySize uint32 = 0x4025
	GroupRetain     uint32 = 0x4030 // the retain data
	GroupRetainSize uint32 = 0x4035
	GroupData       uint32 = 0x4040 // the data of the program
	GroupDataSize   uint32 = 0x4045
	GroupDataBit0   uint32 = 0x4048 // bit 0 of a byte of GroupData; the next seven groups have the others

	GroupInput      uint32 = 0xF020 // %I
	GroupInputBit   uint32 = 0xF021 // %IX
	GroupInputSize  uint32 = 0xF025
	GroupOutput     uint32 = 0xF030 // %Q
	GroupOutputBit  uint32 = 0xF031 // %QX
	GroupOutputSize uint32 = 0xF035
)

// Index groups for the whole process image. Beckhoff names them, but does not document
// what a request has to have, so nothing in this module sends one: use the bytes that the
// documentation of your device gives. A server can have a handler for them.
const (
	GroupInputClear    uint32 = 0xF040 // sets the inputs to 0
	GroupOutputClear   uint32 = 0xF050 // sets the outputs to 0
	GroupImageExchange uint32 = 0xF060 // reads inputs and writes outputs
	GroupImageWatchdog uint32 = 0xF064 // of the outputs
)

// Where the process image starts in its groups, in bytes.
const (
	inputBase  = 0x1F400
	outputBase = 0x3E800
)

// Address is a place in the memory of a PLC or in the process image.
type Address struct {
	Group  uint32
	Offset uint32
	Size   int // in bytes; 1 for a bit, which is a byte with 0 or 1
}

// ParseAddress returns the place of an address as a PLC program has it: "%MW10", "%IX2.7",
// "%qb0". The number is always that of a byte, whatever the size is: %MW2 has the bytes 2
// and 3, and %MB3 is one of them. X stands for a bit, B, W, D and L for 1, 2, 4 and 8
// bytes.
func ParseAddress(s string) (Address, error) {
	fail := func(why string) (Address, error) {
		return Address{}, fmt.Errorf("%w: address %q: %s", ErrValue, s, why)
	}
	up := strings.ToUpper(s)
	if len(up) < 4 || up[0] != '%' {
		return fail("want one such as %MW10 or %IX2.7")
	}
	var group uint32
	var base uint64
	switch up[1] {
	case 'M':
		group = GroupMemory
	case 'I':
		group, base = GroupInput, inputBase
	case 'Q':
		group, base = GroupOutput, outputBase
	default:
		return fail("the area is none of I, Q and M")
	}
	size, isBit := map[byte]int{'X': 1, 'B': 1, 'W': 2, 'D': 4, 'L': 8}[up[2]], up[2] == 'X'
	if size == 0 {
		return fail("the size is none of X, B, W, D and L")
	}
	number, place, dotted := strings.Cut(up[3:], ".")
	if dotted != isBit {
		return fail("a bit, and nothing else, has a dot and a number from 0 to 7")
	}
	at, err := strconv.ParseUint(number, 10, 32)
	if err != nil {
		return fail("the number is not right")
	}
	a := Address{group, 0, size}
	if at += base; !isBit {
		if at > math.MaxUint32 {
			return fail("the number is too large")
		}
		a.Offset = uint32(at)
		return a, nil
	}
	n, err := strconv.ParseUint(place, 10, 8)
	if err != nil || n > 7 {
		return fail("a bit has a number from 0 to 7")
	}
	if at > math.MaxUint32/8 {
		return fail("the number is too large")
	}
	a.Offset = uint32(at)
	a, _ = a.Bit(int(n))
	return a, nil
}

// Bit returns the place of one bit, 0 to 7, of the first byte of a. It returns false when
// the group has no bits that can be accessed on their own.
func (a Address) Bit(n int) (Address, bool) {
	if n < 0 || n > 7 {
		return Address{}, false
	}
	switch a.Group {
	case GroupMemory, GroupInput, GroupOutput:
		if a.Offset > math.MaxUint32/8 {
			return Address{}, false
		}
		return Address{a.Group + 1, 8*a.Offset + uint32(n), 1}, true
	case GroupData:
		return Address{GroupDataBit0 + uint32(n), a.Offset, 1}, true
	}
	return Address{}, false
}
