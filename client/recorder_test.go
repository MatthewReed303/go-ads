// SPDX-License-Identifier: MIT

package client

import (
	"errors"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/capture"
)

// A recorder has frames that the client does not take, too. One that ends in the middle is not
// recorded, and ends the connection as without a recorder.
func TestRecorder(t *testing.T) {
	r := capture.NewRecorder(0)
	run(t, []Option{WithRecorder(r), WithLimits(Limits{Memory: 1000})}, func(t *testing.T, c *Client, d *device) {
		sample, _ := adscodec.AppendNotification(nil, []adscodec.Sample{{Handle: 7, Data: make([]byte, 5000)}})
		d.notifyRaw(sample)
		d.notify(8)
		synctest.Wait()
		if err := c.Err(); err != nil {
			t.Error(err)
		}
	})
	run(t, []Option{WithRecorder(r)}, func(t *testing.T, c *Client, d *device) {
		h := ams.Header{Target: c.LocalAddr(), Command: adscodec.CmdNotification, Length: 8}
		if _, err := d.raw.Write(h.Append([]byte{0, 0, 40, 0, 0, 0})); err != nil {
			t.Error(err)
		}
		_ = d.raw.Close()
		<-c.Done()
		if !errors.Is(c.Err(), ErrConnectionLost) {
			t.Error(c.Err())
		}
	})
	all := r.Recording()
	if len(all.Subscriptions) != 1 || all.Subscriptions[0].Bytes != 5001 || all.Quality.Messages != 2 {
		t.Errorf("%+v %+v", all.Subscriptions, all.Quality)
	}
}
