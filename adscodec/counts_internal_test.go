// SPDX-License-Identifier: MIT

package adscodec

import (
	"errors"
	"math"
	"testing"
)

// A number of 32 bits that says how many things follow is the true number, or the
// encoder fails and appends nothing: with more than the number can say, none is
// written that is smaller. The lengths here are given, since no test can have 4 GiB.
func TestCountsThatDoNotFit(t *testing.T) {
	const most = math.MaxUint32
	if n, err := fits32(most, "things"); err != nil || n != most {
		t.Error(n, err)
	}
	if n, err := fits32(most+1, "things"); !errors.Is(err, ErrMalformed) || n != 0 {
		t.Error(n, err)
	}
	entry := LogEntry{Sender: []byte("PlcTask"), Text: []byte("too hot")}
	if b, err := entry.append([]byte{1}, most+1); !errors.Is(err, ErrMalformed) || b != nil {
		t.Errorf("a log entry with a text of 4 GiB: %x, %v", b, err)
	}
	whole, err := entry.Append(nil)
	if b, again := entry.append(nil, uint64(len(entry.Text))); err != nil || again != nil || string(b) != string(whole) || le.Uint32(whole[32:]) != 7 {
		t.Errorf("%x, %v; %x, %v", whole, err, b, again)
	}
	message := ServiceMessage{Service: 1, Tags: []ServiceTag{{ID: 5, Data: []byte{1}}}}
	if b, err := message.append([]byte{1}, most+1); !errors.Is(err, ErrMalformed) || b != nil {
		t.Errorf("a message with 2^32 tags: %x, %v", b, err)
	}
	if b, err := message.Append(nil); err != nil || le.Uint32(b[20:]) != 1 {
		t.Errorf("%x, %v", b, err)
	}
}
