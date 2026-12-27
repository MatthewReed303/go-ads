# Roadmap

go-ads is to be the reference for ADS in the open: everything that any other implementation can do, in client and server, with evidence, and easier to use than any of them.

Planned, not promised. The numbers show the order. [GAP-ANALYSIS.md](GAP-ANALYSIS.md) has the content of each gap (G, T), and [OPPORTUNITIES.md](OPPORTUNITIES.md) why some work comes early that closes no gap (O).

## Every release

A release is ready when all of this holds. The lists below only add to it.

1. `make check` and the interoperability suite pass on amd64 and arm64, without a skipped test.
2. Every changed line that can run is covered, and the thresholds are not lowered.
3. Each new wire format has its source in [STANDARDS.md](STANDARDS.md), a decoder with a fuzz target and limits, and a client and a server side.
4. Each new feature was tested with an independent implementation in every direction that one offers. Where none has it, the documentation says so.
5. The matrix of ads-interop is up to date, and "Lacks" in its [comparison](https://github.com/otfabric/ads-interop/blob/main/docs/FUNCTIONALITY.md#against-all-references-together) is shorter by what the release closed.
6. No refusal turned into a guess, no repetition that the caller did not ask for.

adsctl follows each release of the library with the commands for it. ads-interop comes before, when a release needs a new operation or fixture.

## Before v1.0.0

The API may still change in each of these, where that makes it simpler.

### v0.16.0: texts and states

| | |
|---|---|
| Deliverables | G25 with names in the code page of the device, G26, G41, T7, T8, T9 |
| Needs | ads-interop: the .NET adapter asks for the encoding before it loads symbols |
| Done when | `ä` and `€` arrive in both directions with .NET and ads-client, for the project setting, the attribute, and names. A subscriber sees Run, Stop and Run. Every code in Beckhoff's list has a text |

### v0.17.0: values as Go types

| | |
|---|---|
| Deliverables | G43: `Read[T]` and `Write[T]`, structs with tags, checked against the type table before the first use. G44. O2: Go code from a `.tmc` file |
| Needs | v0.16.0. An ADR for the mapping first |
| Done when | The structures of all fixtures are read and written as Go structs with .NET. A struct that does not fit is refused by name, size and type of the member before a byte is sent. 1000 names are read with one call. Generated code compiles and is the same each time, for every `.tmc` file in the tests. A decode into a struct allocates less than one into a map, shown by a benchmark |

### v0.18.0: connections that work at once and stay

| | |
|---|---|
| Deliverables | G17, G27, G13, G28, G30, G31, and with them O3 and O6 |
| Needs | ads-interop: programs that register with the .NET router, over TCP and a socket, and a login over TLS |
| Done when | A program here and one of .NET run on the same router, in both roles. A login with AdsLib and .NET adds a route, and a wrong password does not. A session notices a restart that left the TCP connection open. A connection to a server without a route succeeds with one call when the caller agreed, and changes nothing when not |

### v0.19.0: symbols and types complete

| | |
|---|---|
| Deliverables | G7, G22, G32 to G40, T5, and O5 on G7 |
| Needs | v0.17.0 for how values look. ads-interop: fixtures with a property, bits, a union, `VARIANT`, a method with an array |
| Done when | The comparison lists nothing as lacking in the categories symbol, type table, type, sum, notification and method calls, but for section 2 and 3 of the gap analysis. 1000 subscriptions are made and removed with ten requests or fewer each |

### v0.20.0: services of the system

| | |
|---|---|
| Deliverables | G45 to G52, G15, T10, in one package with a client and a server side |
| Needs | ads-interop: AdsLib and ads-async as clients for them |
| Done when | AdsLib reads the registry, licences, load, I/O devices and EtherCAT slaves from the server here. The recorded requests to these services are answered byte for byte where the content is the same. The comparison lists nothing as lacking but for section 2 and 3 of the gap analysis |

This is the release where go-ads has the union.

### v0.21.0: a PLC without a PLC

| | |
|---|---|
| Deliverables | O4: a server from a `.tmc` file, with values that change, methods, errors and restarts on demand. G53. O7: recording and replay. `adsctl serve` with both, as a container |
| Needs | v0.19.0 |
| Done when | Every client in ads-interop reads and subscribes to symbols of a server that was made from a `.tmc` file. A recording gives the same result in each of 100 replays, without waiting in real time. The container starts in less than a second |

### v0.22.0: the API as it stays

| | |
|---|---|
| Deliverables | A1: every exported name read once, and what is there twice removed. A2: for each, stable or experimental. A3: runs of hours. O8: guides for those who come from pyads, AdsLib and .NET. Published benchmarks |
| Needs | All before |
| Done when | A run of eight hours with 100 connections, forced losses and 10,000 subscriptions ends with the goroutines, memory and handles that it had after the first ten minutes. Each guide is code that CI runs |

### v1.0.0

The API of v0.22.0 as stable, after at least one release in which nothing had to change.

| Condition | Measured by |
|---|---|
| go-ads has the union of the references | The comparison lists only what sections 2 and 3 of the gap analysis name |
| It is confirmed by others | Every feature that at least one reference has in the other role is tested with one |
| What is not verified is said | Section 4 of the gap analysis, LIMITATIONS.md and the release notes |

Method calls, files and Secure ADS are marked as experimental, and stay outside the promise of a stable API as long as they are.

## Beside the releases

| What | Content | Done when |
|---|---|---|
| **ADS over MQTT**, a module of its own (G14) | 1. Broker, server and client of Beckhoff in ads-interop, and a recording of what they send. 2. An ADR. 3. Client and server | Works with Beckhoff's pair and aioads, in each direction. The core module keeps no dependency |
| **Measurements** (O9), a module of its own | Counters and spans for OpenTelemetry | No dependency in the core module |
| **More references** in ads-interop | tcads-rs, aioads, kevinherron/beckhoff-secure-ads | Each has an adapter and its results in the matrix |

## After v1.0.0

NC axes, persistent data and AMS over a serial line (G24, G16), on demand. A gateway to MQTT and OPC UA, and plugins for Telegraf or Redpanda Connect (O11).

## Evidence

What a release needs can be repeated by anyone, in CI on amd64 and arm64:

- interoperability with implementations written by others: Beckhoff's .NET packages and AdsLib, and the open clients and servers of [ads-interop](https://github.com/otfabric/ads-interop)
- [traffic](../testdata/captures/README.md) and tables that others recorded from TwinCAT 2 and TwinCAT 3 devices, replayed against the client and the server
- tests in virtual time, which give the same result every time
- injected faults: cut and silent connections, refused, late and malformed answers, changes of the program

go-ads against go-ads proves little on its own, because both sides can share a mistake.

**No TwinCAT device was used**, and no release waits for one. A recording shows what a device once did, and is no test with one. The documentation says for each feature what was verified and with what. [Recordings and reports](../CONTRIBUTING.md#recordings-and-reports) of devices are welcome, and become tests that stay.

## Out of scope

Engineering of TwinCAT projects, changes to licences or boot projects, and EtherCAT as a transport. **Transactions** that the PLC program applies ([ADR 0007](adr/0007-plc-side-transactions.md)) stay internal, with version 0 of the contract. No release is planned for them.
