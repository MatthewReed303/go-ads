// SPDX-License-Identifier: MIT

package server_test

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

// A name with a control character is refused: it would write to the terminal or the log
// of who lists the directory, and no program of a PLC has such a name.
func TestFileNamesWithoutControlCharacters(t *testing.T) {
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		f.put("a", "1")
		for _, p := range []string{"a\nb", "a\rb", "\tb", "x\x1b[2J", "a\x7f", "\x01", "sub/a\nb", "a\u0085b", "a\u009bK"} {
			_, err := f.tryOpen(modeWrite, p)
			code(t, fmt.Sprintf("create %q", p), err, adscodec.CodeNotFound)
			_, err = f.tryOpen(modeRead, p)
			code(t, fmt.Sprintf("open %q", p), err, adscodec.CodeNotFound)
			code(t, fmt.Sprintf("rename to %q", p), f.rename(0x80, "a", p), adscodec.CodeNotFound)
			code(t, fmt.Sprintf("delete %q", p), f.delete(0x80, p), adscodec.CodeNotFound)
		}
		entries, err := os.ReadDir(f.dir)
		if err != nil || len(entries) != 2 { // a and sub
			t.Errorf("%v, %v", entries, err)
		}
		// Other names are as before.
		for _, p := range []string{"caf\u00e9", "a b", "a\u00a0b"} {
			h, err := f.tryOpen(modeWrite, p)
			if err != nil {
				t.Fatalf("create %q: %v", p, err)
			}
			if err := f.close(h); err != nil {
				t.Error(err)
			}
		}
		// A byte from 0x80 that is no UTF-8 is a letter of a code page: the server passes it
		// on, and the file system of this machine decides whether it can be a name.
		for _, p := range []string{"gr\xfc\xdfe", "\x85"} {
			h, err := f.tryOpen(modeWrite, p)
			if err == nil {
				err = f.close(h)
			}
			if err != nil && !errors.Is(err, adscodec.CodeDeviceError) {
				t.Errorf("create %q: %v", p, err)
			}
		}
	})
}
