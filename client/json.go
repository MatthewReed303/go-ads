// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/otfabric/go-ads/adscodec"
)

// jsonLength is how long an answer of JSON may be, unless the frames are shorter.
const jsonLength = 1 << 20

// JSON sends a request of the JSON data interface of TwinCAT 3 (TF6020) and returns the
// answer. value is anything that [json.Marshal] takes, such as a [json.RawMessage]. Beckhoff
// documents these requests:
//
//	{"symbol":"MAIN.nCounter"}                                  reads; the answer has a "value" too
//	{"symbol":"MAIN.nCounter","datatype":null}                  asks for the type as well
//	{"symbol":"MAIN.nCounter","value":42}                       writes
//	{"symbol":"MAIN.fbTest#M_Add","parameter":{"a":4,"b":3}}    calls a method
//	{"symbols":null}                                            lists the symbols
//
// and an array of them for several variables. What an answer says when a request failed is
// not documented, and neither is how it writes an enumeration or a TIME: look at the answer before
// you take a write for done. A device without the interface refuses the request.
//
// No device and no other implementation was there to test it with. Prefer [Read], [Write]
// and [Device.CallMethod], which check the types of the program. As it can write and
// call, JSON is sent once, and an error is as for [Device.ReadWrite].
func (d *Device) JSON(ctx context.Context, value any) (json.RawMessage, error) {
	request, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("json: %w: %w: %w", ErrNotSent, adscodec.ErrValue, err)
	}
	b, err := d.ReadWrite(ctx, adscodec.GroupJSON, 0, d.jsonRoom(), append(request, 0))
	return d.jsonAnswer(b, err)
}

func (d *Device) jsonRoom() int { return d.room(jsonLength) }

// jsonAnswer returns the text up to the zero that ends it, if there is one.
func (d *Device) jsonAnswer(b []byte, err error) (json.RawMessage, error) {
	if err != nil {
		return nil, fmt.Errorf("json: %w", err)
	}
	if b, _, _ = bytes.Cut(b, []byte{0}); !json.Valid(b) {
		return nil, d.invalid("json", fmt.Errorf("%d bytes that are no JSON", len(b)))
	}
	return b, nil
}

// JSONDocument reads the JSON document that a device keeps, or the part of it that path
// names; all of it for "". It is not the JSON of [Device.JSON]. The .NET packages describe
// it, without the form of a path.
//
// No device and no other implementation was there to test it with.
func (d *Device) JSONDocument(ctx context.Context, path string) (json.RawMessage, error) {
	data, err := jsonTexts(path)
	if err != nil {
		return nil, err
	}
	b, err := d.Read(ctx, adscodec.GroupJSONLength, 0, 4)
	if err != nil {
		return nil, fmt.Errorf("json: %w", err)
	}
	if len(b) != 4 {
		return nil, d.invalid("json", fmt.Errorf("a length of %d bytes, want 4", len(b)))
	}
	n := binary.LittleEndian.Uint32(b)
	if int64(n) > int64(d.jsonRoom()) {
		return nil, d.over(fmt.Errorf("json: %w: a document of %d bytes", ErrLimit, n))
	}
	b, err = d.ReadWrite(ctx, adscodec.GroupJSONGet, 0, int(n), data)
	return d.jsonAnswer(b, err)
}

// SetJSONDocument sets a member of what path names in the document that a device keeps. An
// empty path is the whole document, and an empty member replaces what the path names. value
// is as for [Device.JSON]. It is sent once.
//
// No device and no other implementation was there to test it with.
func (d *Device) SetJSONDocument(ctx context.Context, path, member string, value any) error {
	text, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("json: %w: %w: %w", ErrNotSent, adscodec.ErrValue, err)
	}
	data, err := jsonTexts(path, member, string(text))
	if err != nil {
		return err
	}
	return d.Write(ctx, adscodec.GroupJSONSet, 0, data)
}

// DeleteJSONDocument deletes a member of what path names in the document that a device
// keeps. Both empty is refused with [adscodec.ErrValue], as it would delete the whole document:
// use [Device.ClearJSONDocument] for that.
//
// No device and no other implementation was there to test it with.
func (d *Device) DeleteJSONDocument(ctx context.Context, path, member string) error {
	if path == "" && member == "" {
		return fmt.Errorf("json: %w: %w: neither a path nor a member", ErrNotSent, adscodec.ErrValue)
	}
	data, err := jsonTexts(path, member)
	if err != nil {
		return err
	}
	return d.Write(ctx, adscodec.GroupJSONDelete, 0, data)
}

// ClearJSONDocument deletes the whole document that a device keeps.
//
// No device and no other implementation was there to test it with.
func (d *Device) ClearJSONDocument(ctx context.Context) error {
	return d.Write(ctx, adscodec.GroupJSONDelete, 0, []byte{0, 0})
}

// jsonTexts returns texts with a zero behind each.
func jsonTexts(list ...string) ([]byte, error) {
	var out []byte
	for _, s := range list {
		if strings.ContainsRune(s, 0) {
			return nil, fmt.Errorf("json: %w: %w: a zero in %q", ErrNotSent, adscodec.ErrValue, s)
		}
		out = append(append(out, s...), 0)
	}
	return out, nil
}
