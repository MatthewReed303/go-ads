# Roadmap

Planned, not promised. The version numbers show the order.

| Release | Content |
|---|---|
| v0.1.0 | AMS/TCP, the ADS commands, client and server, notifications, reading and writing symbols |
| v0.2.0 | Sum commands, discovery and routes |
| v0.3.0 | Complex data types: type descriptions, structures, arrays and enumerations |
| v0.4.0 | Sum commands by symbol handle, types from `.tmc` files |
| v0.5.0 | Symbols opened with the handle first |
| v0.6.0 | Online changes noticed through the counters of TwinCAT 3 |
| v0.7.0 | A symbol and its types opened together, tied to one revision of the program; typed access only that way |
| v0.8.0 | Remote method calls ([ADR 0006](adr/0006-remote-method-calls.md)), experimental |
| v0.9.0 | Correct values and an orderly end: subscriptions removed when a client closes, the encoding of strings, subranges, inherited types, and program changes that can be missed today |
| v0.10.0 | More sum commands and notifications, times and attributes |
| v0.11.0 | Several devices behind one address, and a session that reconnects ([ADR 0008](adr/0008-router-and-reconnection.md)) |
| v0.12.0 | Hardening: a stricter check that a connection works, and statistics of a session over all connections |
| v0.13.0 | File access and the system service ([ADR 0009](adr/0009-files-and-system-service.md)), files experimental |
| v0.14.0 | [Traffic recorded from devices](../testdata/captures/README.md) in the tests, and `INT` of TwinCAT 2 |
| v0.15.0 | An experimental TLS transport for Secure ADS ([ADR 0010](adr/0010-secure-ads-transport.md)) |
| v0.16.0 | Texts of projects where every `STRING` is UTF-8, the state of a device by notification, and more tests with other implementations |
| v0.17.0 | The API as it will stay: a review of all of it, and runs of hours |
| v1.0.0 | That API as stable, without what is experimental, and the evidence of [automated tests](#evidence) for it |

[GAP-ANALYSIS.md](GAP-ANALYSIS.md) has the content of each release in detail, and why in this order.

## Evidence

No release waits for a test with a TwinCAT device. The project has none, and does not plan on one. What a release needs can be repeated by anyone, in CI on amd64 and arm64:

- interoperability with implementations written by others: Beckhoff's .NET server and AdsLib, and the open clients and servers of [ads-interop](https://github.com/otfabric/ads-interop)
- [traffic](../testdata/captures/README.md) and tables that others recorded from TwinCAT 2 and TwinCAT 3 devices, replayed against the client and the server. A recording shows what a device once did, and is no test with one
- tests in virtual time, which give the same result every time
- injected faults: cut and silent connections, refused, late and malformed answers, changes of the program

go-ads against go-ads proves little on its own, because both sides can share a mistake.

**TwinCAT devices stay an unverified environment**, and every document and release note that touches on them says so. What only a device can confirm is not claimed: method calls, transactions and Secure ADS stay experimental, also in v1.0.0, and outside its promise of a stable API. Reports of tests with a device are welcome, with the exact version and a capture or a log. [DEVICE-VALIDATION.md](DEVICE-VALIDATION.md) has the steps, and [GAP-ANALYSIS.md](GAP-ANALYSIS.md#6-only-a-twincat-device-can-tell) the questions.

Experimental does not mean less tested. Secure ADS gets the full set of tests that needs no device: verification of certificates, authentication of both sides, interoperability, and failures that must send nothing in plain ADS. What stays open is whether a TwinCAT router takes it.

## Apart from the releases

**Transactions** that the PLC program applies ([ADR 0007](adr/0007-plc-side-transactions.md)) are a milestone of their own and hold up no release. The contract stays experimental with version 0. Until experiments with a TwinCAT device are done, the client is internal: a release has its source and neither exposes nor supports it ([TRANSACTIONS.md](TRANSACTIONS.md)). After them the contract is frozen, the client becomes public, and code for the PLC is published.

ADS over MQTT comes after v1.0.0, in a module of its own.

Out of scope: EtherCAT, TwinCAT engineering, and changes to licences or boot projects.
