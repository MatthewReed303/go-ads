// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"github.com/otfabric/go-ads/capture"
	"github.com/otfabric/go-ads/examples/internal/extest"
)

const want = `56 exchanges in 2m8s

client                  device                 operation                   requests  errors  median     max        
192.168.1.99.1.1:32807  5.13.117.96.1.1:10000  ReadState                   17        0       1.043ms    1.16ms     
192.168.1.99.1.1:32807  5.13.117.96.1.1:200    Read, group 0x1             15        0       200.259ms  200.348ms  
192.168.1.99.1.1:32806  5.13.117.96.1.1:10000  ReadWrite, group 0xc8       8         3       677µs      701µs      
192.168.1.99.1.1:32771  5.13.117.96.1.1:10000  ReadState                   3         0       768µs      1.108ms    
192.168.1.99.1.1:32808  5.13.117.96.1.1:100    AddNotification, group 0x1  2         0       355µs      1.055ms    
192.168.1.99.1.1:32806  5.13.117.96.1.1:10000  Read, group 0x2bc           2         0       1.259ms    1.263ms    
192.168.1.99.1.1:32808  5.13.117.96.1.1:100    DeleteNotification          1         0       351µs      351µs      
192.168.1.99.1.1:32806  5.13.117.96.1.1:500    ReadDeviceInfo              1         1       338µs      338µs      
192.168.1.99.1.1:32806  5.13.117.96.1.1:800    ReadDeviceInfo              1         0       373µs      373µs      
192.168.1.99.1.1:32806  5.13.117.96.1.1:900    ReadDeviceInfo              1         1       345µs      345µs      
192.168.1.99.1.1:32806  5.13.117.96.1.1:300    ReadDeviceInfo              1         0       349µs      349µs      
192.168.1.99.1.1:32806  5.13.117.96.1.1:10000  Read, group 0xdc            1         0       682µs      682µs      
192.168.1.99.1.1:32806  5.13.117.96.1.1:10000  Read, group 0x2bf           1         0       193.332ms  193.332ms  
192.168.1.99.1.1:32806  5.13.117.96.1.1:10000  Read, group 0x384           1         0       1.13ms     1.13ms     
192.168.1.99.1.1:32806  5.13.117.96.1.1:10000  Read, group 0x2be           1         0       858µs      858µs      

refused by the device:
  packet 36, 5.13.117.96.1.1:10000: ReadWrite, group 0xc8: ads: no real time (0x2)
  packet 40, 5.13.117.96.1.1:10000: ReadWrite, group 0xc8: ads: no real time (0x2)
  packet 46, 5.13.117.96.1.1:10000: ReadWrite, group 0xc8: ads: no real time (0x2)
  and 2 more

subscriptions:
  handle 17 of 5.13.117.96.1.1:100, group 0x1 offset 0xffff, every 0s: 0 samples, ended by the client: true
  handle 18 of 5.13.117.96.1.1:100, group 0x1 offset 0xffff, every 0s: 0 samples, ended by the client: false

174 packets, 110 AMS messages; complete: false (2 unanswered, 0 without request, 0 gaps, 0 malformed)
6 discovery datagrams; requests for a route with a password in packets [8]
`

func TestRun(t *testing.T) {
	var out bytes.Buffer
	file := filepath.Join("..", "..", "testdata", "captures", "iti", "unknown_cx1020_route-then-online.pcap")
	if err := run(t.Context(), &out, file); err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)
}

// A file that is no recording is an error, and nothing is printed.
func TestNoRecording(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), &out, "main.go"); !errors.Is(err, capture.ErrFormat) || out.Len() != 0 {
		t.Fatalf("%v, %q", err, out.String())
	}
}
