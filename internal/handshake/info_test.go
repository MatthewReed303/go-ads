// SPDX-License-Identifier: MIT

package handshake

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/secure"
)

var router = ams.NetID{10, 20, 30, 40, 1, 1}

// The layout is that of TlsConnectInfo::Encode in AdsLib at 8642936.
func TestInfo(t *testing.T) {
	want := "4000" + "1000" + "01" + "00" + "0a141e280101" + "00" + "00" + "0000" + strings.Repeat("00", 16) + hex.EncodeToString([]byte("host")) + strings.Repeat("00", 28)
	if got := hex.EncodeToString(info{flags: flagSelfSigned, netID: router, name: "host"}.append(nil)); got != want {
		t.Errorf("%s, want %s", got, want)
	}
	for _, n := range []int{0, 1, 31, 32, 33, 64, 1023} {
		in := info{flags: flagResponse | flagAllowed, error: 3, netID: router, name: strings.Repeat("n", n)}
		b := in.append(nil)
		if size := 64 + max(0, n+1-32); len(b) != size {
			t.Errorf("a name of %d: %d bytes, want %d", n, len(b), size)
		}
		r := bytes.NewReader(append(b, 1, 2, 3))
		if got, err := readInfo(r, true, nil); err != nil || got != in || r.Len() != 3 {
			t.Errorf("a name of %d: %+v, %v, %d bytes left", n, got, err, r.Len())
		}
	}
}

// change returns a request with other bytes from offset on.
func change(name string, offset int, to ...byte) []byte {
	b := info{netID: router, name: name}.append(nil)
	copy(b[offset:], to)
	return b
}

func TestReadInfoRefuses(t *testing.T) {
	long := strings.Repeat("n", 40)
	for name, b := range map[string][]byte{
		"version 0":                    change("a", 4, 0),
		"version 2":                    change("a", 4, 2),
		"an answer to a request":       change("a", 2, 1),
		"unknown flag":                 change("a", 3, 2),
		"length too small":             change("a", 0, 63),
		"length too large":             change("a", 0, 65),
		"login without length":         change("a", 12, 1),
		"name too long":                change("a", 14, 1, 4),
		"name longer than the message": change("a", 14, 33),
		"name does not end":            change("a", 32, bytes.Repeat([]byte{'n'}, 32)...),
		"name ends before its length":  change(long, 40, 0),
		"short name, other length":     change("a", 14, 5),
	} {
		if _, err := readInfo(bytes.NewReader(append(b, make([]byte, 600)...)), false, nil); !errors.Is(err, secure.ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := readInfo(bytes.NewReader(change("a", 4, 2)), false, nil); !errors.Is(err, secure.RefusedVersion) {
		t.Error(err)
	}
	if _, err := readInfo(bytes.NewReader(change("a", 0)), true, nil); !errors.Is(err, secure.ErrMalformed) {
		t.Errorf("a request for an answer: %v", err)
	}
	whole := info{netID: router, name: long}.append(nil)
	for n := range whole {
		if _, err := readInfo(bytes.NewReader(whole[:n]), false, nil); !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
}

func TestReadInfoLogin(t *testing.T) {
	b := change("a", 12, 5, 7)
	b[0] += 12
	if i, err := readInfo(bytes.NewReader(append(b, "user\x00secret\x00"...)), false, nil); err != nil || !i.login || i.name != "a" {
		t.Errorf("%+v, %v", i, err)
	}
}

func FuzzReadInfo(f *testing.F) {
	f.Add(info{netID: router, name: "a"}.append(nil), false)
	f.Add(info{flags: flagResponse | flagAllowed, netID: router, name: strings.Repeat("n", 100)}.append(nil), true)
	f.Fuzz(func(t *testing.T, b []byte, response bool) {
		r := bytes.NewReader(b)
		i, err := readInfo(r, response, nil)
		if err != nil {
			return
		}
		if i.login {
			return // it is not kept
		}
		if checkName(i.name) != nil {
			t.Fatalf("%+v cannot be sent", i)
		}
		if again, err := readInfo(bytes.NewReader(i.append(nil)), response, nil); err != nil || again != i {
			t.Fatalf("%+v, %v, want %+v", again, err, i)
		}
	})
}
