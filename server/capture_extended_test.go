// SPDX-License-Identifier: MIT

//go:build captures

package server_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/capture"
	"github.com/otfabric/go-ads/server"
)

// TestCaptureServerExtended sends the requests that PLCs refused with 0x705, and
// those for the device information, to a server. The others need the symbols of
// the PLCs at their addresses, or services that nobody published; the test counts
// them. A request to a service of the system is answered from what the recorded answer
// holds, decoded and encoded again. See "make captures-extended".
func TestCaptureServerExtended(t *testing.T) {
	dir := os.Getenv("ADS_CAPTURES")
	m, err := capture.LoadExtended(captures, dir)
	if err != nil {
		t.Fatal(err)
	}
	var n struct{ same, services, denied, other, unpaired int }
	for _, c := range m.Captures {
		f, err := capture.Open(filepath.Join(dir, c.File))
		if err != nil {
			t.Fatal(err)
		}
		all, _ := f.Exchanges()
		for _, x := range all {
			if x.Request == nil || x.Response == nil {
				n.unpaired++
				continue
			}
			q, a := x.Request.Data, x.Response.Data
			h, err := ams.ParseHeader(q[6:])
			if err != nil {
				t.Fatal(err)
			}
			info := adscodec.DeviceInfo{}
			var enable func(*server.Server) error
			switch code := adscodec.ReturnCode(binary.LittleEndian.Uint32(a[capture.HeaderLen:])); {
			case h.Command == adscodec.CmdReadDeviceInfo:
				name, _, _ := bytes.Cut(a[46:62], []byte{0})
				info = adscodec.DeviceInfo{Name: string(name), Major: a[42], Minor: a[43], Build: binary.LittleEndian.Uint16(a[44:])}
			case code == adscodec.CodeInvalidSize:
			case code == adscodec.CodeAccessDenied:
				n.denied++ // by the access rights of TwinCAT, which the server does not have
				continue
			case code == adscodec.CodeOK:
				if enable = recorded(t, h, q[capture.HeaderLen:], a[capture.HeaderLen:]); enable == nil {
					n.other++
					continue
				}
				n.services++
			default:
				t.Errorf("%s: frame %d: %v", c.File, x.Response.Frame, code)
			}
			replayOne(t, c.File, h, info, enable, q, a)
			n.same++
		}
	}
	if n != (struct{ same, services, denied, other, unpaired int }{same: 96, services: 83, denied: 3, other: 324, unpaired: 32}) {
		t.Errorf("%+v", n)
	}
}
