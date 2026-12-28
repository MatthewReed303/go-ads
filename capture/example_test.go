// SPDX-License-Identifier: MIT

package capture_test

import (
	"fmt"

	"github.com/otfabric/go-ads/capture"
)

// What a client and a device did, from a recording of the network. The file is of a
// Beckhoff CX1020 and belongs to the ICS pcap collection of ITI; see
// THIRD_PARTY_NOTICES.md.
func ExampleRecording_Traffic() {
	r, err := capture.Open("../testdata/captures/iti/unknown_cx1020_route-then-online.pcap")
	if err != nil {
		fmt.Println(err)
		return
	}
	// A recording can begin in the middle and have holes. Quality says so.
	fmt.Println("complete:", r.Quality.Complete())
	for _, t := range r.Traffic() {
		if t.Errors > 0 {
			fmt.Printf("%v to %v, %s: %d requests, %d refused\n", t.Client, t.Device, t.Operation(), t.Requests, t.Errors)
		}
	}
	// Output:
	// complete: false
	// 192.168.1.99.1.1:32806 to 5.13.117.96.1.1:10000, ReadWrite, group 0xc8: 8 requests, 3 refused
	// 192.168.1.99.1.1:32806 to 5.13.117.96.1.1:500, ReadDeviceInfo: 1 requests, 1 refused
	// 192.168.1.99.1.1:32806 to 5.13.117.96.1.1:900, ReadDeviceInfo: 1 requests, 1 refused
}
