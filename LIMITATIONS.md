# Limitations

## Not implemented

- The attributes of methods: a return value of the type `STRING` that is not ASCII is an error when the method has any. Of the other attributes, only `TcEncoding` has an effect.
- Method calls with pointers, references, interfaces, `VAR_IN_OUT`, `TcRpcLengthIs`, or an array as a parameter or return value. A structure with an array in it works. The same holds for a type that the table does not describe down to its elementary types, or that has a flag that is not known to be harmless, such as a copy mask. Such a method is refused when it is opened. No callable method of a TwinCAT device was seen yet, so this may refuse more than it has to.
- Method calls in a sum command.
- Bit fields of more than one bit: no source for their layout was found. A value with one is refused.
- `SumSubscribe` and `SumUnsubscribe` send one command and nothing else: a device without it answers with an error, as TwinCAT 2 is reported to do, and the subscriptions are not made one by one instead. No TwinCAT was asked.
- Notifications "in context" in the server: it refuses these modes. `Device.Subscribe` sends them, and no device was tested.
- Parts of a symbol that are bits, by name, in the server.
- Removing a route over UDP, and route requests with an encrypted password ([docs/STANDARDS.md](docs/STANDARDS.md#discovery-and-routes)). Over ADS, `client.Device.RemoveRoute` removes a route.
- In `server.Router`: forwarding to devices on other machines, and the services of a router on AMS port 1.
- In `connect.Dial`: a login with Secure ADS. It adds a route over UDP only, with the password in clear. For Secure ADS, call `client.RegisterSecure` first.
- Files: a position in a file, text mode, directories (making and removing them), copy, status and hash. There is no convenience function for the time of the device, the registry or starting a program, on purpose: see [ADR 0009](docs/adr/0009-files-and-system-service.md).
- ADS over MQTT. See [docs/ROADMAP.md](docs/ROADMAP.md).
- Of [Secure ADS](#secure-ads): pre-shared keys.

## Behaviour to know about

- An AMS router keeps one connection for each IP address. A client on a machine that already runs an AMS router, such as TwinCAT, can break that router's connection to the device.
- **A program on a local router is experimental** (`client.WithRegistration`, `Server.Register`, `Router.ServeLocal`). Beckhoff names the frames and does not describe them. What is in them was measured at the router of its .NET packages, and other implementations agree. No TwinCAT router was tried.
- That router keeps a port for a while after its program ended without giving it back: longer than 25 s in our test. Prefer port 0 to a fixed one.
- **Two clients with one AMS address cannot use a program at `Router.ServeLocal` at the same time.** The second gets 0x708, busy, until the router has noticed that the first is gone, which can take a quarter of an hour when its connection broke without a word: that is up to TCP and the operating system. The router keeps an address for its connection until that one ends, so a connection that uses more and more addresses is refused new ones (0x70A) when it has a quarter of `Limits.Clients` at one program. A router of another vendor has rules of its own: a server that is registered there cannot tell two connections with one address apart. `client.Dial` takes the IP address of the machine with `.1.1` and port 33000, so two processes on one machine need `WithLocalAddr`. A device that was added to the router tells them apart.
- **A program at our router learns that a client is gone when that one had a subscription.** Handles alone stay until the limits or `ReleaseClient`.
- **A server at a router of another vendor does not learn when a client crashed.** It notices one that gave its port back with the next notification to it. The rest stays until the limits or `ReleaseClient`: `Clients` of the server shows it. The server never releases a client because it is silent.
- `Server.Register` does not register again when the router stops.
- `Session.WatchRestarts` sees a restart at its next look, 2 s later by default. Until then only the device can refuse an old handle, and it may not. A device that does not count its starts cannot be watched. The two counters come from the source of AdsLib and ads-client; no restart of a device was tested.
- `WithPruning` deletes the notifications of every other program with the same AMS address. With several clients at one device, give each an address of its own, or do not use it.
- Only a connection that ends, or silence, tells that a route is missing. `connect.Dial` can therefore try to add a route that exists already, when you gave it one.
- A `client.Session` repeats no request, not even a read. After `ErrOutcomeUnknown` the application decides.
- When a subscription of a `client.Session` to a structure, an array or an enumeration comes back, the session reads the definition of the type and of every type in it, with one request for each, or the whole table when the device has no single types. That takes up to 16 requests more for the revision. The subscription ends with `ErrStaleTypes` when anything in them differs, and also when the device does not describe one of them, such as an enumeration for which it gives only the data type ID. A change right between that and the subscription can go unnoticed.
- When a device ended a subscription and the connection stayed, a `client.Session` does not release the old symbol handle: its number may belong to another one by then. If the device did keep it, it has one handle more until the connection ends.
- A `client.Session` gives up a connection without any valid answer to a request, on time or late, when the request timeout has passed since the first request was sent. A frame counts when its invoke ID, command and source match a request and it is an error, or has the size that Beckhoff specifies for the answer to that command. For requests that were given up before the first answer, it remembers as many as `Limits.Requests`. One that has answered before, and then breaks without a word, is noticed by the operating system only, which can take minutes. Until then requests time out and no sample comes. Use a cyclic subscription where that has to be noticed sooner.
- After a loss, a `client.Session` can receive samples of its old subscriptions: a device may keep them. They are dropped and counted as `unmatched`.
- `Session.Subscribe` notices a stopped PLC from the notification without data that Beckhoff describes. Whether a device sends it in each case was not tested. When the client has no memory for that frame, or the network loses the connection with it, only the loss of the connection is noticed.
- The symbol table has to fit one frame: `client.Limits.FrameData`, 16 MiB by default.
- `client.Write` and `Variable.Write` write the whole symbol. If you read a structure, change a member and write it back, you also write back the other members, which the PLC may have changed in between. To change some members, write those: `client.WriteMany` takes `Main.motor.speed` and `Main.motor.on` together.
- They refuse what they could damage: pointers, `PVOID` and references, unions, function blocks and other types with methods, types without a description, and structures with bytes that no member explains. Write their members one by one. A flag of the type or of the symbol counts too. For a member it looks at the structure around it as well. `client.Write` with a `Device` reads no type table for an elementary type, so it does not notice when only the structure says that a member is an address. Whether a TwinCAT device does that was not tested.
- A type table is that of the PLC program when it was read. After an online change or a download, read it again. `Types.Check` tells when.
- **An online change can still go unnoticed.** The check is best effort, not a guarantee: only the PLC program itself could make a check and a write one step. Right before `Variable.Write`, `client.Write`, `WriteMany` and `WriteAll` write, they compare the `Revision` of the device with that of the type table: the symbol version, and the counter of online changes and the compile time that TwinCAT 3 keeps ([docs/STANDARDS.md](docs/STANDARDS.md#data-types)). They then can still write a structure with its old layout, and so change other members than you meant, unless the device refuses the handle:
  - when the change comes after the check read the counter, and before the write. The check is a series of requests and not a snapshot: after the counter, it releases the handle and reads the symbol version once more, and then the write goes out;
  - when the device does not have the counter, such as TwinCAT 2: `Variable.Revision().HasOnlineChanges` is false then, and nothing else says so. The symbol and its types can then be from different programs too.
- `Types.Encode` refuses a number outside the bounds of a subrange. The bounds are in the name of the type only, such as `INT (1..5)`; when they are not numbers, a write is refused. A value that the device has outside the bounds is read as it is. Writes of bytes are not checked.
- Each `Variable.Read` and `Variable.Write` sends up to eight requests more, to check the revision, and up to three times that when goroutines see a change at the same time. `ReadAll` and `WriteAll` do that once for all their variables. For faster reads use `Variable.Raw`, convert the bytes with `Variable.Decode`, and call `Variable.Check` now and then: a value from between two checks can be from another program. The same holds for the samples of `Variable.Subscribe`.
- `ReadMany`, `WriteMany`, `OpenMany`, `ReadAll` and `WriteAll` need a device with sum commands. One without them gives its error, and the client does not send single requests instead. Beckhoff does not promise that the values of one sum command are from the same cycle, and more variables than `Limits.SumItems` are read with several commands. A write has to fit one.
- `Types.Find` finds no bits, and nothing behind a pointer or a reference. It looks at no more than `Limits.TypeValues` parts of one symbol. A pattern has to have brackets where elements of an array are meant: `Main.motors[*].on`.
- A symbol or type table that does not fit one frame cannot be read in parts: the offset for that is known from one implementation, which did not test it with every TwinCAT. `Device.Symbol` and `Device.Type` read single entries.
- `Device.OpenHandle` gets the size and the type of a symbol with its handle. Its type is not checked against a type table, and no TwinCAT device was tried.
- `Handle`, the sum commands and access by index group do not check the revision. They write the bytes they are given: what was a `DINT` can be a `REAL` by then, unless the device refuses the handle.
- Typed access needs a device that gives its symbol version, and that permits access to it. It fails with a device that answers 0x701, 0x702 or 0x704 to that, also for an elementary type. The servers of the ads crate (0x702) and of ads-async (0x704) do. Use `Handle` with `adscodec.EncodeValue` and `adscodec.DecodeValue` there, without protection against a change of the program.
- A change that a `Handle` or a sum command runs into (0x711) does not make a `Types` stale. One that is found with a `Types`, with `Device.Revision` or when a table is read does, for every table of that device that the client read before.
- **Method calls are experimental.** Beckhoff does not publish how inputs and results are laid out. The layout here is what two independent implementations agree on; no TwinCAT device was tried.
- **A method call is no transaction.** Beckhoff documents that a method runs after the PLC program, in the computing time left in the cycle. That does not make it atomic, does not keep other tasks from the same variables, and a long one can exceed the cycle time.
- An online change between the check before a call and the call can go unnoticed, as for a write. The device can then run the method with wrong inputs and answer with a success: Beckhoff's .NET server was seen to do that. On a device without a counter of online changes, `OpenMethod` therefore needs `AllowUndetectedOnlineChange`.
- A method call is never repeated. After `ErrOutcomeUnknown` nothing tells whether it ran, unless the program has a way to ask. A method that starts something should take an identifier from the caller.
- **Files are experimental.** The numbers and modes are published by Beckhoff, and most of the bytes are not: they come from the source of AdsLib and ads-rs. No TwinCAT device was tried.
- `Files.WriteFile` is no atomic replacement, and does not show that the content survives a loss of power. The device could use a temporary name that another program made at the same time: no request is known that creates a file only when there is none. The name has 128 random bits.
- A temporary file stays when it is not certain whose it is, or when it can be the only copy of the content. `FileReport.Temporary` has its path. Nothing cleans up later.
- `Files.AppendFile` has no safe form: it changes the file, and reads all of it to check the end. The check covers the length and what was added, and not what was in the file before. So a change by something else at the same time makes it fail only if it touches one of these.
- Paths are printable ASCII, 255 bytes at most. A listing also shows names that cannot be sent back. One directory at a time.
- `Files.ReadFile` gives no snapshot of a file. It compares size and time before and after, and does not notice a change that leaves both as they were.
- An operation on a file belongs to one connection. After a loss the device may keep the file open, and no published page says for how long.
- `server.Files` renames without `Overwrite` through a hard link, so that it cannot replace anything. On a file system without hard links it refuses. Its limits do not count what other programs add. A file with more than one name (hard links) can only be read. On Windows this was compiled and not run. It answers with an error when a write is not complete, where TwinCAT is documented to report a success.
- **There are no transactions.** A set of values that the PLC program applies as a whole or not at all is being developed in `internal/transaction`, which programs outside this module cannot import. No release is planned for it: see [docs/TRANSACTIONS.md](docs/TRANSACTIONS.md).
- A method that a function block inherits is found only if the device lists it for that type. Whether TwinCAT does was not tested.
- An open method costs up to 17 requests for each call, 16 of them to check the revision, and more when goroutines see a change at the same time.
- The order of members and the bytes between them come from the device, not from alignment rules here.
- A `STRING` is Latin-1, or UTF-8 when the program says that all are, or when its declaration has the attribute `TcEncoding` with that value. Text that is not ASCII is neither written nor read when it is not clear which it is: the attributes cannot be read, name another encoding, or belong only to a type such as `TYPE T_Text : STRING`. So it is with a `Device` in place of `Types` for a member of a structure, unless the device gives the attribute with the member: use the type table there. `adscodec.DecodeValue` and `Types.Decode` see only a type, and read a `STRING` as Latin-1.
- A `STRING` that should be UTF-8 and is not valid is an error, also when the PLC program cut it in the middle of a character. Read its bytes with a `Handle`.
- **A PLC project can make every `STRING` UTF-8**, with the setting "UTF8 Encoding for STRING". TwinCAT says so from 3.1.4026 on, in its answer to 0xF00F, and the client reads and writes a `STRING` as that. No device of an older version was seen with the setting; use `client.WithUTF8Strings` for one that does not report it. A device that does not know 0xF00F (0x701 or 0x702) is older than the setting, and its text is taken for Latin-1. **One that refuses the answer (0x704) does not say how it stores a `STRING`**: text that is not ASCII is then neither read nor written, unless its declaration has the attribute or the option is set. Numbers do not depend on it. The client asks when the first `STRING` is opened, and again when it sees that the program changed.
- Names, comments and attributes are read and written in the code page that the device reports: Windows-1252, or UTF-8 (65001). A device that does not know 0xF00F has them in Latin-1. **With any other code page, such as 1250, and with a device that refuses to tell, only ASCII is certain**: another byte is read as U+FFFD, and a name with other characters is not sent. A type or a name of an enumeration that has U+FFFD cannot be used for a conversion. No device with another code page than 1252 was seen. A name or an entry with other characters than ASCII costs one more request: once for each state of the program for typed access, and each time before the revision of the program is known. A table with a name or a comment that should be UTF-8 and is not valid is refused as a whole.
- `Device.SubscribeState` was not tested with another implementation or with a device. Beckhoff documents the notification for a PLC.
- A function block or a structure that extends another type has the members of both, whether the device lists them all or only its own. Which of the two TwinCAT does was not tested. When the table does not describe the type that is extended, the value is refused. When it has an entry for it without members, as for an empty function block, a read leaves out the bytes of that type and a write is refused.
- The server sends the first sample of a subscription 20 ms after it wrote the answer, or one cycle if that is shorter. AdsLib drops a sample that comes before it has stored the handle, and ADS has no message that says when a client is ready. So the pause makes a lost first sample unlikely, but a client or network that stalls for longer can still lose it. With notifications on change, such a client sees the value when it changes next; one that must not miss it reads the symbol after it subscribed.
- A TwinCAT 2 was recorded that sends samples with four bytes too many in front. They are dropped and counted as malformed, as nothing tells where the sample starts.
- The server refuses a subscription whose sample does not fit one frame: `server.Limits.FrameData` less 28 bytes.
- `SumRead` does not say how many bytes the device had for an item. A recorded controller with TwinCAT 3 puts what was in its buffer behind a value that is shorter, and reports a success. A value shorter than asked for is filled up, so ask for the size of the symbol, or use `SumReadEx` or `SumReadEx2`. No independent server has 0xF084.
- `SumReadAll` sends several commands for a long list, so its values are not all from one moment. There is no such function for writes: a part of them could succeed.
- A date or a time has no time zone on the wire: a `time.Time` here is in UTC and shows the clock of the device. What is no such value is given as its number, a `uint64`: an `LTIME` of more than 292 years, a time of day of 24 hours or more, a `DATE` that is not at midnight, and an `LDATE` or `LDT` with the highest bit set. Beckhoff has two ranges for these, 1677 to 2262 and 1970 to 2554, so such a number can be a date before 1970 or after 2262; a write of such a date is refused.
- A sum write is not atomic: an item that fails does not undo the others.
- `SumWrite` with the index groups and offsets of symbols can write to other symbols after an online change. `SumWriteHandles` uses handles, which the device can refuse then. Neither protects a structure whose layout changed.
- `SumOpen`, `SumReadHandles`, `SumWriteHandles` and `SumClose` do not fall back to single requests on a device without sum commands.
- `Handle.Close` waits for the operations that use the handle.
- The server looks at values once in each cycle, so a value that changes twice within a cycle gives one sample.
- The server collects samples for the maximum delay that a client asks for, and sends them in one frame. It sends them sooner when the frame has 4 KiB, when the batches of a connection take 1 MiB, or when memory is short. A larger sample goes alone, and at once.
- A device can send all samples of a maximum delay at once. `SubscribeRequest.QueueSamples` has to hold them, or samples are lost.
- Devices were seen to answer a wrong password over UDP with a message that is not valid. `discovery.AddRoute` then returns `ErrOutcomeUnknown` with `ErrInvalidAnswer`, and only the text of the error speaks of the password. ads-async understands only that form, so it reports a timeout when `discovery.Responder` refuses it.
- `discovery` ignores an answer that does not repeat the invoke ID of the request. Some devices are reported to send another one.
- `discovery` uses IPv4 only, and texts in ASCII only.
- `discovery.Responder` does not add routes to a `server.Server`, whose routes are fixed when it is made.
- A device may confirm that it removed a route and keep it: list the routes to be sure.
- `ams.ParseHeader` does not check the data length against the input or a limit; the caller must.

- `tmc` does not know what a device runs. Two builds of a project can have the same names with other layouts.
- `tmc` gives symbols without an index group and offset, and leaves out methods, properties, initial values, and attributes other than `TcEncoding`.
- `tmc` reads UTF-8 and ISO-8859-1. It refuses files of more than 64 MiB, with more than a million elements for types, members, symbols and the like, with a name of more than 4096 bytes, or whose types and symbols take more than 128 MiB, where every use of a type counts with its name. The largest file seen has 350 KB, and the longest type name 87 bytes.
- `tmc` refuses a file that declares a type with the name of an elementary type, or one that starts with `ARRAY`, `POINTER TO` or `REFERENCE TO`, and one with a document type declaration.

## Secure ADS

`client.WithTLS` and `server.WithTLS` are experimental. They were tested with Beckhoff's .NET router and AdsLib, and **not with a TwinCAT router**. They are not ready for production before that.

- **A TwinCAT 3.1.4026 router with its default settings refuses the connection.** It has TLS 1.2 then, with two DHE-CBC cipher suites that Go does not have, and this module adds none. Set the router to TLS 1.3, in `StaticRoutes.xml`:

```xml
<RemoteConnections><Server><Tls><Version>tlsv1.3</Version></Tls></Server></RemoteConnections>
```

  Then set `TLS13Only` too. According to [Beckhoff](https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads.TcpRouter/8.0.123), the router has one of the two versions and not both, and refuses Secure ADS over 127.0.0.1.
- What follows the TLS handshake is not specified. It was read from the source of AdsLib, and Beckhoff's .NET router understands it.
- A NetID is no name in a certificate. The client learns which router it talks to, by its certificate, and not whether a device behind it has the NetID that it claims: `Client.Secure` tells both.
- **A login was not tested with an independent server**, because none is known that accepts one: the router of the .NET packages does not, and AdsLib is a client only. `client.RegisterSecure` was tested with the server here.
- Certificates are not checked for revocation. Take a fingerprint or a CA out of the settings, and make a new client or server: neither reads them again, nor does it end a connection when a certificate expires.
- Discovery and `discovery.AddRoute` use UDP, which has no TLS.

## Verification

- `tmc` was tested with files of public projects, three of them in this repository. No type table of a device was at hand for the same build, so whether a device gives every type the same name and layout was not tested.

- No test ran against a TwinCAT runtime or a Beckhoff device, and [none is planned](docs/ROADMAP.md#evidence). So `client.Session` was not tested with a PLC that stops, starts or gets a download. What happens to handles and types in an online change was not tested either, nor whether a device lets every client read the counter of online changes.
- [Recorded traffic](testdata/captures/README.md) of a CX1020 and of other TwinCAT installations is replayed against the client and the server. It covers what somebody asked these devices once: device information, states, reads, handles, sum reads, subscriptions, tables, discovery and routes. [docs/FEATURE-STATUS.md](docs/FEATURE-STATUS.md#recorded-devices) lists it, and what is in no recording.
- Types were tested with those of the ads-interop fixtures, and with tables that another project recorded from TwinCAT 2.11 and 3.1.4026. Unions, bit members and subranges were not read from another implementation.
- Of the route table over ADS, `Device.Routes` was tested with Beckhoff's package SystemServer. `AddRoute` and `RemoveRoute` were tested only against handlers written here. The layout comes from two open-source implementations.
- Adding a route over UDP was tested against a server that checks the user but keeps no route. That shows that the messages are right, not that a TwinCAT device installs the route.
- Search was tested on loopback, not with a broadcast on a network.
- Files were tested with AdsLib and ads-rs as clients of the server here, and with a server of ads-interop that keeps files. That one was written by the same author from the same sources, so it says little about TwinCAT. No test shows what a TwinCAT device does when a disk is full, when a file is in use, or when a connection ends in the middle.
- WriteControl was tested with servers that only store the state, and that ignore the data.
- PLC4X looks up elementary types in the type table too. Without entries for them it reads and writes such symbols only as bytes.
- The unit of the times of a notification is 100 ns, as in AdsLib and the .NET packages. Another page of Beckhoff says 1 ms, no TwinCAT device was asked, and no recording answers it: see [docs/STANDARDS.md](docs/STANDARDS.md#observed).
- No independent server gives an error for a single item of a sum read. The client is tested with answers of TwinCAT 2.11 and 3.1.4026 that another project recorded.
- `SumOpen` as a whole was tested only against the server of this module. No reference server has both sum commands and entries of symbols: against ads-rs, handles, the write by handle and its errors were tested one by one.
- Method calls were tested with Beckhoff's .NET packages in both directions, and with ads-client against the server here. What a device answers to a wrong input length, or to a call after an online change, is not known.
- Certification: none.
