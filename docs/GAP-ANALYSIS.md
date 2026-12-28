# Gap analysis, December 2026

What the known ADS implementations can do and go-ads cannot, with what is needed to close each gap. [ROADMAP.md](ROADMAP.md) has the releases, and [OPPORTUNITIES.md](OPPORTUNITIES.md) what goes beyond the others.

**Third edition.** The goal changed: go-ads is to have everything that any reference implementation has, not only what they share. The numbers of the items go on from the editions before.

**Basis:** a reading of the sources of seven references: AdsLib, the .NET packages of Beckhoff, ads-rs, ads-client, ads-async, pyads and PLC4X. Not only their API: also constants, internal code, examples, tests and documentation. About twenty other open projects were looked at too, among them aioads, tcads-rs, tc-otel and RuneRoven/go-ads. The [functionality matrix](https://github.com/otfabric/ads-interop/blob/main/docs/FUNCTIONALITY.md) of ads-interop has the result for each feature and implementation, and [compares go-ads with all references together](https://github.com/otfabric/ads-interop/blob/main/docs/FUNCTIONALITY.md#against-all-references-together). That list is generated, and is the measure for this document.

| go-ads v0.15.0, of 209 features | Like all references together | More than any reference | Only a part | Missing | No reference has it either |
|---|--:|--:|--:|--:|--:|
| Client | 89 | 10 | 18 | 51 | 41 |
| Server, of 190 that apply | 58 | 36 | 5 | 11 | 80 |

The comparison is one of parts, not of whole features: when one reference describes a property and another reads it, the union has both, and a library that only describes it has a part.

The most that one reference provides is 125 in a client and 72 in a server, both by the .NET packages. go-ads has 117 and 99. All seven together provide 161 and 98.

Support means that a library has it. **What a TwinCAT device does was not tested**, by this project for any of it.

## Summary

1. **A third of what is missing is services of the system**: the log, the registry, load, licences, EtherCAT. Each is small, and the bytes are known.
2. **Two gaps cost the most users**: values come as `any` and `map[string]any` instead of Go types (G43), and a program beside a TwinCAT router cannot use it (G17).
3. **The recordings answer more than was noticed.** They have requests to the log, the registry, the real-time system, the tasks and the router with the answers of devices. This settles the layout where the sources only suggest it.
4. **Few things cannot be done from public evidence.** Section 3 names what is missing for each.

## What is left at v0.22.0

Of the 161 features that the seven references have together in a client, go-ads has 148 whole, 6 in part, and lacks 7. Of the 98 in a server it has 90 whole and 8 in part. **These 21 stay here until each is closed.** Six of them are closed by the pull request for v0.23.0, go-ads#53, and the table says how; the matrix of ads-interop follows with that release. "Evidence" means that nobody shows the bytes, so that they would have to be guessed.

| Feature | Role | Now | What is lacking | Waits for |
|---|---|---|---|---|
| `transport.own-router` | client | missing | Several clients that share one connection to a device through a router | The next version: `Router.Forward`, as [ADR 0015](adr/0015-forwarding.md) describes it |
| `transport.own-router` | server | part | Forwarding to other machines | The same |
| `transport.secure-ads` | client | part | A pre-shared key, and a login. No TwinCAT router was seen | `crypto/tls` has no pre-shared key |
| `transport.secure-ads` | server | part | A pre-shared key | The same |
| `discovery.nat-route` | client | missing | The values of the flags | Evidence |
| `discovery.remote-fingerprint` | client | part | Index group 807. The fingerprint in the answer of a search is there | Evidence |
| `type-table.refactor-info` | client | missing | The layout behind the flag | Evidence |
| `type-table.protection-levels` | client | missing | The layout | Evidence |
| `sum.plc-specific` | client | missing | What a PLC answers to 0x4090 and 0x4091 | Evidence |
| `service.file-manage` | client | missing | Where the root of a path is | Evidence |
| `service.file-stat` | client | missing | Which layout is right. `Files.Stat` has the same facts by another request | Evidence |
| `service.license` | client | part | Handling licence files | Evidence: no reference and no page has a request for it |
| `type.bit-member` | client | part | Fields of more than one bit | Evidence |
| `type.interface` | client | part | What an interface points to | Evidence: no recording and no reference shows how a device names it |
| `type.variant` | client | part | A `VARIANT` inside a structure | go-ads#53: read by the names that the .NET client uses |
| `type-table.inheritance` | server | part | The members of the base are not added by the server itself | go-ads#53: both forms are read by .NET and ads-client. The application chooses one |
| `type.subrange` | server | part | The bounds are not checked at a write | go-ads#53: a PLC does not check them either, as the tests of ads-client show |
| `type.pointer`, `type.reference` | server | part | Bytes only: they point to no symbol of the server | go-ads#53: a function to set the target |
| `type.interface` | server | part | Bytes only | Evidence: how a device describes an interface was not seen |
| `type.function-block` | server | part | An instance with values, besides its description and methods | go-ads#53: read by .NET and ads-client |

ADS over MQTT is not among them, because no version of the seven that ads-interop pins has it. It is item G14 all the same.

## 1. Missing, and to be closed

**Size**: S under 200 lines with tests, M under 800, L more. **Bytes known from** has the evidence for the wire format: B a page or manual of Beckhoff, H code or packages that Beckhoff publishes, O other implementations, and how many agree. **Recorded** says whether [traffic of a device](../testdata/captures/README.md) shows it. Client and server get each wire format together, unless the row says otherwise.

### Values and access

| # | What is missing | Who has it | Bytes known from | Recorded | ads-interop needs | adsctl | Size, after | Release |
|---|---|---|---|---|---|---|---|---|
| G43 | **Go types**: a structure of the PLC as a Go struct, an elementary value as its Go type (`type.native-struct`). Client only | .NET, pyads and AdsLib in part, tcads-rs | No new bytes | – | Nothing: the fixture `types` has structures for both directions | – | L | v0.17.0 |
| G44 | Many symbols by name in one call, an error for each, split at the limit (`sum.split`); some members of a structure without the others (`symbol.write-partial`), as a sum of members and not as read, change and write; a range of an array (`symbol.array-range`); a decoded value by subscription on a plain `Client` (`notification.by-symbol`) | .NET, pyads, ads-client, PLC4X, each some | No new bytes | Sum reads, yes | Cases for a range and for members | `read` with many names, `MAIN.a[1..4]` | M, G43 | v0.17.0 |
| G25 | Texts of a project with "UTF8 Encoding for STRING" (`type-table.string-encoding`), and names in the code page of the device | .NET, ads-client | B, H, O | The flags and the code page, both without UTF-8 | The .NET adapter has to ask for the encoding first: otherwise its first symbol loader ignores the flag | `info`, and right texts everywhere | M | v0.16.0 |
| G41 | A text for each return code (`command.error-texts`): 26 have one | .NET, ads-rs, ads-client, pyads | B | – | – | Better messages | S | v0.16.0 |
| G39 | Search by pattern (`symbol.pattern-search`) | .NET | No new bytes | – | – | `symbols 'MAIN.*.speed'` | S | v0.17.0 |

### Connections and routes

| # | What is missing | Who has it | Bytes known from | Recorded | ads-interop needs | adsctl | Size, after | Release |
|---|---|---|---|---|---|---|---|---|
| G17 | **The router of a local TwinCAT**: ask for a port, give it back, note its state (`transport.local-router`, `transport.router-note`), several programs on it (`transport.own-router`). In the server: let local programs register | .NET on both sides, ads-client, ads-rs, pyads | O: ads-rs, ads-client and ads-async agree. The .NET documentation names the messages | A router that asks a registered program, not the registration | The router of the .NET adapter for programs that register. Clients of ads-rs and ads-client against the router here | `--local-router` | M | v0.18.0 |
| G27 | The same over a Unix socket (`transport.unix-socket`), for programs on the controller | .NET, tcads-rs | H for the path, the messages of G17 | No | The .NET router with a socket in a shared volume | `--local-router` finds it | S, G17 | v0.18.0 |
| G13 | Secure ADS: a user and a password make the target add the route (`transport.secure-ads-login`) | AdsLib, .NET | H: source of AdsLib. The .NET documentation agrees | No | A login in the .NET router, and AdsLib as the client | `--tls-user` | M | v0.18.0 |
| G28 | Notice a restart of TwinCAT (`service.restart-detection`), restart it and wait (`service.restart-wait`), delete notifications left from an earlier connection (`notification.prune-unknown`) as an option, notice a device that went silent | AdsLib, .NET, ads-client; ads-async for the third | H and O. They use two different counters: the restart index, or bits of the flags. Both are read | The state of the system service, 51 times, with 4 as the restart index and 0 as the flags. A sample of an earlier connection | A server that raises the counters, and one that sends samples nobody asked for | `control restart --wait`, `watch` | M | v0.18.0 |
| G31 | Connect with an IP address only: ask for the NetID, check the route, add it when the caller agreed (`discovery.connect-by-address`) | RuneRoven | No new bytes | Yes, all three steps | – | `adsctl doctor` | S | v0.18.0 |
| G30 | Description and full host name in the discovery (`discovery.host-details`), names for the flags of a route and of a redundant controller (`service.redundancy-state`) | .NET, ads-rs in part | H and O | Discovery without these tags | Tags in the answers of the server here, read by .NET | `discover`, `route list` | S | v0.18.0 |

### Symbols and types

| # | What is missing | Who has it | Bytes known from | Recorded | ads-interop needs | adsctl | Size, after | Release |
|---|---|---|---|---|---|---|---|---|
| G7 | Sums of notifications (`sum.add-notification`, `sum.delete-notification`), and 0xF080 without results in the server (`sum.without-results`) | .NET, ads-rs, tcads-rs, RuneRoven | Four implementations. The header of Beckhoff can be read in two ways for 0xF085, and names data for 0xF086 that nobody sends | No | Client operations for .NET and ads-rs against the server here | `watch` with many names | M | v0.19.0 |
| G26 | The state of the device by notification (`notification.device-state`), and by index group (`command.device-state-by-index`) | .NET, ads-client | B | No | A case for it with .NET and ads-client | `watch --state` | S | v0.16.0 |
| G32 | Handle, size and type in one request (`symbol.handle-get-ex`) | ads-client | H and O agree | No | ads-client against the server here | – | S | v0.17.0 |
| G33 | The end of the entries: more flags (`symbol.extended-flags`), the task (`symbol.context`), comments of enumeration values, the type behind a pointer, earlier names (`type-table.enum-comments`, `deref-item`, `refactor-info`) | ads-client, .NET | O: ads-client decodes all but the last. H for the flags | Type tables, without these flags | Entries with them in the server here, read by ads-client | `symbols`, `methods` | M | v0.19.0 |
| G34 | Older devices: the elementary types that the table of TwinCAT 2 leaves out (`type-table.base-types-tc2`), 0xF00C when 0xF00F is refused (`symbol.upload-info`), 0xF007 when 0xF009 is (`symbol.info-by-name`), an error answer without a length | ads-client | O | Tables of 2.11 | – | Nothing new: the functions for symbols use them | S | v0.19.0 |
| G35 | Bits, unions, function blocks, pointers and references as values, read and written (`type.bit-member`, `type.union`, `type.pointer`, `type.reference`, `symbol.bit`, `symbol.dereference`, `type.function-block`, `type.interface`), and properties read by their handle (`type.property`). The write of an address or of a whole instance is a call of its own, and no accident of a typed write | ads-client, .NET, ads-rs, pyads | H and O | Members of one bit | Fixtures with each of them for the .NET server | Values instead of refusals | M | v0.19.0 |
| G36 | `VARIANT` (`type.variant`) | .NET | H, in part: widths of four fields are not published | No | The .NET client and server show the bytes | `read` | M | v0.19.0 |
| G37 | Oversampling arrays, and arrays whose length another variable has (`type.oversampling-array`, `type.any-size-array`) | .NET | H for the flags, B for the PLC side | No | A fixture | – | S | v0.19.0 |
| G22 | Method calls with arrays and `VAR_IN_OUT` (`rpc.array`, `rpc.in-out`) | .NET, in part | O: what the .NET packages send | No | Two methods in the fixture `methods` | `call` | M | v0.19.0 |
| G38 | Areas of the memory and the process image: retain, data, sizes, bits by address, to clear and exchange the image, a watchdog for the outputs (`symbol.static-address`, `retain-data-area`, `image-size`, `bit-by-address`, `image-clear`, `image-exchange`, `image-watchdog`) | AdsLib, pyads, ads-async, .NET | B, H | Reads and writes of 0x4030 and 0x4040 | Cases with a `%M` address | Names such as `%MW10` | S | v0.19.0 |
| G54 | **Without the sum commands**: single reads in place of a sum that the device refuses (`sum.fallback`), and writes one after the other. Both only when the caller asks for it: an option, or a function of its own. Each item has its outcome, nothing is atomic, and a write that may have been carried out is not repeated | .NET | No new bytes | – | A server without sums | `read --no-sum` | S | v0.19.0 |
| G40 | JSON: read, write and list symbols, call methods; one document in the device (`symbol.json`, `symbol.json-dom`) | None provides it. .NET documents the second | B for the first, H for the second | No | No reference has it. Only our own tests | – | M | v0.19.0 |

### Only in the server

| # | What is missing | Who has it | Bytes known from | Recorded | ads-interop needs | adsctl | Size, after | Release |
|---|---|---|---|---|---|---|---|---|
| G53 | What a program has to answer with a handler of its own today: routes over ADS (`discovery.add-route-ads`, `remove-route-ads`, `list-routes-ads`), the target description (`service.target-info`), the state of the system (`service.system-state-info`), the counter of online changes (`symbol.online-change`), types that extend others (`type-table.inheritance`), subscriptions in a task (`notification.in-context`), and samples that were left out (`notification.loss`). Subscriptions to an index group of the application (`command.add-notification`), the process image (`symbol.static-address`), one bit (`type.bit-member`), and the symbols of a `.tmc` file (`type-table.tmc`) | .NET has routes, the description, inheritance and index groups; ads-async the symbols of a file; the rest nobody | The client has all of them | State and description, yes | .NET, ads-client and AdsLib as clients | `serve` | M | v0.21.0 |

### Services of the system

All of them are free of state for a client, so they go into one package with a server side for tests and simulation.

| # | What is missing | Who has it | Bytes known from | Recorded | ads-interop needs | adsctl | Size, after | Release |
|---|---|---|---|---|---|---|---|---|
| G45 | **Log of TwinCAT**: live messages (`service.system-log`), and a line of one's own (`service.system-log-write`) | ads-async, tcads-rs | O: two agree on reading, one has writing | The subscription, 12 times, no message | ads-async against the server here | `adsctl log` | M | v0.20.0 |
| G46 | **Load**: of the real-time system, its latency, the tasks with their exceed counter (`service.rt-info`, `service.cpu-load`, `service.task-data`), shared cores (`service.shared-cores`) | AdsLib in part; RuneRoven, tc-otel | H for settings and latency, O for the rest | Load of the processor 1148 times, a task 58 times | AdsLib against the server here | `system load` | M | v0.20.0 |
| G47 | Router: name, memory, ports (`service.router-info`) | None whole. .NET has the structures | B, H in part | Two requests, 8 times | – | `system router` | S | v0.20.0 |
| G48 | Registry (`service.registry`) | AdsLib | H, in full | Reads of single values, 44 times, also of missing ones. AdsLib never sends that form | AdsLib against the server here | `registry`, writes with `--yes` | M | v0.20.0 |
| G49 | Licences (`service.license`), versions and project of the target, network settings (`service.target-project`, `service.product-version`, `service.net-info`) | AdsLib, ads-rs | H and O for the first two | Three kinds of requests, 9 times | AdsLib against the server here | `system license`, `info` | S | v0.20.0 |
| G50 | Start a program, shut down or restart the computer (`service.start-process`, `service.host-shutdown`) | AdsLib; tcads-rs | H; O, one source | No | AdsLib against the server here, which only records it | With `--yes`, never repeated | S | v0.20.0 |
| G51 | Time of the device, read and set (`service.time`, `service.time-set`) | None of the seven. tcads-rs | O, one source | No | No reference has it | – | S | v0.20.0 |
| G52 | Files: a position in a file, directories, copy, attributes of one file (`service.file-seek`, `file-manage`, `file-stat`) | ads-async for the last | H for the numbers, O for one layout | No | – | `file` | S | The attributes of one file are in `Files.Stat` since v0.13.0. The others are open: section 3 |
| G15 | CoE and SoE, EtherCAT master with its slaves, clocks and raw commands, I/O devices, PCI search, diagnosis of an industrial PC (`service.coe`, `soe`, `ethercat-master`, `ethercat-dc-diagnosis`, `ethercat-command`, `io-devices`, `pci-scan`, `ipc-diagnostics`), and NetIDs relative to the system (`transport.relative-net-id`) | AdsLib, .NET in part | B for CoE, SoE and most of the master, H for the rest | CoE over EtherCAT, in two recordings of the extended list | AdsLib against the server here | `ethercat`, `coe` | L | v0.20.0 |
| G24 | Axes of the NC (`service.nc`), persistent data (`service.persistent-data`) | None | B: tables of index groups | No | No reference has it | – | M | The axes: v0.25.0. What the request for persistent data looks like is not known |

### Another transport

| # | What is missing | Who has it | Bytes known from | Recorded | ads-interop needs | adsctl | Size, after | Release |
|---|---|---|---|---|---|---|---|---|
| G14 | ADS over MQTT, with TLS and discovery (`transport.mqtt`, `mqtt-tls`, `discovery.mqtt`, `enable-route`) | A separate package of Beckhoff for .NET; aioads and tc-otel | B for topics and discovery. O for the payload: both have the AMS header without the six bytes of AMS/TCP. They contradict each other on the topic of an answer. Beckhoff's .NET pair, recorded on 2026-12-28, answers on `/ams` of the one who asked: [ADR 0016](adr/0016-ads-over-mqtt.md) | No | Broker, server and client of Beckhoff in containers, from its published example. Then aioads as a client | `--mqtt` | L | Done but for pre-shared keys: `adsmqtt` v0.1.0, a module of its own |
| G16 | AMS over a serial line (`transport.ams-serial`) | None. PLC4X describes the frame | B | No | No reference has it | – | M | `adsserial` v0.1.0 |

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
| D12 | Registration with a TwinCAT router | Open until G17 | Three implementations agree |
| D13 | When a device sets the UTF-8 flag | Follows the flag; an option sets it by hand | The .NET client does so |

## 5. In go-ads, missing from adsctl

What the tables above name for adsctl comes in the release after the library has it. From before:

| # | What | Release |
|---|---|---|
| C2, C3 | Raw ReadWrite with `--yes`; the type table, `adsctl types`. Planned for v0.13.0 and not done | With the services of the system |
| C5, C8 | Handles in one sum, the other sum commands | v0.14.0 |
| C4, C6 | A server from a `.tmc` file, with methods, files, routes and a counter of online changes | v0.17.0 |

## 6. Workflows of engineering tools

The matrix counts what a library can say to a device. That does not tell whether someone who maintains a machine gets their work done with it. So this is a list of its own: whole tasks that a tool does from beginning to end. It is not a part of the union, and closes no gap above.

Read for it: [adstool](https://github.com/Beckhoff/ADS/tree/86429369ae9ab01c51ab12c551fb72a7a7caa398/AdsTool) of Beckhoff, [TwinCatAdsTool](https://github.com/fbarresi/TwinCatAdsTool), [janwilmans/beckhoff](https://github.com/janwilmans/beckhoff), and the description of [TF6010 ADS Monitor](https://www.beckhoff.com/tf6010). The first three are open source and were read in December 2026. TF6010 is a product that was not run. "Parts" means that every request exists and the task is left to the user.

| # | Task | Who does it | go-ads | adsctl | What is missing |
|---|---|---|---|---|---|
| W1 | **Persistent variables**: save, look into, compare, check against a device, restore | TwinCatAdsTool | Parts: the flag for persistent symbols, types, sums, the check for a changed program | Parts | A file format, and what happens when the program has changed since |
| W2 | **Boot project**: back up, look into, compare, check, restore | janwilmans/beckhoff, as a ZIP | Parts: `BootFiles`, uploads that are verified, states, `Session.Restart` | Parts: `file --boot`, `restart` | Going through directories, a manifest with a checksum for each file, a report of what was not done. Making a directory: only AdsLib's flag at opening a file is known, see section 3 |
| W3 | **All commands of adstool** | adstool | The library has the services with v0.20.0 | Comes with v0.16.0 and v0.17.0 | Keys in hardware, see W8 |
| W4 | **A recording explained**: what is in a pcap, who talks to whom, errors, times between request and answer | TF6010; Wireshark for single frames | The decoders. Reading a pcap is for our tests only | No | A reader for users, on the code of O7 |
| W5 | **Trace of one's own traffic** while a program runs | TF6010 | Statistics and events without content | Statistics in part | A hook with the decoded request and answer, without credentials and without the values unless asked for |
| W6 | **Sequences of commands** with conditions, to test a device | TF6010 | Any Go program | Any shell, with JSON and exit codes | A format, if someone needs more than a script |
| W7 | **Traffic inside the router of TwinCAT**, between programs of one computer | TF6010 | No | No | How a router hands it out: nothing public was found. A capture on the network does not have it |
| W8 | **Keys in hardware** for Secure ADS: TPM, PKCS#11 | adstool, with providers of OpenSSL | Yes: `secure.Client` takes a `tls.Certificate`, whose key can be any `crypto.Signer`. Not tested with hardware | Files only | A way for adsctl to use one without cgo or OpenSSL |

A restore writes to a machine, so W1 and W2 share these rules: nothing is written before the whole file was checked against the device, the user agrees to a list of what changes, a write is never repeated by itself, and the result says for each variable or file whether it was written, refused, not tried, or unknown.

## 7. Evidence that is thin

| # | What | Test to add | Release |
|---|---|---|---|
| T5 | Unions, bits, properties and `VARIANT` | Done against the server here, with the clients of .NET and ads-client: the fixture `shapes` of ads-interop. No other server can declare them, and none has subranges | v0.19.0, with G35 |
| T7 | Several samples in a frame, and the maximum delay | Clients of .NET, AdsLib and pyads against the server here | v0.16.0 |
| T8 | A client with many requests and subscriptions, and after it is gone | Clients of .NET, AdsLib and ads-client | v0.16.0 |
| T9 | Texts in UTF-8 | .NET and ads-client in both directions | v0.16.0 |
| T10 | Requests to the log, the registry, the tasks and the router | Done: replay of the recordings against client and server, byte for byte | v0.20.0 |
| T11 | Independent servers: none has a sum with a failed item, 0xF084 to 0xF086, files, unions, properties or a `VARIANT` | No open project was found that has them. Recordings and strict comparison of requests stay the evidence | – |

Four more projects are worth an adapter in ads-interop, because their code is independent: Beckhoff's pair for MQTT, aioads, tcads-rs with the most functions of an open client, and kevinherron/beckhoff-secure-ads.
