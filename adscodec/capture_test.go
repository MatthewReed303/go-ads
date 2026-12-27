// SPDX-License-Identifier: MIT

package adscodec

import (
	"testing"

	"github.com/otfabric/go-ads/internal/capture"
)

// seeds returns messages that devices and tools sent, as seeds of the fuzz
// tests: the content of the discovery datagrams, or the data of the requests or
// answers with a command.
func seeds(f *testing.F, udp bool, command uint16, answer bool) (all [][]byte) {
	f.Helper()
	messages, err := capture.Seeds("../testdata/captures")
	if err != nil {
		f.Fatal(err)
	}
	for _, m := range messages {
		switch {
		case m.UDP != udp:
		case udp:
			all = append(all, m.Data)
		case m.Data[22] == byte(command) && (m.Data[24]&1 != 0) == answer:
			all = append(all, m.Data[capture.HeaderLen:])
		}
	}
	if len(all) == 0 {
		f.Fatal("no seeds")
	}
	return all
}
