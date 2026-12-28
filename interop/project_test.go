// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/otfabric/go-ads/tmc"
)

// testProject has clients use a server whose types and symbols come from the .tmc file of a
// project that TwinCAT built. What they list is compared with the file.
func testProject(t *testing.T, net lan) {
	const name = "beckhoff_dotnet-sample.tmc"
	b, err := os.ReadFile("../tmc/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	f, err := tmc.Parse(b, tmc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	type entry struct {
		Type string
		Size uint32
	}
	want := map[string]entry{}
	for _, s := range f.Modules[0].Symbols {
		if s.Size > 0 {
			want[s.Name] = entry{s.Type, s.Size}
		}
	}
	if len(want) < 30 {
		t.Fatalf("%d symbols", len(want))
	}
	for i, adapter := range net.only(t, []string{"beckhoff-dotnet", "ads-client"}, secureClients) {
		t.Run(adapter, func(t *testing.T) {
			t.Parallel()
			client := peerOf(t, net, adapter, "shapes", 170+i, 172+i, "-tmc", "/tmc/"+name)
			var list struct {
				Symbols []struct {
					Name string
					entry
				}
			}
			a := client("symbols")
			if err := json.Unmarshal(a.Result, &list); err != nil || !a.OK {
				t.Fatal(a, err)
			}
			got := map[string]entry{}
			for _, s := range list.Symbols {
				got[s.Name] = s.entry
			}
			for name, e := range want {
				if got[name] != e {
					t.Errorf("%s: %+v, want %+v", name, got[name], e)
				}
			}
			for name, value := range map[string]string{"MAIN.dint1": "-7", "MAIN.text": `"a text"`, "MAIN.PLCArray[3]": "1234", "MAIN.lreal1": "2.5"} {
				if a := client("write-value", "--symbol", name, "--value", value); !a.OK {
					t.Errorf("write %s: %s", name, a)
				}
				if a := client("read-value", "--symbol", name); !a.OK || !sameJSON(t, a.Result, `{"value":`+value+`}`, "") {
					t.Errorf("%s: %s, want %s", name, a, value)
				}
			}
			for _, name := range []string{"MAIN.PLCStruct", "MAIN.complexStruct1"} {
				a := client("read-value", "--symbol", name)
				var v struct{ Value map[string]any }
				if err := json.Unmarshal(a.Result, &v); err != nil || !a.OK || len(v.Value) == 0 {
					t.Errorf("%s: %s, %v", name, a, err)
				}
			}
		})
	}
}
