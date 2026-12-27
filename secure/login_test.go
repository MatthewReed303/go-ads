// SPDX-License-Identifier: MIT

package secure

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// A login shows nothing, also where fmt cannot call its methods.
func TestLogin(t *testing.T) {
	l := NewLogin("Administrator", "s3cret")
	if l.User() != "Administrator" || l.Password() != "s3cret" || (Login{}).User() != "" || (Login{}).Password() != "" {
		t.Error("another login")
	}
	if !l.Is("Administrator", "s3cret") || l.Is("Administrator", "s3cre") || l.Is("administrator", "s3cret") || l.Is("", "") || !(Login{}).Is("", "") {
		t.Error("Is")
	}
	type application struct {
		login Login
		more  *Login
	}
	for _, v := range []any{l, &l, application{l, &l}, &application{l, &l}, []Login{l}, map[string]application{"a": {l, &l}}} {
		text := fmt.Sprintf("%v %+v %#v %s %q %x %d", v, v, v, v, v, v, v)
		b, err := json.Marshal(v)
		if err != nil {
			t.Error(err)
		}
		if text += string(b); strings.Contains(text, "Admin") || strings.Contains(text, "s3cret") || strings.Contains(text, fmt.Sprintf("%x", "s3cret")) {
			t.Error(text)
		}
	}
}
