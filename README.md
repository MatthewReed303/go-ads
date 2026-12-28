# go-ads

[![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?style=flat&logo=go)](https://go.dev/)
[![Go Reference](https://pkg.go.dev/badge/github.com/otfabric/go-ads.svg)](https://pkg.go.dev/github.com/otfabric/go-ads)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![CI Status](https://github.com/otfabric/go-ads/actions/workflows/ci.yml/badge.svg)](https://github.com/otfabric/go-ads/actions/workflows/ci.yml)
[![Interop](https://github.com/otfabric/go-ads/actions/workflows/interop.yml/badge.svg)](https://github.com/otfabric/go-ads/actions/workflows/interop.yml)
[![Code Coverage](https://codecov.io/gh/otfabric/go-ads/graph/badge.svg)](https://codecov.io/gh/otfabric/go-ads)
[![Latest Release](https://img.shields.io/github/v/release/otfabric/go-ads?label=release)](https://github.com/otfabric/go-ads/releases)

A Go implementation of ADS (Automation Device Specification) and AMS, the protocol of Beckhoff TwinCAT devices. No cgo, no dependencies outside the standard library, except in the separate modules `adsmqtt` and `adsserial`.

**Status: v0, the API may change.** The client and the server work over TCP. They are tested against eight other implementations, Beckhoff's own among them, but not against a TwinCAT runtime or a real device: see [INTEROPERABILITY.md](INTEROPERABILITY.md). [LIMITATIONS.md](LIMITATIONS.md) lists what is missing.

- `client`: a session that reconnects and can notice a restart of the device, a program on a local router (experimental), device information and state, reads and writes by address or symbol name, several of them in one command, symbol table, structures, unions and arrays, notifications, the route table, calls of PLC methods (experimental), files of the device (experimental), and the services of the system such as the registry, load, logger, licences and EtherCAT (experimental)
- `discovery`: finds devices over UDP and adds routes to them
- `connect`: reaches a device by its address alone, and adds a route when you permit it (experimental)
- `server`: one or several devices, a program on a local router, or a router that forwards to devices on other machines (experimental), with symbols, handlers for index groups and methods, files of a directory, services of the system that the application enables, notifications, and an allow list of clients
- `secure`: who is trusted with Secure ADS (experimental), for the client and the server
- `tmc`: reads the types and symbols of a TwinCAT project from its `.tmc` file
- `snapshot`: keeps the persistent variables of a device in a file, compares them, and restores them (experimental)
- `bootproject`: keeps the boot project of a device in an archive with checksums, compares it, and puts it back (experimental)
- `capture`: says what a recording of ADS traffic has in it: who asked what, how long it took, and what failed. Its recorder does that for a running client, and writes a file for Wireshark (experimental)
- `adscodec` and `ams`: the wire format, without I/O
- [`adsmqtt`](adsmqtt/README.md): ADS over MQTT (experimental), a module of its own with its own version and dependencies
- [`adsserial`](adsserial/README.md): ADS over a serial line (experimental), a module of its own on [go-serial](https://github.com/otfabric/go-serial)

New to ADS? Start with [PROTOCOL.md](PROTOCOL.md).

ADS has no encryption and no authentication. Use it on a protected network, and read [SECURITY.md](SECURITY.md). Secure ADS, which is ADS over TLS, is experimental here, and **a TwinCAT router with its default settings cannot be reached with it**: see [LIMITATIONS.md](LIMITATIONS.md#secure-ads).

## Install

```bash
go get github.com/otfabric/go-ads@latest
```

It needs Go 1.26 or later.

## Example

```go
c, err := client.Dial(ctx, "192.0.2.1", client.WithLocalAddr(local)) // the device needs a route to local
if err != nil {
	return err
}
defer c.Close()

plc := c.Device(ams.Addr{NetID: netID, Port: 851})
n, err := client.Read[int32](ctx, plc, "Main.counter")

type Motor struct {
	Speed float64
	On    bool `ads:"bEnabled"` // the name in the PLC, when it is another one
}
types, err := plc.Types(ctx) // describes structures, arrays and enumerations
motor, err := client.Open[Motor](ctx, types, "Main.motor")
if err != nil {
	return err
}
defer motor.Close(ctx)
value, err := motor.Read(ctx) // a Motor

speeds, err := client.ReadMany[float64](ctx, types, []string{"Main.motor.speed", "Main.pump.speed"})
```

A Go type is compared with the type table of the device first. When a name, a type or a size does not fit, the error says which, and nothing is read or written. With `any` in place of `Motor`, a structure is a `map[string]any`.

Without the NetID, and with a route that is made when it is missing (experimental):

```go
found, err := connect.Dial(ctx, "192.0.2.1", connect.Options{
	Route:     &discovery.Route{UserName: user, Password: password}, // without it, nothing is changed
	Discovery: []discovery.Option{discovery.InsecureSendPasswordInClear()},
})
if err != nil {
	return err // a *connect.Error: what failed, and what is known about the route
}
defer found.Client.Close()
plc := found.Client.Device(ams.Addr{NetID: found.NetID, Port: 851})
```

On the machine of a TwinCAT router no route is needed (experimental):

```go
c, err := client.Dial(ctx, client.LocalRouterAddress(), client.WithRegistration(0))
```

A method of a function block with the attribute `TcRpcEnable` can be called. This is experimental, and the error says what is known about the call: see [ERRORS.md](ERRORS.md#method-calls).

```go
result, err := plc.CallMethod(ctx, types, "Main.pump", "Start", map[string]any{"speed": 1200})
// result.Return, result.Outputs["accepted"]
```

[e2e/example_test.go](e2e/example_test.go) is a complete program with a server, a client and a notification.

## Related repositories

- [adsctl](https://github.com/otfabric/adsctl): the command-line tool on this library
- [ads-interop](https://github.com/otfabric/ads-interop): independent ADS implementations in containers, for interoperability tests

## Documentation

| Document | Content |
|---|---|
| [PROTOCOL.md](PROTOCOL.md) | ADS for newcomers |
| [API.md](API.md) | What the packages offer |
| [ERRORS.md](ERRORS.md) | Errors and how to test for them |
| [ARCHITECTURE.md](ARCHITECTURE.md) | Packages, goroutines and locks |
| [OBSERVABILITY.md](OBSERVABILITY.md) | Counters, log records and events |
| [INTEROPERABILITY.md](INTEROPERABILITY.md) | What was tested against which implementation |
| [docs/FEATURE-STATUS.md](docs/FEATURE-STATUS.md) | Every feature and its evidence |
| [LIMITATIONS.md](LIMITATIONS.md) | What is missing or unverified |
| [docs/ROADMAP.md](docs/ROADMAP.md) | What each release delivered, the current work, and what comes next |
| [docs/TRANSACTIONS.md](docs/TRANSACTIONS.md) | Transactions applied by the PLC program: in development, internal and not supported |
| [docs/GAP-ANALYSIS.md](docs/GAP-ANALYSIS.md) | What other implementations have and this one lacks |
| [docs/OPPORTUNITIES.md](docs/OPPORTUNITIES.md) | What to do better than the others, ranked |
| [docs/STANDARDS.md](docs/STANDARDS.md) | Sources of the wire format |
| [docs/adr/](docs/adr/README.md) | Architecture decisions |
| [TESTING.md](TESTING.md) | How to test |
| [CONTRIBUTING.md](CONTRIBUTING.md) | How to contribute |
| [SECURITY.md](SECURITY.md) | Reporting a vulnerability |
| [RELEASE.md](RELEASE.md) | Release notes |
| [docs/upgrading.md](docs/upgrading.md) | What to change in your code for each release that broke something |

## License

[MIT](LICENSE). This project is not affiliated with or endorsed by Beckhoff. Beckhoff and TwinCAT are trademarks of Beckhoff Automation.
