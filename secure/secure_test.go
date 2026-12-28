// SPDX-License-Identifier: MIT

package secure_test

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
)

func TestFingerprint(t *testing.T) {
	c := testcert.New(t, nil)
	f := secure.FingerprintOf(c.Leaf)
	if f != secure.Fingerprint(sha256.Sum256(c.Certificate.Certificate[0])) {
		t.Error("it is not the SHA-256 of the DER")
	}
	s := f.String()
	var pairs []string
	for i := 0; i < len(s); i += 2 {
		pairs = append(pairs, s[i:i+2])
	}
	for _, in := range []string{s, strings.ToUpper(s), strings.Join(pairs, ":"), strings.Join(pairs, "-"), strings.Join(pairs, " ")} {
		if got, err := secure.ParseFingerprint(in); err != nil || got != f {
			t.Errorf("%q: %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", s[2:], s + "00", s[:63], "x" + s[1:]} {
		if _, err := secure.ParseFingerprint(in); !errors.Is(err, secure.ErrConfig) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestRefusal(t *testing.T) {
	for r, want := range map[secure.Refusal]string{1: "version", 2: "host name", 3: "unknown certificate", 4: "password", 0: "reason 0", 9: "reason 9"} {
		if got := r.Error(); !strings.Contains(got, want) {
			t.Errorf("%d: %q", uint8(r), got)
		}
	}
}

// Is compares in a time that does not depend on where the texts differ, nor on their lengths.
func TestLoginIs(t *testing.T) {
	l := secure.NewLogin("Administrator", "s3cret")
	for _, x := range []struct {
		user, password string
		want           bool
	}{
		{"Administrator", "s3cret", true}, {"Administrator", "s3cre", false}, {"Administrator", "s3cret ", false}, {"administrator", "s3cret", false},
		{"", "", false}, {"Administrator", "", false}, {"Administrators3cret", "", false}, {"Administrator\x00", "s3cret", false},
	} {
		if got := l.Is(x.user, x.password); got != x.want {
			t.Errorf("%q, %q: %t", x.user, x.password, got)
		}
	}
	if !secure.NewLogin("", "").Is("", "") {
		t.Error("an empty login")
	}
}
