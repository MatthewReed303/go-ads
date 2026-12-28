// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"errors"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/ams"
)

func TestParseInfo(t *testing.T) {
	id := ams.NetID{192, 0, 2, 1, 1, 1}
	for text, want := range map[string]Station{
		`<info><online name="PLC" osVersion="10.0" osPlatform="2" tcVersion="3.1.4024" more="x">true</online></info>`: {id, true, "PLC", "10.0", "2", "3.1.4024"},
		`<info><online name='a&amp;b'>false</online></info>`:                                                          {id, false, "a&b", "", "", ""},
		"<?xml version=\"1.0\"?>\n<info>\n <!-- x --><online> true </online>\n</info>":                                {id, true, "", "", "", ""},
	} {
		if got, err := parseInfo(id, []byte(text)); err != nil || got != want {
			t.Errorf("%s: %+v, %v", text, got, err)
		}
	}
	for _, text := range []string{
		"", "true", "<info/>", "<info><online>maybe</online></info>", "<info><online>true", "<online>true</online>",
		"<info><online>true</online><online>true</online></info>", "<info><online><b>true</b></online></info>",
		`<!DOCTYPE info [<!ENTITY a "true">]><info><online>&a;</online></info>`, "<info><online>&a;</online></info>",
		`<info><online name="` + strings.Repeat("x", maxInfoText+1) + `">true</online></info>`,
		"<info><online>true</online></info>" + strings.Repeat(" ", maxInfo),
		"<info><online>true</online></info><info><online>true</online></info>",
	} {
		if got, err := parseInfo(id, []byte(text)); !errors.Is(err, errInfo) {
			t.Errorf("%.80s: %+v, %v", text, got, err)
		}
	}
}

func FuzzParseInfo(f *testing.F) {
	f.Add([]byte(`<info><online name="PLC">true</online></info>`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if s, err := parseInfo(ams.NetID{1}, b); err == nil && (len(b) > maxInfo || len(s.Name) > maxInfoText) {
			t.Errorf("%+v", s)
		}
	})
}
