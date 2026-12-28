// SPDX-License-Identifier: MIT

package capture

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// Traffic is what a client and a device did with one kind of request.
type Traffic struct {
	Client, Device ams.Addr
	Command        uint16
	Group          uint32 // for the commands that have one

	Requests, Answers int
	Errors            int // answers with an error, also in a part of a sum command
	Sent, Received    int // bytes of ADS data

	Times Times
}

// Operation is what the request does, such as "Read, value by handle".
func (t *Traffic) Operation() string { return operation(t.Command, t.Group) }

// Operation is what the request does, such as "Read, value by handle".
func (e *Exchange) Operation() string { return operation(e.Command, e.Group) }

// Times say how long answers took, where the recording was made: the network can be in them.
type Times struct {
	Count    int // with a request and an answer, and a clock that went forward
	Negative int // left out, since the clock went back

	Min, Median, Max time.Duration
	// P95 and P99 were not reached by that many percent of the answers. They are 0 with less
	// than 20 and 100 answers, which say nothing about them.
	P95, P99 time.Duration
}

// Traffic sums up the exchanges, for each client, device and kind of request.
func (r *Recording) Traffic() []Traffic {
	type key struct {
		client, device ams.Addr
		command        uint16
		group          uint32
	}
	places, all, took := map[key]int{}, []Traffic{}, [][]time.Duration{}
	for i := range r.Exchanges {
		e := &r.Exchanges[i]
		k := key{e.Client, e.Device, e.Command, e.Group}
		n, ok := places[k]
		if !ok {
			n = len(all)
			places[k] = n
			all, took = append(all, Traffic{Client: e.Client, Device: e.Device, Command: e.Command, Group: e.Group}), append(took, nil)
		}
		t := &all[n]
		t.Sent += e.Sent
		t.Received += e.Received
		if e.Frame != 0 {
			t.Requests++
		}
		if e.AnswerFrame != 0 {
			t.Answers++
		}
		if e.Failed() {
			t.Errors++
		}
		switch {
		case !e.Answered():
		case e.Took < 0:
			t.Times.Negative++
		default:
			took[n] = append(took[n], e.Took)
		}
	}
	for i := range all {
		all[i].Times.set(took[i])
	}
	slices.SortStableFunc(all, func(a, b Traffic) int { return cmp.Compare(b.Requests+b.Answers, a.Requests+a.Answers) })
	return all
}

func (t *Times) set(all []time.Duration) {
	if t.Count = len(all); t.Count == 0 {
		return
	}
	slices.Sort(all)
	// The smallest value that has this share of the others at or below it.
	at := func(percent int) time.Duration { return all[(len(all)*percent+99)/100-1] }
	t.Min, t.Median, t.Max = all[0], at(50), all[len(all)-1]
	if len(all) >= 20 {
		t.P95 = at(95)
	}
	if len(all) >= 100 {
		t.P99 = at(99)
	}
}

var commands = map[uint16]string{
	adscodec.CmdReadDeviceInfo: "ReadDeviceInfo", adscodec.CmdRead: "Read", adscodec.CmdWrite: "Write", adscodec.CmdReadState: "ReadState", adscodec.CmdWriteControl: "WriteControl",
	adscodec.CmdAddNotification: "AddNotification", adscodec.CmdDeleteNotification: "DeleteNotification", adscodec.CmdReadWrite: "ReadWrite",
}

// groups have the same meaning at every port that has them.
var groups = map[uint32]string{
	adscodec.GroupHandleByName: "handle by name", adscodec.GroupValueByName: "value by name", adscodec.GroupValueByHandle: "value by handle", adscodec.GroupReleaseHandle: "release of a handle",
	adscodec.GroupInfoByName: "place by name", adscodec.GroupInfoByNameEx: "symbol by name", adscodec.GroupSymbolVersion: "symbol version", adscodec.GroupSymbolUpload: "all symbols",
	adscodec.GroupUploadInfo: "size of the symbols", adscodec.GroupUploadInfo2: "size of the symbols and types", adscodec.GroupTypeUpload: "all types", adscodec.GroupTypeByName: "type by name",
	adscodec.GroupDeviceState: "device state", adscodec.GroupInput: "inputs", adscodec.GroupInputBit: "input bit", adscodec.GroupOutput: "outputs", adscodec.GroupOutputBit: "output bit",
	adscodec.GroupSumRead: "sum of reads", adscodec.GroupSumReadEx: "sum of reads", adscodec.GroupSumReadEx2: "sum of reads", adscodec.GroupSumWrite: "sum of writes",
	adscodec.GroupSumReadWrite: "sum of read-writes", adscodec.GroupSumAddNotification: "sum of subscriptions", adscodec.GroupSumDeleteNotification: "sum of unsubscriptions",
}

// operation leaves out the name of a group that has another meaning at another port.
func operation(command uint16, group uint32) string {
	name, ok := commands[command]
	switch {
	case !ok:
		return fmt.Sprintf("command %d", command)
	case groups[group] != "":
		return name + ", " + groups[group]
	case command == adscodec.CmdRead || command == adscodec.CmdWrite || command == adscodec.CmdReadWrite || command == adscodec.CmdAddNotification:
		return fmt.Sprintf("%s, group %#x", name, group)
	}
	return name
}
