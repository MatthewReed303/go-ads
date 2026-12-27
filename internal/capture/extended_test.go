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
		"ReadDeviceInfo request": 8, "ReadDeviceInfo response": 8,
		"Read request": 307, "Read response": 296, "Read response, error": 1,
		"ReadState request": 2, "ReadState response, error": 2,
		"Write request": 13, "Write response": 13,
		"AddNotification request": 20, "AddNotification response": 18,
		"Notification request": 67, malformedNotification: 2,
		"ReadWrite request": 55, longReadWrite: 41, "ReadWrite response": 89, "ReadWrite response, error": 5,
		"tshark: answer to a ReadWrite not decoded":                   6,
		"tshark: answer to a Read with less than 2 bytes not decoded": 19,
		"ads-async: result of a ReadState not decoded":                2,
		tripSame: 902, tripOneWay: 2, tripRefused: 43,
	})
}

func TestExchangesExtended(t *testing.T) {
	dir, m := extended(t)
	// 19 and 9 are of tf6000-72: the router sends the requests to 127.0.0.1.1.1,
	// and the server answers from its own NetID.
	checkExchanges(t, dir, m, [3]int{4 + 19, 9, 55})
}

func TestTablesExtended(t *testing.T) {
	dir, m := extended(t)
	checkTables(t, dir, m, tables{symbols: 2602, types: 783, members: 2591, attributes: 419, sized: 2586, same: 419, padded: 2725, other: 239, masked: 2})
}

func aoe(t *testing.T) (string, capture.Manifest) {
	t.Helper()
	dir := os.Getenv("ADS_CAPTURES")
	m, err := capture.LoadAoE(corpus, dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, m
}

// TestAoEExtended has the captures with ADS over EtherCAT, apart from those of
// TCP: the codecs do not depend on the transport.
func TestAoEExtended(t *testing.T) {
	dir, m := aoe(t)
	checkCorpus(t, dir, m, tally{"Write request": 4, "Write response": 2, tripSame: 6})
	checkExchanges(t, dir, m, [3]int{2, 0, 2})
}
