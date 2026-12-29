// SPDX-License-Identifier: MIT

package capture

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// The decoders that made the reference results, which are not of go-ads.
const (
	Tshark   = "tshark"
	AdsAsync = "ads-async"
)

// Reference is what another decoder makes of one AMS/TCP frame: its fields, as
// the text that it writes. For tshark they are without "ams.", and without the
// fields that it derives from other packets.
type Reference struct {
	Frame  int               `json:"frame"`
	Fields map[string]string `json:"fields"`
}

// ReferenceName returns the name of the results of a decoder for a capture.
func ReferenceName(file, decoder string) string { return file + "." + decoder + ".jsonl.gz" }

// maxReference is how many bytes the results of a decoder have at most, unpacked.
const maxReference = 64 << 20

// References reads the results of a decoder for a capture, in the order of the
// messages.
func References(dir, file, decoder string) ([]Reference, error) {
	name := ReferenceName(file, decoder)
	f, err := os.OpenInRoot(dir, filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	b, err := io.ReadAll(io.LimitReader(z, maxReference+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(b) > maxReference { // and not the results that have room, as if they were all
		return nil, fmt.Errorf("%s: %w: more than %d bytes", name, ErrFormat, maxReference)
	}
	var all []Reference
	for d := json.NewDecoder(bytes.NewReader(b)); ; {
		var r Reference
		switch err := d.Decode(&r); {
		case errors.Is(err, io.EOF):
			return all, nil
		case err != nil:
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		all = append(all, r)
	}
}
