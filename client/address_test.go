// SPDX-License-Identifier: MIT

package client

import (
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

func TestAddressAnswers(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		d.answers(t, counted(1), counted(1, 2, 3), refusal)
		_, err := dev.ReadAddress(ctx, "%MW2")
		want(t, err, ErrInvalidAnswer)
		_, err = dev.AreaSize(ctx, adscodec.GroupMemorySize)
		want(t, err, ErrInvalidAnswer)
		_, err = dev.ReadAddress(ctx, "%MW2")
		want(t, err, adscodec.CodeInvalidIndexGroup)
	})
}
