// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/bootproject"
	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/internal/simplc"
)

const want = `3 files of 192.0.2.10.1.1, complete: true, changed meanwhile: 0
  CurrentConfig.xml, 29 bytes, sha256 b79729d6
  Plc/Port_851.app, 26 bytes, sha256 f3172dba
  Plc/Port_851.bootdata, 16 bytes, sha256 8c156878
Plc/Port_851.app: differs, 26 bytes in the archive, 40 on the device
2 files are the same; TwinCAT is in Run
nothing written: TwinCAT is not in Config. Switch it, or agree with -not-in-config
1 files that are replaced: saved
Plc/Port_851.app: written
complete: true
3 files are the same; TwinCAT is in Config
`

// Backup, then the device gets another program, compare, and restore.
func TestRun(t *testing.T) {
	leakcheck.Check(t)
	root := t.TempDir()
	plc, err := simplc.StartSystem(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := plc.Close(); err != nil {
			t.Error(err)
		}
	})
	file := filepath.Join(t.TempDir(), "boot.zip")
	var out bytes.Buffer
	do := func(action string, yes, notInConfig bool) error {
		return run(t.Context(), &out, plc.Target(), action, file, yes, notInConfig)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(do("backup", false, false))

	program := filepath.Join(root, "Boot", "Plc", "Port_851.app")
	must(os.WriteFile(program, []byte("compiled program, build 8, a longer one\n"), 0o644))
	must(do("compare", false, false))

	// Not without -yes, and not while TwinCAT runs.
	if err := do("restore", false, false); err == nil {
		t.Fatal("restored without -yes")
	}
	if err := do("restore", true, false); !errors.Is(err, bootproject.ErrState) {
		t.Fatal(err)
	}
	plc.Server.SetState(adscodec.DeviceState{ADS: adscodec.StateConfig})
	must(do("restore", true, false))
	must(do("compare", false, false))
	extest.Equal(t, out.String(), want)

	if b, err := os.ReadFile(program); err != nil || string(b) != simplc.Project["Plc/Port_851.app"] {
		t.Errorf("%q, %v", b, err)
	}
	// The program that was replaced is in the second archive.
	b, err := os.ReadFile(file + ".before.zip")
	must(err)
	before, err := bootproject.Read(bytes.NewReader(b), int64(len(b)))
	if err != nil || len(before.Files) != 1 || string(before.Files[0].Data) != "compiled program, build 8, a longer one\n" {
		t.Errorf("%+v, %v", before, err)
	}
}
