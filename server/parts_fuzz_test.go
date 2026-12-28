// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// FuzzTakeApart gives the forwarding a request and an answer of strangers. Leaving parts of a
// sum out has to give a sum that reads the same, and the answer to it, put together again,
// one code for each part.
func FuzzTakeApart(f *testing.F) {
	const byHandle = adscodec.GroupValueByHandle
	reads := adscodec.AppendSumReadRequest(nil, []adscodec.ReadRequest{{Group: byHandle, Offset: 1, Length: 2}, {Group: byHandle, Offset: 2, Length: 3}})
	writes, _ := adscodec.AppendSumWriteRequest(nil, []adscodec.WriteRequest{{Group: byHandle, Offset: 1, Data: []byte{1}}, {Group: adscodec.GroupReleaseHandle, Data: []byte{1, 0, 0, 0}}})
	both, _ := adscodec.AppendSumReadWriteRequest(nil, []adscodec.ReadWriteRequest{{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("a\x00")}, {Group: byHandle, Offset: 1, ReadLength: 2}})
	for group, data := range map[uint32][]byte{adscodec.GroupSumRead: reads, adscodec.GroupSumReadEx: reads, adscodec.GroupSumReadEx2: reads, adscodec.GroupSumWrite: writes, adscodec.GroupSumReadWrite: both, adscodec.GroupSumDeleteNotification: make([]byte, 8)} {
		b, _ := adscodec.ReadWriteRequest{Group: group, Offset: 2, ReadLength: 100, Data: data}.Append(nil)
		f.Add(adscodec.CmdReadWrite, false, b, make([]byte, 16), uint8(1))
	}
	f.Add(adscodec.CmdWrite, true, make([]byte, 12), []byte{}, uint8(0))
	f.Fuzz(func(t *testing.T, command uint16, files bool, body, answer []byte, leave uint8) {
		h := ams.Header{Command: command, Length: uint32(len(body))}
		if files {
			h.Target.Port = adscodec.PortSystemService
		}
		b := append(h.Append(nil), body...)
		q, err := takeApart(h, b[ams.HeaderLen:], 500)
		if err != nil {
			return
		}
		kept := 0
		for i := range q.parts {
			if leave>>(i%8)&1 == 0 || !q.refuse(i, adscodec.CodeAccessDenied) {
				kept++
			}
		}
		if q.refused != nil && q.longest(func(int) bool { return true }) > min(q.most, 1<<16) {
			return // the client gets a refusal
		}
		if q.refused != nil && kept > 0 {
			h, b = q.leaveOut(h, b)
			if int(h.Length) != len(b)-ams.HeaderLen {
				t.Fatalf("a frame of %d bytes says %d", len(b), h.Length)
			}
			less, err := takeApart(h, b[ams.HeaderLen:], 500)
			if err != nil || len(less.parts) != kept {
				t.Fatalf("%d parts of %d left: %v", kept, len(q.parts), err)
			}
		}
		_, all, whole, err := q.answers(ams.Header{}, answer)
		if err != nil {
			return
		}
		if len(all) != len(q.parts) || q.refused == nil && !bytes.Equal(whole, answer) {
			t.Fatalf("%d answers to %d parts", len(all), len(q.parts))
		}
	})
}
