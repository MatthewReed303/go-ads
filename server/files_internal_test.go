// SPDX-License-Identifier: MIT

package server

import (
	"errors"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

// What two requests at a time do to one file, and the end of a connection
// during one of them. Over the network the moment cannot be chosen.
func TestOpenFileStates(t *testing.T) {
	f, err := OpenFiles(t.TempDir(), FileOptions{Write: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	c := &conn{link: &link{}}
	open := func() (uint32, *openFile) {
		b, err := c.openFile(f, (adscodec.FileModeWrite | adscodec.FileModeBinary | adscodec.FileModePlus).WithRoot(1), Request{ReadLength: 4, Data: []byte("a")})
		if err != nil {
			t.Fatal(err)
		}
		h, _ := adscodec.ParseHandle(b)
		return h, c.files.files[h]
	}
	h, o := open()
	if err := o.begin(); err != nil {
		t.Fatal(err)
	}
	for name, do := range map[string]func(Request) ([]byte, error){"close": c.closeFile, "read": c.readFile, "write": c.writeFile} {
		if _, err := do(Request{Offset: h}); !errors.Is(err, adscodec.CodeBusy) {
			t.Error(name, err)
		}
	}
	// The connection ends: the request that uses the file closes it.
	c.files.release()
	if len(f.open) != 1 {
		t.Error("closed while it is in use")
	}
	if err := o.begin(); !errors.Is(err, adscodec.CodeInvalidIndexOffset) {
		t.Error(err)
	}
	o.end()
	o.release()
	if len(f.open) != 0 {
		t.Error("not closed")
	}
	// A request that comes late gets no handle, and leaves nothing open.
	if _, err := c.openFile(f, (adscodec.FileModeRead | adscodec.FileModeBinary).WithRoot(1), Request{ReadLength: 4, Data: []byte("a")}); !errors.Is(err, adscodec.CodeNoMoreHandles) || len(f.open) != 0 {
		t.Error(err, len(f.open))
	}

	// Errors of the file system reach the client.
	c = &conn{link: &link{}}
	h, o = open()
	_ = o.file.Close()
	if _, err := c.readFile(Request{Offset: h, ReadLength: 1}); !errors.Is(err, adscodec.CodeDeviceError) {
		t.Error(err)
	}
	if _, err := c.writeFile(Request{Offset: h, Data: []byte("1")}); !errors.Is(err, adscodec.CodeDeviceError) || f.bytes != 0 {
		t.Error(err, f.bytes)
	}
	if _, err := c.closeFile(Request{Offset: h}); !errors.Is(err, adscodec.CodeDeviceError) || len(f.open) != 0 {
		t.Error(err)
	}
}

// The numbers of handles start again, and one in use is left out.
func TestFileHandleNumbers(t *testing.T) {
	c := &conn{link: &link{}}
	c.lastFile.Store(lastFileHandle - firstFileHandle - 1)
	c.files.searches = map[uint32]*search{firstFileHandle: {}}
	for _, want := range []uint32{lastFileHandle, firstFileHandle + 1} {
		if h, ok := addHandle(&c.files, &c.files.searches, 9, &c.lastFile, &search{}); !ok || h != want {
			t.Errorf("%#x, want %#x", h, want)
		}
	}
}

func FuzzMatches(f *testing.F) {
	f.Add("a*b?", "axxbc")
	f.Add("**", "")
	f.Fuzz(func(t *testing.T, pattern, name string) {
		if len(pattern) > 20 || len(name) > 20 {
			return
		}
		if got, want := matches(pattern, name), pattern == "*.*" || slowMatches(pattern, name); got != want {
			t.Fatalf("%q %q: %v, want %v", pattern, name, got, want)
		}
	})
}

// slowMatches is the definition.
func slowMatches(p, n string) bool {
	switch {
	case p == "":
		return n == ""
	case p[0] == '*':
		return slowMatches(p[1:], n) || n != "" && slowMatches(p, n[1:])
	}
	return n != "" && (p[0] == '?' || p[0] == n[0]) && slowMatches(p[1:], n[1:])
}
