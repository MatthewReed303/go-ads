// SPDX-License-Identifier: MIT

package twin_test

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/otfabric/go-ads/tmc"
	"github.com/otfabric/go-ads/twin"
)

func Example() {
	project, err := tmc.Parse([]byte(`<TcModuleClass><DataTypes/><Modules><Module><DataAreas><DataArea><AreaNo CreateSymbols="1"/>
<Symbol><Name>Main.bFill</Name><BitSize>8</BitSize><BaseType>BOOL</BaseType><Default><Bool>true</Bool></Default></Symbol>
<Symbol><Name>Main.fLevel</Name><BitSize>64</BitSize><BaseType>LREAL</BaseType></Symbol>
</DataArea></DataAreas></Module></Modules></TcModuleClass>`), tmc.Options{})
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	device, err := twin.New(project, twin.Options{Simulated: true})
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = device.Close(ctx) }()

	if _, err := device.Every("tank", 100*time.Millisecond, func(s *twin.Step) error {
		level := twin.Get[float64](s, "Main.fLevel")
		if twin.Get[bool](s, "Main.bFill") {
			level += 0.5
		}
		twin.Set(s, "Main.fLevel", level)
		twin.Set(s, "Main.bFill", level < 3)
		return nil
	}); err != nil {
		log.Fatal(err)
	}
	for range 3 {
		if err := device.Advance(ctx, 300*time.Millisecond); err != nil {
			log.Fatal(err)
		}
		_ = device.Do(ctx, func(s *twin.Step) error {
			fmt.Println(device.Now(), twin.Get[float64](s, "Main.fLevel"), twin.Get[bool](s, "Main.bFill"))
			return nil
		})
	}
	// Output:
	// 300ms 2 true
	// 600ms 3 false
	// 900ms 3 false
}
