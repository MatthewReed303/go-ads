// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/capture"
)

func checkVersion() error {
	out, err := exec.Command("tshark", "--version").Output()
	if err != nil {
		return err
	}
	if f := strings.Fields(string(out)); len(f) < 3 || f[2] != wireshark {
		return fmt.Errorf("tshark is %.40q, want %s: wireshark.sh builds it", out, wireshark)
	}
	return nil
}

// raw lets Wireshark read the files as they are, and wants the same messages, in
// the same order and the same frames, with the same headers. So nothing that the
// reader of this repository does is in what it is compared with, except for the
// files that Wireshark refuses, which the list names.
func raw(m capture.Manifest, dir string) error {
	var all []error
	messages, files := 0, 0
	for _, c := range m.Captures {
		name := filepath.Join(dir, filepath.FromSlash(c.File))
		f, err := capture.Open(name)
		if err == nil {
			var theirs []string
			if theirs, err = summary(name); c.Wireshark != nil && c.Wireshark.Refused {
				if err == nil {
					return fmt.Errorf("%s: Wireshark reads it, which the list denies", c.File)
				}
				theirs, err = converted(name)
			} else {
				files++
			}
			if err == nil {
				ours := headers(f)
				messages += len(ours)
				err = compare(ours, theirs, c.Wireshark)
			}
		}
		if err != nil {
			all = append(all, fmt.Errorf("%s: %w", c.File, err))
		}
	}
	fmt.Printf("%d messages in %d captures, %d of them read by Wireshark as they are\n", messages, len(m.Captures), files)
	return errors.Join(all...)
}

// compare wants the same lines. With an exception for messages that Wireshark
// has twice, it wants ours in their order, and nothing else than a copy of one.
func compare(ours, theirs []string, e *capture.Exception) error {
	want := len(ours)
	if e != nil && e.Messages != 0 {
		want = e.Messages
	}
	if len(theirs) != want {
		return fmt.Errorf("messages of Wireshark: %d, want %d", len(theirs), want)
	}
	header := func(line string) string { _, h, _ := strings.Cut(line, " "); return h }
	i := 0
	for _, line := range theirs {
		switch {
		case i < len(ours) && line == ours[i]:
			i++
		case want != len(ours) && slices.ContainsFunc(ours, func(o string) bool { return header(o) == header(line) }):
		default:
			return fmt.Errorf("message of Wireshark %q, ours with the number %d is %q", line, i+1, append(ours, "")[i])
		}
	}
	if i != len(ours) {
		return fmt.Errorf("not in Wireshark: %q", ours[i])
	}
	return nil
}

// headers returns the frame and the AMS header of each message, as summary does.
func headers(f *capture.File) (all []string) {
	le := binary.LittleEndian
	for _, m := range f.Messages {
		if m.UDP {
			continue
		}
		if len(m.Data) < capture.HeaderLen {
			all = append(all, fmt.Sprintf("%d a message of %d bytes", m.Frame, len(m.Data)))
			continue
		}
		h := m.Data[6:]
		all = append(all, fmt.Sprintf("%d %v %d %v %d %d 0x%04x %d 0x%08x 0x%08x", m.Frame, ams.NetID(h[:6]), le.Uint16(h[6:]), ams.NetID(h[8:14]), le.Uint16(h[14:]), le.Uint16(h[16:]), le.Uint16(h[18:]), le.Uint32(h[20:]), le.Uint32(h[24:]), le.Uint32(h[28:])))
	}
	return all
}

// summary asks tshark for the header of each AMS message in a file.
func summary(name string) (all []string, err error) {
	args := []string{"-n", "-r", name, "-Y", "ams", "-T", "fields", "-E", "separator=/t", "-E", "occurrence=a", "-E", "aggregator=,", "-e", "frame.number"}
	for _, f := range []string{"targetnetid", "targetport", "sendernetid", "senderport", "cmdid", "stateflags", "cbdata", "errorcode", "invokeid"} {
		args = append(args, "-e", "ams."+f)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tshark", args...).Output()
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(out)) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		// A frame can have several messages: each field has a value of each then.
		var columns [][]string
		for _, f := range fields[1:] {
			columns = append(columns, strings.Split(f, ","))
		}
		for i := range columns[0] {
			one := []string{fields[0]}
			for _, c := range columns {
				if len(c) != len(columns[0]) {
					return nil, fmt.Errorf("tshark has %q", line)
				}
				one = append(one, c[i])
			}
			all = append(all, strings.Join(one, " "))
		}
	}
	return all, nil
}

func converted(name string) ([]string, error) {
	name, remove, err := convert(name)
	if err != nil {
		return nil, err
	}
	defer remove()
	return summary(name)
}

// convert writes the packets of a capture to a pcap file, and returns its name.
func convert(name string) (string, func(), error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return "", nil, err
	}
	packets, err := capture.Packets(bytes.NewReader(b))
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", "captures")
	if err != nil {
		return "", nil, err
	}
	remove := func() { _ = os.RemoveAll(dir) }
	name = filepath.Join(dir, "converted.pcap")
	if err := os.WriteFile(name, pcap(packets), 0o600); err != nil {
		remove()
		return "", nil, err
	}
	return name, remove, nil
}
