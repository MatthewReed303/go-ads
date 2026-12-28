// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/otfabric/go-ads/ams"
)

// Station is what somebody on the network says about itself, in the document at its info
// topic. Nothing proves it.
type Station struct {
	NetID  ams.NetID
	Online bool // false when it said that it goes, or the broker lost it

	Name       string
	OSVersion  string
	OSPlatform string
	TcVersion  string
}

const (
	maxInfo     = 4096 // bytes of a document
	maxInfoText = 256  // bytes of one text in it
)

var errInfo = errors.New("ads over mqtt: not a document for the search")

// parseInfo reads <info><online name="…">true</online></info>. It comes from a stranger.
func parseInfo(id ams.NetID, b []byte) (Station, error) {
	s := Station{NetID: id}
	if len(b) > maxInfo {
		return s, fmt.Errorf("%w: %d bytes", errInfo, len(b))
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	depth, found, text := 0, false, ""
	for {
		t, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return s, fmt.Errorf("%w: %w", errInfo, err)
		}
		switch t := t.(type) {
		case xml.Directive: // a document type could define entities
			return s, fmt.Errorf("%w: a declaration", errInfo)
		case xml.StartElement:
			depth++
			want := map[int]string{1: "info", 2: "online"}[depth]
			if want == "" || t.Name.Local != want || depth == 2 && found {
				return s, fmt.Errorf("%w: an element that has no place there", errInfo)
			}
			if depth == 2 {
				found = true
				if err := s.attributes(t.Attr); err != nil {
					return s, err
				}
			}
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 2 {
				text += string(t)
			}
		}
	}
	switch strings.TrimSpace(text) {
	case "true":
		s.Online = true
	case "false":
	default:
		return s, fmt.Errorf("%w: neither true nor false", errInfo)
	}
	return s, nil
}

func (s *Station) attributes(all []xml.Attr) error {
	for _, a := range all {
		to := map[string]*string{"name": &s.Name, "osVersion": &s.OSVersion, "osPlatform": &s.OSPlatform, "tcVersion": &s.TcVersion}[a.Name.Local]
		if len(a.Value) > maxInfoText {
			return fmt.Errorf("%w: a text of %d bytes", errInfo, len(a.Value))
		}
		if to != nil {
			*to = a.Value
		}
	}
	return nil
}

// document is what this station says about itself.
func document(name string, online bool) []byte {
	var b bytes.Buffer
	b.WriteString(`<info><online name="`)
	_ = xml.EscapeText(&b, []byte(name)) // a Buffer takes everything
	fmt.Fprintf(&b, `">%t</online></info>`, online)
	return b.Bytes()
}
