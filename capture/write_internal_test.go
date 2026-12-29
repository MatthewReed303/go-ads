// SPDX-License-Identifier: MIT

package capture

import (
	"bytes"
	"math"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// A packet names its interface with a number of 32 bits. A transport that has no number
// left gets none that is another's: the file is refused, and a report counts the frames
// that are not in it. The room of the file is given, since no test has 2^32 transports.
func TestInterfaceNumbers(t *testing.T) {
	if n, err := number(math.MaxUint32, maxInterfaces); err != nil || n != math.MaxUint32 {
		t.Error(n, err)
	}
	for _, room := range []uint64{maxInterfaces, math.MaxUint64} {
		if n, err := number(math.MaxUint32+1, room); err == nil || n != 0 || !strings.Contains(err.Error(), "room for 4294967296") {
			t.Error(n, err)
		}
	}
	r := NewRecorder(0)
	r.room = 1 // one number is there
	state := ams.Header{Target: ams.Addr{Port: 851}, Source: ams.Addr{Port: 30000}, Command: adscodec.CmdReadState, StateFlags: adscodec.FlagCommand, InvokeID: 1}.Append(nil)
	r.Connection("TCP").Record(true, state)
	r.Connection("TLS").Record(true, state)
	r.Connection("TCP").Record(true, state) // behind the one without a place: the file ends there
	var out bytes.Buffer
	if n, err := r.WriteTo(&out); err == nil || n != 0 || out.Len() != 0 {
		t.Errorf("%d bytes of a file, %v", n, err)
	}
	if q := r.Recording().Quality; q.Messages != 1 || q.Dropped != 2 || q.Complete() {
		t.Errorf("%+v", q)
	}
	// With room for both, all is there.
	r.room = 0
	if n, err := r.WriteTo(&out); err != nil || n == 0 {
		t.Errorf("%d bytes, %v", n, err)
	}
	if q := r.Recording().Quality; q.Messages != 3 || q.Dropped != 0 {
		t.Errorf("%+v", q)
	}
}
