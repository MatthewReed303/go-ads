# Interoperability

`make interop` tests this module against the reference implementations of [ads-interop](https://github.com/otfabric/ads-interop).

**Evidence:** the Interop workflow runs on linux/amd64 and linux/arm64 for every pull request that changes code, and every night. It uses the images of ads-interop v0.13.0, pinned by digest in [interop/interop_test.go](interop/interop_test.go).

| Implementation | Version |
|---|---|
| Beckhoff.TwinCAT.Ads (.NET packages) | 8.0.123 |
| Beckhoff/ADS (AdsLib) | commit 86429369, 125 after v113.0.33 |
| ads (Rust) | 0.4.4 |
| ads-client (Node.js) | 2.2.0 |
| ads-async (Python) | 0.3.1 |
| Apache PLC4X (Java) | 1.0.0 |
| pyads (Python) | 3.6.0. Its client is a wrapper of AdsLib and no evidence of its own; its server is |
| aioads (Python) | 0.1.0, as a client. Over MQTT too, see [below](#ads-over-mqtt) |

No TwinCAT runtime and no Beckhoff device was tested.

Apart from these runs, the client and the server are tested with [traffic that others recorded](testdata/captures/README.md) from a CX1020 with TwinCAT 2.11, controllers with TwinCAT 3 and other TwinCAT installations. That is evidence for the format of the messages, and not for how a live device behaves with go-ads: [docs/FEATURE-STATUS.md](docs/FEATURE-STATUS.md#recorded-devices) keeps the two apart.

## Our client against the .NET server

| Operation | Result |
|---|---|
| Device information, state | Works |
| Symbol table; handles; reads by handle and by address | Works for 15 symbols: BOOL, BYTE, integers, REAL, LREAL, STRING, WSTRING |
| Type table | Works: 16 types |
| A structure, an array, an enumeration and an alias | Read; the first three also written and read back |
| Parts by name: `Main.struct1.count`, `Main.array1[1]` | Works |
| Writes by name and by address | Works |
| Every elementary type at both limits, WSTRING, nested structures, an array with two dimensions, one with a negative index | Read, written and read back |
| Structures, an array of structures, an array with two dimensions and one with a negative index as Go types | Read, written and read back. What the server has is compared through the map. A struct with a member that is too small is refused by name, and nothing is sent |
| WriteControl | Works: the state changes. The server ignores the data |
| Cyclic notifications | 100 and 200 ms: samples come about 10 ms later than the cycle, measured once; no test has the number |
| Unknown symbol | `CodeSymbolNotFound` |
| Notifications | Works with `client.WithCompatibility(client.DotNetNotificationLength)`. Without it they are dropped and counted, and the connection stays open |
| `client.Session` after a lost connection | The subscription comes back after one gap. The server goes on sending the samples of the old subscriptions; they are dropped. Now and then it answers nothing on the new connection: the session then makes another one |
| Method calls, with `client.AllowUndetectedOnlineChange` because this server has no counter | Works: mixed sizes, outputs between inputs, strings, a structure in and out, arrays in, out and returned, a `VAR_IN_OUT`, no parameters. A refused call is an unknown outcome with the code 1 |

## Our client's transactions

The package `internal/transaction`, which is [not supported for use](docs/TRANSACTIONS.md), against a program in C# of [ads-interop](https://github.com/otfabric/ads-interop/blob/main/docs/TRANSACTIONS.md), behind the .NET server. It is a second implementation of the rules in [ADR 0007](docs/adr/0007-plc-side-transactions.md), written from that record without code of this module. It has the same maintainer. The contract is experimental and not from Beckhoff, and **this is no evidence that it works with TwinCAT**.

| What | Result |
|---|---|
| Applied; submitted again from a stored receipt; rejected without a partial assignment | Works. The SHA-256 that the server computed of the values that arrived is that of the receipt |
| The answer to `Submit` is lost | The outcome is unknown, and `Status` on another connection settles it |
| Cancelled before the submission, and while pending | Works |
| Online change before the submission, and while pending | Not sent, and rejected. The change is a counter that goes up: no type changes |
| Restarts with and without records, a new generation, no free records | Works, and stays unknown where the record is lost |
| Contradictory answers, and contracts that do not fit | Refused: an unknown outcome, or an error of `Open` |
| The model in `internal/transaction/model`, given the same random requests and events | The same answers, and each kind of answer occurs |

## Our client's sum commands

| Command | Server | Result |
|---|---|---|
| Sum read (0xF080) | ads-async | Works for the symbols of the fixture, WSTRING excepted. When an item fails, this server answers the whole command with an error |
| Sum read (0xF080), sum write (0xF081) | pyads | Works by address. It gives no answer when an item does not exist. Its entries of symbols are malformed, and refused |
| Sum write (0xF081) | ads-rs | Works, with an error for the item that fails |
| Sum read-write (0xF082) | ads-rs | Works, with an error for each item that fails |
| Sum write by handle: 0xF005 in 0xF081, with a handle from 0xF082 | ads-rs | Works, with an error for the item with an unknown handle. Its only symbol was used, through `SumReadWrite` and `SumWrite` |
| Release of handles: 0xF006 in 0xF081 | none | ads-rs wants the handle in another place than Beckhoff, see [docs/STANDARDS.md](docs/STANDARDS.md#sum-commands) |
| Sum read | Beckhoff .NET | It has no sum commands: `CodeServiceNotSupported`. With `WithSingleRequests`, several variables are read and written there |

The server of ads-rs is the device that the tests of that crate run against.

## Files

Experimental. The files are on AMS port 10000. The test looks at the directory of our server itself, and not only at the answers.

| Client | Server | Result |
|---|---|---|
| AdsLib, ads (Rust) | here | Work: read a file of 3 MB, write 5000 bytes with every value, write something shorter, append, list a directory, delete; a missing file gives 0x70C |
| AdsLib | here | Renames, with and without replacing. Without, the file that exists stays as it is |
| Beckhoff .NET | here | Reads the state of the system service |
| ads-async | here | It cannot send the name of a file, whatever the server is |
| here | ads (Rust) | Reads its one file. An upload is refused before anything is sent that can change a file, because this server has no listing |
| here | Beckhoff .NET with files | Works: upload with SHA-256, replacing, append, rename, list, delete, the boot directory. AdsLib reads the content after each step |
| here | Beckhoff .NET | Target description and list of routes, both answered by Beckhoff's package SystemServer itself |

**The files of that .NET server are not Beckhoff's.** Its package passes the requests on, and the adapter of ads-interop keeps the files in memory and gives the state. It was written from the same sources as this module, by the same author. So it shows that our client does its steps in the right order and that AdsLib understands the same bytes, and not how TwinCAT behaves. See [its documentation](https://github.com/otfabric/ads-interop/blob/v0.13.0/docs/FILES.md).

## Services of the system

Experimental. The registry, licences, the real-time system, the logger, EtherCAT and the rest that TwinCAT has besides the PLC. The client is `adstool`, the command-line program of AdsLib, which ads-interop builds from Beckhoff's source without a change, and ads-async for the logger. The tests compare all that `adstool` prints, and look at what the server's application was asked for: an answer without an error is not enough.

| Client | What it did at the server here | How the effect was checked |
|---|---|---|
| adstool | `registry export` of a key with texts, numbers of 32 and 64 bits, bytes and a list, and a key below it | The whole text |
| adstool | `registry import` of a file with new keys, and of one that deletes them | Package `client` reads the keys and values back |
| adstool | `license` with `onlineinfo`, `platformid`, `systemid` and `volumeno` | The whole text |
| adstool | `rtime read-latency`, `reset-latency` and `set-shared-cores` | The whole text, and the calls of the application |
| adstool | `pciscan`, with and without a match | The whole text |
| adstool | `ecat list-masters`, which counts the slaves with a raw command, and `list-slaves` | The whole text |
| adstool | `dc-diag` with `print`, `activate`, `clear` and `deactivate` | The whole text, and the calls of the application |
| adstool | `startprocess`, with and without a directory, arguments and `--hidden` | The call of the application |
| aioads | Disables and enables a route over MQTT, for good and until the restart, and asks for one that does not exist | The call of the application, and its refusal |
| ads-async | Subscribes to the logger | The time, port, sender and text of three messages, none lost or twice |

A server that was not told to have these services refuses all of it. `adstool` does the same over Secure ADS with a shared CA; ads-async and aioads have no Secure ADS.

What this does not show:

- **The client of this module.** No server but the one here has these services, so `client.Registry`, `client.Log` and the others are tested with our own server and with recorded answers.
- **What TwinCAT answers.** For most of these requests the source of AdsLib is where the layout is known from. That its program understands the server shows that the source was read correctly.
- **What none of the reference clients asks for**: [docs/FEATURE-STATUS.md](docs/FEATURE-STATUS.md) lists it as tested only.

`adstool` prints a REG_DWORD with its bytes the other way round, compared with what its own import sends for the same number.

## Secure ADS

Experimental. `TestInteropSecure` runs the tests above over TLS, as far as the other side has it.

| Client | Server | Trust | What runs |
|---|---|---|---|
| here | Beckhoff .NET router | shared CA | All tests of the client with that server: information, symbols, types, values, notifications, requests at the same time, a session that reconnects, method calls, transactions, and files |
| Beckhoff .NET | here | shared CA, fingerprint | With a CA all tests of the server with that client, and with fingerprints the main ones |
| AdsLib | here | shared CA, fingerprint | The same |
| here | Test target of AdsLib | fingerprint | TLS 1.2 and 1.3, the state, and each reason to refuse |

- Refused, as they should be: a certificate of another CA, one that expired, another fingerprint, another name, a NetID that is not that of the certificate, and a connection without TLS.
- **The .NET router is not a TwinCAT router**, and takes incoming connections with a CA only.
- **The test target of AdsLib is no device.** Beckhoff wrote it for the unit tests of that library. It takes any certificate, so it shows that the messages agree and not who would be let in.
- No server that others wrote has sum commands and Secure ADS, so our client was not tested with both at once.

### Login with a user and a password

AdsLib and Beckhoff's .NET router log in at the server here. The right password adds a peer with the certificate of the client, which then gets in without a login. A client without a login, and one with a wrong password, get nothing before that.

**The other direction was not tested**: no server that others wrote is known to accept a login. The router of the .NET packages takes incoming connections with a CA only.

## Programs at a local router

A program and a router are in containers that share a network, as on one computer. Each program reads the state, writes a value, reads it and gets two notifications.

| Router | Programs |
|---|---|
| Beckhoff .NET | `client.WithRegistration`, and `Server.Register`, over TCP and a Unix socket. The .NET client, ads (Rust) and ads-client over TCP, and the .NET client over the socket, use the server that registered. AdsLib reaches it from another machine |
| `Router.ServeLocal` here | The clients of .NET, ads (Rust) and ads-client over TCP, .NET over the socket, a .NET server that registers, and `client.WithRegistration` |

- ads (Rust) gets no notifications from the .NET server, with or without a router: it drops them for their length, see [docs/STANDARDS.md](docs/STANDARDS.md#observed).
- This is the router of a .NET package and not the one of TwinCAT.
- Not tested with another implementation: a restart of TwinCAT, deleting notifications of an earlier connection, and package `connect`, whose parts are.

## Through a router that forwards

A router of `server` is between a client and a server that others wrote, or between a client that others wrote and `server`. The tests are those without a router.

| Client | Server behind the router | Over |
|---|---|---|
| here | .NET: information, symbols, types, values, subscriptions, files, a session that reconnects | plain ADS, and Secure ADS on both sides |
| here | ads (Rust), ads-async and pyads: sum commands. ads (Rust): files | plain ADS |
| .NET, AdsLib | here: all values and operations of the adapter, files with AdsLib | plain ADS, and Secure ADS on both sides |
| ads (Rust), ads-client, ads-async, PLC4X, pyads, aioads | here: all values and operations of the adapter, files with ads (Rust) | plain ADS |

- The router is always ours. This shows that both sides accept what it makes, and **not that TwinCAT forwards in the same way**.
- The router of Beckhoff's .NET packages does not forward: with a route to each side, it answers 0x6 and does not connect to the device.
- The .NET client and ads (Rust) ask for several subscriptions with handles that do not exist, and expect one return code for each. ads-client asks for a handle with room for the type of the symbol, which is then behind the handle.
- Search and route requests over UDP are not forwarded, so these tests leave them out.

## ADS over MQTT

Experimental, in the module [adsmqtt](adsmqtt/README.md). `make mqtt-interop` runs the broker Mosquitto 2.1.4, Beckhoff's .NET packages 7.0.172, which are the last ones with AdsOverMqtt, and aioads 0.1.0. CI runs it on linux/amd64 and linux/arm64 for every pull request that changes code, with the images of ads-interop v0.13.0, pinned by digest.

| | Result |
|---|---|
| Our client, .NET server | Works: information, state, types, all symbols of the fixture `baseline`, writes, a subscription on change with its first sample |
| .NET client, our server | Works: the same, read and written by handle, a list of the symbols, cyclic subscriptions |
| aioads, our server, at the same time as .NET | Works: the same without the information about the device, and sum reads. aioads reads a name of 20 bytes, and there are 16 |
| A client whose NetID the server does not let in | Gets no answer |
| A device that hangs during a write | "Outcome unknown" after the timeout. The write is done once, when the device goes on |
| A device that is killed during a write and starts again | "Outcome unknown", and an old handle sends nothing. The session subscribes again, and the write is not repeated |
| The broker starts again | Client and server connect again, with nothing sent twice. The .NET server does not come back by itself |
| TLS, a login for each program, and the rights that the README has | Works between our client and server. A wrong authority, password or right gets no answer. A program that may write to a device can claim the NetID of another client: the device does what it asks, and it does not see the answer |

The .NET packages answer on `ams` and leave no document at the broker. aioads listens on `ams/res` only and wants the document. So these two do not work with each other. go-ads works with both, because it reads both topics and answers on `ams/res`.

Not tested: a TwinCAT router, another broker, and the references with TLS.

## Discovery and routes over UDP

These tests show that the messages agree, not that a TwinCAT device installs a route: the server of ads-rs builds its answers with the message type of that crate, checks the user and keeps no route.

| Our side | Other side | Identify | Add a route | Wrong password |
|---|---|---|---|---|
| `discovery.Identify`, `AddRoute` | server of ads-rs | Works | Works | `CodeInvalidAccess` |
| `discovery.Responder` | AdsLib | Works: the NetID, which is all it reads | Works | Refused with 0x704 |
| | ads (Rust) | Works | Works | Refused with 0x704 |
| | ads-async | Works | Works | It does not understand the answer and reports a timeout, see [LIMITATIONS.md](LIMITATIONS.md) |

Of the route table over ADS, the list was read from Beckhoff's package SystemServer. Adding and removing were not tested against another implementation.

## Unions, bits, properties and VARIANT

The fixture `shapes` of ads-interop, in our server. No server of the other implementations can declare these, so this is the only direction.

| Value | Beckhoff .NET | ads-client |
|---|---|---|
| A union | Read as a whole and by member, written by member | The same |
| A structure with bits | Read. A bit is written by its name | It does not decode a structure with a bit. A bit alone is read and written |
| `VARIANT` | Reads DINT, BOOL, STRING, an array of INT and an empty one. Writes a string and an empty one | Not supported by it |
| A property | Read and written by name | Refused: it asks for the index group and offset of the entry, and a property has none |
| An oversampling array | The element `[T4]` stands for all samples | Not supported by it |

## A server from a project file

The types and symbols of a [project that TwinCAT built](tmc/testdata/README.md), added to our server from its `.tmc` file. Beckhoff .NET and ads-client list every symbol with the name, type and size of the file. They write and read a DINT, an LREAL, a text and an element of an array, and read two structures.

This shows that others understand what the server makes of the file, not that a PLC with this program answers the same.

## Snapshots at a server that is not ours

`snapshot.Take` saves all variables of Beckhoff's .NET server, twice, and the file is read again. Four variables are changed, a number, a text, an array and an `LREAL`, and `Restore` writes these four and no other. Each is `written` and `verified`. This server has no sum commands, so it runs with `client.WithSingleRequests`. It does not tell about online changes, so the test gives the consent for that.

## Other clients against our server

| Client | Works | Does not work |
|---|---|---|
| Beckhoff .NET | Information, state, symbol table, reads, writes, value conversion, notifications | Notifications need `server.WithCompatibility(server.DotNetAddNotification)` |
| AdsLib | What the adapter offers: information, state, symbol table, reads, writes, notifications | |
| ads (Rust) | What the adapter offers | |
| ads-client | What the adapter offers | |
| ads-async | Information, symbol table, reads, writes, notifications | Types of 64 bits, see below |
| PLC4X | Information, WriteControl, the symbol table, cyclic notifications and those on change, reads and writes of bytes, by name too, and of elementary types, strings, dates, times of day, arrays and structures by type: PLC4X looks elementary types up in the type table, where the server lists them | Enumerations, see below |
| pyads (AdsLib) | What the adapter offers | |
| aioads | What the adapter offers: symbols, types, reads of all values by type, bytes, notifications, sum read and read-write, routes over MQTT | Information about the device: it reads 20 bytes for a name of 16. A device state other than 0 |

Value conversion covers every symbol of the fixture: elementary types, strings, a structure, an array, an enumeration and an alias. ads-client uses the type table of the server for it. The .NET client also asks for the parts of the structure and the array by name.

Every client but aioads also asks two devices behind one `server.Router`, with the same NetID and different ports, and a third port without a device: it gets the information of each, and 0x6. ads-async does not look at the error code in the AMS header, and reports an empty answer as a success there.

### Values at their limits

Each client but aioads, which only reads them, writes 30 values by type: both limits of every elementary type, strings, an enumeration, arrays and structures. The test compares the bytes that the server stored with the expected ones, looks for changes elsewhere, and reads the value back. The exact deviations are in [interop/reference_test.go](interop/reference_test.go); one more or one less fails the test. None of them is a defect of this module.

| Client | Deviates |
|---|---|
| AdsLib | **Writes wrong bytes for SINT and LINT and reports a success**: the text of the number. The adapter does not offer the other types that the library does not know. An array by type: its tool decides by the data type of the symbol alone, which is that of the elements, as on a TwinCAT 3 device, and gives the first element |
| ads-client | **An array with two dimensions: writes 24 bytes for 12, over the next variable**. No LDATE, LTIME_OF_DAY and LDATE_AND_TIME |
| ads-async | Types of 64 bits, WSTRING, nested structures, and STRING outside ASCII. It reads an array with two dimensions as one list, and writes no array with two dimensions or a negative index |
| pyads | Sends a STRING as UTF-8. It reads an array with two dimensions as one list and does not write one. No nested structures |
| PLC4X | Enumerations; the largest LTIME, LDATE and LDT |

As bytes, by name, every client reads and writes all of them.

### Notification times

For a cycle of 100 ms, samples arrive 100 ms apart at Beckhoff .NET, AdsLib, pyads, ads-client and aioads, and 10 ms apart at ads (Rust), ads-async and PLC4X, which send milliseconds where this server and Beckhoff's .NET server read units of 100 ns. See [docs/STANDARDS.md](docs/STANDARDS.md#observed): what TwinCAT does is open.

Sum commands, each with items that succeed and items that fail:

| Client | Sum read | Sum write | Sum read-write |
|---|---|---|---|
| Beckhoff .NET | Works | Works | Works |
| ads-client | Works | Works | Works |
| ads (Rust) | Works, with 0xF083 | Works | Works |
| AdsLib | Not offered by the adapter | the same | the same |

Method calls, with the same methods as above and one that the handler refuses with 0x706:

| Client | Result |
|---|---|
| Beckhoff .NET | Works |
| ads-client | Works |
| AdsLib, ads (Rust) | Not offered by the adapters |

Values that depend on their declaration, with types and symbols of the test server of this module and not of the fixture:

| Value | Beckhoff .NET | ads-client |
|---|---|---|
| A `STRING` with `TcEncoding`, as a symbol, as a member, and in an array that is a member | UTF-8, as here | the same |
| An array of `STRING` that is a symbol | UTF-8, as here | Latin-1 |
| A `STRING` with the attribute only in the entry of its type | Latin-1. Refused here, unless it is ASCII | the same |
| A type that extends another one, whose entry has all members | All members, as here | the same |
| The same, whose entry has only its own members | Only those: the adapter shows the member list of the library, which leaves the base out | All members, as here |
| A `STRING` of a program that is UTF-8 as a whole, read and written | UTF-8, as here | Latin-1: the library shows the flag only |
| A name with `€` in the code page 65001, in the symbol list | UTF-8, as here | the same |
| The same name in a request | UTF-8, as here | Windows-1252: the symbol is not found |

This shows how clients read such entries, and not what a TwinCAT device sends.

Every client also gets the right return code for an unknown symbol, and for a write to a read-only symbol by handle and by address.

What was learned about the implementations is in [docs/STANDARDS.md](docs/STANDARDS.md#observed).
