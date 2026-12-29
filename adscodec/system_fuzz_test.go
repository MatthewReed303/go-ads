// SPDX-License-Identifier: MIT

package adscodec_test

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

// again checks that a value that was parsed is the same after it was encoded and parsed.
func again[T any](t *testing.T, b []byte, parse func([]byte) (T, error), encode func(T) ([]byte, error)) {
	t.Helper()
	v, err := parse(b)
	if err != nil {
		return
	}
	out, err := encode(v)
	if err != nil {
		t.Fatalf("%+v was parsed, and not encoded: %v", v, err)
	}
	if w, err := parse(out); err != nil || !reflect.DeepEqual(v, w) {
		t.Fatalf("%+v became %+v, %v", v, w, err)
	}
}

type appender interface{ Append([]byte) []byte }

func one[T appender](v T) ([]byte, error) { return v.Append(nil), nil }

func each[T appender](all []T) ([]byte, error) {
	var b []byte
	for _, v := range all {
		b = v.Append(b)
	}
	return b, nil
}

func FuzzSystem(f *testing.F) {
	program, _ := adscodec.ProgramStart{Path: `C:\a.exe`, Directory: `C:\`, Arguments: "-b"}.Append(nil)
	line, _ := adscodec.LogLine{Kind: adscodec.LogHint, Sender: "a", Text: "b"}.Append(nil)
	write, _ := adscodec.AppendRegistryWrite(nil, `Software\a`, adscodec.RegistryValue{Name: "v", Type: adscodec.RegistryDWord, Data: []byte{1, 0, 0, 0}})
	pci := adscodec.AppendPCIDevices(nil, make([]adscodec.PCIDevice, 2))
	for _, b := range [][]byte{program, line, write, pci, make([]byte, 4), make([]byte, 1024), make([]byte, 4096)} {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 1<<16 {
			return
		}
		again(t, b, adscodec.ParseProcessorSettings, one)
		again(t, b, adscodec.ParseLatency, one)
		again(t, b, adscodec.ParseTaskCounters, one)
		again(t, b, adscodec.ParseRouterStatus, one)
		again(t, b, adscodec.ParseRouterPorts, each)
		again(t, b, adscodec.ParsePCIID, one)
		again(t, b, adscodec.ParseLicenses, each)
		if e, err := adscodec.ParseLogEntry(b); err == nil { // a sender without a zero byte gets one, and is shorter then
			encoded, err := e.Append(nil)
			if err != nil {
				t.Fatal(err)
			}
			again(t, encoded, adscodec.ParseLogEntry, func(e adscodec.LogEntry) ([]byte, error) { return e.Append(nil) })
		}
		again(t, b, adscodec.ParseSlaveStates, each)
		again(t, b, adscodec.ParseSlaveIdentity, one)
		again(t, b, adscodec.ParseFrameCounters, one)
		again(t, b, adscodec.ParseClockStatistics, one)
		again(t, b, adscodec.ParseEtherCATCommand, one)
		again(t, b, adscodec.ParseProductVersion, one)
		if p, err := adscodec.ParseProgramStart(b); err == nil {
			if out, err := p.Append(nil); err == nil && !bytes.Equal(out, b) { // an error when it is not ASCII
				t.Fatalf("%q became %q", b, out)
			}
		}
		if all, found, err := adscodec.ParsePCIDevices(b); err == nil && (len(all) > len(b)/60 || uint32(len(all)) > found) {
			t.Fatal(len(all))
		}
		_, _, _, _ = adscodec.ParseLogLine(b)
		if key, v, err := adscodec.ParseRegistryWrite(b); err == nil {
			if out, err := adscodec.AppendRegistryWrite(nil, key, v); err == nil {
				k, w, err := adscodec.ParseRegistryWrite(out)
				if err != nil || k != key || !reflect.DeepEqual(v, w) {
					t.Fatalf("%q %+v became %q %+v, %v", key, v, k, w, err)
				}
			}
		}
		if v, err := adscodec.ParseRegistryValue(b); err == nil {
			_, _ = v.Uint()
			_, _ = v.Texts()
			_, _ = v.Append(nil)
		}
	})
}
