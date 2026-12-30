// SPDX-License-Identifier: MIT

package tmcgen_test

import (
	"fmt"
	"log"

	"github.com/otfabric/go-ads/tmc"
	"github.com/otfabric/go-ads/tmcgen"
)

func ExampleGenerate() {
	project := []byte(`<TcModuleClass><DataTypes>
<DataType><Name>E_State</Name><BitSize>16</BitSize><BaseType>INT</BaseType>
 <EnumInfo><Text>Stopped</Text><Enum>0</Enum></EnumInfo><EnumInfo><Text>Running</Text><Enum>1</Enum></EnumInfo></DataType>
</DataTypes><Modules><Module><DataAreas><DataArea><AreaNo CreateSymbols="1"/>
<Symbol><Name>Main.bEnabled</Name><BitSize>8</BitSize><BaseType>BOOL</BaseType></Symbol>
<Symbol><Name>Main.eState</Name><BitSize>16</BitSize><BaseType>E_State</BaseType></Symbol>
</DataArea></DataAreas></Module></Modules></TcModuleClass>`)
	file, err := tmc.Parse(project, tmc.Options{})
	if err != nil {
		log.Fatal(err)
	}
	code, err := tmcgen.Generate(file, tmcgen.Options{Package: "plc"})
	if err != nil {
		log.Fatal(err)
	}
	for _, s := range code.Symbols {
		fmt.Printf("%s: plc.%s\n", s.Name, s.Go)
	}
	fmt.Println(len(code.Omitted), "left out")
	// Output:
	// Main.bEnabled: plc.MainBEnabled
	// Main.eState: plc.MainEState
	// 0 left out
}
