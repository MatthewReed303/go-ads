// SPDX-License-Identifier: MIT

package adscodec_test

import (
	"bytes"
	"errors"
	"reflect"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

func TestSlaveStates(t *testing.T) {
	want := []adscodec.SlaveState{
		{State: adscodec.EtherCATOp},
		// Beckhoff's example: 0x24 is a missing link at port B.
		{adscodec.EtherCATPreOp, adscodec.SlaveFaultError | adscodec.SlaveFaultInit, adscodec.LinkMissing | adscodec.LinkPortB},
	}
	raw := []byte{0x08, 0, 0x52, 0x24}
	got, err := adscodec.ParseSlaveStates(raw)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v, %v", got, err)
	}
	if b := got[1].Append(got[0].Append(nil)); !bytes.Equal(b, raw) {
		t.Errorf("% x", b)
	}
	if a, b := got[0].Link.String(), got[1].Link.String(); a != "ok" || b != "missing link, port B" {
		t.Errorf("%q, %q", a, b)
	}
	if _, err := adscodec.ParseSlaveStates(raw[:3]); !errors.Is(err, adscodec.ErrMalformed) {
		t.Error(err)
	}
	for s, want := range map[adscodec.EtherCATState]string{1: "INIT", 2: "PREOP", 3: "BOOT", 4: "SAFEOP", 8: "OP", 0: "EtherCATState(0)"} {
		if s.String() != want {
			t.Errorf("%d: %s", uint8(s), s)
		}
	}
}

func TestSlaveIdentityAndFrames(t *testing.T) {
	id := adscodec.SlaveIdentity{Vendor: 2, Product: 0x044c2c52, Revision: 0x120000, Serial: 4}
	if got, err := adscodec.ParseSlaveIdentity(id.Append(nil)); err != nil || got != id || len(id.Append(nil)) != adscodec.SlaveIdentityLen {
		t.Errorf("%+v, %v", got, err)
	}
	c := adscodec.FrameCounters{Time: 1, Cyclic: 2, LostCyclic: 3, Acyclic: 4, LostAcyclic: 5}
	if got, err := adscodec.ParseFrameCounters(c.Append(nil)); err != nil || got != c || len(c.Append(nil)) != adscodec.FrameCountersLen {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := adscodec.ParseSlaveIdentity(make([]byte, 15)); !errors.Is(err, adscodec.ErrMalformed) {
		t.Error(err)
	}
	if _, err := adscodec.ParseFrameCounters(make([]byte, 19)); !errors.Is(err, adscodec.ErrMalformed) {
		t.Error(err)
	}
}

func TestMailboxOffsets(t *testing.T) {
	// Beckhoff's example: 0x1C120001 is index 0x1C12, subindex 1.
	if o := adscodec.CoEOffset(0x1C12, 1, false); o != 0x1C120001 {
		t.Errorf("%#x", o)
	}
	o := adscodec.CoEOffset(0x1018, 0, true)
	if index, sub, complete := adscodec.ParseCoEOffset(o); o != 0x10180100 || index != 0x1018 || sub != 0 || !complete {
		t.Errorf("%#x: %#x, %d, %v", o, index, sub, complete)
	}
	o, err := adscodec.SoEOffset(1, adscodec.SoEValue, 0x8001)
	if drive, element, idn := adscodec.ParseSoEOffset(o); err != nil || o != 0x01408001 || drive != 1 || element != adscodec.SoEValue || idn != 0x8001 {
		t.Errorf("%#x: %d, %#x, %#x, %v", o, drive, element, idn, err)
	}
	if _, err := adscodec.SoEOffset(8, adscodec.SoEValue, 1); !errors.Is(err, adscodec.ErrValue) {
		t.Error(err)
	}
}
