# Roadmap

**go-ads has what it set out to have, and its feature set is frozen since v0.31.0** ([ADR 0023](adr/0023-api-freeze.md)). v1.0.0 is that API with a promise. From now on it is kept correct, secure and current. What is new comes from people who need it.

[GAP-ANALYSIS.md](GAP-ANALYSIS.md) has the content of each gap (G, T), and [OPPORTUNITIES.md](OPPORTUNITIES.md) the ideas behind the numbers with O.

## Now

| | |
|---|---|
| Security fixes | Always, and first. [SECURITY.md](../SECURITY.md) says how to report a problem |
| Corrections | Whatever contradicts a device, the documentation of Beckhoff or an independent implementation is a defect |
| Dependencies | Go, the libraries of the nested modules, and the pinned references of ads-interop, which are checked every day |
| Contributions | Issues and pull requests get an answer. [Recordings and reports](../CONTRIBUTING.md#recordings-and-reports) from devices are the most valuable |

## Backlog

Ideas, and no plans. None has a date or an order, and none is begun before somebody needs it: [how to ask for one](../CONTRIBUTING.md#features).

| | What | What is there today |
|---|---|---|
| O8 | Guides for those who come from pyads, AdsLib and Beckhoff's .NET packages, and more examples from real systems | [Three guides](guides/test-without-a-plc.md), and the [examples](../examples/README.md) |
| O11 | A plugin for Telegraf or Redpanda Connect, and a gateway to MQTT and OPC UA | The library, and JSON lines of `adsctl watch` |
| O7 | A recording replayed as a server | `capture` reads recordings. A simulated device comes from a `.tmc` file |
| O5 | Groups of values: names with a rate each, from which sums and subscriptions are planned | `ReadMany`, `ReadAll`, subscriptions for each name |
| O14 | go-otfp recognises ADS devices with go-ads | |
| W6 | Sequences of commands with conditions | A Go program or a shell script |
| | tcads-rs and kevinherron/beckhoff-secure-ads as references in ads-interop | Eight other implementations |

Two things wait for evidence and not for demand: what [the gap analysis](GAP-ANALYSIS.md#3-what-the-evidence-does-not-allow) lists as unknown in the protocol, and W7, the traffic inside a router. A recording or a description would open them.

**Not planned:** benchmarks against other implementations (O13), a module for OpenTelemetry or another metrics system, and the items under [Out of scope](#out-of-scope).

## Every release

A release is ready when all of this holds.

1. `make check` and the interoperability suite pass on amd64 and arm64, without a skipped test.
2. Every changed line that can run is covered, and the thresholds are not lowered.
3. Each new wire format has its source in [STANDARDS.md](STANDARDS.md), a decoder with a fuzz target and limits, and a client and a server side.
4. Each new feature was tested with an independent implementation in every direction that one offers. Where none has it, the documentation says so.
5. The matrix of ads-interop is up to date, and "Lacks" in its [comparison](https://github.com/otfabric/ads-interop/blob/main/docs/FUNCTIONALITY.md#against-all-references-together) is not longer than before.
6. No refusal turned into a guess, no repetition that the caller did not ask for.

adsctl gets a release when something in the library matters to its users. The nested modules get one when something in them changed.

## Released

What each release since the third edition of the gap analysis delivered. [RELEASE.md](../RELEASE.md) has the notes, also of the releases before v0.16.0, and [upgrading.md](upgrading.md) what to change in your code. The evidence for each feature is in [FEATURE-STATUS.md](FEATURE-STATUS.md). None of it was tested with a TwinCAT device.

| Release | Date | Status | What it delivered |
|---|---|---|---|
| v0.16.0 | 2026-12-27 | Released | Texts and states: `STRING` in UTF-8 and names in the code page of the device (G25), the state of a device by notification (G26), a text for each return code (G41), tests T7 and T8. T9 followed with ads-interop v0.9.0 |
| v0.17.0, v0.17.1 | 2026-12-27 | Released | Values as Go types (G43, O1), many names in one call, members, ranges and decoded subscriptions (G44), search by pattern (G39), handle with size and type (G32). [ADR 0011](adr/0011-values-as-go-types.md) |
| v0.18.0 | 2026-12-27 | Released | Routes and connections: a program on a local router (G17, G27), a login with Secure ADS (G13), restarts noticed (G28, O6), connect by address (G31, O3), host details (G30). [ADR 0012](adr/0012-routes-and-connections.md). No independent server accepts a login, so the client side of G13 has own tests only |
| v0.19.0, v0.19.1 | 2026-12-27 | Released | Symbols, types, calls, sums and notifications: G7, G22, G33 to G38, G40, G54, T5. What section 3 of the gap analysis names stays open |
| v0.20.0 | 2026-12-28 | Released | Services of the system, client and server: G45 to G51, G15, T10. [ADR 0013](adr/0013-services-of-the-system.md) |
| v0.21.0 | 2026-12-28 | Released | What the server lacked (G53): symbols from a `.tmc` file or the table of another device, routes over ADS, subscriptions to addresses of the application. `Device.SumWriteAll` |
| v0.22.0, v0.22.1 | 2026-12-28 | Released | Snapshots of persistent variables (W1, O15): package `snapshot`. [ADR 0014](adr/0014-snapshots.md) |
| v0.23.0 | 2026-12-28 | Released | The union: a router that forwards to other machines ([ADR 0015](adr/0015-forwarding.md), O12), pointers, references and a `VARIANT` in a structure, and `server.WithPeer` for the module `adsmqtt` v0.1.0 (G14, O10, [ADR 0016](adr/0016-ads-over-mqtt.md)). The audit of the union has no record: see [section 8](GAP-ANALYSIS.md#8-the-audit-of-the-union) of the gap analysis |
| v0.24.0 | 2026-12-28 | Released | Archives of the boot project (W2, O16): package `bootproject`, [ADR 0017](adr/0017-boot-project-archives.md). The task context of a symbol, `Server.ServeSystemState`, routes over MQTT switched, and aioads in the interoperability tests |
| v0.25.0 | 2026-12-28 | Released | Axes of the NC (G24, [ADR 0018](adr/0018-nc-axes.md)), `Server.ServeJSON`, and frames as short as a connection needs, for the module `adsserial` v0.1.0 (G16) |
| v0.26.0 | 2026-12-28 | Released | A recording explained (W4, O17, P1): package `capture`, [ADR 0019](adr/0019-analysis-of-captures.md) |
| v0.27.0 | 2026-12-28 | Released | The traffic of a running client (W5, O18, P1): `capture.Recorder` and `client.WithRecorder`, [ADR 0020](adr/0020-live-tracing.md) |
| v0.30.0 | 2026-12-30 | Released | A device from a project and Go code for it (O2, O4 in part, P2): packages `twin` and `tmcgen`, faults on demand, three guides. [ADR 0021](adr/0021-digital-twins-and-generated-code.md) |
| v0.31.0 | 2026-12-30 | Released | The counters for any metrics system (O9, P4): package `metrics`, with examples for Prometheus and OpenTelemetry. [ADR 0022](adr/0022-metrics.md) |
| v1.0.0 | 2026-12-30 | Released | The API as it stays, and no new function. [ADR 0023](adr/0023-api-freeze.md) |

With v0.23.0 to v0.25.0 go-ads has the union of the references as far as public evidence allows. The [generated comparison](https://github.com/otfabric/ads-interop/blob/main/docs/FUNCTIONALITY.md#against-all-references-together) of ads-interop has the current numbers. **No gap that can be implemented is open.** Those that wait for protocol evidence, and those left out on purpose, remain in the gap inventory of the [gap analysis](GAP-ANALYSIS.md). They are no unfinished work, and no condition for a release.

Between them, v0.28.0 and v0.29.0 were the hardening round: documentation, static analysis, a security review, end-to-end tests, limits and a soak test. What it built runs in CI and at night.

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
