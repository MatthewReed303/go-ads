// SPDX-License-Identifier: MIT

//go:build captures

package capture_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/capture"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

// Wireshark finds the same requests, answers and errors in the file of a recorder as its
// report has, in the same packets, for a connection in clear and one with TLS.
func TestRecorderExtended(t *testing.T) {
	c, s := testcert.New(t, nil), testcert.New(t, nil)
	for name, x := range map[string]struct {
		serve []server.Option
		with  []client.Option
	}{
		"tcp": {nil, nil},
		"TLS over tcp": {
			[]server.Option{server.WithTLS(secure.Server{Certificate: s.Certificate, NetID: plc.NetID, Peers: []secure.Peer{{NetID: pc, Fingerprints: []secure.Fingerprint{c.Fingerprint()}}}})},
			[]client.Option{client.WithTLS(secure.Client{Certificate: c.Certificate, Fingerprints: []secure.Fingerprint{s.Fingerprint()}})},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := capture.NewRecorder(0)
			recordTraffic(t, r, x.serve, x.with, func(_ *client.Client, d *client.Device) {
				mixed(t, d, 1)
				if err := d.Write(t.Context(), 0x9999, 0, make([]byte, 100_000)); err == nil { // in two packets
					t.Error("no error")
				}
			})
			file := filepath.Join(t.TempDir(), "x.pcapng")
			f, err := os.Create(file)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = r.WriteTo(f); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
			sameAsWireshark(t, file, "go-ads "+name)
		})
	}
}

// sameAsWireshark compares what this package and tshark make of a file.
func sameAsWireshark(t *testing.T, file, transport string) {
	t.Helper()
	all, err := capture.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	if !all.Reconstructed || len(all.Exchanges) == 0 {
		t.Errorf("%+v", all)
	}
	want := map[string]bool{}
	line := func(frame int, target, source ams.Addr, command uint16, answer bool, size int) string {
		return fmt.Sprintf("%d %v %v %d %v %d", frame, target, source, command, answer, size)
	}
	for _, e := range all.Exchanges {
		if e.Frame != 0 {
			want[line(e.Frame, e.Device, e.Client, e.Command, false, e.Sent)] = true
		}
		if e.AnswerFrame != 0 {
			want[line(e.AnswerFrame, e.Client, e.Device, e.Command, true, e.Received)] = true
		}
	}
	out, err := exec.CommandContext(t.Context(), "tshark", "-r", file, "-Y", "ams", "-T", "fields", "-E", "separator=;",
		"-e", "frame.number", "-e", "ams.targetnetid", "-e", "ams.targetport", "-e", "ams.sendernetid", "-e", "ams.senderport",
		"-e", "ams.cmdid", "-e", "ams.state_response", "-e", "ams.cbdata", "-e", "frame.interface_name", "-e", "tcp.analysis.flags", "-e", "_ws.malformed").Output()
	if err != nil {
		t.Fatal(err)
	}
	samples := 0
	for l := range strings.Lines(string(out)) {
		f := strings.Split(strings.TrimSpace(l), ";")
		if len(f) != 11 || f[8] != transport || f[9] != "" || f[10] != "" {
			t.Errorf("%q", l)
			continue
		}
		if f[5] == fmt.Sprint(adscodec.CmdNotification) {
			samples++
			continue
		}
		answer := f[6] == "True" || f[6] == "1"
		got := fmt.Sprintf("%s %s:%s %s:%s %s %v %s", f[0], f[1], f[2], f[3], f[4], f[5], answer, f[7])
		if !want[got] {
			t.Errorf("Wireshark has %s", got)
		}
		delete(want, got)
	}
	if len(want) != 0 || samples != all.Quality.Messages-len(all.Exchanges)*2+all.Quality.Unanswered+all.Quality.Unrequested {
		t.Errorf("Wireshark does not have %v, and %d notifications", want, samples)
	}
}
