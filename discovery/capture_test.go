// SPDX-License-Identifier: MIT

package discovery

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/capture"
)

const captures = "../testdata/captures"

// What the recordings have, written down by hand from their bytes and the
// description of the protocol in PLC4X. No decoder of go-ads made it.
var (
	cx1020    = ams.Addr{NetID: ams.NetID{5, 13, 117, 96, 1, 1}, Port: 10000}
	cxName    = "CX_0D7560"
	cxVersion = Version{2, 11, 2228}
	// The numbers of Windows CE 6.0. The rest of the 276 bytes is zero, where
	// other systems have a text.
	cxOS = adscodec.OSVersion{Major: 6, Minor: 0, Build: 0, Platform: 3}
	// The tool gives its own address as the source, with the port of its own
	// system service.
	toolPort uint16 = 10000
)

// recorded returns the pairs of a request and the answer after it, of the
// captures that go-ads has.
func recorded(t *testing.T) (all [][2][]byte) {
	t.Helper()
	m, err := capture.Load(captures)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range m.Captures {
		f, err := capture.Open(filepath.Join(captures, c.File))
		if err != nil {
			t.Fatal(err)
		}
		var request []byte
		for _, x := range f.Messages {
			switch {
			case !x.UDP:
			case x.Data[11]&0x80 == 0: // no answer; both sides use port 48899
				request = x.Data
			case request == nil:
				t.Errorf("%s: frame %d has no request", c.File, x.Frame)
			default:
				all = append(all, [2][]byte{request, x.Data})
				request = nil
			}
		}
		if request != nil {
			t.Errorf("%s: a request has no answer", c.File)
		}
	}
	return all
}

func parse(t *testing.T, b []byte) adscodec.ServiceMessage {
	t.Helper()
	m, err := adscodec.ParseServiceMessage(b)
	if err != nil {
		t.Fatalf("%v: %x", err, b)
	}
	again, err := m.Append(nil)
	if err != nil || !bytes.Equal(again, b) {
		t.Errorf("encoded again it is\n%x, %v, want\n%x", again, err, b)
	}
	return m
}

func tag(id adscodec.TagID, text string) adscodec.ServiceTag {
	return adscodec.ServiceTag{ID: id, Data: []byte(text)}
}

func sameTags(a, b []adscodec.ServiceTag) bool {
	return slices.EqualFunc(a, b, func(x, y adscodec.ServiceTag) bool { return x.ID == y.ID && bytes.Equal(x.Data, y.Data) })
}

// TestCaptureDatagrams compares every datagram with what was read by hand, and
// encodes it again to the same bytes.
func TestCaptureDatagrams(t *testing.T) {
	identify, routes := 0, 0
	hosts := map[string]int{}
	for _, pair := range recorded(t) {
		q, a := parse(t, pair[0]), parse(t, pair[1])
		if a.Service != q.Service|adscodec.ServiceAnswer || a.InvokeID != q.InvokeID || a.Source != cx1020 || q.Source.Port != toolPort || q.InvokeID != 0 {
			t.Errorf("%+v, %+v", q, a)
		}
		switch q.Service {
		case adscodec.ServiceIdentify:
			identify++
			os := "\x14\x01\x00\x00" + "\x06\x00\x00\x00" + "\x00\x00\x00\x00" + "\x00\x00\x00\x00" + "\x03\x00\x00\x00"
			if want := []adscodec.ServiceTag{tag(5, cxName+"\x00"), tag(4, os+strings.Repeat("\x00", 256)), tag(3, "\x02\x0b\xb4\x08")}; len(q.Tags) != 0 || !sameTags(a.Tags, want) {
				t.Errorf("%+v, %+v", q, a)
			}
		case adscodec.ServiceAddRoute:
			routes++
			host, _ := q.Tag(adscodec.TagHost)
			hosts[host.Text()]++
			want := []adscodec.ServiceTag{tag(12, "HOST1XXXXXXX\x00"), tag(7, string(q.Source.NetID[:])), tag(13, "Administrator\x00"), tag(2, "x\x00"), tag(5, host.Text()+"\x00")}
			if !sameTags(q.Tags, want) || !sameTags(a.Tags, []adscodec.ServiceTag{tag(1, "\x00\x00\x00\x00")}) {
				t.Errorf("%+v, %+v", q, a)
			}
		default:
			t.Errorf("service %d has no test", q.Service)
		}
	}
	if identify != 10 || routes != 6 || hosts["HOST1XXXXXXX"] != 4 || hosts["192.168.1.99"] != 1 || hosts["192.168.1.199"] != 1 {
		t.Errorf("%d and %d pairs, %v", identify, routes, hosts)
	}
}

