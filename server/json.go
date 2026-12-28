// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/otfabric/go-ads/adscodec"
)

// JSONService answers clients that use JSON: the JSON data interface of TwinCAT 3 (TF6020),
// and one document that a device keeps. A function that is nil is not there for clients; see
// [RealtimeService].
//
// Beckhoff documents how the requests travel, and their content by example only: not what an
// answer says about a failure, nor how a TIME or an enumeration looks. So this package has
// the first part, and the application the second. Requests are valid JSON; a client that
// sends something else gets [adscodec.CodeInvalidData]. What a function returns has to be
// valid JSON, and to fit in the answer that the client asked for.
//
// It is experimental: no other implementation has it.
type JSONService struct {
	// Request answers a request such as {"symbol":"MAIN.nCounter"}. It can read, write and
	// call methods, as the request says.
	Request func(ctx context.Context, request json.RawMessage) (json.RawMessage, error)

	// Document returns what a path names in the document, all of it for "". The form of a
	// path is not documented.
	Document func(ctx context.Context, path string) (json.RawMessage, error)
	// SetDocument sets a member of what the path names. An empty path is the whole
	// document, and an empty member replaces what the path names.
	SetDocument func(ctx context.Context, path, member string, value json.RawMessage) error
	// DeleteDocument deletes a member of what the path names: the whole document when both
	// are empty.
	DeleteDocument func(ctx context.Context, path, member string) error
}

// ServeJSON gives clients JSON, or takes it away with a zero j.
func (s *Server) ServeJSON(j JSONService) error {
	at0 := func(cmd uint16, texts int, do func(ctx context.Context, text []string) ([]byte, error)) Handler {
		return func(ctx context.Context, r Request) ([]byte, error) {
			if r.Offset != 0 {
				return nil, adscodec.CodeInvalidIndexOffset
			}
			// Counted before they are split: a zero byte costs more than itself then.
			if r.Command != cmd || bytes.Count(r.Data, []byte{0}) != texts || r.Data[len(r.Data)-1] != 0 {
				return nil, adscodec.CodeInvalidData
			}
			text := bytes.Split(r.Data, []byte{0})
			list := make([]string, texts)
			for i := range list {
				list[i] = string(text[i])
			}
			b, err := do(ctx, list)
			if err != nil {
				return nil, err
			}
			return fixed(r, b)
		}
	}
	answer := func(v json.RawMessage, err error) ([]byte, error) {
		switch {
		case err != nil:
			return nil, err
		case !json.Valid(v):
			return nil, adscodec.CodeDeviceError
		}
		return append(bytes.Clone(v), 0), nil
	}
	var request, length, get, set, remove Handler
	if j.Request != nil {
		request = at0(adscodec.CmdReadWrite, 1, func(ctx context.Context, text []string) ([]byte, error) {
			if !json.Valid([]byte(text[0])) {
				return nil, adscodec.CodeInvalidData
			}
			return answer(j.Request(ctx, json.RawMessage(text[0])))
		})
	}
	if j.Document != nil {
		length = func(ctx context.Context, r Request) ([]byte, error) {
			if r.Offset != 0 {
				return nil, adscodec.CodeInvalidIndexOffset
			}
			b, err := answer(j.Document(ctx, ""))
			if err != nil {
				return nil, err
			}
			return fixedUint32(r, count32(len(b)))
		}
		get = at0(adscodec.CmdReadWrite, 1, func(ctx context.Context, text []string) ([]byte, error) { return answer(j.Document(ctx, text[0])) })
	}
	if j.SetDocument != nil {
		set = at0(adscodec.CmdWrite, 3, func(ctx context.Context, text []string) ([]byte, error) {
			if !json.Valid([]byte(text[2])) {
				return nil, adscodec.CodeInvalidData
			}
			return nil, j.SetDocument(ctx, text[0], text[1], json.RawMessage(text[2]))
		})
	}
	if j.DeleteDocument != nil {
		remove = at0(adscodec.CmdWrite, 2, func(ctx context.Context, text []string) ([]byte, error) {
			return nil, j.DeleteDocument(ctx, text[0], text[1])
		})
	}
	return s.serve("JSON", service{adscodec.GroupJSON, nil, request, nil}, service{adscodec.GroupJSONLength, length, nil, nil},
		service{adscodec.GroupJSONGet, nil, get, always}, service{adscodec.GroupJSONSet, nil, set, nil}, service{adscodec.GroupJSONDelete, nil, remove, nil})
}
