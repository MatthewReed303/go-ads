// SPDX-License-Identifier: MIT

package capture_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/capture"
)

// plcValues are the values that the program of the recorded PLC gives its
// variables. The program is in ManualAdsDriverTest.java of Apache PLC4X, in the
// commit of the recording.
var plcValues = map[string]any{
	"BOOL": true, "BYTE": uint64(42), "WORD": uint64(42424), "DWORD": uint64(4242442424),
	"SINT": int64(-42), "USINT": uint64(42), "INT": int64(-2424), "UINT": uint64(42424), "DINT": int64(-242442424), "UDINT": uint64(4242442424),
	"LINT": int64(-4242442424242424242), "ULINT": uint64(4242442424242424242),
	"REAL": float64(float32(3.14159265359)), "LREAL": 2.71828182846,
	"TIME": 1234 * time.Millisecond, "LTIME": 1000*24*time.Hour + 15*time.Hour + 23*time.Minute + 12*time.Second + 34*time.Millisecond + 2*time.Microsecond + 44,
	"DATE":          time.Date(1978, 3, 28, 0, 0, 0, 0, time.UTC),
	"TIME_OF_DAY":   15*time.Hour + 36*time.Minute + 30*time.Second + 123*time.Millisecond,
	"TOD":           16*time.Hour + 17*time.Minute + 18*time.Second + 123*time.Millisecond,
	"DATE_AND_TIME": time.Date(1996, 5, 6, 15, 36, 30, 0, time.UTC), "DT": time.Date(1972, 3, 29, 0, 0, 0, 0, time.UTC),
	"STRING": "hurz", "WSTRING": "wolf",
}

// TestValues decodes what the PLC sent for each elementary type, alone and in
// sum reads, and compares it with the program of the PLC.
func TestValues(t *testing.T) {
	f, err := capture.Open(filepath.Join(corpus, "plc4x", "plc4x_twincat3_iec-types.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	all, _ := f.Exchanges()
	types := map[uint32]string{} // by handle
	alone, sums := map[string]int{}, map[string]int{}
	longer := 0
	check := func(frame int, handle uint32, b []byte, n map[string]int) {
		t.Helper()
		typ := types[handle]
		// PLC4X asks for more than a text has. The PLC gives all of it, and what is
		// behind the text is what was in its buffer: parts of other values.
		if size, err := adscodec.SizeOf(typ); err == nil && strings.HasSuffix(typ, "STRING") && len(b) > size {
			b = b[:size]
			longer++
		}
		v, err := adscodec.DecodeValue(typ, b)
		if at, ok := v.(time.Time); ok && err == nil {
			if want, ok := plcValues[typ].(time.Time); ok && at.Equal(want) {
				v = want
			}
		}
		if err != nil || typ == "" || v != plcValues[typ] {
			t.Errorf("frame %d: %s is %v, %v, want %v", frame, typ, v, err, plcValues[typ])
		}
		n[typ]++
		again, err := adscodec.EncodeValue(typ, v)
		end := len(b)
		if typ == "WSTRING" { // behind the end is the rest of an earlier text
			end = len("wolf\x00") * 2
		}
		if err != nil || len(again) != len(b) || string(again[:end]) != string(b[:end]) {
			t.Errorf("frame %d: %s encoded again is %x, %v, want %x", frame, typ, again, err, b)
		}
	}
	for _, x := range all {
		request, answer := x.Request.Data[capture.HeaderLen:], x.Response.Data[capture.HeaderLen:]
		if x.Request.Data[22] == byte(adscodec.CmdRead) {
			r, err := adscodec.ParseReadRequest(request)
			if err != nil || r.Group != adscodec.GroupValueByHandle || len(answer) != 8+int(r.Length) {
				t.Fatalf("frame %d: %+v, %v", x.Request.Frame, r, err)
			}
			check(x.Request.Frame, r.Offset, answer[8:], alone)
			continue
		}
		r, err := adscodec.ParseReadWriteRequest(request)
		if err != nil {
			t.Fatal(err)
		}
		switch r.Group {
		case adscodec.GroupHandleByName:
			h, err := adscodec.ParseHandle(answer[8:])
			if err != nil {
				t.Fatal(err)
			}
			types[h] = strings.TrimSuffix(strings.TrimPrefix(string(r.Data), "main.hurz_"), "\x00")
		case adscodec.GroupSumRead:
			items, err := adscodec.ParseSumReadRequest(r.Data, r.Offset)
			if err != nil || len(items) != len(plcValues) {
				t.Fatalf("frame %d: %d items, %v", x.Request.Frame, len(items), err)
			}
			results, err := adscodec.ParseSumReadAnswer(answer[8:], items)
			if err != nil {
				t.Fatalf("frame %d: %v", x.Request.Frame, err)
			}
			for i, one := range results {
				if one.Err() != nil {
					t.Errorf("frame %d: item %d: %v", x.Request.Frame, i, one.Err())
				}
				check(x.Request.Frame, items[i].Offset, one.Data, sums)
			}
		default:
			t.Errorf("frame %d: group %#x has no test", x.Request.Frame, r.Group)
		}
	}
	if longer != 200 {
		t.Errorf("%d texts with bytes behind them, want 200", longer)
	}
	for typ := range plcValues {
		if alone[typ] != 1 || sums[typ] != 100 {
			t.Errorf("%s: read %d times alone and %d in a sum, want 1 and 100", typ, alone[typ], sums[typ])
		}
	}
}
