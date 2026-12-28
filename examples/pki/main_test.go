// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
	"time"

	"github.com/otfabric/go-ads/secure"
)

func TestRun(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pki")
	var out bytes.Buffer
	if err := run(t.Context(), &out, dir, "gateway", 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	// The fingerprint is another one each time: the key is new.
	m := regexp.MustCompile(`\Agateway\.crt and gateway\.key in .*pki, valid for 2 days\nfingerprint: ([0-9a-f]{64})\n\z`).FindStringSubmatch(out.String())
	if m == nil {
		t.Fatalf("%q", out.String())
	}
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "gateway.crt"), filepath.Join(dir, "gateway.key"))
	if err != nil {
		t.Fatal(err)
	}
	if got := secure.FingerprintOf(pair.Leaf).String(); got != m[1] {
		t.Errorf("printed %s, the file has %s", m[1], got)
	}
	if left := time.Until(pair.Leaf.NotAfter); left < 47*time.Hour || left > 48*time.Hour {
		t.Error(left)
	}
	if info, err := os.Stat(filepath.Join(dir, "gateway.key")); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}

	// A second run replaces nothing.
	if err := run(t.Context(), &out, dir, "gateway", time.Hour); !errors.Is(err, fs.ErrExist) {
		t.Error(err)
	}
}
