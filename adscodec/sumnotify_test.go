// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestSumNotifications(t *testing.T) {
	items := []AddNotificationRequest{
		{Group: 0x4020, Offset: 1, Length: 2, Mode: TransOnChange, MaxDelay: time.Millisecond, Cycle: 10 * time.Millisecond},
		{Group: 0xF005, Offset: 7, Length: 4, Mode: TransCyclic, Cycle: time.Second},
	}
	b, err := AppendSumAddNotificationRequest(nil, items)
	first, second := "20400000 01000000 02000000 04000000 10270000 a0860100", "05f00000 07000000 04000000 03000000 00000000 80969800"
	reserved := "00000000 00000000 00000000 00000000"
	if want := unhex(t, first+reserved+second+reserved); err != nil || !bytes.Equal(b, want) {
		t.Errorf("%x, %v", b, err)
	}
	if got, err := ParseSumAddNotificationRequest(b, 2); err != nil || !reflect.DeepEqual(got, items) {
		t.Error(got, err)
	}
	if _, err := AppendSumAddNotificationRequest(nil, []AddNotificationRequest{{Cycle: -1}}); !errors.Is(err, ErrMalformed) {
		t.Error(err)
	}
	results := []SumHandle{{Handle: 5}, {Code: CodeInvalidIndexGroup}}
	answer := AppendSumHandles(nil, results)
	if want := unhex(t, "00000000 05000000 02070000 00000000"); !bytes.Equal(answer, want) {
		t.Errorf("%x", answer)
	}
	answer[12] = 9 // the handle of an item that failed says nothing
	if got, err := ParseSumHandles(answer, 2); err != nil || !reflect.DeepEqual(got, results) || got[0].Err() != nil || !errors.Is(got[1].Err(), CodeInvalidIndexGroup) {
		t.Error(got, err)
	}
	handles := AppendSumDeleteNotificationRequest(nil, []uint32{5, 6})
	if want := unhex(t, "05000000 06000000"); !bytes.Equal(handles, want) {
		t.Errorf("%x", handles)
	}
	if got, err := ParseSumDeleteNotificationRequest(handles, 2); err != nil || !reflect.DeepEqual(got, []uint32{5, 6}) {
		t.Error(got, err)
	}
	for name, err := range map[string]error{
		"without reserved": second2(ParseSumAddNotificationRequest(unhex(t, first+second), 2)),
		"nothing":          second2(ParseSumAddNotificationRequest(nil, 0)),
		"absurd number":    second2(ParseSumAddNotificationRequest(b, 1<<32-1)),
		"no handles":       second2(ParseSumDeleteNotificationRequest(nil, 0)),
		"too many handles": second2(ParseSumDeleteNotificationRequest(handles, 3)),
		"half an answer":   second2(ParseSumHandles(answer[:12], 2)),
		"answer for more":  second2(ParseSumHandles(answer, 1)),
		"negative":         second2(ParseSumHandles(nil, -1)),
	} {
		if !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func second2[T any](_ T, err error) error { return err }

func FuzzParseSumNotifications(f *testing.F) {
	b, _ := AppendSumAddNotificationRequest(nil, []AddNotificationRequest{{Group: 0x4020, Offset: 1, Length: 2, Mode: TransOnChange}})
	f.Add(uint32(1), b)
	f.Add(uint32(2), AppendSumHandles(nil, []SumHandle{{Handle: 5}, {Code: 1}}))
	f.Fuzz(func(t *testing.T, n uint32, b []byte) {
		if items, err := ParseSumAddNotificationRequest(b, n); err == nil {
			again, err := AppendSumAddNotificationRequest(nil, items)
			if err != nil {
				t.Fatalf("%x: %v", b, err)
			}
			if got, err := ParseSumAddNotificationRequest(again, n); err != nil || !reflect.DeepEqual(got, items) {
				t.Fatalf("%v became %v, %v", items, got, err)
			}
		}
		if handles, err := ParseSumDeleteNotificationRequest(b, n); err == nil && !bytes.Equal(AppendSumDeleteNotificationRequest(nil, handles), b) {
			t.Fatalf("delete %x", b)
		}
		if results, err := ParseSumHandles(b, int(n%64)); err == nil {
			for i, r := range results {
				if r.Err() != nil && r.Handle != 0 {
					t.Fatalf("item %d: %+v", i, r)
				}
			}
		}
	})
}
