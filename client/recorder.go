// SPDX-License-Identifier: MIT

package client

import (
	"bytes"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/capture"
	"github.com/otfabric/go-ads/internal/transport"
)

// recorded is a connection whose frames are kept in a recorder. It reads each frame as a
// whole, also one that the client only looks at.
type recorded struct {
	transport.Conn
	tap  *capture.Tap
	body []byte       // of the last Next
	rest bytes.Reader // of body
}

func (r *recorded) Next() (ams.Header, error) {
	h, err := r.Conn.Next()
	if err != nil {
		return h, err
	}
	if r.body, err = r.Conn.Body(); err != nil {
		return h, err
	}
	r.rest.Reset(r.body)
	r.tap.Record(false, append(h.Append(make([]byte, 0, ams.HeaderLen+len(r.body))), r.body...))
	return h, nil
}

func (r *recorded) Body() ([]byte, error) { return r.body, nil }

func (r *recorded) Read(p []byte) (int, error) { return r.rest.Read(p) }

func (r *recorded) Write(frame []byte) (int, error) {
	r.tap.Record(true, frame) // before the answer can come
	return r.Conn.Write(frame)
}
