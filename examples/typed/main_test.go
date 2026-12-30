// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/tmc"
	"github.com/otfabric/go-ads/tmcgen"
)

const want = `the tank is Idle at 0 %
Tank 1 fills to 90 %, within 30s
`

func project(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../twin/Tank.tmc")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRun(t *testing.T) {
	leakcheck.Check(t)
	var out bytes.Buffer
	if err := run(t.Context(), &out, project(t)); err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)
}

// The PLC was changed and the code was not made again.
func TestAnotherProject(t *testing.T) {
	leakcheck.Check(t)
	changed := bytes.Replace(project(t), []byte("<Text>Fault</Text>"), []byte("<Text>Failed</Text>"), 1)
	var out bytes.Buffer
	if err := run(t.Context(), &out, changed); !errors.Is(err, adscodec.ErrMapping) || out.Len() != 0 {
		t.Fatalf("%v, after %q", err, out.String())
	}
}

// Without this, code from an old project stays unnoticed.
func TestUpToDate(t *testing.T) {
	file, err := tmc.Parse(project(t), tmc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	code, err := tmcgen.Generate(file, tmcgen.Options{Package: "tank"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join("internal", "tank", "tank.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, code.Source) {
		t.Error("internal/tank/tank.go is not the code of the project: run go generate")
	}
}
