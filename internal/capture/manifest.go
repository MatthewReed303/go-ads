// SPDX-License-Identifier: MIT

package capture

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Manifest is testdata/captures/manifest.json, or extended.json or aoe.json there.
type Manifest struct {
	Tshark   string    `json:"tshark"` // version that made the reference results
	Captures []Capture `json:"captures"`
}

// Capture describes a file of testdata/captures.
type Capture struct {
	File     string `json:"file"`
	SHA256   string `json:"sha256"`
	Evidence string `json:"evidence"` // the class, see the README
	Device   string `json:"device"`
	Date     string `json:"date"`
	Covers   string `json:"covers"`

	Original Original `json:"original"`

	Packets      int `json:"packets"`
	Messages     int `json:"messages"`     // AMS/TCP frames
	Datagrams    int `json:"datagrams"`    // of the discovery protocol
	Unanswered   int `json:"unanswered"`   // requests without an answer in the file
	Unrequested  int `json:"unrequested"`  // answers without a request in the file
	DeviceErrors int `json:"deviceErrors"` // answers with an AMS or ADS error

	// Wireshark is there when it does not make the same messages of the file as
	// this package.
	Wireshark *Exception `json:"wireshark,omitempty"`
}

// Exception is a known difference between Wireshark and this package.
type Exception struct {
	// Refused: Wireshark does not read the file.
	Refused bool `json:"refused,omitempty"`
	// Messages is how many it has, when it has some of them twice.
	Messages int    `json:"messages,omitempty"`
	Reason   string `json:"reason"`
}

// Original is the file as it was published.
type Original struct {
	URL     string `json:"url"`
	Member  string `json:"member,omitempty"` // of the ZIP file at URL
	Licence string `json:"licence"`
	SHA256  string `json:"sha256"`
	// Archive is the SHA-256 of what is at URL, when that is a ZIP or gzip file:
	// SHA256 is that of the capture in it.
	Archive  string `json:"archiveSha256,omitempty"`
	Bytes    int64  `json:"bytes"` // at URL
	Packets  int    `json:"packets"`
	Modified string `json:"modified"` // what is different in File
}

// LoadExtended reads the list of the captures that are not in the repository,
// since their terms do not allow it or are not known, and checks it against the
// originals in another directory. Every one must be there.
func LoadExtended(dir, originals string) (Manifest, error) {
	return load(dir, "extended.json", originals)
}

// LoadAoE does the same for the captures with ADS over EtherCAT, which are kept
// apart from those of a TCP connection.
func LoadAoE(dir, originals string) (Manifest, error) {
	return load(dir, "aoe.json", originals)
}

// Load reads the manifest in dir, and checks it against the files there: each
// has its checksum, also the results of the other decoders, which have theirs in
// SHA256SUMS, and there is no other file in the directories there.
func Load(dir string) (Manifest, error) {
	m, err := load(dir, "manifest.json", dir)
	if err != nil {
		return m, err
	}
	var known []string
	for _, c := range m.Captures {
		known = append(known, c.File, ReferenceName(c.File, Tshark), ReferenceName(c.File, AdsAsync))
	}
	if err := checkSums(dir, known); err != nil {
		return m, err
	}
	files, err := filepath.Glob(filepath.Join(dir, "*", "*"))
	if err != nil {
		return m, err
	}
	for _, f := range files {
		rel := filepath.ToSlash(strings.TrimPrefix(f, dir+string(filepath.Separator)))
		if !slices.Contains(known, rel) {
			return m, fmt.Errorf("capture: %s is not in the manifest", rel)
		}
	}
	return m, nil
}

// checkSums checks that SHA256SUMS has the files, and no others, with their
// checksums.
func checkSums(dir string, files []string) error {
	b, err := readIn(dir, "SHA256SUMS")
	if err != nil {
		return err
	}
	sums := map[string]string{}
	for line := range strings.Lines(string(b)) {
		sum, name, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "  ")
		if sums[name] != "" || !slices.Contains(files, name) {
			return fmt.Errorf("capture: SHA256SUMS has %q, which is twice there or not in the manifest", name)
		}
		sums[name] = sum
	}
	for _, f := range files {
		b, err := readIn(dir, f)
		if err != nil {
			return err
		}
		if got := Sum(b); got != sums[f] {
			return fmt.Errorf("capture: %s has the SHA-256 %s, SHA256SUMS has %q", f, got, sums[f])
		}
	}
	return nil
}

// Distinct checks that no two captures in the three lists in dir have the same
// content, under whatever name. It does not read the captures.
func Distinct(dir string) error {
	seen := map[string]string{}
	for _, list := range []string{"manifest.json", "extended.json", "aoe.json"} {
		m, err := read(dir, list)
		if err != nil {
			return err
		}
		for _, c := range m.Captures {
			// The file can be what was published.
			for _, sum := range slices.Compact([]string{c.SHA256, c.Original.SHA256}) {
				if other := seen[sum]; other != "" {
					return fmt.Errorf("capture: %s is the same as %s", c.File, other)
				}
				seen[sum] = c.File
			}
		}
	}
	return nil
}

// readIn reads a file below dir. The name comes from a list, and cannot lead elsewhere.
func readIn(dir, name string) ([]byte, error) {
	f, err := os.OpenInRoot(dir, filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}

// read reads a list in dir.
func read(dir, list string) (Manifest, error) {
	var m Manifest
	b, err := readIn(dir, list)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, err
	}
	if len(m.Captures) == 0 {
		return m, errors.New("capture: the manifest has no captures")
	}
	// What reads and writes the captures joins File to a directory.
	for _, c := range m.Captures {
		if !filepath.IsLocal(filepath.FromSlash(c.File)) {
			return m, fmt.Errorf("capture: %q is no file below the directory of the captures", c.File)
		}
	}
	return m, nil
}

// load reads a list in a directory, and checks the files in dir against it.
func load(lists, list, dir string) (Manifest, error) {
	m, err := read(lists, list)
	if err != nil {
		return m, err
	}
	seen := map[string]bool{}
	for _, c := range m.Captures {
		b, err := readIn(dir, c.File)
		if err != nil {
			return m, err
		}
		if got := Sum(b); got != c.SHA256 {
			return m, fmt.Errorf("capture: %s has the SHA-256 %s, want %s", c.File, got, c.SHA256)
		}
		if seen[c.File] {
			return m, fmt.Errorf("capture: %s is twice in the manifest", c.File)
		}
		seen[c.File] = true
	}
	return m, nil
}

// Sum returns the SHA-256 of b in hexadecimal.
func Sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
