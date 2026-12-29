# ADR 0013: Services of the system, and which of them can stop a machine

- Status: Accepted (maintainer, 2026-12-27, with four amendments: what decides maturity, state-changing operations, the slaves of EtherCAT, and the server). Replaces point 3 of [ADR 0009](0009-files-and-system-service.md). The `Task.Load` of point 19 is the function `client.LoadOf` in the code
- Date: 2026-12-27

## Context

Beside the PLC, a TwinCAT device answers at other AMS ports: the system service, the real-time system, the router, the licence server, the logger, the I/O server and each EtherCAT master. Fifteen of the features that go-ads lacks against the reference implementations are there. v0.20.0 closes them.

[ADR 0009](0009-files-and-system-service.md) left some of them out on purpose (its point 3): starting a program, the registry, the number of processor cores, and shutting down the computer. It said that they do not belong in a file API. This record replaces that point. They get types of their own, with rules that fit what they can do.

### What the bytes are known from

| Service | AMS port | Source of the layout | Recorded from a device |
|---|---|---|---|
| Registry: keys, values with their type, write, delete | 10000 | AdsLib | No |
| Registry: one value by name | 10000 | The recordings. AdsLib does not send this form | 44 times |
| Version of TwinCAT (160) | 10000 | tcads-rs, one source | No |
| Name and network adapters (701, 702) | 10000 | Numbers by Beckhoff; the answers are recorded | 3 times each |
| Start a program (500) | 10000 | The tool of AdsLib and tcads-rs agree: three lengths, then three texts; [the function block](https://infosys.beckhoff.com/content/1033/tcplclib_tc2_utilities/35042443.html) has the same texts | No |
| Time (400) | 10000 | tcads-rs, one source | No |
| Shut down or restart the computer | 10000 | tcads-rs, one source. [Beckhoff documents](https://infosys.beckhoff.com/content/1033/tcplclib_tc2_utilities/35040907.html) a delay in seconds, which fits | No |
| Shared processor cores (1200) | 10000 | AdsLib and tcads-rs disagree on the command: Write, and ReadWrite. We send what Beckhoff's own code sends | No |
| Hardware diagnosis (MDP) | 10000 | [The information model](https://infosys.beckhoff.com/content/1033/devicemanager/262978315.html); 0xF302 as for CoE | No |
| Settings and latency of the real-time system | 200 | AdsLib | No |
| Load and its limit | 200 | RuneRoven/go-ads. tc-otel reads the load elsewhere | Load, 1151 times |
| Data of a task, exceed counter | That of the task | RuneRoven/go-ads and tc-otel. **They disagree**, see below | 29 times each |
| Status of the router, its ports | 1 | Beckhoff's .NET package has public decoders. We gave them numbered bytes, and read which field each byte is in | No |
| Search for PCI devices | 1 | AdsLib | No |
| Licences, IDs of the system | 30 | AdsLib and ads-rs agree | No |
| Log: live messages | 100 | ads-async and tcads-rs agree, but for the length of the text | The subscription, 12 times, no message |
| Log: write a line | 100 | tcads-rs, one source | No |
| I/O devices | 300 | AdsLib | No |
| EtherCAT master and slaves, CoE, SoE | 0xFFFF, or the address of the slave | [Table by Beckhoff](https://infosys.beckhoff.com/content/1033/tcsystemmanager/1089026187.html) | CoE, in two recordings |
| Statistics of the distributed clocks, raw EtherCAT commands | 0xFFFF | AdsLib | No |

**The data of a task.** tc-otel reads the first four bytes as a counter of 16 bits and a mark. RuneRoven/go-ads reads one counter of 32 bits. In the recording, the counter goes from 49260 to 49473 in 209 ms, with a task of 1 ms, and keeps rising with zero in the upper half. The marks that tc-otel reports, 0x71 and 0xC0, are what the upper half of a long-running counter looks like. We take it as 32 bits.

### What stays open

No layout is known for these, and nothing is sent for them:

- Position in a file, copy, checksum, size by handle, and making or removing a directory. The numbers 124 to 130 and 135 to 139 are published, the data is not. tcads-rs has some of them, with the root of a path where AdsLib has the flags of a rename.
- Status of a file (134). ads-async has a layout of 36 bytes, but with every field shifted by the 4 bytes of a handle that this answer may not have. **The same facts come from the search (133)**, whose layout is established, so a client can have them without 134.
- E-mail, changing the NetID, the driver installation, and `BIOSAPI`.

## Decision

### Shape

1. Each service is a type of its own, bound to its AMS port, as `client.SystemService` is: `Realtime`, `Task`, `RouterService`, `Licenses`, `Log`, `IO`, `EtherCATMaster` and `EtherCATSlave`. The registry, the computer and the hardware diagnosis hang on `SystemService`. A request can so never reach the wrong port by mistake.
2. The wire formats are in `adscodec`, for both directions. The server uses the same ones.
3. All of them begin with a mark in the documentation, and evidence ends that, not a version number. A service keeps it in v1.0.0 and later when nothing but go-ads itself has confirmed it. The mark goes, for each service on its own, when an independent implementation exchanged it with go-ads, or when the answers of a device were recorded and are decoded as they should be. The documentation of each says what its evidence is, in the words of the table above. Amended by the maintainer on 2026-12-29: no part of go-ads has a mark of its own for its maturity from v0.28.0 on. The evidence stays beside each service.
4. An answer is checked before it is used: its length, and every count in it against the bytes that are there. A count never decides how much memory is taken (ADR 0004).
5. Answers may be longer than what is known, because TwinCAT adds fields. Shorter ones are an error. The exceptions are the router status, which has two forms of 32 and 40 bytes, told apart by their length, and every answer that is a list, which has to end with a whole entry.

### Three classes

6. **Reads** follow the rules of every read: never repeated by the library, `client.Session` may be used.
7. **State-changing operations**: a registry value, a line in the log, resetting a counter or the latency, an SDO or SoE value, the state of a slave. Nothing says that they can be undone, or that they are harmless: a counter that was reset is gone, the old value of a registry entry is lost unless the caller read it, and an SDO can configure a drive that moves. The documentation of each says what it changes. They are sent once. When no answer arrives, the error is `ErrOutcomeUnknown`, as for a write to the PLC.
8. **State-changing operations with consent**, because they can stop a machine or take away more than one value: starting a program, setting the clock, shutting down or restarting the computer, the number of shared cores, the state of an EtherCAT master, deleting a registry key, and a raw EtherCAT command that writes. For them also holds:
   - Each needs a value in its arguments that says so, and whose zero is refused: `client.ShutDown{Confirm: true, After: ...}`. Neither a zero value nor a request built from a loop can do it by accident.
   - None is reachable through `client.Session`. A session connects again by itself, and must not be able to carry such a request to the device after a restart.
   - A shut down or a restart is **sent**, not done: the device may answer and wait, or not answer because it is going down. Both are reported as what they are. The library does not wait for the device to return; `Restart` of ADR 0012 is for TwinCAT and not for the computer.
9. Deleting a registry key takes everything below it. The library does not list what that is. It refuses an empty path, and a path with one part only, such as `SOFTWARE`.

### Registry

10. A key is a path below one of three roots. A value has a name, a type and bytes. The types with an established layout have constructors and accessors: `REG_SZ`, `REG_EXPAND_SZ`, `REG_BINARY`, `REG_DWORD`, `REG_QWORD`, `REG_MULTI_SZ` and `REG_NONE`. Others are returned as bytes with their number, and not written.
11. Texts: AdsLib sends and reads them as bytes with one zero. Which code page a device uses is not known. Names and texts outside ASCII are returned as bytes and refused when written, as for files.
12. A list ends with 0x70C. A device that never sends it ends at a limit (ADR 0004), with an error that says so.
13. The recorded form, one value by name, is a function of its own. The answer has no type, so it returns bytes.
14. Import and export of `.reg` files belongs to adsctl, not to the library.

### Log

15. Live messages are a notification of group 1, offset 0xFFFF. An entry has the time, the kind, the port and the name of the sender, and the text. The text ends at its zero byte, or with the sample. Its length is not used, because ads-async saw wrong ones in long messages.
16. The kinds are a set of bits. An unknown bit is kept.
17. **Writing a line has no answer**: it is a notification that the client sends. The function returns when the bytes were given to the connection, and its documentation says that no one knows whether the logger took it. It is not `ErrOutcomeUnknown`, because that is for a request that has an answer.
18. A line can have a `%s`, for which TwinCAT puts in a second text. The library sends the text as an argument and `%s` as the format, always, so a text of the caller is never a format.

### Tasks and load

19. The counters of a task run over. `Task.Load` takes two readings and gives the share of time between them, computed without sign. It needs the cycle time from the caller, since the task does not tell it.
20. The load of the processor and its limit are whole percent.

### Router, licences and I/O

21. The search for PCI devices takes 64 results at most, the limit of the protocol. When a device reports more than it sent, the answer says that it is not complete.
22. IDs of a system and of licences identify a device. The library does not log them, and the documentation asks not to publish them.
23. NetIDs of I/O devices can be relative, `0.0.0.0.x.y`. They are completed with the first four parts of the device's NetID, as AdsLib does, and only there: anywhere else such an address is refused as before.

### EtherCAT

24. States and link status are types with names. The bits for errors are kept apart from the state.
25. The master sends addresses and states in the same order, in answers of their own. The same number of slaves does not mean the same slaves. So the client reads the addresses and the identity of each slave (vendor, product, revision and serial number) before the states and after them, and compares both lists in order. When anything differs, it gets an error and no list, because a state could then belong to another slave. An identity that the master refuses to give is compared as such, and shown as not known. Even so the list is a best-effort observation and not an atomic snapshot: a slave can be exchanged and put back in between, two slaves without a serial number look alike, and the states are from a moment that has passed. The documentation says so.
26. CoE takes index and subindex, with complete access as an option. SoE takes drive, number and element. An abort code of the slave comes as the ADS error that the master makes of it. We do not know more, and say so.
27. A raw EtherCAT command goes to the bus while the machine runs. Only reading commands (APRD, FPRD, BRD, LRD) are in the plain function. Every other needs the class of point 8.

### Hardware diagnosis

28. Modules have no fixed address: a device makes the list when it starts. The client reads the list (0xF020) and finds a module by its type, and never keeps an address across a restart. The library has names for the module types that Beckhoff documents, and reads and writes any element by index. It has no table of all elements.

### Server

29. A server answers a service only when the application enables it, and gives it data for it. Without it, the answer stays as before: the port is not there, or the index group is not supported.
30. The three classes hold there as well. Enabling the reads of a service does not enable its changes: each administrative or state-changing one needs a function of the application, which gets the decoded request, and is refused without it. By default nothing reaches the operating system of the computer that the server runs on: go-ads has no function that starts a program, touches the registry, reads the network adapters or shuts down, and none that an application could switch on by mistake.
31. The registry of a server is a tree in memory with a limit for keys, values and bytes, and read-only unless the application says otherwise.

## Consequences

- AdsLib becomes an independent client for the registry, licences, real-time settings and latency, I/O devices, EtherCAT slaves, clocks, PCI and starting a program. ads-async becomes one for the log. No reference is a server for any of it, so for a client the evidence is what is recorded, and what AdsLib accepts from the server here.
- What has one source only is named as such in [STANDARDS.md](../STANDARDS.md): the version of TwinCAT, writing to the log, and shutting down.
- The rest of the file functions stay open in the gap analysis, with what is missing.

## Alternatives

- **One generic function, "send to port".** `Device.Read` is that already, and stays. It cannot check, name or refuse anything.
- **Leaving out what can stop a machine.** AdsLib and tcads-rs have it, and those who need it would build the bytes by hand, without any of the rules above.
- **A guess for the time service**, from the 16 bytes of `TIMESTRUCT`. A page with numbers and another with a structure do not make a layout.

## Corrections

2026-12-28, after two reviews of the code against the sources. None changes a decision.

- Starting a program has three lengths in front of the texts. The first version of the code left them out.
- tcads-rs has the time of the device, so it is no longer open. Setting it needs consent.
- The limit of the load has one source and not two. tc-otel reads another block.
- The length of a log message is not used, see point 15.
