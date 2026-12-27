// SPDX-License-Identifier: MIT

package capture

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
}

// Original is the file as it was published.
type Original struct {
	URL      string `json:"url"`
	Member   string `json:"member,omitempty"` // of the ZIP file at URL
	Licence  string `json:"licence"`
	SHA256   string `json:"sha256"`
	Bytes    int64  `json:"bytes"`
	Packets  int    `json:"packets"`
	Modified string `json:"modified"` // what is different in File
}

// LoadExtended reads the list of the captures that are not in the repository,
// since their terms do not allow it or are not known, and checks it against the
// originals in another directory. Every one must be there.
func LoadExtended(dir, originals string) (Manifest, error) {
	return load(filepath.Join(dir, "extended.json"), originals)
}

// LoadAoE does the same for the captures with ADS over EtherCAT, which are kept
// apart from those of a TCP connection.
func LoadAoE(dir, originals string) (Manifest, error) {
	return load(filepath.Join(dir, "aoe.json"), originals)
}

// Load reads the manifest in dir, and checks it against the files there: each
// has its checksum, and there is no other file in the directories there.
func Load(dir string) (Manifest, error) {
	m, err := load(filepath.Join(dir, "manifest.json"), dir)
	if err != nil {
		return m, err
	}
	var known []string
	for _, c := range m.Captures {
		known = append(known, c.File, ReferenceName(c.File, Tshark), ReferenceName(c.File, AdsAsync))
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

// load reads a list, and checks the files in a directory against it.
func load(list, dir string) (Manifest, error) {
	var m Manifest
	b, err := os.ReadFile(list)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, err
	}
	if len(m.Captures) == 0 {
		return m, errors.New("capture: the manifest has no captures")
	}
	seen := map[string]bool{}
	for _, c := range m.Captures {
		b, err := os.ReadFile(filepath.Join(dir, c.File))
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
