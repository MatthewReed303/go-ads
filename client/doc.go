// SPDX-License-Identifier: MIT

// Package client is an ADS client.
//
// A [Client] is one connection to one AMS router, and a [Device] is one AMS
// address behind that router. Any number of goroutines may use them.
//
//	c, err := client.Dial(ctx, "192.0.2.1", client.WithLocalAddr(local))
//	if err != nil {
//		return err
//	}
//	defer c.Close()
//	plc := c.Device(ams.Addr{NetID: netID, Port: 851})
//	n, err := client.Read[int32](ctx, plc, "Main.counter")
//
// # Values
//
// [Read], [Write] and [Open] access a variable by name as a Go type. A structure of the
// PLC is a struct of Go, whose fields have the names of the members:
//
//	type Motor struct {
//		Speed float64
//		On    bool `ads:"bEnabled"`
//	}
//
//	types, err := plc.Types(ctx)
//	if err != nil {
//		return err
//	}
//	motor, err := client.Open[Motor](ctx, types, "Main.motor")
//	if err != nil {
//		return err
//	}
//	defer motor.Close(ctx)
//	v, err := motor.Read(ctx) // a Motor
//
// The Go type is compared with the type table of the device before anything else is sent,
// and one that does not fit is refused: see [adscodec.Bind]. With any as the type, a
// structure is a map[string]any and an array is a []any. Keep the types: reading them is
// the expensive part, and with a [Device] in their place each call reads what it needs.
//
// A [Variable] checks for each read and before each write that the PLC program is still
// the one the types are from. When it changed, the error matches [ErrStaleTypes]: read the
// types and open the symbol again. That is best effort and no transaction, see
// [Variable.Write]. [Handle] gives the bytes without any check.
//
// [ReadMany] and [WriteMany] take many names, and [ReadAll] and [WriteAll] many open
// variables, with a few requests for all of them and an error for each.
//
// # Method calls
//
// [Device.CallMethod] and [Device.OpenMethod] call a method of a function block.
// This is experimental. A call runs code in the PLC and is never repeated:
// [MethodHandle.Call] says what each error means.
//
// # One connection for each router
//
// An AMS router keeps one connection for each IP address. A second client, or
// another ADS program on the same machine, can break the first one. Share a
// Client between goroutines and devices.
//
// A Client ends with its connection. [DialSession] gives a [Session], which connects
// again and brings its subscriptions back, for programs that run unattended.
//
// The device answers only when it has a route to the AMS NetID of the client;
// without one, requests time out or the connection is closed.
//
// # Outcomes
//
// The client never repeats a request. An error that matches [ErrNotSent]
// means that nothing was sent. One that matches [ErrOutcomeUnknown] means that
// the device may have done what was asked: a timeout does not prove that a
// write failed. An [adscodec.ReturnCode] is the device's own answer.
//
// # Security
//
// ADS has no encryption and no authentication. Use it on a protected network.
package client
