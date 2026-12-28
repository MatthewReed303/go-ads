// SPDX-License-Identifier: MIT

package adscodec_test

import (
	"bytes"
	"errors"
	"reflect"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

func TestRegistryValue(t *testing.T) {
	type R = adscodec.RegistryValue
	texts := func(all ...string) (out [][]byte) {
		for _, s := range all {
			out = append(out, []byte(s))
		}
		return out
	}
	for _, c := range []struct {
		v     R
		texts [][]byte
		n     uint64
	}{
		{v: R{Name: "none"}},
		{v: R{Name: "", Type: adscodec.RegistryString, Data: []byte("text\x00")}, texts: texts("text")},
		{v: R{Name: "path", Type: adscodec.RegistryExpandString, Data: []byte("%TC%\x00")}, texts: texts("%TC%")},
		{v: R{Name: "bin", Type: adscodec.RegistryBinary, Data: []byte{0, 0xFF}}},
		{v: R{Name: "dword", Type: adscodec.RegistryDWord, Data: []byte{1, 2, 0, 0}}, n: 513},
		{v: R{Name: "qword", Type: adscodec.RegistryQWord, Data: []byte{1, 0, 0, 0, 1, 0, 0, 0}}, n: 1<<32 | 1},
		{v: R{Name: "multi", Type: adscodec.RegistryMultiString, Data: []byte("a\x00bc\x00\x00")}, texts: texts("a", "bc")},
		{v: R{Name: "multi of none", Type: adscodec.RegistryMultiString, Data: []byte{0}}},
	} {
		b, err := adscodec.AppendRegistryWrite(nil, `Software\X`, c.v)
		if err != nil || !bytes.HasPrefix(b, []byte("Software\\X\x00"+c.v.Name+"\x00")) {
			t.Errorf("%s: % x, %v", c.v.Name, b, err)
			continue
		}
		key, got, err := adscodec.ParseRegistryWrite(b)
		if err != nil || key != `Software\X` || got.Name != c.v.Name || got.Type != c.v.Type || !bytes.Equal(got.Data, c.v.Data) {
			t.Errorf("%s: %q, %+v, %v", c.v.Name, key, got, err)
		}
		if all, ok := got.Texts(); !reflect.DeepEqual(all, c.texts) || ok != (c.texts != nil || c.v.Type == adscodec.RegistryMultiString) {
			t.Errorf("%s: texts %q, %v", c.v.Name, all, ok)
		}
		if n, ok := got.Uint(); n != c.n || ok != (c.n != 0) {
			t.Errorf("%s: number %d, %v", c.v.Name, n, ok)
		}
	}
	for name, v := range map[string]R{
		"unknown type": {Type: 5}, "short number": {Type: adscodec.RegistryDWord, Data: []byte{1}}, "long number": {Type: adscodec.RegistryQWord, Data: make([]byte, 9)},
		"text without end": {Type: adscodec.RegistryString, Data: []byte("a")}, "no text": {Type: adscodec.RegistryString}, "two texts": {Type: adscodec.RegistryString, Data: []byte("a\x00b\x00")},
		"text not ASCII": {Type: adscodec.RegistryString, Data: []byte("é\x00")}, "texts not ASCII": {Type: adscodec.RegistryMultiString, Data: []byte("é\x00\x00")},
		"texts without end": {Type: adscodec.RegistryMultiString, Data: []byte("a\x00")}, "texts of nothing": {Type: adscodec.RegistryMultiString}, "bytes after the texts": {Type: adscodec.RegistryMultiString, Data: []byte("a\x00\x00b")},
		"name with a zero byte": {Name: "a\x00"},
	} {
		if _, err := adscodec.AppendRegistryWrite(nil, "k", v); !errors.Is(err, adscodec.ErrValue) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := adscodec.AppendRegistryWrite(nil, "é", R{}); !errors.Is(err, adscodec.ErrValue) {
		t.Errorf("a key that is not ASCII: %v", err)
	}
	for _, s := range []string{"", "key", "key\x00", "key\x00name\x00\x01\x00\x00"} {
		if _, _, err := adscodec.ParseRegistryWrite([]byte(s)); !errors.Is(err, adscodec.ErrMalformed) {
			t.Errorf("%q: %v", s, err)
		}
	}
}

// The group of a recorded request, and the names that Windows has.
func TestRegistryRoot(t *testing.T) {
	r := adscodec.RegistryLocalMachine
	if r.Group() != 0xC8 || r.DeleteGroup() != 206 || r.String() != "HKEY_LOCAL_MACHINE" {
		t.Error(r, r.Group(), r.DeleteGroup())
	}
	r = adscodec.RegistryClassesRoot
	if r.Group() != 202 || r.DeleteGroup() != 208 || r.String() != "HKEY_CLASSES_ROOT" || adscodec.RegistryRoot(3).String() != "RegistryRoot(3)" {
		t.Error(r, r.Group(), r.DeleteGroup())
	}
}
