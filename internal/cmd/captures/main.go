// SPDX-License-Identifier: MIT

// Command captures makes the files of testdata/captures from the published
// recordings:
//
//	captures fetch <dir>      downloads the originals and checks their SHA-256
//	captures generate <dir>   makes the captures, the results of the other decoders and the
//	                          manifest. When something that is there would change, it writes
//	                          nothing and says what: a change can be an error of the reader
//	captures accept <dir>     same, and writes the changes too
//	captures verify <dir>     makes the captures again and compares them
//	captures raw <dir>        compares the messages with those that Wireshark finds in the
//	                          files as they are, also in those of the repository
//	captures extended <dir>   downloads the captures of extended.json, which are not in the
//	                          repository, and makes the results of the other decoders there
//	captures count <dir>      writes the numbers of packets and messages in extended.json
//
// It runs in the root of the repository.
package main

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	_ "embed" // for decode.py
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/otfabric/go-ads/internal/capture"
)

const captures = "testdata/captures"

// wireshark is the version of tshark that the results are from, and the only one
// that is used. wireshark.sh builds it.
const wireshark = "5.0.1"

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: captures fetch|generate|accept|verify|extended|raw|count <directory of the originals>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "captures:", err)
		os.Exit(1)
	}
}

func run(command, dir string) error {
	if err := capture.Distinct(captures); err != nil {
		return err
	}
	switch command {
	case "generate", "accept", "extended", "raw":
		if err := checkVersion(); err != nil {
			return err
		}
	}
	if command == "raw" {
		return errors.Join(runList(command, "manifest.json", captures), runList(command, "extended.json", dir), runList(command, "aoe.json", dir))
	}
	if command == "extended" || command == "count" {
		return errors.Join(runList(command, "extended.json", dir), runList(command, "aoe.json", dir))
	}
	return runList(command, "manifest.json", dir)
}

func runList(command, list, dir string) error {
	b, err := os.ReadFile(filepath.Join(captures, list))
	if err != nil {
		return err
	}
	var m capture.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	// File is joined to a directory, to read and to write there.
	for _, c := range m.Captures {
		if !filepath.IsLocal(filepath.FromSlash(c.File)) {
			return fmt.Errorf("%s: %q is no file below the directory of the captures", list, c.File)
		}
	}
	switch command {
	case "fetch":
		return fetch(m, dir)
	case "extended":
		if list == "aoe.json" {
			return extended(m, dir, mailboxes)
		}
		return extended(m, dir, wholeMessages)
	case "count":
		if err := each(m, dir, func(c *capture.Capture, f *capture.File) error { count(c, f); return nil }); err != nil {
			return err
		}
		return write(m, filepath.Join(captures, list))
	case "raw":
		return raw(m, dir)
	case "generate", "accept":
		return generate(&m, dir, captures, command == "accept")
	case "verify":
		files, _, err := mask(m, dir)
		if err != nil {
			return err
		}
		for i, c := range m.Captures {
			if got := capture.Sum(files[i]); got != c.SHA256 {
				return fmt.Errorf("%s: made again, it has the SHA-256 %s, want %s", c.File, got, c.SHA256)
			}
		}
		fmt.Printf("%d captures are what the originals give\n", len(files))
		return nil
	}
	return fmt.Errorf("unknown command %q", command)
}

// local is where an original is kept: two of them can have the same name.
func local(dir string, c capture.Capture) string {
	return filepath.Join(dir, c.Original.SHA256[:16]+path.Ext(c.Original.URL))
}

func original(dir string, c capture.Capture) ([]byte, error) {
	b, err := os.ReadFile(local(dir, c))
	if err != nil {
		return nil, err
	}
	if got := capture.Sum(b); got != c.Original.SHA256 {
		return nil, fmt.Errorf("%s has the SHA-256 %s, want %s", local(dir, c), got, c.Original.SHA256)
	}
	return b, nil
}

// extended downloads the captures that are not in the repository, and makes the
// results of the other decoders next to them.
func extended(m capture.Manifest, dir string, tshark decoder) error {
	client := &http.Client{Timeout: 2 * time.Minute}
	for _, c := range m.Captures {
		name := filepath.Join(dir, filepath.FromSlash(c.File))
		if b, err := os.ReadFile(name); err == nil && capture.Sum(b) == c.SHA256 {
			continue
		}
		b, err := download(client, c.Original.URL, c.Original.Bytes)
		switch {
		case err != nil:
		case c.Original.Archive != "" && capture.Sum(b) != c.Original.Archive:
			err = fmt.Errorf("it has the SHA-256 %s, want %s", capture.Sum(b), c.Original.Archive)
		case c.Original.Member != "":
			b, err = member(b, c.Original.Member)
		case path.Ext(c.Original.URL) == ".gz":
			b, err = decompress(b)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", c.Original.URL, err)
		}
		if got := capture.Sum(b); got != c.SHA256 {
			return fmt.Errorf("%s has the SHA-256 %s, want %s", c.Original.URL, got, c.SHA256)
		}
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, b, 0o600)); err != nil {
			return err
		}
	}
	return each(m, dir, func(c *capture.Capture, f *capture.File) error {
		_, err := references(dir, c.File, f, tshark)
		return err
	})
}

