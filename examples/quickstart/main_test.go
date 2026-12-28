// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/leakcheck"
)

const want = `device quickstart 1.0.0, state Run
Main.level: 41
Main.level after the write: 42
read Main.missing: the device has no such symbol
write Main.counter: refused by the device: ads: reading or writing not permitted (0x704)
write after Close: not sent
`

func TestRun(t *testing.T) {
	leakcheck.Check(t)
	var out bytes.Buffer
	device := ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	local := ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}
	if err := run(t.Context(), &out, "", device, local); err != nil {
		t.Fatal(err)
	}
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

// The example of README.md is this program, without the comment of the package.
func TestReadme(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	code := regexp.MustCompile(`(?s)\A.*?\npackage main\n`).ReplaceAllString(string(b), "package main\n")
	if !strings.Contains(string(readme), "```go\n"+code+"```\n") {
		t.Error("main.go is not the example of README.md: copy it there from \"package main\" on")
	}
}
