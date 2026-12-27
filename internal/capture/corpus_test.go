// SPDX-License-Identifier: MIT

package capture_test

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/capture"
)

const corpus = "../../testdata/captures"

// TestCorpus decodes every AMS/TCP frame of every capture with go-ads, compares
// each field with what tshark and ads-async make of it, and encodes it again to
// the same bytes. The counts say that nothing was left out.
func TestCorpus(t *testing.T) {
	m, err := capture.Load(corpus)
	if err != nil {
		t.Fatal(err)
	}
	checkCorpus(t, corpus, m, tally{
		"ReadDeviceInfo request": 26, "ReadDeviceInfo response": 14, "ReadDeviceInfo response, AMS error": 12,
		"Read request": 1291, "Read response": 1284, "Read response, error": 4,
		"ReadState request": 1226, "ReadState response": 1220,
		"WriteControl request": 4, "WriteControl response": 4,
		"AddNotification request": 14, "AddNotification response": 14,
		"DeleteNotification request": 6, "DeleteNotification response": 6,
		"Notification request": 2,
		"ReadWrite request":    184, "ReadWrite response": 166, "ReadWrite response, error": 18,
		// What the others do not decode.
		"tshark: answer to a ReadWrite not decoded":                   42,
		"tshark: answer to a Read with less than 2 bytes not decoded": 8,
		"ads-async: result of a ReadState not decoded":                1220,
		"ads-async: nothing to decode, AMS error":                     12,
		"ads-async: WriteControl not decoded":                         4,
		tripSame:                                                      5487, tripNormalised: 8,
	})
}

// checkCorpus checks the captures of a manifest in a directory.
func checkCorpus(t *testing.T, dir string, m capture.Manifest, want tally) {
	t.Helper()
	total := tally{}
	for _, c := range m.Captures {
		t.Run(filepath.Base(c.File), func(t *testing.T) {
			f, err := capture.Open(filepath.Join(dir, c.File))
			if err != nil {
				t.Fatal(err)
			}
			// An original has packets of other protocols too.
			if f.Packets != c.Packets || f.Gaps+f.Conflicts+f.Incomplete+f.Rest != 0 || len(f.Other) != 0 && dir == corpus {
				t.Fatalf("%+v", *f)
			}
			var frames []capture.Message
			datagrams := 0
			for _, x := range f.Messages {
				if x.UDP {
					datagrams++
					continue
				}
				frames = append(frames, x)
			}
			if len(frames) != c.Messages || datagrams != c.Datagrams {
				t.Fatalf("%d messages and %d datagrams, want %d and %d", len(frames), datagrams, c.Messages, c.Datagrams)
			}
			references := map[string][]capture.Reference{}
			for _, decoder := range []string{capture.Tshark, capture.AdsAsync} {
				r, err := capture.References(dir, c.File, decoder)
				if err != nil {
					t.Fatal(err)
				}
				if len(r) != len(frames) {
					t.Fatalf("%s has %d messages, want %d", decoder, len(r), len(frames))
				}
				references[decoder] = r
			}
			for i, x := range frames {
				got, kind := decode(t, x)
				// What go-ads refuses is known, one by one.
				if file, bad := refused[kind]; bad && file != c.File {
					t.Errorf("frame %d: %s: %x", x.Frame, kind, x.Data)
				}
				total[kind]++
				total[got.trip]++
				for decoder, all := range references {
					if all[i].Frame != x.Frame {
						t.Fatalf("%s has frame %d, want %d", decoder, all[i].Frame, x.Frame)
					}
				}
				compareTshark(t, x.Frame, got, references[capture.Tshark][i].Fields, total)
				compareAdsAsync(t, x.Frame, got, references[capture.AdsAsync][i].Fields, total)
			}
		})
	}
	for _, k := range slices.Sorted(maps.Keys(total)) {
		if total[k] != want[k] {
			t.Errorf("%s: %d, want %d", k, total[k], want[k])
		}
	}
	for k, n := range want {
		if total[k] == 0 && n != 0 {
			t.Errorf("%s: none, want %d", k, n)
		}
	}
}

type tally map[string]int

const (
	malformedNotification = "Notification, refused"
	longReadWrite         = "ReadWrite request, refused"
)

