// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/otfabric/go-ads/capture"
	"github.com/otfabric/go-ads/examples/internal/extest"
)

const want = `from a recorder: true, 9 exchanges, 0 frames dropped, complete: true

device              operation                         requests  errors  sent  received  timed  
192.0.2.10.1.1:851  ReadWrite, handle by name         2         1       56    20        2      
192.0.2.10.1.1:851  ReadState                         1         0       0     8         1      
192.0.2.10.1.1:851  ReadWrite, symbol by name         1         0       27    54        1      
192.0.2.10.1.1:851  Write, value by handle            1         0       14    4         1      
192.0.2.10.1.1:851  Read, value by handle             1         0       12    10        1      
192.0.2.10.1.1:851  AddNotification, value by handle  1         0       40    8         1      
192.0.2.10.1.1:851  DeleteNotification                1         0       4     4         1      
192.0.2.10.1.1:851  Write, release of a handle        1         0       16    4         1      

refused: ReadWrite, handle by name Main.missing: ads: symbol not found (0x710)
subscription to Main.level: 1 samples, ended by the client: true
the file, read again: from a recorder: true, 9 exchanges
`

func TestRun(t *testing.T) {
	plc := extest.PLC(t)
	var out bytes.Buffer
	file := filepath.Join(t.TempDir(), "trace.pcapng")
	if err := run(t.Context(), &out, plc.Target(), file); err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)

	// The file is one that package capture reads, and only its owner may read it.
	r, err := capture.Open(file)
	if err != nil || !r.Reconstructed || len(r.Exchanges) != 9 {
		t.Fatalf("%+v, %v", r, err)
	}
	if info, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("%v, %v", info, err)
	}
}
