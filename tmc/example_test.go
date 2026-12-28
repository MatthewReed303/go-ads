// SPDX-License-Identifier: MIT

package tmc_test

import (
	"fmt"
	"os"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/tmc"
)

// Read the types and symbols of a PLC project from the .tmc file that TwinCAT
// writes when it builds the project. The file is of a sample by Beckhoff.
func ExampleParse() {
	b, err := os.ReadFile("testdata/beckhoff_java-sample.tmc")
	if err != nil {
		fmt.Println(err)
		return
	}
	file, err := tmc.Parse(b, tmc.Options{})
	if err != nil {
		fmt.Println(err)
		return
	}
	// Types that the file names and does not describe cannot be converted.
	fmt.Println("without a layout:", len(file.Incomplete))

	types, err := adscodec.NewTypes(file.Types, adscodec.TypeLimits{})
	if err != nil {
		fmt.Println(err)
		return
	}
	// The file has no addresses: those are of the device. A symbol of one bit
	// cannot be converted, and is left out here.
	shown := 0
	for _, s := range file.Modules[0].Symbols {
		size, err := types.SizeOfSymbol(s)
		if err != nil || shown == 3 {
			continue
		}
		fmt.Println(s.Name, s.Type, size)
		shown++
	}
	// Output:
	// without a layout: 1
	// PLCStruct.intVal INT 2
	// MAIN.PLCVar DWORD 4
	// PLCStruct.dintVal DINT 4
}
