// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/internal/capture"
)

// A capture or a result that is there does not change without being accepted,
// and then nothing is written.
func TestReplace(t *testing.T) {
	put := func(dir string, files map[string]string, captures ...capture.Capture) string {
		for name, text := range files {
			p := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := write(capture.Manifest{Captures: captures}, filepath.Join(dir, "manifest.json")); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	a, b := capture.Capture{File: "a/x", SHA256: "1", Messages: 5}, capture.Capture{File: "a/y", SHA256: "2"}
	fewer, listed := a, b
	fewer.Messages, listed.SHA256 = 4, ""
	for name, c := range map[string]struct {
		files    map[string]string
		captures []capture.Capture
		want     string
	}{
		"the same":         {map[string]string{"a/x": "one", "SHA256SUMS": "new"}, []capture.Capture{a, b}, ""},
		"a new capture":    {map[string]string{"a/x": "one", "a/y": "two", "SHA256SUMS": "new"}, []capture.Capture{a, b}, ""},
		"another content":  {map[string]string{"a/x": "two", "SHA256SUMS": "new"}, []capture.Capture{a, b}, "a/x would change"},
		"another number":   {map[string]string{"a/x": "one", "SHA256SUMS": "new"}, []capture.Capture{fewer, b}, "the numbers of a/x would change"},
		"one that is gone": {map[string]string{"a/y": "two", "SHA256SUMS": "new"}, []capture.Capture{b}, "the numbers of a/x would change"},
	} {
		to := put(t.TempDir(), map[string]string{"a/x": "one", "SHA256SUMS": "old"}, a, listed)
		from := put(t.TempDir(), c.files, c.captures...)
		err := replace(from, to, false)
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if sums, _ := os.ReadFile(filepath.Join(to, "SHA256SUMS")); (string(sums) == "new") != (c.want == "") {
			t.Errorf("%s: it wrote %q", name, sums)
		}
		if err := replace(from, to, true); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if sums, _ := os.ReadFile(filepath.Join(to, "SHA256SUMS")); string(sums) != "new" {
			t.Errorf("%s: accepted, and it is %q", name, sums)
		}
	}
}

func TestCompare(t *testing.T) {
	ours := []string{"1 a", "2 b", "2 c"}
	twice := &capture.Exception{Messages: 4}
	for name, c := range map[string]struct {
		theirs []string
		e      *capture.Exception
		good   bool
	}{
		"the same":             {ours, nil, true},
		"one is missing":       {ours[:2], nil, false},
		"one more":             {append(ours[:3:3], "3 d"), nil, false},
		"another frame":        {[]string{"1 a", "2 b", "3 c"}, nil, false},
		"another order":        {[]string{"1 a", "2 c", "2 b"}, nil, false},
		"one twice":            {[]string{"1 a", "2 b", "2 c", "3 c"}, twice, true},
		"one twice, unknown":   {[]string{"1 a", "2 b", "2 c", "3 d"}, twice, false},
		"twice, one missing":   {[]string{"1 a", "2 b", "3 b", "4 b"}, twice, false},
		"it is not twice":      {ours, twice, false},
		"twice, no exception":  {[]string{"1 a", "2 b", "2 c", "3 c"}, nil, false},
		"another kind of note": {ours, &capture.Exception{Refused: true}, true},
	} {
		if err := compare(ours, c.theirs, c.e); (err == nil) != c.good {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A list names its files below the directory of the captures. One that leads elsewhere is
// refused before anything is read or written by its name.
func TestRunListLocal(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	lists := filepath.FromSlash(captures)
	if err := os.MkdirAll(lists, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "originals")
	for _, name := range []string{"../outside.pcap", "/outside.pcap", "a/../../outside.pcap", ""} {
		if err := write(capture.Manifest{Captures: []capture.Capture{{File: name, SHA256: "1"}}}, filepath.Join(lists, "manifest.json")); err != nil {
			t.Fatal(err)
		}
		for _, command := range []string{"fetch", "count", "verify"} {
			if err := runList(command, "manifest.json", dir); err == nil || !strings.Contains(err.Error(), "no file below") {
				t.Errorf("%s with %q: %v", command, name, err)
			}
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%q: something was made in %s: %v", name, dir, err)
		}
	}
	// A name below the directory gets as far as its file, which is not there.
	if err := write(capture.Manifest{Captures: []capture.Capture{{File: "a/x.pcap", SHA256: "1"}}}, filepath.Join(lists, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	if err := runList("count", "manifest.json", dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a local name: %v", err)
	}
}