func each(m capture.Manifest, dir string, do func(*capture.Capture, *capture.File) error) error {
	for i := range m.Captures {
		c := &m.Captures[i]
		f, err := capture.Open(filepath.Join(dir, filepath.FromSlash(c.File)))
		if err == nil {
			err = do(c, f)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", c.File, err)
		}
	}
	return nil
}

// member returns a file of a ZIP archive.
func member(b []byte, name string) ([]byte, error) {
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, err
	}
	f, err := z.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, capture.MaxFile))
}

func decompress(b []byte) ([]byte, error) {
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(z, capture.MaxFile))
}

func fetch(m capture.Manifest, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	for _, c := range m.Captures {
		if _, err := original(dir, c); err == nil {
			continue
		}
		b, err := download(client, c.Original.URL, c.Original.Bytes)
		if err != nil {
			return fmt.Errorf("%s: %w", c.Original.URL, err)
		}
		if got := capture.Sum(b); got != c.Original.SHA256 {
			return fmt.Errorf("%s has the SHA-256 %s, want %s", c.Original.URL, got, c.Original.SHA256)
		}
		if err := os.WriteFile(local(dir, c), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// download tries again when the server is busy or the connection fails. What
// it returns is checked by its SHA-256.
func download(client *http.Client, url string, size int64) (b []byte, err error) {
	for wait := time.Second; ; wait *= 3 {
		var again bool
		if b, again, err = get(client, url, size); err == nil || !again || wait > 27*time.Second {
			return b, err
		}
		fmt.Fprintf(os.Stderr, "captures: %s: %v, again in %v\n", url, err, wait)
		time.Sleep(wait)
	}
}

func get(client *http.Client, url string, size int64) (b []byte, again bool, err error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = resp.Body.Close() }()
	if code := resp.StatusCode; code != http.StatusOK {
		return nil, code >= 500 || code == http.StatusTooManyRequests, errors.New(resp.Status)
	}
	b, err = io.ReadAll(io.LimitReader(resp.Body, size+1))
	return b, true, err
}

// mask returns the captures for the manifest, and the number of packets of the
// originals. The names that replace others are the same in all files.
func mask(m capture.Manifest, dir string) (files [][]byte, packets []int, err error) {
	k := newMasker()
	for _, c := range m.Captures {
		b, err := original(dir, c)
		if err != nil {
			return nil, nil, err
		}
		p, err := capture.Packets(bytes.NewReader(b))
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", c.File, err)
		}
		out, err := k.capture(p)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", c.File, err)
		}
		files, packets = append(files, out), append(packets, len(p))
	}
	for i, c := range m.Captures {
		if err := k.check(files[i]); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", c.File, err)
		}
	}
	return files, packets, nil
}

// generate makes everything in a new directory first, and compares it with what
// is in to.
func generate(m *capture.Manifest, dir, to string, accept bool) error {
	files, packets, err := mask(*m, dir)
	if err != nil {
		return err
	}
	temp, err := os.MkdirTemp("", "captures")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	m.Tshark = wireshark
	var sums []string
	for i := range m.Captures {
		c := &m.Captures[i]
		name := filepath.Join(temp, filepath.FromSlash(c.File))
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o755), os.WriteFile(name, files[i], 0o644)); err != nil {
			return err
		}
		f, err := capture.Read(bytes.NewReader(files[i]))
		if err != nil {
			return err
		}
		names, err := references(temp, c.File, f, tshark)
		if err != nil {
			return err
		}
		sums = append(sums, names...)
		c.SHA256, c.Original.Packets = capture.Sum(files[i]), packets[i]
		count(c, f)
		sums = append(sums, c.SHA256+"  "+c.File+"\n")
	}
	slices.SortFunc(sums, func(a, b string) int { return strings.Compare(a[64:], b[64:]) })
	if err := errors.Join(write(*m, filepath.Join(temp, "manifest.json")), os.WriteFile(filepath.Join(temp, "SHA256SUMS"), []byte(strings.Join(sums, "")), 0o644)); err != nil {
		return err
	}
	return replace(temp, to, accept)
}

