// SPDX-License-Identifier: MIT

//go:build captures

package capture_test

import (
	"os"
	"testing"

	"github.com/otfabric/go-ads/internal/capture"
)

// extended is where "captures extended" put the captures that are not in the
// repository. The tests of this file are for "make captures-extended", and fail
// without them.
func extended(t *testing.T) (string, capture.Manifest) {
	t.Helper()
	dir := os.Getenv("ADS_CAPTURES")
	m, err := capture.LoadExtended(corpus, dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, m
}

func TestCorpusExtended(t *testing.T) {
	dir, m := extended(t)
	checkCorpus(t, dir, m, tally{
		"ReadDeviceInfo request": 7, "ReadDeviceInfo response": 7,
		"Read request": 284, "Read response": 283, "Read response, error": 1,
		"ReadState request": 2, "ReadState response, error": 2,
		"Write request": 11, "Write response": 11,
		"AddNotification request": 17, "AddNotification response": 15,
		"Notification request": 64, malformedNotification: 2,
		"ReadWrite request": 48, longReadWrite: 41, "ReadWrite response": 82, "ReadWrite response, error": 5,
		"tshark: answer to a ReadWrite not decoded":                   6,
		"tshark: answer to a Read with less than 2 bytes not decoded": 9,
		"ads-async: result of a ReadState not decoded":                2,
	})
}

func TestExchangesExtended(t *testing.T) {
	dir, m := extended(t)
	checkExchanges(t, dir, m, [3]int{4, 0, 37})
}

func TestTablesExtended(t *testing.T) {
	dir, m := extended(t)
	checkTables(t, dir, m, tables{symbols: 962, types: 570, members: 1030, attributes: 368, sized: 962, same: 219, padded: 1205, other: 108})
}
