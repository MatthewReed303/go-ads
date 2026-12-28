// SPDX-License-Identifier: MIT

package adsserial

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/otfabric/go-serial"
)

// Port opens a serial port with [go-serial]. The speed and the format have to be those of
// the other end; without them it is 9600 baud, 8 data bits, no parity and 1 stop bit.
//
// A timeout of 0 becomes one that suits the speed, because Windows needs one to send while it
// waits for bytes. A shorter one ends the connection there when a frame takes longer to send.
//
// [go-serial]: https://github.com/otfabric/go-serial
func Port(cfg serial.Config) Open {
	if cfg.Timeout == 0 {
		cfg.Timeout = patience(cfg.BaudRate)
	}
	return func(context.Context) (io.ReadWriteCloser, error) {
		p, err := serial.Open(&cfg)
		if err != nil {
			return nil, err
		}
		return waiting{p}, nil
	}
}

// patience is twice as long as the longest frame takes, with 12 bits for each byte, and half
// a second.
func patience(baud serial.BaudRate) time.Duration {
	if baud <= 0 {
		baud = serial.Baud9600
	}
	return time.Second/2 + 2*12*(maxUser+overhead)*time.Second/time.Duration(baud)
}

// waiting is a port on which a Read without bytes in time is no error.
type waiting struct{ serial.Port }

func (w waiting) Read(b []byte) (int, error) {
	n, err := w.Port.Read(b)
	if errors.Is(err, serial.ErrTimeout) {
		err = nil
	}
	return n, err
}