// replace copies the files in from to another directory. Unless it may, it
// changes no capture and no result that is there: it reports them, and copies
// nothing. The manifest and the checksums change with a new capture, so for these
// only the entries that are there count.
func replace(from, to string, accept bool) error {
	names, err := filepath.Glob(filepath.Join(from, "*", "*"))
	if err != nil {
		return err
	}
	if !accept {
		var changed []error
		for _, name := range names {
			rel, _ := filepath.Rel(from, name)
			old, err := os.ReadFile(filepath.Join(to, rel))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			now, err2 := os.ReadFile(name)
			if err := errors.Join(err, err2); err != nil {
				return err
			}
			if !bytes.Equal(old, now) {
				changed = append(changed, fmt.Errorf("%s would change", filepath.ToSlash(rel)))
			}
		}
		was, err := manifest(to)
		if err != nil {
			return err
		}
		now, err := manifest(from)
		if err != nil {
			return err
		}
		for _, c := range was.Captures {
			i := slices.IndexFunc(now.Captures, func(n capture.Capture) bool { return n.File == c.File })
			if c.SHA256 != "" && (i < 0 || !reflect.DeepEqual(c, now.Captures[i])) {
				changed = append(changed, fmt.Errorf("the numbers of %s would change", c.File))
			}
		}
		if len(changed) > 0 {
			return fmt.Errorf("nothing is written: look at the changes, and use accept when they are right:\n%w", errors.Join(changed...))
		}
	}
	for _, name := range append(names, filepath.Join(from, "manifest.json"), filepath.Join(from, "SHA256SUMS")) {
		rel, _ := filepath.Rel(from, name)
		b, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(to, rel)), 0o755), os.WriteFile(filepath.Join(to, rel), b, 0o644)); err != nil {
			return err
		}
	}
	return nil
}

func manifest(dir string) (m capture.Manifest, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(b, &m)
}

func write(m capture.Manifest, name string) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(name, append(b, '\n'), 0o644)
}

// decoder returns what another program makes of a file.
type decoder func(name string, f *capture.File) ([]byte, error)

// references writes what the other decoders make of a capture next to it, and
// returns the checksums of these files.
func references(dir, file string, f *capture.File, tshark decoder) (sums []string, err error) {
	for name, decode := range map[string]decoder{capture.Tshark: tshark, capture.AdsAsync: adsAsync} {
		b, err := decode(filepath.Join(dir, filepath.FromSlash(file)), f)
		if err == nil {
			b, err = compress(b)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", file, name, err)
		}
		name := capture.ReferenceName(file, name)
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), b, 0o644); err != nil {
			return nil, err
		}
		sums = append(sums, capture.Sum(b)+"  "+name+"\n")
	}
	return sums, nil
}

// count writes the numbers of a capture into its description.
func count(c *capture.Capture, f *capture.File) {
	c.Packets, c.Messages, c.Datagrams = f.Packets, 0, 0
	for _, x := range f.Messages {
		if x.UDP {
			c.Datagrams++
		} else {
			c.Messages++
		}
	}
	c.Unanswered, c.Unrequested, c.DeviceErrors = 0, 0, 0
	exchanges, _ := f.Exchanges()
	for _, x := range exchanges {
		switch {
		case x.Response == nil:
			c.Unanswered++
		case x.Request == nil:
			c.Unrequested++
		case failed(x.Response.Data[6:]):
			c.DeviceErrors++
		}
	}
}

// failed reports whether an answer has an AMS error, or a result that is not 0.
func failed(ams []byte) bool {
	data := ams[capture.HeaderLen-6:]
	return binary.LittleEndian.Uint32(ams[24:]) != 0 || len(data) >= 4 && binary.LittleEndian.Uint32(data) != 0
}

// derived are fields that tshark takes from other packets, and one that it
// writes without a value.
var derived = []string{"response_in", "response_to", "response_time", "ads_data"}

// wholeMessages gives tshark every message in a packet of its own, for the
// fields: what it makes of them does not depend on how it puts TCP segments
// together. It does not show that the messages are right or all there: raw does.
func wholeMessages(name string, f *capture.File) ([]byte, error) {
	if path.Ext(name) == ".cap" { // no TCP
		return tshark(name, f)
	}
	var packets []capture.Packet
	var frames []int
	for i, m := range f.Messages {
		if m.UDP {
			continue
		}
		total := 40 + len(m.Data)
		if total > 0xFFFF {
			total = 0 // as with an offloaded segment: tshark takes the length of the packet
		}
		ip := binary.BigEndian.AppendUint16([]byte{0x45, 0}, uint16(total))
		ip = append(ip, 0, 0, 0, 0, 64, 6, 0, 0, 192, 0, 2, 1, 192, 0, 2, 2)
		tcp := binary.BigEndian.AppendUint16(nil, uint16(49152+i)) // a connection for each; tshark goes by the lower port
		tcp = binary.BigEndian.AppendUint16(tcp, capture.PortTCP)
		tcp = append(tcp, 0, 0, 0, 1, 0, 0, 0, 1, 0x50, 0x18, 0xFF, 0xFF, 0, 0, 0, 0)
		packets = append(packets, capture.Packet{Time: m.Time, Data: slices.Concat(make([]byte, 12), []byte{8, 0}, ip, tcp, m.Data)})
		frames = append(frames, m.Frame)
	}
	dir, err := os.MkdirTemp("", "captures")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	name = filepath.Join(dir, "whole.pcap")
	if err := os.WriteFile(name, pcap(packets), 0o600); err != nil {
		return nil, err
	}
	b, err := tshark(name, f)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	for line := range bytes.Lines(b) {
		var r capture.Reference
		if err := json.Unmarshal(line, &r); err != nil {
			return nil, err
		}
		r.Frame = frames[r.Frame-1]
		if line, err = json.Marshal(r); err != nil {
			return nil, err
		}
		out.Write(append(line, '\n'))
	}
	return out.Bytes(), nil
}

