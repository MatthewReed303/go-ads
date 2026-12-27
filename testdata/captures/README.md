# Recorded ADS traffic

Traffic of Beckhoff devices and TwinCAT installations that others recorded and published, and what the tests do with it. **This is recorded traffic, replayed. It is no test against a live device, and no claim of conformance**: a recording shows what one version of one device did with the requests that it got, and nothing about any other request.

[manifest.json](manifest.json) has for each file its source with the pinned revision, the SHA-256 of the original and of the file here, the licence, the device, the date, and what was changed. [SHA256SUMS](SHA256SUMS) has the checksums of all files, also of the results of the other decoders. The tests check them, and that no two recordings in any list have the same content.

## Sources and terms

| Directory | Source | Terms |
|---|---|---|
| `iti/` | [ITI/ICS-Security-Tools](https://github.com/ITI/ICS-Security-Tools/tree/bcb93ee1cdf395a457cc08f639cf29aab5975f01/pcaps/beckoff), all ten files | [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/), the licence of that repository |
| `plc4x/` | [Apache PLC4X](https://github.com/apache/plc4x) | [Apache License 2.0](https://www.apache.org/licenses/LICENSE-2.0) |
| `dsian/` | [dsian.TwinCAT.Ads.Server.Mock](https://github.com/densogiaichned/dsian.TwinCAT.Ads.Server.Mock/tree/49e6089e35a1846dc3bd66cb6d5d0ce6d223484c) | MIT |

[THIRD_PARTY_NOTICES.md](../../THIRD_PARTY_NOTICES.md) has the notices.

The files are not the originals. Of those of ITI and PLC4X, only the packets of TCP port 48898 and UDP port 48899 are here, and passwords, names of client computers and hardware addresses of clients were replaced by others of the same length, in whole messages and in every packet that has a part of one. The tool looks for each replaced value in all files that it made, except for those of less than four bytes. That is for what it knows to replace in these recordings, and no proof that any other recording has nothing personal in it. The checksums of IP and TCP were computed again. Nothing in an AMS message was changed otherwise, except in the requests for routes that have the password and the name. Those of `dsian/` were converted from the format of Microsoft Network Monitor.

## Evidence

A: the device names itself in the traffic. B: a controller, as its author says or as the hardware address of Beckhoff (00:01:05) shows. C: TwinCAT, and whether it ran on a controller or a PC is not known. Only A and B support a statement about a device.

| File | Original | Class | Recorded | Packets | AMS messages | Datagrams | Has |
|---|---|:-:|---|--:|--:|--:|---|
| `iti/unknown_cx1020_route-by-address.pcap` | `addroute.pcapng` | A | 2016-05-30 | 12 | 3 | 4 | Discovery, a request for a route with an IP address, and ReadState before and after it: the device answers only once the route is there |
| `iti/unknown_cx1020_route-by-name.pcap` | `addroute1.pcapng` | A | 2016-05-30 | 16 | 5 | 4 | Two requests for a route with a computer name, ReadState, and an answer without its request |
| `iti/unknown_cx1020_route-then-online.pcap` | `addrouteuse444444444.pcapng` | A | 2016-05-30 | 174 | 110 | 6 | Discovery, a route, then the engineering tool going online: notifications, registry, target description, device information, state |
| `iti/unknown_cx1020_route-from-another-address.pcap` | `beckoffaddroute.pcapng` | A | 2016-05-30 | 206 | 130 | 6 | Connections that end without an answer because the route has another address, then a route and the engineering tool going online |
| `iti/unknown_cx1020_online-10-minutes.pcap` | `beckoffiplink.pcapng` | A | 2016-05-25 | 7285 | 4179 | 2 | The engineering tool online for ten minutes: ReadState and reads at the same time, connections of the router, registry, target description |
| `iti/unknown_cx1020_online-36-seconds.pcap` | `beckoffiplinktc.pcapng` | A | 2016-05-27 | 128 | 87 | 2 | The engineering tool online |
| `iti/unknown_cx1020_discovery-state.pcap` | `beckoffiplinktc2.pcapng` | A | 2016-05-27 | 8 | 2 | 2 | Discovery and ReadState |
| `iti/unknown_cx1020_online-1-minute.pcap` | `beckoffiplinktc3.pcapng` | A | 2016-05-27 | 294 | 182 | 2 | The engineering tool online, and the connections of the router |
| `iti/unknown_cx1020_online-28-seconds.pcap` | `beckofflink.pcapng` | A | 2016-05-25 | 127 | 88 | 2 | The engineering tool online |
| `iti/unknown_cx1020_state-other-client-address.pcap` | `invokeid12.pcapng` | A | 2016-05-30 | 5 | 2 | 2 | Discovery and ReadState from a client with an IP address that is not that of its NetID |
| `plc4x/plc4x_twincat3_read-wstring.pcap` | `manual-test-capture.pcapng` | B | 2020-11-18 | 204 | 204 | 0 | A handle for the name of a WSTRING, and 101 reads with that handle |
| `plc4x/plc4x_twincat3_iec-types.pcap` | `manual-test-capture.pcapng` | B | 2020-11-18 | 292 | 292 | 0 | Handles for 23 variables of all elementary types of IEC 61131-3, a read of each, and 100 sum reads (0xF080) of all in changing order |
| `dsian/unknown_twincat3_device-info.pcap` | `ReadDeviceInfo.cap` | C | 2021-01-06 | 2 | 2 | 0 | ReadDeviceInfo of the system service |
| `dsian/unknown_twincat3_system-version.pcap` | `ReadRequestPort10k.cap` | C | 2021-01-08 | 2 | 2 | 0 | The version resource of the system service (group 700, offset 3), which names version 3.1.4024.11 |
| `dsian/unknown_twincat3_write-control.pcap` | `ReadStateWriteControl.cap` | C | 2021-01-06 | 161 | 161 | 0 | WriteControl to the states 6 and 15 of the ports 200 and 300, with ReadState of the system service around it |
| `dsian/unknown_twincat3_symbols.pcap` | `ReadSymbolsPort851.cap` | C | 2021-01-06 | 46 | 46 | 0 | Upload of the symbols and types of a PLC, symbols by name (0xF004), handles, subscriptions with a sample, and the group 0x850000E, which is not published |

Together 8,962 packets, 5,495 AMS messages and 32 discovery datagrams. The originals of ITI have 9,334 packets.

## Not in the repository

[extended.json](extended.json) lists recordings whose terms are not stated, most of them attachments of issues, whose terms are not those of the repository, and one with the name of a computer in it. `make captures-extended` downloads them into a directory outside the repository, checks their SHA-256, and runs the same tests with them. It fails when one is missing. For the fields, tshark gets each message in a packet of its own there; for the messages it gets the files as they are. The Nightly workflow runs it with Wireshark 5.0.1, which it builds from the source with a checksum; `make test` does not need them.

| File there | Class | Device | Packets | AMS messages | Has |
|---|:-:|---|--:|--:|---|
| `plc4x-1433/plc4x_cx8190_sum-write.pcapng` | B | Beckhoff CX8190, TwinCAT 3.1.4024.11, as the author of the issue says | 151 | 60 | Symbols and types, subscriptions with samples, and sum writes that the PLC refuses with 0x705 |
| `plc4x-1433/plc4x_twincat3_sum-write.pcapng` | B | Controller with a network card of Beckhoff, TwinCAT 3.1, PLC runtime 3.1.1926 | 73 | 20 | The same with another PLC program |
| `plc4x-1156/plc4x_cx8190_write.pcapng` | B | Beckhoff CX8190, as the author of the issue says | 200 | 44 | Symbols and types, subscriptions, reads and writes by address |
| `plc4x-1509/plc4x_twincat3_structures.pcapng` | B | Controller with a network card of Beckhoff, PLC runtime 3.1.1204 | 3746 | 20 | A type table of 52 KB, and a write without data. TCP segments that were sent again |
| `plc4x-311/unknown_cx9000_short-upload-info.pcapng` | B | Beckhoff CX9000-0001, TwinCAT 2.11.2286, as the author of the issue says | 2 | 2 | A read of 0xF00F with a length of 1, refused with 0x705 |
| `plc4x-66/unknown_twincat_read-address.cap` | C | TwinCAT on a PC | 2 | 2 | A read by address |
| `plc4x-66/unknown_twincat_handle.cap` | C | TwinCAT on a PC | 2 | 2 | A handle by name |
| `beckhoff-ads-50/adslib_twincat2_malformed-notification.pcap` | C | TwinCAT 2, PLC runtime at port 811. The model is not known | 18 | 6 | Notifications with four bytes too many in front, and more behind them |
| `beckhoff-ads-97/adslib_unknown_echoed-request.pcapng` | C | A device with a wrong route. The model is not known | 2 | 2 | The request of the client comes back as it was |
| `beckhoff-ads-97/adslib_twincat3_handle.pcapng` | B | Controller with a network card of Beckhoff, PLC runtime at port 851 | 6 | 6 | A handle by name, a read with it, and its release |
| `beckhoff-ads-136/adslib_cx-bsd_handle-denied.pcapng` | B | Beckhoff CX with TwinCAT/BSD, as the author of the issue says | 26 | 2 | 0x723 as the answer to a ReadWrite |
| `beckhoff-ads-136/adslib_cx-bsd_state-denied.pcapng` | B | Beckhoff CX with TwinCAT/BSD, as the author of the issue says | 59 | 2 | 0x723 as the answer to a ReadState: eight bytes, as for a Read |
| `beckhoff-ads-136/adslib_cx-bsd_state-denied-2.pcapng` | B | Beckhoff CX with TwinCAT/BSD, as the author of the issue says | 72 | 2 | The same, with the PLC running |
| `beckhoff-ads-190/adslib_pc_subscribe.pcapng` | C | TwinCAT on a PC, over the loopback interface | 9 | 1 | A subscription without an answer |
| `beckhoff-ads-190/adslib_pc_subscribe-no-route.pcapng` | C | TwinCAT on a PC, over the loopback interface | 7 | 1 | The same without a route |
| `dsian/unknown_twincat3_demo.cap` | C | TwinCAT 3.1.4024, recorded by the ADS Monitor of TwinCAT inside of a PC. Whether the devices are hardware is not known | 710 | 710 | Traffic of the engineering tool with the ports 10, 11, 30, 100, 200, 301, 302, 851 and 10000. Not in the repository since it has the name of a computer |
| `plc4x-1626/plc4x_twincat3_large-tables.pcapng` | C | TwinCAT 3.1.4020, as the author of the issue says | 467 | 12 | Device information, a value by name, the version of the symbol table, and large symbol and type tables |
| `home-assistant-38150/adslib_twincat3_subscribe.pcapng` | C | TwinCAT 3 by its AMS port 851; hardware not known | 29 | 16 | Subscriptions with several samples in a frame, one of them for a subscription of an earlier connection; a write and a release of a handle |
| `home-assistant-38150/adslib_twincat3_subscribe-failing.pcapng` | C | The same | 21 | 9 | A sample between a request and its answer, after which the client stopped |
| `tf6000-72/twincat-router_beckhoff-dotnet_unanswered.pcapng` | C | TwinCAT 3.1.4024.32 on a PC with a server of Beckhoff.TwinCAT.Ads 6.1.260: software on both ends | 56 | 28 | Requests from the local router to a program that is registered with it, which stops to answer |

Together 5,658 packets and 947 AMS messages.

### ADS over EtherCAT

[aoe.json](aoe.json) lists two recordings of an EtherCAT network, apart from those of TCP. They have the same terms, and `make captures-extended` has them too. go-ads has no such transport: the tests take the AMS messages out of the mailboxes, and check the codecs and what the client sends with them. A frame passes the recorder twice, on its way to the devices and back, and a message that a device took counts once.

| File there | Class | Device | Packets | AMS messages | Has |
|---|:-:|---|--:|--:|---|
| `soem-572/twincat_el6224_aoe-init.pcapng` | B | Beckhoff EL6224, an IO-Link terminal, with TwinCAT as the master, as the author of the issue says | 4125 | 4 | ADS over EtherCAT: a Write of the NetID that the terminal gets, with its answer |
| `soem-572/soem_el6224_aoe-init.pcapng` | B | The same terminal, with SOEM as the master | 6866 | 2 | The same Write, which no device takes: the frame comes back with the working counter 0, so it is there twice |

## What the tests do

- `internal/capture` reads the files with a parser of its own, which does not use the codecs under test: pcap, pcapng and Network Monitor files, TCP streams with segments that were cut, repeated or out of order, and the frames of the ADS Monitor. Every length is checked, and `FuzzRead` gives it damaged files.
- `TestCorpus` decodes every AMS message with the codecs and encodes it again, see [below](#encoded-again). It compares every field with what tshark 5.0.1 and ads-async 0.3.1 make of it. Their results are next to each file (`.tshark.jsonl.gz`, `.ads-async.jsonl.gz`), so the tests need neither.
- `TestValues` compares the values of 23 types with those that the PLC program has in the source of PLC4X. `TestTables` reads the symbol and type tables of the PLCs, which are descriptions and no values.
- `TestCaptureClient` gives the recorded answers to the client, whole and in pieces of 7 bytes. The client has to send the recorded requests, once each, and return the recorded values, errors and samples. An answer belongs to a request by the connection, both AMS addresses, the command and the whole invoke ID, and a sample to a subscription by the address of the device and the handle. `TestCaptureReplay` has made up messages where taking any less finds the wrong one. `TestCaptureCut` ends the connection inside of an answer.
- `TestCaptureServer`, `TestCapturePLC` and `TestCaptureTwinCAT3` send the recorded requests to the server and compare its answers.
- `discovery` does both with the datagrams.
- The messages are seeds of the fuzz tests of the codecs and the server.
- `captures raw`, every night, lets Wireshark 5.0.1 read all 38 files as they are, and wants the same messages in the same frames with the same headers. That is what shows that no message is missing: the results for `TestCorpus` in the extended set are made from messages that the reader here took out of TCP. Two exceptions are in the lists with their reason: Wireshark refuses three files of the Network Monitor, and gets their packets from the reader here, and it counts two messages of an EtherCAT recording twice.

Each test counts what it did, and fails when a number differs. So a file or a message that is left out does not go unnoticed. Everything runs in memory: nothing is sent to a network, and **recorded requests must never be sent to an installation**, as some of them stop a PLC.

### What each kind of test shows

| Test | Shows | Does not show |
|---|---|---|
| Decoding a recorded message | go-ads reads what was sent | That it gives the data the right meaning, except where values are known |
| Encoding it again | The encoder writes the same format | |
| The client with recorded answers | The client sends a request like the recorded one, and takes the answer | What the device does with any other request |
| The server with recorded requests | The server reads the requests, and frames and dispatches its answers like the device | That it means the same as the device: most of the answers were given to it for the test |
| Stateful operations with an [implementation written by others](../../INTEROPERABILITY.md) | Interoperability of the behaviour | That a TwinCAT device does the same |

The client is replayed with its functions for single requests, such as `ReadWrite`. A recorded sum command goes through as the bytes of a `ReadWrite`. That does not show that `SumRead` makes the same request, or reads its answer right.

### Encoded again

| Messages | In the repository | Not in the repository | EtherCAT |
|---|--:|--:|--:|
| The same bytes | 5,487 | 902 | 6 |
| The same, but for the reserved bytes of a request for a notification or those behind the name of a device, where go-ads writes zeros | 8 | 0 | 0 |
| Decoded, and not encoded: a refused ReadState with the length of a Read, a form that go-ads does not send | 0 | 2 | 0 |
| Refused: 2 notifications with four bytes too many, 41 ReadWrite requests that are longer than they say | 0 | 43 | 0 |

| Entries of symbol and type tables | In the repository | Not in the repository |
|---|--:|--:|
| The same bytes | 19 | 419 |
| The same, but for zeros up to a multiple of 8 at the end | 72 | 2,725 |
| Other bytes, listed one by one with the fields and the reason in [differences.tsv](differences.tsv) | 2 | 239 |
| Not encoded, since they have a copy mask, listed there too | 0 | 2 |

All 2,630 symbol entries are read, counting a table each time that a PLC sent it. For 2,614 the declared size is that of the type. The other 16 are pointers to types that the PLC does not list, so there is nothing to compare. No value of these symbols was converted, except those of `TestValues`.

What is different on purpose, and counted:

| Difference | Why |
|---|---|
| Invoke IDs, handles of symbols and notifications | Each side chooses its own. The tests check that they are used as a pair |
| A cycle time of 0, which some tools send | The client sends 100 ms, its default |
| The reserved bytes of a request for a notification | A client of Beckhoff leaves what was in its memory there. go-ads sends zeros and ignores them |
| Bytes behind the zero of a device name, and behind the text of a STRING or WSTRING | Left from what was there before. go-ads sends zeros |
| Symbol and type entries filled with zeros up to a multiple of 8 bytes, by TwinCAT 3 | A reader goes by the length of the entry. go-ads does not add them |
| Number of a member in its type entry | Some devices have it, others 0. go-ads writes it |
| Types with a copy mask are not encoded again | A `DataType` does not keep the mask. The test wants it at its place in the entry, with the bytes that follow from the members |
| Attributes behind the last one that an entry counts, such as `TcImplements` | They are outside of what the count announces. go-ads ignores them |
| Values in the entries of properties, and the GUID of methods and their parameters | A `DataType` does not keep them |

## What was not taken

- `beckhoff_ads.pcapng` of nDPI has the messages of ITI's `beckoffiplinktc.pcapng`.
- The three recordings of the 4SICS laboratory have no ADS.
- The attachments of the PLC4X issues 845, 1646, 1780 and PLC4X-278 have no ADS.
- The datagrams and frames in the XML test files of PLC4X: go-ads decodes all 11 datagrams and encodes them to the same bytes. They have credentials, the recordings of ITI have the same services, and the eight frames have no device.
- [adscodec/testdata/types](../../adscodec/testdata/types/README.md) has tables of a TwinCAT 2.11 and a TwinCAT 3.1.4026 that PLC4X recorded as bytes and not as packets.
- Searched without a result, December 2026: the test files of Beckhoff's AdsLib, pyads, ads-rs, ads-client and ads-async, those of Wireshark, Zeek, Suricata and Scapy, and Zenodo and DataCite. IEEE DataPort, Kaggle, Mendeley Data and CloudShark could not be searched.

## Make them again

`make captures-verify` runs the tests above, without a network. `make captures-generate` downloads the originals, checks them, and makes the files, the results of the other decoders and the manifest. When something that is here would change, it writes nothing and lists it, since the reason can be an error of the reader: `go run ./internal/cmd/captures accept <directory>` takes the changes, after they were looked at. It needs tshark 5.0.1, no other version, and Docker for ads-async, whose image is pinned. `internal/cmd/captures/wireshark.sh` builds that tshark on Linux. Everything runs on a decoded copy: Docker gets no network.
