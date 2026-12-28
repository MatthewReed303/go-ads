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
| Deliverables | G25 with names in the code page of the device, G26, G41, T7, T8 |
| Done when | Text is never written in an encoding that is not known, nor in one of an earlier program. `€` in a name arrives in both directions with .NET. A subscriber sees Run, Stop and Run. Every code in Beckhoff's list has a text |
| After it | T9: the .NET adapter of ads-interop asks for the encoding before it loads symbols. Done with ads-interop v0.9.0: `STRING` in UTF-8 is tested with .NET |

### v0.17.0: values as Go types, and access to symbols

| | |
|---|---|
| Deliverables | G43: values and structures of the PLC as Go types, checked against the type table before the first use. G44: many names in one call, members, ranges, decoded subscriptions. G32, G39 without tables in parts: that waits for a second source of the offset, see section 3 of the gap analysis |
| Needs | v0.16.0. An ADR for the mapping first |
| Done when | The structures of all fixtures are read and written as Go structs with .NET. A struct that does not fit is refused by name, size and type of the member before a byte is sent. 1000 names are read with one call. A decode into a struct allocates less than one into a map, shown by a benchmark |

### v0.18.0: routes and connections

Done, but for what needs an independent server that accepts a login: none is known.

| | |
|---|---|
| Deliverables | G17, G27, G13, G28, G30, G31 |
| Needs | ads-interop: programs that register with the .NET router, over TCP and a socket, and a login over TLS |
| Done when | A program here and one of .NET run on the same router, in both roles. A login with AdsLib and .NET adds a route, and a wrong password does not. A session notices a restart that left the TCP connection open. A connection to a server without a route succeeds with one call when the caller agreed, and changes nothing when not |

O3 and O6 are the same code seen from the user, and come with it.

### v0.19.0: symbols, types, calls, sums and notifications complete

Done, but for what section 3 of the gap analysis names.

| | |
|---|---|
| Deliverables | G7, G22, G33 to G38, G40, G54, T5 |
| Needs | v0.17.0 for how values look. ads-interop: fixtures with a property, bits, a union, `VARIANT`, a method with an array |
| Done when | The comparison lists nothing of the client as lacking or in part in these categories, but for section 2 and 3 of the gap analysis. 1000 subscriptions are made and removed with ten requests or fewer each. A device without sums is read only when the caller asked for single requests, and a write whose outcome is unknown is sent once |

### v0.20.0: services of the system

| | |
|---|---|
| Deliverables | G45 to G52, G15, T10: system, files, EtherCAT and diagnosis, with a client and a server side |
| Needs | ads-interop: AdsLib and ads-async as clients for them |
| Done when | AdsLib reads the registry, licences, load, I/O devices and EtherCAT slaves from the server here. The recorded requests to these services are answered byte for byte where the content is the same. The comparison lists nothing of the client as lacking but for ADS over MQTT, and section 2 and 3 of the gap analysis |

### v0.21.0: what the server lacked

| | |
|---|---|
| Deliverables | G53: symbols from a description, routes, subscriptions to addresses of the application. Writes over several sums |
| Needs | Nothing |
| Done when | Two independent clients list, read and write the symbols of a server made from a file of TwinCAT |

### v0.22.0: snapshots

| | |
|---|---|
| Deliverables | W1 of the workflows below: package `snapshot`, by [ADR 0014](adr/0014-snapshots.md) |
| Needs | Nothing |
| Done when | Persistent variables are saved, compared and restored, also at an independent server. A restore that is cut off at any request says what was written and what is unknown |

### v0.23.0: the union

| | |
|---|---|
| Deliverables | A router that passes frames on to other machines, with an ADR about who may use it (G17). G14, **ADS over MQTT**, as a Go module of its own, so that the core has no dependency. An audit of the union |
| Needs | ads-interop: Beckhoff's broker, server and client for MQTT, and a recording of what they send. Then an ADR |
| Done when | ADS over MQTT works with Beckhoff's pair and aioads, in each direction. The audit has read the sources of all references again, in their newest version, and the comparison lists only what sections 2 and 3 of the gap analysis name, for client and server |

This is the release where go-ads has the union. Neither the server nor MQTT is left out of that claim.

### Next to it and after it: ahead of the others

What no reference has. It can start earlier where it shares code with a gap, and holds up none.