// mailboxes returns what tshark makes of the messages in EtherCAT frames. It has
// a frame twice, once for each time that it passed the recorder.
func mailboxes(name string, f *capture.File) ([]byte, error) {
	b, err := tshark(name, f)
	if err != nil {
		return nil, err
	}
	var out []byte
	for line := range bytes.Lines(b) {
		var r capture.Reference
		if err := json.Unmarshal(line, &r); err != nil {
			return nil, err
		}
		if slices.ContainsFunc(f.Messages, func(m capture.Message) bool { return m.Frame == r.Frame }) {
			out = append(out, line...)
		}
	}
	return out, nil
}

// tshark returns what tshark makes of the AMS/TCP frames of a file, as lines of
// JSON. Which answer it gives to a request is not used: it
// goes by the invoke ID, and TwinCAT 2 uses one again for the next request.
func tshark(name string, _ *capture.File) ([]byte, error) {
	if path.Ext(name) == ".cap" { // it refuses the times in the files of the ADS Monitor
		converted, remove, err := convert(name)
		if err != nil {
			return nil, err
		}
		defer remove()
		name = converted
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tshark", "-n", "-r", name, "-Y", "ams", "-T", "json", "-J", "frame ams ecat", "--no-duplicate-keys")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var packets []struct {
		Source struct{ Layers map[string]json.RawMessage } `json:"_source"`
	}
	if err := json.Unmarshal(out, &packets); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	for _, p := range packets {
		var frame map[string]any
		if err := json.Unmarshal(p.Source.Layers["frame"], &frame); err != nil {
			return nil, err
		}
		number, err := strconv.Atoi(fmt.Sprint(frame["frame.number"]))
		if err != nil {
			return nil, err
		}
		// One message is an object, more are a list.
		raw := p.Source.Layers["ams"]
		if raw == nil { // in the mailbox of an EtherCAT device
			raw = p.Source.Layers["ecat"]
		}
		var all []any
		if json.Unmarshal(raw, &all) != nil {
			all = []any{nil}
			if err := json.Unmarshal(raw, &all[0]); err != nil {
				return nil, err
			}
		}
		for _, one := range all {
			r := capture.Reference{Frame: number, Fields: map[string]string{}}
			raw := map[string]string{}
			flatten(one, raw)
			for k, v := range raw {
				k = strings.TrimPrefix(k, "ams.")
				if !slices.Contains(derived, k) {
					r.Fields[k] = v
				}
			}
			line, err := json.Marshal(r)
			if err != nil {
				return nil, err
			}
			b.Write(append(line, '\n'))
		}
	}
	return b.Bytes(), nil
}

// image has ads-async 0.3.1, from ads-interop v0.7.0.
const image = "ghcr.io/otfabric/ads-interop-ads-async@sha256:41cce50dd986235d98dc69768dd97813ca6a96b1ce63f9a7458bb5d19e9adc60"

//go:embed decode.py
var decode string

// adsAsync returns what ads-async makes of the AMS/TCP frames, as tshark does.
func adsAsync(_ string, f *capture.File) ([]byte, error) {
	var in strings.Builder
	for _, m := range f.Messages {
		if !m.UDP {
			fmt.Fprintf(&in, "%d %x\n", m.Frame, m.Data)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "-i", "--network", "none", "--entrypoint", "python", image, "-c", decode)
	cmd.Stdin, cmd.Stderr = strings.NewReader(in.String()), os.Stderr
	return cmd.Output()
}

func compress(b []byte) ([]byte, error) {
	var out bytes.Buffer
	z, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	_, err = z.Write(b)
	err = errors.Join(err, z.Close())
	return out.Bytes(), err
}

// flatten collects the fields of a tree of tshark.
func flatten(v any, to map[string]string) {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if s, ok := x.(string); ok {
				if strings.HasPrefix(k, "ams.") {
					to[k] = s
				}
				continue
			}
			flatten(x, to)
		}
	case []any:
		for _, x := range v {
			flatten(x, to)
		}
	}
}
