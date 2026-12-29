// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"fmt"
	"strings"
	"testing"
)

// testShapes has two clients read and write the fixture "shapes" of package server: a
// union, bits, VARIANTs and a property. No server of a reference can declare these.
// PLC4X does not connect without the name of an online version, and pyads has no
// structures by name.
func testShapes(t *testing.T, net lan) {
	f, _ := fixture(t, "shapes")
	for i, adapter := range net.only(t, []string{"beckhoff-dotnet", "ads-client"}, secureClients) {
		t.Run(adapter, func(t *testing.T) {
			t.Parallel()
			// refused has what a client cannot do, with a part of its message.
			refused := map[string]string{}
			if adapter == "ads-client" {
				refused["Shapes.bits"] = "Converting raw value" // the structure; each bit it reads and writes
				// It reads a property at the address of its entry, which has none.
				refused["Shapes.drive"], refused["Shapes.drive.speed"] = "Converting raw value", "error 1794"
				for _, s := range f.Symbols {
					if strings.Contains(s.Name, "variant") {
						refused[s.Name] = "Converting raw value"
					}
				}
			}
			client := peerOf(t, net, adapter, "shapes", 108+i, 110+i)
			read := func(name, want string) {
				t.Helper()
				a := client("read-value", "--symbol", name)
				if part, ok := refused[name]; ok {
					if a.OK || !strings.Contains(a.Error.Message, part) {
						t.Errorf("%s: %s, want an error with %q", name, a, part)
					}
				} else if !a.OK || !sameJSON(t, a.Result, `{"value":`+want+`}`, "") {
					t.Errorf("%s: %s, want %s", name, a, want)
				}
			}
			for _, s := range append(f.Symbols, f.Properties...) {
				read(s.Name, s.JSON)
			}
			write := func(name, value, want string) {
				t.Helper()
				if a := client("write-value", "--symbol", "Shapes."+name, "--value", value); !a.OK {
					t.Errorf("write %s: %s", name, a)
				}
				read("Shapes."+name, want)
			}
			for _, w := range [][2]string{{"union.halves[1]", "77"}, {"union.low", "9"}, {"bits.busy", "false"}, {"bits.count", "55"}} {
				write(w[0], w[1], w[1])
			}
			for name, want := range map[string]string{"union": "09004d00", "bits": "0100370001c8"} {
				if a := client("read-by-name", "--symbol", "Shapes."+name, "--length", fmt.Sprint(len(want)/2)); !a.OK || !strings.Contains(string(a.Result), `"`+want+`"`) {
					t.Errorf("%s has the bytes %s, want %s", name, a, want)
				}
			}
			if adapter == "ads-client" {
				return
			}
			write("drive.speed", "1234", "1234")
			write("drive.position", "-1", "-1")
			read("Shapes.drive", `{"position":-1,"speed":1234}`)
			write("variantDint", `{"type":"STRING(9)","value":"a text"}`, `"a text"`)
			write("variantBool", "null", "null")
			// It finds the GUID of no elementary type, whatever the device has for it.
			a := client("write-value", "--symbol", "Shapes.variantList", "--value", `{"type":"ARRAY [0..1] OF DINT","value":[7,8]}`)
			if a.OK || !strings.Contains(a.Error.Message, "Cannot determine the type GUID of 'DINT'") {
				t.Errorf("a list in a VARIANT: %s", a)
			}
			read("Shapes.variantList", "[1,-2,300]")
		})
	}
}