**The workflows of engineering tools come first** ([section 6](GAP-ANALYSIS.md#6-workflows-of-engineering-tools) of the gap analysis), in this order:

| | |
|---|---|
| 1 | W1: `adsctl snapshot save`, `inspect`, `diff`, `validate` and `restore`, for persistent variables |
| 2 | W2: `adsctl project backup`, `inspect`, `diff`, `validate` and `restore`, for the boot project |
| 3 | W3: what adsctl still lacks of adstool. Most of it comes before, with the commands for v0.20.0 |
| 4 | W4: `adsctl capture inspect`, `summary` and `stats`, for a pcap. Shares its reader with O7 |
| 5 | W5: `adsctl trace`, for one's own traffic |
| 6 | W6: sequences of commands |
| Needs | An ADR for the format of a snapshot and of an archive, and for what a restore does when the device has another program |
| Done when | A snapshot of the fixtures is saved, compared and restored, also at an independent server. A restore that is cut off at any step says what was written and what is unknown. A file from another program is refused before a byte is sent |

W7, the traffic inside a router, stays open until something public says how a router hands it out.

**After parity**, the maintainer set this order on 2026-12-28. No gap that can be implemented is open. Those that wait for evidence, and those left out on purpose, stay in the [gap analysis](GAP-ANALYSIS.md) and are no condition for a release.

| | |
|---|---|
| P1 | Analysis of recordings, and live tracing: W4 and W5 |
| P2 | Digital twins, and simulation from a project: O4 |
| P3 | Benchmarks for speed and scale, against the other implementations: O13 |
| P4 | Diagnostics in production, metrics and observability: O9 |
| P5 | Guides, and examples from real systems: O8 |

Then:

| | |
|---|---|
| Deliverables | O2: Go code from a `.tmc` file. O4: a server from such a file, with values that change, methods, errors and restarts on demand, as a container. O7: recording and replay. O5: groups of values. O9: measurements, in a module of its own. O8: guides for those who come from pyads, AdsLib and .NET. O13: published benchmarks |
| Needs | v0.23.0 |
| Done when | Generated code compiles and is the same each time, for every `.tmc` file in the tests. Every client in ads-interop reads and subscribes to symbols of a server that was made from a `.tmc` file. A recording gives the same result in each of 100 replays. Each guide is code that CI runs |

### v1.0.0: the API as it stays

| Condition | Measured by |
|---|---|
| go-ads has the union of the references | The audit of v0.23.0, repeated |
| The API is the one to keep | Every exported name was read once, and what is there twice is gone. At least one release before in which nothing had to change |
| It is confirmed by others | Every feature that at least one reference has in the other role is tested with one |
| It holds for long | A run of eight hours with 100 connections, forced losses and 10,000 subscriptions ends with the goroutines, memory and handles that it had after the first ten minutes |
| What is known about each feature is said | The four answers below, in [FEATURE-STATUS.md](FEATURE-STATUS.md) |

**Method calls, files and Secure ADS get a stable API with it**, like everything else that is mature. That no TwinCAT device was used is a fact beside the API, and no reason to call it experimental. Four questions, which have nothing to do with each other:

| Question | Answered by |
|---|---|
| Will the API stay? | The version: from v1.0.0 on, yes |
| Is the implementation mature? | Tests, limits, fuzzing, the outcomes of failures |
| Does it work with the software of others? | ads-interop, for each feature and direction |
| Was it seen with a device? | Recordings and reports. Reports of users answer it over time |

Until v1.0.0 they keep the mark "experimental", because their API may still change. For the services of the system, v1.0.0 alone does not end it: each needs evidence from others first ([ADR 0013](adr/0013-services-of-the-system.md), point 3).

## References to add

tcads-rs, aioads and kevinherron/beckhoff-secure-ads, each with an adapter in ads-interop and its results in the matrix. aioads comes with v0.23.0.

## After v1.0.0

Persistent data (G24), on demand. A gateway to MQTT and OPC UA, and plugins for Telegraf or Redpanda Connect (O11).

## Evidence

What a release needs can be repeated by anyone, in CI on amd64 and arm64:

- interoperability with implementations written by others: Beckhoff's .NET packages and AdsLib, and the open clients and servers of [ads-interop](https://github.com/otfabric/ads-interop)
- [traffic](../testdata/captures/README.md) and tables that others recorded from TwinCAT 2 and TwinCAT 3 devices, replayed against the client and the server
- tests in virtual time, which give the same result every time
- injected faults: cut and silent connections, refused, late and malformed answers, changes of the program

go-ads against go-ads proves little on its own, because both sides can share a mistake.

**No TwinCAT device was used**, and no release waits for one. A recording shows what a device once did, and is no test with one. The documentation says for each feature what was verified and with what. [Recordings and reports](../CONTRIBUTING.md#recordings-and-reports) of devices are welcome, and become tests that stay.

## Out of scope

Engineering of TwinCAT projects, changes to licences, changes inside a boot project, and EtherCAT as a transport. A boot project is backed up and restored as it is (W2). **Transactions** that the PLC program applies ([ADR 0007](adr/0007-plc-side-transactions.md)) stay internal, with version 0 of the contract. No release is planned for them.
