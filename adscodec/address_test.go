// SPDX-License-Identifier: MIT

package adscodec

import (
	"errors"
	"math"
	"testing"
)

func TestParseAddress(t *testing.T) {
	for s, want := range map[string]Address{
		"%MB3": {0x4020, 3, 1}, "%MW10": {0x4020, 10, 2}, "%md48": {0x4020, 48, 4}, "%ML8": {0x4020, 8, 8}, "%MX7.5": {0x4021, 61, 1},
		"%IB0": {0xF020, 0x1F400, 1}, "%IX0.0": {0xF021, 0xFA000, 1}, "%QB0": {0xF030, 0x3E800, 1}, "%QX0.0": {0xF031, 0x1F4000, 1}, "%QX1.7": {0xF031, 0x1F400F, 1},
		"%MB4294967295": {0x4020, math.MaxUint32, 1}, "%MX536870911.7": {0x4021, math.MaxUint32, 1},
	} {
		if got, err := ParseAddress(s); err != nil || got != want {
			t.Errorf("%s: %+v, %v", s, got, err)
		}
	}
	for _, s := range []string{"", "%MW", "MW10", "%XW1", "%MZ1", "%M10", "%MW1.2", "%MX1", "%MX1.8", "%MX1.", "%MX1.-1", "%MW-1", "%MW+1", "%MW1x", "%IB4294967295", "%MB4294967296", "%MX536870912.0"} {
		if got, err := ParseAddress(s); !errors.Is(err, ErrValue) {
			t.Errorf("%s: %+v, %v", s, got, err)
		}
	}
	if a, ok := (Address{GroupData, 5, 4}).Bit(3); !ok || a != (Address{0x404B, 5, 1}) {
		t.Error(a, ok)
	}
	for _, c := range []struct {
		a   Address
		bit int
	}{{Address{GroupMemory, 0, 1}, 8}, {Address{GroupMemory, 0, 1}, -1}, {Address{GroupRetain, 0, 1}, 0}, {Address{GroupMemory, math.MaxUint32, 1}, 0}} {
		if a, ok := c.a.Bit(c.bit); ok {
			t.Errorf("%+v: %+v", c, a)
		}
	}
}