// refused are the messages that go-ads does not decode, with the only capture
// that may have them.
var refused = map[string]string{
	// Four bytes too many in front, and the rest of a buffer behind.
	malformedNotification: "beckhoff-ads-50/adslib_twincat2_malformed-notification.pcap",
	// It announces 36 bytes and has 256. TwinCAT takes it.
	longReadWrite: "dsian/unknown_twincat3_demo.cap",
}

// decoded is what go-ads makes of a message. The names of the fields are those
// of tshark.
type decoded struct {
	header ams.Header
	fields map[string]uint64
	data   []byte // read, or written by a ReadWrite
	name   string
	result bool // there is a return code
	// reserved are the last bytes of a request for a notification.
	reserved []byte
	trip     string // what became of the bytes, when they were encoded again
}

// What becomes of a message that is decoded and encoded again.
const (
	tripSame       = "round trip: the same bytes"
	tripNormalised = "round trip: the same but for reserved bytes or those behind a name"
	tripOneWay     = "round trip: decoded, and not encoded"
	tripRefused    = "round trip: refused"
)

// decode decodes a message with go-ads, and checks what it is when it is encoded
// again.
func decode(t *testing.T, x capture.Message) (decoded, string) {
	t.Helper()
	fail := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("frame %d: %v: %x", x.Frame, err, x.Data)
		}
	}
	h, err := ams.ParseHeader(x.Data[6:])
	fail(err)
	data := x.Data[capture.HeaderLen:]
	if int(h.Length) != len(data) {
		t.Fatalf("frame %d: %d bytes of data, the header says %d", x.Frame, len(data), h.Length)
	}
	d := decoded{header: h, fields: map[string]uint64{}, trip: tripSame}
	response := h.StateFlags&adscodec.FlagResponse != 0
	name := map[uint16]string{
		adscodec.CmdReadDeviceInfo: "ReadDeviceInfo", adscodec.CmdRead: "Read", adscodec.CmdReadState: "ReadState",
		adscodec.CmdWrite: "Write", adscodec.CmdWriteControl: "WriteControl", adscodec.CmdNotification: "Notification",
		adscodec.CmdAddNotification: "AddNotification", adscodec.CmdDeleteNotification: "DeleteNotification", adscodec.CmdReadWrite: "ReadWrite",
	}[h.Command]
	if name == "" {
		t.Fatalf("frame %d: command %d has no test", x.Frame, h.Command)
	}
	kind := name + map[bool]string{false: " request", true: " response"}[response]
	again := h.Append(binary.LittleEndian.AppendUint32([]byte{0, 0}, uint32(ams.HeaderLen+len(data))))
	switch {
	case h.ErrorCode != 0:
		kind += ", AMS error"
		if len(data) != 0 {
			t.Errorf("frame %d: %d bytes of data with an AMS error", x.Frame, len(data))
		}
	case !response:
		switch h.Command {
		case adscodec.CmdRead:
			r, err := adscodec.ParseReadRequest(data)
			fail(err)
			d.fields = map[string]uint64{"ads_indexgroup": uint64(r.Group), "ads_indexoffset": uint64(r.Offset), "ads_cblength": uint64(r.Length)}
			again = r.Append(again)
		case adscodec.CmdReadWrite:
			r, err := adscodec.ParseReadWriteRequest(data)
			d.fields = map[string]uint64{"ads_indexgroup": uint64(binary.LittleEndian.Uint32(data)), "ads_indexoffset": uint64(binary.LittleEndian.Uint32(data[4:])), "ads_cbreadlength": uint64(binary.LittleEndian.Uint32(data[8:])), "ads_cbwritelength": uint64(binary.LittleEndian.Uint32(data[12:]))}
			if err != nil {
				d.data = data[16 : 16+min(int(d.fields["ads_cbwritelength"]), len(data)-16)]
				d.trip = tripRefused
				return d, longReadWrite
			}
			if len(r.Data) != int(d.fields["ads_cbwritelength"]) {
				t.Errorf("frame %d: %d bytes", x.Frame, len(r.Data))
			}
			d.data = r.Data
			again, err = r.Append(again)
			fail(err)
		case adscodec.CmdAddNotification:
			r, err := adscodec.ParseAddNotificationRequest(data, false)
			fail(err)
			const unit = 100 * time.Nanosecond
			d.fields = map[string]uint64{"ads_indexgroup": uint64(r.Group), "ads_indexoffset": uint64(r.Offset), "ads_cblength": uint64(r.Length), "ads_transmode": uint64(r.Mode), "ads_maxdelay": uint64(r.MaxDelay / unit), "ads_cycletime": uint64(r.Cycle / unit)}
			again, err = r.Append(again)
			fail(err)
			// Beckhoff's own client leaves what was in its memory in the reserved
			// bytes. go-ads ignores them, and sends zeros.
			d.reserved = data[24:]
			if len(bytes.Trim(d.reserved, "\x00")) > 0 {
				d.trip = tripNormalised
			}
			copy(again[len(again)-len(d.reserved):], d.reserved)
		case adscodec.CmdWrite:
			r, err := adscodec.ParseWriteRequest(data)
			fail(err)
			d.fields = map[string]uint64{"ads_indexgroup": uint64(r.Group), "ads_indexoffset": uint64(r.Offset), "ads_cblength": uint64(len(r.Data))}
			d.data = r.Data
			again, err = r.Append(again)
			fail(err)
		case adscodec.CmdWriteControl:
			r, err := adscodec.ParseWriteControlRequest(data)
			fail(err)
			d.fields = map[string]uint64{"ads_state": uint64(r.ADSState), "ads_devicestate": uint64(r.DeviceState), "ads_cblength": uint64(len(r.Data))}
			d.data = r.Data
			again, err = r.Append(again)
			fail(err)
		case adscodec.CmdNotification:
			n, err := adscodec.ParseNotification(data, false)
			d.fields = map[string]uint64{"ads_cblength": uint64(binary.LittleEndian.Uint32(data)), "ads_noteblocksstamps": uint64(binary.LittleEndian.Uint32(data[4:]))}
			if err != nil {
				d.trip = tripRefused
				return d, malformedNotification
			}
			again, err = adscodec.AppendNotification(again, slices.Collect(n.Samples()))
			fail(err)
		case adscodec.CmdDeleteNotification:
			n, err := adscodec.ParseHandle(data)
			fail(err)
			d.fields["ads_notificationhandle"] = uint64(n)
			again = adscodec.AppendHandle(again, n)
		}
	default:
		code, rest, err := adscodec.SplitResult(data)
		fail(err)
		d.result = true
		d.fields["adsresult"] = uint64(code)
		if code != adscodec.CodeOK {
			kind += ", error"
			if h.Command == adscodec.CmdReadState {
				// TwinCAT/BSD answers as for a Read: a length of 0, and no states.
				if !bytes.Equal(rest, make([]byte, 4)) {
					t.Errorf("frame %d: %x", x.Frame, x.Data)
				}
				d.fields["ads_state"], d.fields["ads_devicestate"], d.trip = 0, 0, tripOneWay
				return d, kind
			}
		}
		again = adscodec.AppendResult(again, code)
		switch h.Command {
		case adscodec.CmdRead, adscodec.CmdReadWrite: // also with an error
			d.data, err = adscodec.ParseCounted(rest)
			fail(err)
			d.fields["ads_cblength"] = uint64(len(d.data))
			again, err = adscodec.AppendCounted(again, d.data)
			fail(err)
		case adscodec.CmdReadState:
			s, err := adscodec.ParseDeviceState(rest)
			fail(err)
			d.fields["ads_state"], d.fields["ads_devicestate"] = uint64(s.ADS), uint64(s.Device)
			again = s.Append(again)
		case adscodec.CmdAddNotification:
			n, err := adscodec.ParseHandle(rest)
			fail(err)
			d.fields["ads_notificationhandle"] = uint64(n)
			again = adscodec.AppendHandle(again, n)
		case adscodec.CmdReadDeviceInfo:
			i, err := adscodec.ParseDeviceInfo(rest)
			fail(err)
			d.fields["ads_versionversion"], d.fields["ads_versionrevision"], d.fields["ads_versionbuild"] = uint64(i.Major), uint64(i.Minor), uint64(i.Build)
			d.name = i.Name
			again, err = i.Append(again)
			fail(err)
			if i.Name == "I/O Server" {
				// TwinCAT 2 leaves what was in its memory behind the zero byte. go-ads
				// does not keep that, and sends zeros.
				const garbage = "\x00\x00COM%"
				if !bytes.HasSuffix(x.Data, []byte(garbage)) || !bytes.HasSuffix(again, make([]byte, 6)) {
					t.Errorf("frame %d: %x", x.Frame, x.Data)
				}
				again = append(again[:len(again)-len(garbage)], garbage...)
				d.trip = tripNormalised
			}
		}
	}
	if !bytes.Equal(again, x.Data) {
		t.Errorf("frame %d: encoded again it is\n%x, want\n%x", x.Frame, again, x.Data)
	}
	return d, kind
}

