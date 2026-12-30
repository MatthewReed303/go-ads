# Gap analysis, state of v0.27.0

What the known ADS implementations can do and go-ads cannot, what was closed and in which release, and what stays open and why. [ROADMAP.md](ROADMAP.md) has the releases, and [OPPORTUNITIES.md](OPPORTUNITIES.md) what goes beyond the others.

**Fourth edition, 2026-12-28.** The goal of the third edition was that go-ads has everything that any reference implementation has, not only what they share. That is reached as far as public evidence allows: no gap that can be implemented from public evidence is open. The numbers of the items go on from the editions before, so that older documents and release notes still point to the right line.

**Basis:** a reading of the sources of seven references: AdsLib, the .NET packages of Beckhoff, ads-rs, ads-client, ads-async, pyads and PLC4X. Not only their API: also constants, internal code, examples, tests and documentation. aioads is the eighth reference: it runs in the tests of this repository since v0.24.0. About twenty other open projects were looked at too, among them tcads-rs, tc-otel and RuneRoven/go-ads. The [functionality matrix](https://github.com/otfabric/ads-interop/blob/main/docs/FUNCTIONALITY.md) of ads-interop has the result for each feature and implementation, and [compares go-ads with all references together](https://github.com/otfabric/ads-interop/blob/main/docs/FUNCTIONALITY.md#against-all-references-together). That list is generated, and is the measure for this document.

**The numbers are not repeated here.** How many features go-ads has whole, in part, or not at all changes with each release of go-ads and of ads-interop. See the generated comparison in ads-interop: [docs/FUNCTIONALITY.md](https://github.com/otfabric/ads-interop/blob/main/docs/FUNCTIONALITY.md#against-all-references-together), made from the data in [docs/functionality](https://github.com/otfabric/ads-interop/tree/main/docs/functionality). The comparison is one of parts, not of whole features: when one reference describes a property and another reads it, the union has both, and a library that only describes it has a part.

Support means that a library has it. **What a TwinCAT device does was not tested**, by this project for any of it.

## Evidence classes

Every statement about a feature in this document is one of four, and they are not the same thing:

| Class | Means |
|---|---|
| Own tests only | Implemented, and tested with the client and the server of this module. Both sides can share a mistake |
| Independent implementation | Tested with software that was not written here, in the interoperability tests |
| Recorded device traffic | Checked against traffic or tables that somebody recorded from a device. A recording shows what a device once did, and is no test with one |
| No evidence | Not implemented, because nobody shows the bytes |

[FEATURE-STATUS.md](FEATURE-STATUS.md) has the class for each feature and role, and is the reference for it. The tables below only summarise.

## Summary

1. **The union is there, as far as it can be built from public evidence.** Sections 2 and 3 name what is not there, and why.
2. **What is open waits for protocol evidence, or is left out on purpose.** These items remain in the gap inventory. They are not unfinished release commitments: no release waits for them, and none is planned for them.
3. **The recordings answered more than was noticed at first.** They have requests to the log, the registry, the real-time system, the tasks and the router with the answers of devices. This settled the layout where the sources only suggest it.
4. **Evidence is uneven.** Much of the client side of the system services, the NC, the JSON interfaces, boot project archives and the serial line have own tests only. Section 7 and [FEATURE-STATUS.md](FEATURE-STATUS.md) say where.

## What is left at v0.27.0

These rows stay here until each is closed. "Evidence" means that nobody shows the bytes, so that they would have to be guessed. For the current status of each feature in the matrix, see the [generated comparison](https://github.com/otfabric/ads-interop/blob/main/docs/FUNCTIONALITY.md#against-all-references-together).

| Feature | Role | What is lacking | Kind | Waits for |
|---|---|---|---|---|
| `transport.secure-ads` | client, server | A pre-shared key | Left out on purpose | `crypto/tls` of Go has no pre-shared key, and this module has no other TLS |
| `transport.secure-ads-login` | client | Nothing in the code: the login exists since v0.18.0. It has own tests only, because no independent server that accepts a login is known. The server side was tested with AdsLib and Beckhoff's .NET router | Thin evidence | An independent server that accepts a login |
| `discovery.nat-route` | client | The values of the flags | Waits for evidence | A recording or a description |
| `discovery.remote-fingerprint` | client | Index group 807. The fingerprint in the answer of a search is there | Waits for evidence | The same |
| `type-table.refactor-info` | client | The layout behind the flag | Waits for evidence | The same |
| `type-table.protection-levels` | client | The layout | Waits for evidence | The same |
| `type-table.inheritance` | server | Which of the two forms a device sends. Both are read by .NET and ads-client, and the application chooses one | Waits for evidence | A type table of a device with such a type |
| `sum.plc-specific` | client | What a PLC answers to 0x4090 and 0x4091 | Waits for evidence | An answer of a PLC |
| `service.file-manage` | client | Where the root of a path is | Waits for evidence | A recording or a description |
| `service.file-stat` | client | Which layout is right. `Files.Stat` has the same facts by another request | Waits for evidence | The same |
| `service.license` | client | Handling licence files | Waits for evidence | No reference and no page has a request for it |
| `service.persistent-data` | client, server | The bytes of the request (G24) | Waits for evidence | The function block is documented, the bytes are not |
| `type.bit-member` | client | Fields of more than one bit | Waits for evidence | How TwinCAT places them |
| `type.interface` | client, server | What an interface points to, and how a device describes it | Waits for evidence | No recording and no reference shows it |

Section 3 has the longer list of what the evidence does not allow, also where no reference has it either. Section 2 has what is left out on purpose.

## 1. Closed, and in which release

Each gap of the earlier editions that is closed, with the release that closed it. **Evidence** is a summary in the classes above: "own" for own tests only, "independent" with the implementation named, "recorded" for recorded device traffic. Where client and server differ, both are given. No row means that a TwinCAT device was used: none was.

### Values and access

| # | What was missing | Release | Evidence |
|---|---|---|---|
| G43 | **Go types**: a structure of the PLC as a Go struct, an elementary value as its Go type (`client.Read[T]`, `Open[T]`, `adscodec.Bind`). Client only | v0.17.0 | Independent: structures, arrays and nested ones of the fixtures |
| G44 | Many symbols by name in one call with an error for each, some members of a structure, a range of an array, decoded values by subscription | v0.17.0 | Own. The sum commands below it: independent |
| G25 | Texts of a project with "UTF8 Encoding for STRING", and names in the code page of the device | v0.16.0 | Client: own. Server: independent, with the .NET client |
| G41 | A text for each return code in Beckhoff's list | v0.16.0 | Own, against Beckhoff's list |
| G39 | Search by pattern (`Types.Find`) | v0.17.0 | Independent for a member, own for the rest |

### Connections and routes

| # | What was missing | Release | Evidence |
|---|---|---|---|
| G17 | **A program on the router of its machine**: `client.WithRegistration`, `Server.Register`, `Router.ServeLocal` | v0.18.0 | Independent: on the .NET router, and with programs of .NET, ads-rs and ads-client on the router here |
| G17 | A router that forwards to devices on other machines (`Router.Forward`, [ADR 0015](adr/0015-forwarding.md)) | v0.23.0 | Independent: with the eight clients and four servers of ads-interop, plain and with Secure ADS |
| G27 | The same registration over a Unix socket | v0.18.0 | Independent, on the .NET router |
| G13 | Secure ADS: a user and a password make the target add the route (`client.RegisterSecure`, `secure.Server.Login`) | v0.18.0 | Client: own. Server: independent, with AdsLib and the .NET router |
| G28 | Notice a restart of TwinCAT, restart it and wait, delete notifications left from an earlier connection | v0.18.0 | Own. The state of the system service is in recorded traffic |
| G31 | Connect with an IP address only (package `connect`) | v0.18.0 | Own for the whole. Each step: independent |
| G30 | Description and full host name in the discovery, names for the flags of a route and of a redundant controller | v0.18.0 | Own |

### Symbols and types

| # | What was missing | Release | Evidence |
|---|---|---|---|
| G7 | Sums of notifications (0xF085, 0xF086), and 0xF080 without results in the server | v0.19.0 | Client: own. Server: independent, with ads-rs and the .NET client |
| G26 | The state of the device by notification | v0.16.0 | Own, client and server |
| G32 | Handle, size and type in one request | v0.17.0 | Client: own. Server: independent, with ads-client |
| G33 | The end of the entries: extended flags, the task, comments of enumeration values, the type behind a pointer | v0.19.0 | Own. No recording has them. Earlier names (`refactor-info`) stay open: section 3 |
| G34 | Older devices: 0xF00C when 0xF00F is refused, 0xF007 when 0xF009 is, the elementary types that TwinCAT 2 leaves out | v0.19.0 | Own, and recorded tables of TwinCAT 2.11 |
| G35 | Bits, unions, function blocks, pointers and references as values, and properties | v0.19.0. A pointer or reference with its target in the server: v0.23.0 (`Server.SetPointer`) | Client: own, with recorded types. Server: independent, with .NET and ads-client. Bit fields of more than one bit and interfaces stay open: section 3 |
| G36 | `VARIANT` | v0.19.0. Inside a structure: v0.23.0 (`client.ReadMembers`) | Client: own, with bytes that the .NET client sent. Server: independent, with the .NET client |
| G37 | Oversampling arrays, and arrays whose length another variable has | v0.19.0 | Client: own. Server: independent for oversampling, with the .NET client |
| G22 | Method calls with arrays and `VAR_IN_OUT` | v0.19.0 | Independent: the methods of the fixture |
| G38 | Memory and process image by address, sizes, bits by address | v0.19.0 | Own. Bytes of `%M`: independent. To clear and exchange the image, and its watchdog, stay open: section 3 |
| G54 | Single requests in place of a sum command, when the caller asks for it | v0.19.0 | Independent, with the .NET server, which has no sums |
| G40 | JSON data interface and JSON document | Client: v0.19.0. Server (`Server.ServeJSON`): v0.25.0 | Own. No other implementation has them |

### Only in the server

| # | What was missing | Release | Evidence |
|---|---|---|---|
| G53 | Routes over ADS, the target description, the counter of online changes, types that extend others, subscriptions to an index group of the application, the process image, one bit, the symbols of a `.tmc` file (`Server.AddSymbols`) | v0.21.0 | A server from a `.tmc` file: independent, with .NET and ads-client. The target description: recorded, the same bytes. The rest: own |
| G53 | The state of the system service (`Server.ServeSystemState`), and subscriptions in the context of a task | v0.24.0 | The state: own, and read by Beckhoff .NET. The context: own |

### Services of the system

| # | What was missing | Release | Evidence |
|---|---|---|---|
| G45 | Log of TwinCAT: live messages, and a line of one's own | v0.20.0 | Client: own. Server: independent for the messages, with ads-async |
| G46 | Load of the real-time system, latency, tasks, shared cores | v0.20.0 | Client: own. Server: independent with Beckhoff's adstool for settings, latency and shared cores. Load of the processor, 1123 times in the recordings of the repository, and counters of a task: recorded |
| G47 | Router: name, memory, ports | v0.20.0 | Own |
| G48 | Registry | v0.20.0 | Client: own. Server: independent, with adstool. One value by name: recorded |
| G49 | Licences, versions and project of the target | v0.20.0 | Client: own. Server: independent for licences, with adstool. Network adapters stay open: section 3 |
| G50 | Start a program, shut down or restart the computer | v0.20.0 | Client: own. Server: independent for the start of a program, with adstool |
| G51 | Time of the device, read and set | v0.20.0 | Own. Known from one source only |
| G15 | CoE and SoE, EtherCAT master with its slaves, clocks and commands, I/O devices, PCI search, hardware diagnosis | v0.20.0 | Client: own. Server: independent with adstool for the PCI search, the masters, and addresses, states and clocks of slaves. The rest: own |
| G52 | Files: the attributes of one file | In `Files.Stat` since v0.13.0 | Own. A position in a file, directories and copy stay open: section 3 |
| G24 | Axes of the NC: state, flags, reset and stop (`client.NC`, `Server.ServeNC`, [ADR 0018](adr/0018-nc-axes.md)) | v0.25.0 | Own. No other implementation has them. Persistent data stays open: section 3 |

### Another transport

| # | What was missing | Release | Evidence |
|---|---|---|---|
| G14 | ADS over MQTT, with TLS and discovery, in the module `adsmqtt` ([ADR 0016](adr/0016-ads-over-mqtt.md)) | `adsmqtt` v0.1.0, on go-ads v0.23.0 | Independent: with Beckhoff's .NET server and client, and aioads. TLS, login and rights at the broker: own, with Mosquitto. No pre-shared key: section 2 |
| G14 | A route over MQTT of a device enabled and disabled (`Device.SwitchRoute`, `RouteService.Switch`) | v0.24.0 | Client: own. Server: independent, with aioads |
| G16 | AMS over a serial line, in the module `adsserial` | `adsserial` v0.1.0, on go-ads v0.25.0 | Own, also with the example of Beckhoff's specification. No other implementation has it |

## 2. Not taken over

The goal is the same functionality, not the same functions. What a reference can do is not left out because this module would offer it in another way.

| What | Who has it | Why |
|---|---|---|
| Functions of their own for 0xF007 and 0xF00C | ads-rs; three for the second | 0xF009 and 0xF00F give the same and more. What the old ones can do is taken over: the functions for symbols use them where a device has nothing else (G34) |
| Defects of a reference: guessing the encoding of a text, one error for a whole sum, a type by its size alone | Some | A wrong value without an error |
| A pre-shared key for Secure ADS | No reference; one Kotlin library | The TLS of Go has no such mode, and this module has neither cryptography of its own nor OpenSSL |

`service.start-process`, the shutdown and raw EtherCAT commands can do damage. They come with an API that names the danger, are never repeated, and need `--yes` in adsctl.

## 3. What the evidence does not allow

What is missing for each. Reports and recordings that fill a line are welcome, see [CONTRIBUTING.md](../CONTRIBUTING.md#recordings-and-reports).

| What | Missing |
|---|---|
| Routes with another NetID on the far side, routes behind a route, a largest fragment (`discovery.nat-route`, `sub-route`, `route-fragment`) | The order of the fields is published, the values of the flags are not, but for one that ads-rs shows |
| User and password of a route request encrypted (`discovery.encrypted-credentials`) | Key, initial value and padding. TLS with a login (G13) does the same job |
| Routes with TLS over ADS, routes in one direction, the test of a route, the fingerprint of a remote system (`discovery.add-secure-route`, `transport.unidirectional-route`, `discovery.test-route`, `discovery.remote-fingerprint`) | Values of flags for the first two, the bytes for the others. The fingerprint in the discovery is there, which is all that AdsLib and ads-rs have |
| Removing and reading routes over UDP (`discovery.remove-route-udp`, `list-routes-udp`) | The answer of the first, the request of the second |
| The sums 0x4090 and 0x4091 of the PLC runtime (`sum.plc-specific`) | Whether a PLC answers them, and how. .NET sends them, and Beckhoff's documentation calls that experimental and not verified with a PLC. They come as soon as an answer is known |
| Levels of software protection (`type-table.protection-levels`) | The layout. .NET has names in an internal class. The entry is skipped until then |
| Event logger, port 110 (`service.event-logger`) | Any request. Every implementation has the number of the port at most |
| A position in a file, directories, copy (`service.file-seek`, `file-manage`) | Where the root of a path is. tcads-rs has these requests and none of the seven references does. It puts the root into the lower half of the offset, for a rename too, where AdsLib has the flags |
| Network adapters of a device (`service.net-info`), GUID of a project | What the fields mean. One answer with the adapters is recorded, and no reference reads it. The name of the computer is there |
| The symbol and type tables in parts (`symbol.upload-chunked`) | What the index offset of 0xF00B and 0xF00E means. RuneRoven takes it for a position in bytes, did not see it work on TwinCAT 2, and nobody else uses it |
| Bit fields of more than one bit | How TwinCAT places them |
| The status of one file (134, `service.file-stat`) | Which layout is right: that of ads-async is shifted by 4 bytes, see [ADR 0013](adr/0013-services-of-the-system.md). `Files.Stat` has the same facts from the search |
| Secure ADS with a pre-shared key (part of `transport.secure-ads`) | Nothing about ADS: `crypto/tls` of Go has no such keys, and this module has no other TLS |
| Earlier names of a type or a member (`type-table.refactor-info`) | The layout behind the flag. No reference reads it |
| To clear and exchange the process image, and its watchdog (`symbol.image-clear`, `image-exchange`, `image-watchdog`) | What data the requests have. The references have the numbers, and so does go-ads |
| A `VARIANT` in a structure | How its bytes there relate to its value. .NET refuses it too |
| The address of a handle, a value with a mask (`symbol.address-by-handle`, `value-by-handle-masked`), pointer support, forwarded access, symbols by download, XAF objects, FoE, the sums of CoE | Names and numbers only, in .NET and PLC4X |
| ADS over UDP | Framing |

## 4. Assumptions

Where the sources differ or are silent, go-ads follows one of them. **None of this was verified with a TwinCAT device.** It holds up no release. What contradicts it is a defect, and is repaired first.

| # | Question | What go-ads does | Why |
|---|---|---|---|
| D1 | Unit of the times of a subscription | 100 ns | AdsLib, .NET, ads-client. A page of Beckhoff, ads-rs and PLC4X say 1 ms |
| D2 | Handles, types and counters across an online change | Compares the version and the counter before each typed write | The documentation. Another project reports that a handle can mean another variable after a restart, without an error |
| D3 | How long a device keeps subscriptions | Removes them itself, and drops samples it does not know | A recorded sample belonged to an earlier connection. PLC4X reports the same for TwinCAT 3 |
| D4 | Layout of method calls | What .NET and ads-client do | They agree |
| D5 | Transactions of the PLC program | Nothing: the package is internal | No program for a PLC exists ([TRANSACTIONS.md](TRANSACTIONS.md)) |
| D6 | Base types, attributes, bits, and the sign of `LDATE` | Reads what the table says, refuses what it does not explain | Recorded tables of 2.11 and 3.1.4026 decode as a whole |
| D7 | A failed item in a sum, and more than 500 items | Each item has its error, one request has 500 at most | Recorded answers for the first, documentation for the second |
| D8 | Which address a device stores for a route | Sends the one it is told | A recorded CX1020 took it |
| D9 | States that WriteControl accepts | Sends any | Two are recorded |
| D10 | Files | The numbers of Beckhoff, the bytes of AdsLib and ads-rs | They agree |
| D11 | Whether a TwinCAT router takes this Secure ADS | As AdsLib does | Works with AdsLib and .NET |
| D12 | Registration with a TwinCAT router | As the .NET router does, since v0.18.0 | Three implementations agree, and it was tested on the .NET router. No TwinCAT router was tried |
| D13 | When a device sets the UTF-8 flag | Follows the flag; an option sets it by hand | The .NET client does so |

## 5. In go-ads, missing from adsctl

adsctl follows each release of the library with the commands for it. This repository cannot check what adsctl has: its [command list](https://github.com/otfabric/adsctl/blob/main/docs/commands.md) and its [release notes](https://github.com/otfabric/adsctl/blob/main/RELEASE.md) say it. The items C2 to C8 of the earlier editions were plans for adsctl releases that are long out, and are no longer listed here.

## 6. Workflows of engineering tools

The matrix counts what a library can say to a device. That does not tell whether someone who maintains a machine gets their work done with it. So this is a list of its own: whole tasks that a tool does from beginning to end. It is not a part of the union, and closes no gap above.

Read for it: [adstool](https://github.com/Beckhoff/ADS/tree/86429369ae9ab01c51ab12c551fb72a7a7caa398/AdsTool) of Beckhoff, [TwinCatAdsTool](https://github.com/fbarresi/TwinCatAdsTool), [janwilmans/beckhoff](https://github.com/janwilmans/beckhoff), and the description of [TF6010 ADS Monitor](https://www.beckhoff.com/tf6010). The first three are open source and were read in December 2026. TF6010 is a product that was not run. The column for adsctl is from its release notes, which this repository cannot check.

| # | Task | Who does it | go-ads | adsctl | What is missing |
|---|---|---|---|---|---|
| W1 | **Persistent variables**: save, look into, compare, check against a device, restore | TwinCatAdsTool | Package `snapshot`, closed in v0.22.0 ([ADR 0014](adr/0014-snapshots.md)). Tested with Beckhoff's .NET server and the server here | `snapshot` commands, since adsctl v0.18.0 | Nothing |
| W2 | **Boot project**: back up, look into, compare, check, restore | janwilmans/beckhoff, as a ZIP | Package `bootproject`, closed in v0.24.0 ([ADR 0017](adr/0017-boot-project-archives.md)). Own tests only | `project` commands, since adsctl v0.20.0 | Making a directory: only AdsLib's flag at opening a file is known, see section 3. A restore stops when the device lacks a directory |
| W3 | **All commands of adstool** | adstool | The library has the services since v0.20.0 | Since adsctl v0.17.0, by its release notes | Keys in hardware, see W8 |
| W4 | **A recording explained**: what is in a pcap, who talks to whom, errors, times between request and answer | TF6010; Wireshark for single frames | Package `capture`, closed in v0.26.0 ([ADR 0019](adr/0019-analysis-of-captures.md)). Checked against recorded device traffic, with counts compared with Wireshark | `capture` commands, since adsctl v0.21.0 | Nothing |
| W5 | **Trace of one's own traffic** while a program runs | TF6010 | `capture.Recorder` with `client.WithRecorder`, closed in v0.27.0: a recorder and no hook ([ADR 0020](adr/0020-live-tracing.md)). Tested with TCP and TLS. With MQTT and a serial line it was tried once by hand | See the command list of adsctl | Nothing in the library |
| W6 | **Sequences of commands** with conditions, to test a device | TF6010 | Any Go program | Any shell, with JSON and exit codes | A format, if someone needs more than a script |
| W7 | **Traffic inside the router of TwinCAT**, between programs of one computer | TF6010 | No | No | How a router hands it out: nothing public was found. A capture on the network does not have it |
| W8 | **Keys in hardware** for Secure ADS: TPM, PKCS#11 | adstool, with providers of OpenSSL | Yes: `secure.Client` takes a `tls.Certificate`, whose key can be any `crypto.Signer`. Not tested with hardware | Files only | A way for adsctl to use one without cgo or OpenSSL |

A restore writes to a machine, so W1 and W2 share these rules: nothing is written before the whole file was checked against the device, the user agrees to a list of what changes, a write is never repeated by itself, and the result says for each variable or file whether it was written, refused, not tried, or unknown.

## 7. Evidence that is thin

| # | What | Test, and its result | Release |
|---|---|---|---|
| T5 | Unions, bits, properties and `VARIANT` | Done against the server here, with the clients of .NET and ads-client: the fixture `shapes` of ads-interop. No other server can declare them, and none has subranges | v0.19.0, with G35 |
| T7 | Several samples in a frame, and the maximum delay | Done for the server: the clients of .NET, AdsLib, ads-client and pyads take several samples from each of its frames. The client has own tests, and a recording with several samples in a frame that is not in the repository | v0.16.0 |
| T8 | A client with many requests and subscriptions, and after it is gone | Done: six clients at the same time leave nothing behind in the server | v0.16.0 |
| T9 | Texts in UTF-8 | Done for the server: `STRING` in UTF-8 with the .NET client, since ads-interop v0.9.0, and names in UTF-8. The client has own tests | v0.16.0 |
| T10 | Requests to the log, the registry, the tasks and the router | Done: replay of the recordings against client and server, byte for byte | v0.20.0 |
| T11 | Independent servers: none has a sum with a failed item, 0xF084 to 0xF086, files, unions, properties or a `VARIANT` | No open project was found that has them. Recordings and strict comparison of requests stay the evidence | – |

Two more projects are worth an adapter in ads-interop, because their code is independent: tcads-rs, with the most functions of an open client, and kevinherron/beckhoff-secure-ads. Beckhoff's pair for MQTT and aioads, which were named here before, are adapters of ads-interop now and run in the tests of this repository.

## 8. The audit of the union

The roadmap asked for an audit with v0.23.0: the sources of all references read again in their newest version, and the comparison listing only what sections 2 and 3 name. **No document of this repository records that such a reading was done as a whole.** What is recorded: the adapters of ads-interop v0.13.0 pin the versions in [INTEROPERABILITY.md](../INTEROPERABILITY.md), and the generated comparison lists what go-ads lacks against them. Since then the matrix of ads-interop has for each feature the place in the source of each reference, with its version, and on 2026-12-30 each of these versions was the newest. That is the record: [ADR 0023](adr/0023-api-freeze.md#conditions).