// replay answers a request as the CX1020 did, and returns what it was asked. The
// invoke ID is that of the request, since the tool always sent 0.
func replay(t *testing.T, answer []byte) (string, *atomic.Pointer[adscodec.ServiceMessage]) {
	t.Helper()
	asked := new(atomic.Pointer[adscodec.ServiceMessage])
	address, _ := fake(t, func(m adscodec.ServiceMessage) [][]byte {
		asked.Store(&m)
		b := bytes.Clone(answer)
		b[4], b[5], b[6], b[7] = byte(m.InvokeID), byte(m.InvokeID>>8), byte(m.InvokeID>>16), byte(m.InvokeID>>24)
		return [][]byte{b}
	})
	return address, asked
}

// TestCaptureClient gives Identify and AddRoute the recorded answers, and
// compares what they send with the recorded requests.
func TestCaptureClient(t *testing.T) {
	for _, pair := range recorded(t) {
		q := parse(t, pair[0])
		address, asked := replay(t, pair[1])
		if q.Service == adscodec.ServiceIdentify {
			d, err := Identify(t.Context(), address)
			if err != nil || d.Addr != cx1020 || d.Name != cxName || d.Version != cxVersion || d.OS != cxOS || d.Fingerprint != "" || len(d.Tags) != 3 {
				t.Errorf("%+v, %v", d, err)
			}
			if m := asked.Load(); m.Service != q.Service || len(m.Tags) != 0 {
				t.Errorf("%+v", m)
			}
			continue
		}
		text := func(id adscodec.TagID) string {
			f, _ := q.Tag(id)
			return f.Text()
		}
		r := Route{Name: text(adscodec.TagRouteName), NetID: q.Source.NetID, Address: text(adscodec.TagHost), UserName: text(adscodec.TagUserName), Password: text(adscodec.TagPassword)}
		if err := AddRoute(t.Context(), address, r, InsecureSendPasswordInClear()); err != nil {
			t.Error(err)
		}
		// The same fields with the same bytes. The tool sends them in another order.
		m := asked.Load()
		for _, x := range []*adscodec.ServiceMessage{m, &q} {
			slices.SortFunc(x.Tags, func(a, b adscodec.ServiceTag) int { return int(a.ID) - int(b.ID) })
		}
		if m.Service != q.Service || m.Source.NetID != q.Source.NetID || !sameTags(m.Tags, q.Tags) {
			t.Errorf("sent %+v, want %+v", m, q)
		}
	}
}

// TestCaptureResponder sends the recorded requests to a Responder, and compares
// the answers with those of the CX1020.
func TestCaptureResponder(t *testing.T) {
	var got []RouteRequest
	r, err := NewResponder(Info{NetID: cx1020.NetID, Name: cxName, Version: cxVersion}, func(_ context.Context, r RouteRequest) error {
		got = append(got, r)
		if r.Password != "x" {
			return errors.New("wrong password")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	from := net.UDPAddrFromAddrPort(netip.MustParseAddrPort("192.168.1.99:48899"))
	for _, pair := range recorded(t) {
		b := r.respond(pair[0], from)
		if pair[0][8] == byte(adscodec.ServiceAddRoute) {
			if !bytes.Equal(b, pair[1]) {
				t.Errorf("%x, want %x", b, pair[1])
			}
			continue
		}
		// A Responder does not have the version of an operating system.
		want := parse(t, pair[1])
		want.Tags = slices.Delete(want.Tags, 1, 2)
		if m := parse(t, b); m.Service != want.Service || m.Source != want.Source || !sameTags(m.Tags, want.Tags) {
			t.Errorf("%s, want %+v", hex.EncodeToString(b), want)
		}
	}
	if len(got) != 6 || got[0].Address != "192.168.1.99" || got[0].Name != "HOST1XXXXXXX" || got[0].UserName != "Administrator" || got[0].NetID != (ams.NetID{192, 168, 1, 199, 1, 1}) || got[0].Temporary {
		t.Errorf("%d routes", len(got))
	}
}