func compareTshark(t *testing.T, frame int, d decoded, want map[string]string, total tally) {
	t.Helper()
	h := d.header
	got := map[string]string{
		"targetnetid": h.Target.NetID.String(), "targetport": strconv.Itoa(int(h.Target.Port)),
		"sendernetid": h.Source.NetID.String(), "senderport": strconv.Itoa(int(h.Source.Port)),
		"cmdid": strconv.Itoa(int(h.Command)), "stateflags": fmt.Sprintf("0x%04x", h.StateFlags),
		"cbdata": strconv.Itoa(int(h.Length)), "errorcode": fmt.Sprintf("0x%08x", h.ErrorCode), "invokeid": fmt.Sprintf("0x%08x", h.InvokeID),
	}
	for bit, name := range []string{"response", "noreturn", "adscmd", "syscmd", "highprio", "timestampadded", "udp", "initcmd"} {
		got["state_"+name] = strconv.Itoa(int(h.StateFlags >> bit & 1))
	}
	got["state_broadcast"] = strconv.Itoa(int(h.StateFlags >> 15))
	for k, v := range d.fields {
		switch k {
		case "ads_indexgroup", "ads_indexoffset", "adsresult", "ads_notificationhandle":
			got[k] = fmt.Sprintf("0x%08x", v)
		case "ads_state", "ads_devicestate":
			got[k] = fmt.Sprintf("0x%04x", v)
		default:
			got[k] = strconv.FormatUint(v, 10)
		}
	}
	if d.name != "" {
		got["ads_devicename"] = d.name
	}
	// These say that there is an answer of this kind, and nothing of it.
	for _, whole := range []struct{ name, kind string }{
		{"ads_readwrite_res", "tshark: answer to a ReadWrite not decoded"},
		{"ads_read_res", "tshark: answer to a Read with less than 2 bytes not decoded"},
	} {
		if _, ok := want[whole.name]; ok {
			total[whole.kind]++
			got[whole.name] = ""
			delete(got, "adsresult")
			delete(got, "ads_cblength")
		}
	}
	for _, empty := range []string{"ads_readstate_req", "ads_readdinfo_req", "ads_readdinfo_res"} {
		if v, ok := want[empty]; ok && v == "" && len(d.fields) == 0 {
			got[empty] = ""
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("frame %d: tshark has\n%v, go-ads\n%v", frame, want, got)
	}
}

func compareAdsAsync(t *testing.T, frame int, d decoded, want map[string]string, total tally) {
	t.Helper()
	h := d.header
	number := func(v uint64) string { return strconv.FormatUint(v, 10) }
	got := map[string]string{
		"header.target.net_id.octets": hex.EncodeToString(h.Target.NetID[:]), "header.target.port": number(uint64(h.Target.Port)),
		"header.source.net_id.octets": hex.EncodeToString(h.Source.NetID[:]), "header.source.port": number(uint64(h.Source.Port)),
		"header.command_id": number(uint64(h.Command)), "header.state_flags": number(uint64(h.StateFlags)),
		"header.length": number(uint64(h.Length)), "header.error_code": number(uint64(h.ErrorCode)), "header.invoke_id": number(uint64(h.InvokeID)),
	}
	response := h.StateFlags&adscodec.FlagResponse != 0
	names := map[string]string{
		"ads_indexgroup": "index_group", "ads_indexoffset": "index_offset", "ads_cblength": "length", "ads_cbreadlength": "read_length", "ads_cbwritelength": "write_length",
		"ads_noteblocksstamps": "num_stamps", "ads_transmode": "mode", "ads_maxdelay": "max_delay", "ads_cycletime": "cycle_time", "ads_notificationhandle": "handle", "adsresult": "result",
		"ads_versionversion": "version.version", "ads_versionrevision": "version.revision", "ads_versionbuild": "version.build",
	}
	switch {
	case want["type"] == "not decoded":
		total["ads-async: "+map[bool]string{true: "WriteControl", false: "message"}[h.Command == adscodec.CmdWriteControl]+" not decoded"]++
		return
	case response:
		names["ads_cblength"] = "read_length"
	case h.Command == adscodec.CmdWrite:
		names["ads_cblength"] = "write_length"
	}
	for k, v := range d.fields {
		if name, ok := names[k]; ok {
			got["item."+name] = number(v)
		}
	}
	if d.data != nil {
		got["item.data"] = hex.EncodeToString(d.data)
	}
	if d.name != "" {
		got["item.name"] = hex.EncodeToString([]byte(d.name))
	}
	switch {
	case h.ErrorCode != 0:
		total["ads-async: nothing to decode, AMS error"]++
	case h.Command == adscodec.CmdAddNotification && !response:
		got["item.reserved"] = hex.EncodeToString(d.reserved)
	case h.Command == adscodec.CmdNotification:
		got["item.stamp_start"] = "" // it does not decode more here
	case h.Command == adscodec.CmdReadState && !response:
		got["item"] = ""
	case h.Command == adscodec.CmdReadState:
		// It reads the two states from where the return code is.
		total["ads-async: result of a ReadState not decoded"]++
		delete(got, "item.result")
		got["item.ads_state"], got["item.dev_state"] = number(d.fields["adsresult"]), "0"
	}
	want = maps.Clone(want)
	delete(want, "type")
	if h.ErrorCode != 0 { // it makes something of the data that is not there
		maps.DeleteFunc(want, func(k, _ string) bool { return strings.HasPrefix(k, "item") })
	}
	if !maps.Equal(got, want) {
		t.Errorf("frame %d: ads-async has\n%v, go-ads\n%v", frame, want, got)
	}
}

// TestExchanges checks which requests have no answer in the recordings, and why.
func TestExchanges(t *testing.T) {
	m, err := capture.Load(corpus)
	if err != nil {
		t.Fatal(err)
	}
	checkExchanges(t, corpus, m, [3]int{10, 1, 2247})
}

// checkExchanges wants the numbers of requests without an answer, of answers
// without a request, and of requests with an invoke ID that was used before.
func checkExchanges(t *testing.T, dir string, m capture.Manifest, want [3]int) {
	t.Helper()
	unanswered, unrequested, reused := 0, 0, 0
	for _, c := range m.Captures {
		f, err := capture.Open(filepath.Join(dir, c.File))
		if err != nil {
			t.Fatal(err)
		}
		all, short := f.Exchanges()
		missing, extra, failed := 0, 0, 0
		seen := map[string]bool{}
		for _, x := range all {
			if x.Request == nil {
				extra++
				continue
			}
			id := string(x.Request.Data[14:22]) + string(x.Request.Data[34:38])
			if seen[id] {
				reused++
			}
			seen[id] = true
			switch {
			case x.Response == nil:
				missing++
			case x.Response.Frame <= x.Request.Frame:
				t.Errorf("%s: frame %d is answered by %d", c.File, x.Request.Frame, x.Response.Frame)
			default:
				d, _ := decode(t, *x.Response)
				if d.header.ErrorCode != 0 || d.fields["adsresult"] != 0 {
					failed++
				}
			}
		}
		if short != 0 || missing != c.Unanswered || extra != c.Unrequested || failed != c.DeviceErrors {
			t.Errorf("%s: %d short, %d without an answer, %d without a request, %d failed, want 0, %d, %d and %d", c.File, short, missing, extra, failed, c.Unanswered, c.Unrequested, c.DeviceErrors)
		}
		unanswered, unrequested = unanswered+missing, unrequested+extra
	}
	if got := [3]int{unanswered, unrequested, reused}; got != want {
		t.Errorf("%d without an answer, %d without a request, %d with a used invoke ID", unanswered, unrequested, reused)
	}
}
