# Gap analysis, December 2026

What go-ads and adsctl lack, what lacks evidence, and in which order to work on it before v1.0.0. The [decisions](#decisions) of the maintainer are at the end, and [ROADMAP.md](ROADMAP.md) follows them.

**Second edition**, for go-ads v0.15.0 and adsctl v0.12.0. The first was for v0.8.0. The numbers of its items stay, because other documents use them; new ones go on from there.

**Basis:** the [functionality matrix](https://github.com/otfabric/ads-interop/blob/main/docs/FUNCTIONALITY.md) of ads-interop, with 167 features and seven reference implementations, each read in the source of its pinned version. **No TwinCAT runtime was tested**, so nothing here says how a device behaves.

| | Provides, of the features that apply | Behaviour confirmed by another implementation | Only a part of it | Only that a request is answered |
|---|---|---|---|---|
| go-ads client | 111 of 162 (first edition: 91) | 65 (52) | 8 | 4 |
| go-ads server | 99 of 156 (84) | 64 (50) | 6 | 5 |
| adsctl client | 96 of 162 (86) | 46 (40) | 8 | 4 |
| adsctl server | 70 of 156 (63) | 20 (20) | 4 | 2 |

The most that one reference provides is 106 in a client and 70 in a server, both by Beckhoff's .NET packages. All seven together provide 130 and 96. The rest of the confirmed column is not failed: it was not compared with others, most often because no reference has it.

**Size**: S under 200 lines with tests, M under 800, L more. **Priority**: P1 before v1.0.0, P2 useful before v1.0.0, P3 later or on demand.

## Summary

1. **One gap can give wrong text without an error: G25.** A PLC project can make every `STRING` UTF-8, and the device says so. go-ads does not look, and reads and writes such text as Latin-1. It comes first.
2. **Little else is missing that many programs need.** What the references have and go-ads has not is mostly registration with a local router (G17), sums of notifications (G7) and services of the system. The first two wait for a published layout or a device.
3. **Evidence is worth more now than features.** Section 4 has what the references of today can still confirm: batches, unions, bit members, and the server under several requests of a client that others wrote.
4. **The questions for a device are one campaign**: [DEVICE-VALIDATION.md](DEVICE-VALIDATION.md). It holds up no release ([decision 2](#decisions)).
5. **The API has to be read as a whole once before it is frozen** (A1).

## 1. Missing from go-ads

| # | Gap | Who needs it | References | Size | Priority | Milestone |
|---|---|---|---|---|---|---|
| G25 | **The code page and the flags in the answer to 0xF00F are not read.** One flag says that all `STRING` data is UTF-8. It follows the setting "UTF8 Encoding for STRING" of a PLC project and is used from TwinCAT 3.1.4026 on ([Beckhoff.TwinCAT.Ads](https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads/8.0.123), `SymbolUploadFlags`). Without it, `ä` is read as `Ã¤`, and a written `ä` is not valid text in the PLC. The code page is that of names and comments | Everyone with texts that are not ASCII, on current versions of TwinCAT | The .NET client reads both, ads-client uses the code page | M | **P1** | v0.16.0 |
| G26 | A subscription to the ADS state (group 0xF100, offset 0, [documented](https://infosys.beckhoff.com/content/1033/tcadsdll2/12470795403.html)) works in raw form only, and the server refuses it | Programs that have to notice a stopped PLC without asking for it again and again | .NET, ads-client | S | P2 | v0.16.0 |
| G7 | Sum add and delete notification: 0xF085, 0xF086. The descriptions contradict each other | Hundreds of tags subscribed at start. Today each takes a request, several at a time | (ads-rs), .NET client | M | P2 | after D7 |
| G17 | Registration with a local TwinCAT router. Several devices behind one address are done | Software on the TwinCAT PC itself | .NET, ads-rs, ads-client | M | P2 | after D12 |
| G22 | Method calls with arrays and `VAR_IN_OUT` | PLC libraries with buffers | .NET, in part | M | P2 | after D4 |
| G13 | Secure ADS: pre-shared keys, a login. Certificates are done, as experimental | Plants with routes of that kind | AdsLib, .NET | M | P3 | on demand, after D11 |
| G14 | ADS over MQTT | Machines behind NAT, central brokers | None | L | P3 | after v1.0.0 |
| G15, G16, G24 | CoE, SoE, EtherCAT master, NC; process image, JSON; what only the engineering tool asks | Each a few programs | Few or none | S to M each | P3 | on demand. Raw requests carry them today |

**Not proposed**, so that the number of features is no goal in itself: the registry, licences, starting programs, shared cores, router statistics and the event logger, which one reference each has; 0x4090 and 0x4091, which only a header names; a sum write in parts (G19), which can succeed in part; and what others do and go-ads refuses on purpose: guessing an encoding, one error for a whole sum, and a type by its size alone.

### Closed since the first edition

| | |
|---|---|
| v0.9.0 | G1 to G5. What stays open of them needs a device: D2, D6 |
| v0.10.0 | G6, G8 to G10, G19 (reads), G20, G21, G23. The modes "in context" wait for D10, and bit fields of more than one bit for D6 |
| v0.11.0 | G18, and the router of G17 |
| v0.13.0 | G11, G12 for the state and the description of the system. Experimental: D10 |
| v0.15.0 | G13 with certificates. Experimental: D11 |

## 2. The API before v1.0.0

| # | What | Size | Priority |
|---|---|---|---|
| A1 | Read every exported identifier once: names, errors, defaults, what a caller may keep, and what is there twice. After v1.0.0 only additions are possible | M | P1 |
| A2 | Say for each identifier whether it is stable or experimental, in its comment and in [API.md](../API.md): method calls, files and Secure ADS stay outside the promise. Decide whether they stay where they are, as `client.WithTLS` and `MethodHandle` do, or need a package of their own to be left out | S | P1 |
| A3 | Runs of hours: many connections, reconnections and subscriptions, with the memory, goroutines and handles counted at the end | M | P1 |

## 3. In go-ads, missing from adsctl

| # | Gap | Use | Size | Priority |
|---|---|---|---|---|
| C2 | Raw ReadWrite, with `--yes` | Diagnosis of any service, and several steps of the [device campaign](DEVICE-VALIDATION.md) | S | P1 |
| C3 | The type table: `adsctl types` | Tag import, support, the campaign | S | P1 |
| C9 | The code page and flags of G25 in `info`, and texts right in `read`, `write` and `watch` | Everyone with G25 | S | P1 |
| C4 | `.tmc` files in `serve`, and types from one for `read` and `write` | Simulation of a machine without its PLC | S | P2 |
| C5 | Handles taken in one sum in `sum read` | Long tag lists | S | P2 |
| C6 | Methods, a counter of online changes, a route table and files in `serve` | Tests of clients | S each | P3 |
| C7 | Transactions | Recipes | M | wait for D5 |

Closed: C1. `serve` refuses new routes on purpose.

## 4. Implemented, insufficiently tested

These can be closed with the references of today, or with one more fixture.

| # | What | Missing test | Size | Priority |
|---|---|---|---|---|
| T5 | Unions, bit members and subranges | A fixture for the .NET server | M | P1 |
| T7 | Batches and the maximum delay | The clients of .NET, AdsLib and pyads against batches of the server here, and the client here against those of .NET | S | P1 |
| T8 | The server under several requests and several subscriptions of one client, and after that client is gone | The clients of .NET, AdsLib and ads-client do all of that | S | P1 |
| T9 | G25 in both directions | The .NET client reads UTF-8 text from the server here, which sets the flag. Its server cannot set it | S | P1, with G25 |
| T3 | Handles in sums, as one operation of the client | No reference server has all that it needs. Its requests were tested one by one | | stays open |

Closed: T1 for the client, T2 for the client, T4. T6 is a matter of adsctl.

## 5. Cannot be independently verified today

No reference server has it, so a test would only compare this module with itself.

| What | Why |
|---|---|
| 0xF084 in the client | Only clients know it, and the server here |
| 0xF085, 0xF086 | Client and server of ads-rs only, and one author wrote both |
| 0xF080 where one item fails | The servers of ads-async and pyads fail as a whole or do not answer. Covered by answers recorded from TwinCAT 2.11 and 3.1.4026 |
| Files in the client | The server of ads-rs simulates one file and returns the same bytes whatever was written; that of ads-interop is ours. AdsLib and ads-rs confirm the server here |
| Adding and removing a route over ADS | No reference server has it. The list is confirmed by Beckhoff's package SystemServer |
| Counter of online changes | The .NET server has a constant one |
| Secure ADS in the client | One server that others wrote, Beckhoff's .NET router, and with a CA only. The test target of AdsLib has the state and refuses nobody |
| MQTT | No open server |

## 6. Only a TwinCAT device can tell

[Recorded traffic](../testdata/captures/README.md) was searched for answers in December 2026. It settles none of D1 to D13 and narrows some, as the last column says.

**[DEVICE-VALIDATION.md](DEVICE-VALIDATION.md) has the steps that answer them**, on one page for each kind of device. The project has no device, so these stay open and are documented as unverified. They are no condition for a release. Answers from others are welcome. The order is by the damage a wrong assumption can do.

| # | Question | Decides | In recordings |
|---|---|---|---|
| D1 | Unit of the cycle time and the maximum delay: 1 ms or 100 ns. Two pages of Beckhoff disagree, and so do the clients | Whether every subscription is 10,000 times too slow or too fast | Subscriptions with cycles of 0, 100, 1000 and 4000000, none with two samples |
| D2 | Handles, types and the counters across an online change and a download | The safety of typed writes | Nothing |
| D3 | What happens to subscriptions when a connection ends | G1 | A sample came for a handle that the connection had not asked for. So a PLC can keep a subscription of another connection from the same AMS address, and for how long is not known |
| D4 | Layout of method calls | RPC leaves experimental | Nothing |
| D5 | The transaction contract | Version 1 of it | Nothing |
| D6 | Type table: base types, `TcEncoding`, unions, bit fields, packing. Whether `LDATE` and `LDT` are signed | G2, G4, T5 | Tables of TwinCAT 3 programs and one of TwinCAT 2.11 decode as a whole. One has `TcEncoding` with UTF-8 at a member, as read here, two have members of a single bit, and in one type of Beckhoff members share their place, as in a union. None has a base type, or a bit field of more than one bit |
| D7 | Sum commands: a failing item, the limit of 500, 0xF084 to 0xF086 | G6, G7, G19 | A sum write with too little data is refused as a whole. No failing item |
| D8 | Adding and removing routes, and which address is stored | Recommendation for production | A CX1020 accepts a route and answers only after that. No list of routes |
| D9 | WriteControl: states and data that a runtime takes | `adsctl control` | State 6 and 15 for the ports 200 and 300 of TwinCAT 3.1.4024 are accepted, without data |
| D10 | Files ([ADR 0009](adr/0009-files-and-system-service.md)), 0xF011, notifications of 0xF008, in context | G8 to G11 | 0xF008 has a first sample. No files |
| D11 | Secure ADS | G13 | Nothing |
| D12 | How a program registers with a local TwinCAT router. Beckhoff specifies no wire format for it ([ADR 0008](adr/0008-router-and-reconnection.md)) | The rest of G17 | Requests from a router to a registered program, not the registration |
| D13 | Whether a device sets the UTF-8 flag of 0xF00F with the setting of the project, and what an older version with the same setting says | G25: whether the flag is enough, or a caller has to be able to say it | A TwinCAT 3 answer of 64 bytes has the code page 1252 and the flags 3: 64 bits, and elementary types in the table. Others have 24 bytes only |

## 7. Only in OT Fabric

None of the seven references has these. They have no peer to test against, so their evidence is their own tests and, for transactions, a second implementation by the same maintainer.

| What | Value | Risk |
|---|---|---|
| A typed write is refused when the program changed | No value lands in another variable after a download | D2 |
| Outcomes: not sent, refused, unknown; no silent repetition | Safe automation | |
| Transactions applied by the PLC program, with receipts | Recipes as a whole or not at all | D5; experimental, version 0 |
| `--yes` for every change, and a separate consent for a password in clear text | Operators | |
| Types from `.tmc` files in a client | Work without a type table | The size and layout compared with a device: D6 |
| Limits for memory, frames, handles and subscriptions in client and server | Hostile or broken peers | |

## Order of work

| Release | Content |
|---|---|
| go-ads v0.16.0 | **Text and evidence**: G25 with T9, G26, T5, T7, T8 |
| adsctl v0.13.0 | C9, C2, C3. After it, the device campaign needs only one program of its own |
| go-ads v0.17.0 | **The API as it will stay**: A1 and A2, breaking changes included, and A3 |
| go-ads v1.0.0 | v0.17.0, when nothing had to change. Without what is experimental |
| Later | G7, G17, G22 when a device or a specification answers; G14, G15, G16, G24 on demand |

v1.0.0 needs:

1. Nothing open with priority P1 in sections 1, 2 and 4.
2. Every feature that is not experimental confirmed by an implementation that others wrote, or listed in section 5 with the reason.
3. The interoperability suite without a failed or skipped test on amd64 and arm64, for ADS and Secure ADS.
4. The API unchanged since the release before.
5. D1 to D13 answered or documented as unverified. [Decision 2](#decisions) stays: they are no condition. A result of the campaign that contradicts go-ads is a defect, and is repaired first.

**An independent milestone, tied to none of these:** the transaction contract is validated with TwinCAT (D5) when somebody with a device does so, then finalized, then published as an API.

## Decisions

By the maintainer, December 2026.

1. **Releases go on while transactions are held.** Skipping v0.9.0 would not be enough, as v0.10.0 would publish the package too. So `transaction` is an internal package until D5 ([TRANSACTIONS.md](TRANSACTIONS.md)). Nothing outside this repository imported it, its tests keep running, and there is no second module to version.
2. **No release needs a test with a TwinCAT device.** This replaces the decision that v1.0.0 needs one for D1 to D4 and D6 to D9. The project has none, and relies on [automated tests that anyone can repeat](ROADMAP.md#evidence). What was not verified is documented as such.
3. **Secure ADS stays an experimental TLS transport**, also in v1.0.0, until a runtime confirms it (D11).
4. **Correctness comes before features.**
5. **Compatibility is not kept before v1.0.0**, where the API gets better without it.
