// SPDX-License-Identifier: MIT

package adscodec

import (
	"math"
	"math/bits"
	"time"
)

// The dates and times of TwinCAT are numbers of a unit. A date counts from 1970, and
// has no time zone: it is what the clock of the device shows. Beckhoff has two ranges
// for LDATE and LDT, 1677 to 2262 on one page and 1970 to 2554 on another, so a number
// with the highest bit is not taken for a date.

// decodeTime converts the number of a date or a time. A number stays one when it
// does not fit a time.Duration, or is no date or no time of day.
func (t valueType) decodeTime(n uint64) any {
	if t.kind == kindDuration {
		if d, ok := t.duration(n); ok {
			return d
		}
	} else if at, ok := t.time(n); ok {
		return at
	}
	return n
}

func (t valueType) duration(n uint64) (time.Duration, bool) {
	if n > math.MaxInt64 || time.Duration(n) > math.MaxInt64/t.unit || t.day && time.Duration(n) >= 24*time.Hour/t.unit {
		return 0, false
	}
	return time.Duration(n) * t.unit, true
}

func (t valueType) time(n uint64) (time.Time, bool) {
	if n > math.MaxInt64 || t.day && time.Duration(n)%(24*time.Hour/t.unit) != 0 {
		return time.Time{}, false
	}
	units, second := time.Duration(n), time.Second/t.unit
	return time.Unix(int64(units/second), int64(units%second*t.unit)).UTC(), true
}

// timeNumber returns the number for a time.Duration or a time.Time. It returns
// false when the type cannot hold it exactly.
func (t valueType) timeNumber(v any) (uint64, bool) {
	switch v := v.(type) {
	case time.Duration:
		return t.durationNumber(v)
	case time.Time:
		return t.dateNumber(v)
	}
	return 0, false
}

func (t valueType) durationNumber(v time.Duration) (uint64, bool) {
	if t.kind != kindDuration || v < 0 || v%t.unit != 0 || t.day && v >= 24*time.Hour {
		return 0, false
	}
	return uint64(v / t.unit), true
}

func (t valueType) dateNumber(v time.Time) (uint64, bool) {
	if t.kind != kindTime {
		return 0, false
	}
	year, month, day := v.Date()
	hour, minute, second := v.Clock()
	if t.day && (hour|minute|second|v.Nanosecond()) != 0 {
		return 0, false
	}
	seconds := time.Date(year, month, day, hour, minute, second, 0, time.UTC).Unix()
	if seconds < 0 || v.Nanosecond()%int(t.unit) != 0 {
		return 0, false
	}
	high, low := bits.Mul64(uint64(seconds), uint64(time.Second/t.unit))
	n, carry := bits.Add64(low, uint64(v.Nanosecond())/uint64(t.unit), 0)
	return n, high|carry == 0 && n <= math.MaxInt64
}
