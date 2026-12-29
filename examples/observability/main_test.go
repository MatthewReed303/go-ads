// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/internal/simplc"
	"github.com/otfabric/go-ads/server"
)

const want = `{"requests":0,"answers":0,"notifications":0,"samplesLost":0,"malformed":0,"unmatched":0,"compatibility":0,"logDropped":0,"pruned":0,"pruneFailed":0,"deviceErrors":0,"timeouts":0,"cancelled":0,"connectionLost":0,"notSent":0,"invalid":0,"answerTime":{"count":0,"sum":0,"buckets":[0,0,0,0,0,0,0,0,0,0,0,0,0]},"pending":0,"subscriptions":0,"handles":0,"memory":0}
batch 1001
{"requests":1,"answers":1,"notifications":0,"samplesLost":0,"malformed":0,"unmatched":0,"compatibility":0,"logDropped":0,"pruned":0,"pruneFailed":0,"deviceErrors":0,"timeouts":0,"cancelled":0,"connectionLost":0,"notSent":0,"invalid":0,"answerTime":{"count":1,"sum":0,"buckets":[1,0,0,0,0,0,0,0,0,0,0,0,0]},"pending":0,"subscriptions":0,"handles":0,"memory":0}
batch: no answer in 500ms
{"requests":2,"answers":1,"notifications":0,"samplesLost":0,"malformed":0,"unmatched":0,"compatibility":0,"logDropped":0,"pruned":0,"pruneFailed":0,"deviceErrors":0,"timeouts":1,"cancelled":0,"connectionLost":0,"notSent":0,"invalid":0,"answerTime":{"count":1,"sum":0,"buckets":[1,0,0,0,0,0,0,0,0,0,0,0,0]},"pending":0,"subscriptions":0,"handles":0,"memory":0}
batch 1001
{"requests":3,"answers":2,"notifications":0,"samplesLost":0,"malformed":0,"unmatched":1,"compatibility":0,"logDropped":0,"pruned":0,"pruneFailed":0,"deviceErrors":0,"timeouts":1,"cancelled":0,"connectionLost":0,"notSent":0,"invalid":0,"answerTime":{"count":2,"sum":0,"buckets":[2,0,0,0,0,0,0,0,0,0,0,0,0]},"pending":0,"subscriptions":0,"handles":0,"memory":0}
`

const wantLog = `level=INFO msg="ads client: connected" plant="line 1" router=127.0.0.1:48898 local=192.0.2.20.1.1:33000
level=WARN msg="ads client: dropped" plant="line 1" router=127.0.0.1:48898 local=192.0.2.20.1.1:33000 kind=unmatched reason="answer without a request"
level=INFO msg="ads client: disconnected" plant="line 1" router=127.0.0.1:48898 local=192.0.2.20.1.1:33000 reason="ads: client closed"
`

// The second answer of the device takes 1.2 s, longer than the client waits. Time is
// that of the bubble.
func TestRun(t *testing.T) {
	extest.Bubble(t, func(t *testing.T, plc *simplc.PLC) {
		var n atomic.Int32 // handlers of several requests can run at the same time
		err := plc.Server.HandleRead(simplc.GroupBatch, func(ctx context.Context, _ server.Request) ([]byte, error) {
			if n.Add(1) == 2 {
				select {
				case <-time.After(1200 * time.Millisecond):
				case <-ctx.Done():
				}
			}
			return binary.LittleEndian.AppendUint32(nil, 1001), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		var out, logs bytes.Buffer
		if err := run(t.Context(), &out, &logs, plc.Target(), time.Second, 3500*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		extest.Equal(t, out.String(), want)
		// A record begins with its time.
		got := regexp.MustCompile(`(?m)^time=\S+ `).ReplaceAllString(logs.String(), "")
		extest.Equal(t, got, wantLog)
	})
}
