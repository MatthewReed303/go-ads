// SPDX-License-Identifier: MIT

package adscodec_test

import (
	"fmt"

	"github.com/otfabric/go-ads/adscodec"
)

// Convert the bytes of a structure with the type table of a device. A client reads
// the table from the device; this one is written out.
func ExampleNewTypes() {
	types, err := adscodec.NewTypes([]adscodec.DataType{
		{Name: "E_Mode", Type: "INT", DataType: 2, Size: 2, Enum: []adscodec.EnumValue{
			{Name: "Off", Value: int64(0)}, {Name: "Manual", Value: int64(1)}, {Name: "Auto", Value: int64(2)}}},
		{Name: "ST_Motor", DataType: 65, Size: 8, Members: []adscodec.DataType{
			{Name: "speed", Type: "REAL", DataType: 4, Offset: 0, Size: 4},
			{Name: "enabled", Type: "BOOL", DataType: 33, Offset: 4, Size: 1},
			// A PLC aligns an INT at an even offset: byte 5 is not used.
			{Name: "mode", Type: "E_Mode", DataType: 2, Offset: 6, Size: 2},
		}},
	}, adscodec.TypeLimits{})
	if err != nil {
		fmt.Println(err)
		return
	}

	b, err := types.Encode("ST_Motor", map[string]any{"speed": float32(1200), "enabled": true, "mode": 2})
	fmt.Printf("% x %v\n", b, err)

	v, err := types.Decode("ST_Motor", b)
	fmt.Println(v, err)

	name, ok := types.EnumName("E_Mode", v.(map[string]any)["mode"])
	fmt.Println(name, ok)

	// Bytes that are not a value of the type are an error, not a guess.
	_, err = types.Decode("ST_Motor", b[:5])
	fmt.Println(err != nil)
	// Output:
	// 00 00 96 44 01 00 02 00 <nil>
	// map[enabled:true mode:2 speed:1200] <nil>
	// Auto true
	// true
}
