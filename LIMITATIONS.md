# Limitations

## Not implemented

- The attributes of methods: a return value of the type `STRING` that is not ASCII is an error when the method has any. Of the other attributes, only `TcEncoding` has an effect.
- Method calls with pointers, references and interfaces, except a pointer to bytes whose length an input in front of it gives (`TcRpcLengthIs`): that is a `[]byte` as an input or an output. The same holds for a type that the table does not describe down to its elementary types, or that has a flag that is not known to be harmless, such as a copy mask. Such a method is refused when it is opened. No callable method of a TwinCAT device was seen yet, so this may refuse more than it has to.
- Method calls in a sum command.
- Bit fields of more than one bit: no source for their layout was found. A value with one is refused.
- A `VARIANT` in a value: in a structure, or in another `VARIANT`. The bytes there are not those that a device gives for the variable. Read it by its own name, such as `Main.data.value`: that of a member works too. `client.ReadMembers` does that for all of a structure.
- Subscriptions to a `VARIANT`, a property or an element that stands for all samples: such a symbol has no address. The server refuses them.
- To clear and exchange the process image, and its watchdog (index groups 0xF040, 0xF050, 0xF060 and 0xF064). The constants are there, and the pages of Beckhoff do not say which data goes with them.
- Earlier names of a type or a member (refactoring), which the entries of newer devices can have. They are read over.
- **The server has no answers of its own for JSON** (0xF070 to 0xF074). `ServeJSON` handles how the requests travel, and the application answers them. Beckhoff documents requests and answers by example, and not the errors, nor how a time, an enumeration or a name that does not exist looks.
- `SumSubscribe` and `SumUnsubscribe` send one command and nothing else: a device without it answers with an error, as TwinCAT 2 is reported to do, and the subscriptions are not made one by one unless the client has `WithSingleRequests`. A sample that arrives before the answer waits for it, unless the connection had a notification with the same number before: then it is dropped. No TwinCAT was asked.
- Notifications "in context" in the server: it has no tasks, so it samples as without a context. It takes these modes for symbols, and the number of a task only when `Symbol.Flags` has the same. `Device.Subscribe` sends them, also with the number of a task (`adscodec.TransCyclicContext`), and no device was tested.
- Removing a route over UDP, and route requests with an encrypted password ([docs/STANDARDS.md](docs/STANDARDS.md#discovery-and-routes)). Over ADS, `client.Device.RemoveRoute` removes a route.
- In `server.Router`: the services on AMS port 1 are there only when the application gives them, with `ServeRouterInfo`.
- In `connect.Dial`: a login with Secure ADS. It adds a route over UDP only, with the password in clear. For Secure ADS, call `client.RegisterSecure` first.
- Files: a position in a file, text mode, directories (making and removing them), copy, status and hash. The numbers of the requests are published, and not their data. One project has some of them, in a form that does not agree with AdsLib: see [STANDARDS.md](docs/STANDARDS.md#services-of-the-system).
- The network adapters of a device (index group 701), and its event logger (port 110).
- For ADS over MQTT, in the module [adsmqtt](adsmqtt/README.md): pre-shared keys, several NetIDs at one station, and any proof of who sent a message. A device without a last will, as one with Beckhoff's .NET package, is lost without a word. Only when it starts again does the client know, and not if another station started in the 5 seconds before.
- For ADS over a serial line, in the module [adsserial](adsserial/README.md): packets of more than 223 bytes of data. How they are divided is not published.
- Of [Secure ADS](#secure-ads): pre-shared keys.
- A `Session.Subscribe` with a Go type, a server that answers as a device without sum commands, and a counter of online changes in the server. They are new functions and no gaps of what is there: `Session.Subscribe` gives bytes that `Types.Decode` takes, `client.WithSingleRequests` is tested against a device of the tests that fails for a sum command, and the server counts the version of its symbol table itself when symbols are added or removed.

## Behaviour to know about

- **The services of the system are experimental** (registry, licences, load, logger, router, I/O devices, EtherCAT, hardware diagnosis, starting a program, shutting down). Several requests have one source only, among them those for the clock of the device, which no independent program was tested with: see [STANDARDS.md](docs/STANDARDS.md#services-of-the-system). No device was tested.
- **ADS over a serial line is experimental**, in the module [adsserial](adsserial/README.md). It is written from the specification of Beckhoff, and tested with itself and with the example there. No device was asked, and no other implementation has it. A request or an answer has 223 bytes of data at most, so whole symbol and type tables do not fit but for the smallest. A server cannot see that a client was exchanged for another one on the same line. For the same reason a `client.Session` on a line leaves the notifications of its earlier connection at the device after each reconnect, unless it has `client.WithPruning`.
- **`EtherCATMaster.Slaves` is an observation and no snapshot.** It compares addresses and identities before and after it reads the states. A slave that was exchanged and put back in between, or two that look alike without a serial number, are not noticed.
- **Nobody knows whether the logger took a line** of `Log.Write`: the protocol has no answer to it.
- `ShutDown` and `StartProgram` return when the device took the request. The library does not wait for the computer to go down or to return, and does not learn what the program did.
- A shutdown whose answer is lost is `ErrOutcomeUnknown`, also when the reason is that the computer went down.
- `Registry.Keys` and `Registry.Values` cannot tell a key that is not there from one that is empty: the device says the same.
- A message of the logger that is longer than 987 bytes is cut, and nothing says so: the client asks for 1024 bytes, as the tools of TwinCAT do.
- `Server.Log` keeps 256 messages for clients that are slow or have a long cycle. Older ones are lost for them, and counted as `Stats.Delayed`. A client finds the messages at its cycle time, `WithMinCycle` or later.
- An AMS router keeps one connection for each IP address. A client on a machine that already runs an AMS router, such as TwinCAT, can break that router's connection to the device.
- **Forwarding to other machines is experimental** (`Router.Forward`). It is a design of our own: Beckhoff does not describe how a TwinCAT router passes frames on, and the router of its .NET packages does not. Not tested with a TwinCAT device.
  - One hop, from a client through one router to the device. Chains and rings are not supported.
  - UDP is not forwarded: no search, and no request for a route.
  - After the connection to the device was lost, every client has to ask for its handles and subscriptions again. The router does not restore them.
  - The router refuses requests that it cannot read, and sums inside sums, because a handle of another client could be in them.
  - The form of a sum read without return codes (index offset 0) is refused as a whole when one handle in it is not that of the client.
  - Handles inside the data of the application's own index groups, such as those of transactions, are not translated.
  - The handles of files are translated in the index groups that this library knows: open, close, read, write and find (120 to 123, and 133). A request to another index group goes to the device as the client sent it, a handle in its index offset too. That holds for the index groups 124 to 130 of the system service, whose data is not published (a position in a file among them): the router passes them on unchanged, with the handle or the position that the client wrote, and an `Authorizer` of the router is asked about them as file operations (`OperationFile`). Refuse them there when the clients of a router must not reach files of each other.
  - `Limits.Handles` and `Limits.Subscriptions` count for a connection of a client, all its source addresses and all devices together. Files and listings at forwarded devices have a fixed limit of 256 for a connection.
- **A program on a local router is experimental** (`client.WithRegistration`, `Server.Register`, `Router.ServeLocal`). Beckhoff names the frames and does not describe them. What is in them was measured at the router of its .NET packages, and other implementations agree. No TwinCAT router was tried.
- That router keeps a port for a while after its program ended without giving it back: longer than 25 s in our test. Prefer port 0 to a fixed one.
- **Two clients with one AMS address cannot use a program at `Router.ServeLocal` at the same time.** The second gets 0x708, busy, until the router has noticed that the first is gone, which can take a quarter of an hour when its connection broke without a word: that is up to TCP and the operating system. The router keeps an address for its connection until that one ends, so a connection that uses more and more addresses is refused new ones (0x70A) when it has a quarter of `Limits.Clients` at one program. A router of another vendor has rules of its own: a server that is registered there cannot tell two connections with one address apart. `client.Dial` takes the IP address of the machine with `.1.1` and port 33000, so two processes on one machine need `WithLocalAddr`. A device that was added to the router tells them apart.
- **A program at our router learns that a client is gone when it got a request of that client**, with the frame of a notification that came back with 0x6, before the address has another owner. A `Server` releases everything of the client then; what a program of another vendor does with that frame is up to it. While the program does not read, the address stays taken.
- **A server at a router of another vendor does not learn when a client crashed.** It notices one that gave its port back with the next notification to it. The rest stays until the limits or `ReleaseClient`: `Clients` of the server shows it. The server never releases a client because it is silent.
- `Server.Register` does not register again when the router stops.
- `Session.WatchRestarts` sees a restart at its next look, 2 s later by default. Until then only the device can refuse an old handle, and it may not. A device that does not count its starts cannot be watched. The two counters come from the source of AdsLib and ads-client; no restart of a device was tested.
- `WithPruning` deletes the notifications of every other program with the same AMS address. With several clients at one device, give each an address of its own, or do not use it.
- Only a connection that ends, or silence, tells that a route is missing. `connect.Dial` can therefore try to add a route that exists already, when you gave it one.
- A `client.Session` repeats no request, not even a read. After `ErrOutcomeUnknown` the application decides. A subscription of `Session.Subscribe` that is made again waits for each answer as long as the connection lasts. When a router says that the device did not answer, it stays interrupted until the next connection of the session: `SessionSubscriptionStats.Unknown` counts that, and closing the `Client` of the session makes that connection. After the request timeout such a subscription has the state `SubscriptionUnanswered`, and with a router that gave up `SubscriptionUnknown`: `SessionSubscription.State` and its counters are the only report, so an application that must know asks for them.
- When a subscription of a `client.Session` to a structure, an array or an enumeration comes back, the session reads the definition of the type and of every type in it, with one request for each, or the whole table when the device has no single types. That takes up to 16 requests more for the revision. The subscription ends with `ErrStaleTypes` when anything in them differs, and also when the device does not describe one of them, such as an enumeration for which it gives only the data type ID. A change right between that and the subscription can go unnoticed.
- When a device ended a subscription and the connection stayed, a `client.Session` does not release the old symbol handle: its number may belong to another one by then. If the device did keep it, it has one handle more until the connection ends.
- A `client.Session` gives up a connection without any valid answer to a request, on time or late, when the request timeout has passed since the first request was sent. A frame counts when its invoke ID, command and source match a request and it is an error, or has the size that Beckhoff specifies for the answer to that command. For requests that were given up before the first answer, it remembers as many as `Limits.Requests`. One that has answered before, and then breaks without a word, is noticed by the operating system only, which can take minutes. Until then requests time out and no sample comes. Use a cyclic subscription where that has to be noticed sooner.
- After a loss, a `client.Session` can receive samples of its old subscriptions: a device may keep them. They are dropped and counted as `unmatched`.
- `Session.Subscribe` notices a stopped PLC from the notification without data that Beckhoff describes. Whether a device sends it in each case was not tested. When the client has no memory for that frame, or the network loses the connection with it, only the loss of the connection is noticed.
- The symbol table has to fit one frame: `client.Limits.FrameData`, 16 MiB by default.
- `Limits.FrameData` of a client and of a server is 40 bytes at least: the request of a subscription, the longest fixed part of a command. What makes a client, a server or a router returns an error for less.
- `client.Write` and `Variable.Write` write the whole symbol. If you read a structure, change a member and write it back, you also write back the other members, which the PLC may have changed in between. To change some members, write those: `client.WriteMany` takes `Main.motor.speed` and `Main.motor.on` together.
- They refuse what they could damage: pointers, `PVOID` and references, function blocks and other types with methods, types without a description, and structures with bytes that no member explains. `client.WriteMembers` writes their members one by one, in one command that is not atomic, and `client.WritePointer` an address. Of a union they write a member that fills it: a shorter one would leave bytes of the old value, so write that by its own name. A flag of the type or of the symbol counts too. For a member it looks at the structure around it as well. `client.Write` with a `Device` reads no type table for an elementary type, so it does not notice when only the structure says that a member is an address. Whether a TwinCAT device does that was not tested.
- A type table is that of the PLC program when it was read. After an online change or a download, read it again. `Types.Check` tells when.
- **An online change can still go unnoticed.** The check is best effort, not a guarantee: only the PLC program itself could make a check and a write one step. Right before `Variable.Write`, `client.Write`, `WriteMany` and `WriteAll` write, they compare the `Revision` of the device with that of the type table: the symbol version, and the counter of online changes and the compile time that TwinCAT 3 keeps ([docs/STANDARDS.md](docs/STANDARDS.md#data-types)). They then can still write a structure with its old layout, and so change other members than you meant, unless the device refuses the handle:
  - when the change comes after the check read the counter, and before the write. The check is a series of requests and not a snapshot: after the counter, it releases the handle and reads the symbol version once more, and then the write goes out;
  - when the device does not have the counter, such as TwinCAT 2: `Variable.Revision().HasOnlineChanges` is false then, and nothing else says so. The symbol and its types can then be from different programs too.
- `Types.Encode` refuses a number outside the bounds of a subrange. The bounds are in the name of the type only, such as `INT (1..5)`; when they are not numbers, a write is refused. A value that the device has outside the bounds is read as it is. Writes of bytes are not checked, and the server does not check them either: a PLC takes such a number, as the tests of ads-client expect.
- Each `Variable.Read` and `Variable.Write` sends up to eight requests more, to check the revision, and up to three times that when goroutines see a change at the same time. `ReadAll` and `WriteAll` do that once for all their variables. For faster reads use `Variable.Raw`, convert the bytes with `Variable.Decode`, and call `Variable.Check` now and then: a value from between two checks can be from another program. The same holds for the samples of `Variable.Subscribe`.
- `ReadMany`, `WriteMany`, `OpenMany`, `ReadAll` and `WriteAll` need a device with sum commands. One without them gives its error, and the client sends single requests instead only `WithSingleRequests`. Beckhoff does not promise that the values of one sum command are from the same cycle, and more variables than `Limits.SumItems` are read with several commands. A write has to fit one.
- `Types.Find` finds no bits, and nothing behind a pointer or a reference. It looks at no more than `Limits.TypeValues` parts of one symbol. A pattern has to have brackets where elements of an array are meant: `Main.motors[*].on`.
- A symbol or type table that does not fit one frame cannot be read in parts: the offset for that is known from one implementation, which did not test it with every TwinCAT. `Device.Symbol` and `Device.Type` read single entries.
- `Device.OpenHandle` gets the size and the type of a symbol with its handle. Its type is not checked against a type table, and no TwinCAT device was tried.
- `Handle`, the sum commands and access by index group do not check the revision. They write the bytes they are given: what was a `DINT` can be a `REAL` by then, unless the device refuses the handle.
- Typed access needs a device that gives its symbol version, and that permits access to it. It fails with a device that answers 0x701, 0x702 or 0x704 to that, also for an elementary type. The servers of the ads crate (0x702) and of ads-async (0x704) do. Use `Handle` with `adscodec.EncodeValue` and `adscodec.DecodeValue` there, without protection against a change of the program.
- A change that a `Handle` or a sum command runs into (0x711) does not make a `Types` stale. One that is found with a `Types`, with `Device.Revision` or when a table is read does, for every table of that device that the client read before.
- **Method calls are experimental.** Beckhoff does not publish how inputs and results are laid out. The layout here is what two independent implementations agree on, for arrays and `VAR_IN_OUT` too; no TwinCAT device was tried. That of a pointer with a length was seen with the .NET client only, which sends zeros behind such inputs: the server accepts them there and nowhere else.
- `server.SetPointer`: a handle for `Main.p^` stays with the target that the pointer had when the handle was made. What a PLC does is not known. An address in a pointer has a meaning for this server only, and a client that may write the pointer can make it point to any symbol; the symbol there still says who may write it.
- **A `VARIANT` was seen with the .NET client only.** No page of Beckhoff has its bytes. That client was seen to write strings and an empty `VARIANT`; for an elementary type it finds no GUID and fails.
- **JSON is experimental.** No other implementation has it, so only our own tests cover it, and no device was asked.
- **The NC is experimental.** It is written from the documentation of Beckhoff, and only our own tests cover it. No device was asked. No function moves an axis or changes a parameter: `Device.Write` can send what Beckhoff documents. Channels, groups, encoders, controllers, drives and tables have no functions here either. `Axis.Stop` is no safety function.
- A server with an NC has no `%M` for clients, as the parameters of the axes 32, 33 and 37 have its index groups. The PLC goes to another server behind the same `Router`.
- `Device.ReadAddress` and `WriteAddress` know no program: what is at `%MW10` can be another variable after a download. The number counts bytes, so `%MW10` and `%MW11` overlap.
- An array whose length another variable has is read as declared, usually with one element. `client.SizedElements` reads the length, and the elements are read after that: when the program changes the length in between, an element can be missing or be too many.
- **A method call is no transaction.** Beckhoff documents that a method runs after the PLC program, in the computing time left in the cycle. That does not make it atomic, does not keep other tasks from the same variables, and a long one can exceed the cycle time.
- An online change between the check before a call and the call can go unnoticed, as for a write. The device can then run the method with wrong inputs and answer with a success: Beckhoff's .NET server was seen to do that. On a device without a counter of online changes, `OpenMethod` therefore needs `AllowUndetectedOnlineChange`.
- A method call is never repeated. After `ErrOutcomeUnknown` nothing tells whether it ran, unless the program has a way to ask. A method that starts something should take an identifier from the caller.
- **Files are experimental.** The numbers and modes are published by Beckhoff, and most of the bytes are not: they come from the source of AdsLib and ads-rs. No TwinCAT device was tried.
- `Files.WriteFile` is no atomic replacement, and does not show that the content survives a loss of power. The device could use a temporary name that another program made at the same time: no request is known that creates a file only when there is none. The name has 128 random bits.
- A temporary file stays when it is not certain whose it is, or when it can be the only copy of the content. `FileReport.Temporary` has its path. Nothing cleans up later.
- `Files.AppendFile` has no safe form: it changes the file, and reads all of it to check the end. The check covers the length and what was added, and not what was in the file before. So a change by something else at the same time makes it fail only if it touches one of these.
- Paths are printable ASCII, 255 bytes at most. A listing also shows names that cannot be sent back. One directory at a time.
- `Files.ReadFile` gives no snapshot of a file. It compares size and time before and after, and does not notice a change that leaves both as they were. A server without the search of files is read without that comparison.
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
- `SumRead` does not say how many bytes the device had for an item. A recorded controller with TwinCAT 3 puts what was in its buffer behind a value that is shorter, and reports a success. A value shorter than asked for is filled up, so ask for the size of the symbol, or use `SumReadEx2`. With `SumReadEx` (0xF083) a device can give the length that was asked for, as the server here does; what a TwinCAT device puts in the length of an item that failed or was short is in no recording. No independent server has 0xF084.
- `SumReadAll` sends several commands for a long list, so its values are not all from one moment. `SumWriteAll` does so for writes. A part of them can succeed, so it is only for values that do not depend on each other, and nothing writes the others back.
- `Server.Publish` samples a value like a symbol: a client gets the newest one in each cycle, and not each. An address cannot be taken away again, and no service of the server (`ServeNC` and the others) takes an index group that has published values. A subscription to a value of an NC axis ends, with a sample without data, when a later `ServeNC` has no such axis.
- `Server.AddSymbols` gives no values: a `.tmc` file has the start values of a project in another form, which `tmc` does not read. It refuses a list with a symbol that has no size, and one whose symbols contradict each other.
- **Symbols share their bytes when a name is a part of another one**, such as `Main.motor.speed` in `Main.motor`. Variables that share an address for another reason, such as `AT %MW10` or `VAR_IN_OUT`, have bytes of their own in the server.
- A date or a time has no time zone on the wire: a `time.Time` here is in UTC and shows the clock of the device. What is no such value is given as its number, a `uint64`: an `LTIME` of more than 292 years, a time of day of 24 hours or more, a `DATE` that is not at midnight, and an `LDATE` or `LDT` with the highest bit set. Beckhoff has two ranges for these, 1677 to 2262 and 1970 to 2554, so such a number can be a date before 1970 or after 2262; a write of such a date is refused.
- A sum write is not atomic: an item that fails does not undo the others.
- `SumWrite` with the index groups and offsets of symbols can write to other symbols after an online change. `SumWriteHandles` uses handles, which the device can refuse then. Neither protects a structure whose layout changed.
- On a device without sum commands every function that takes one fails, until the client has `WithSingleRequests`. The values are then from different moments, and a write takes as many round trips as it has items.
- A device that has no entries for single symbols (0xF009) can still tell where one is (0xF007). `Open`, `SumOpen` and `Symbol` then work, without the type: only the bytes can be read and written, and a function that converts values gives `adscodec.ErrUnsupportedType`.
- `Handle.Close` waits for the operations that use the handle.
- The server looks at values once in each cycle, so a value that changes twice within a cycle gives one sample.
- The server collects samples for the maximum delay that a client asks for, and sends them in one frame. It sends them sooner when the frame has 4 KiB, when the batches of a connection take 1 MiB, or when memory is short. A larger sample goes alone, and at once.
- A device can send all samples of a maximum delay at once. `SubscribeRequest.QueueSamples` has to hold them, or samples are lost.
- Devices were seen to answer a wrong password over UDP with a message that is not valid. `discovery.AddRoute` then returns `ErrOutcomeUnknown` with `ErrInvalidAnswer`, and only the text of the error speaks of the password. ads-async understands only that form, so it reports a timeout when `discovery.Responder` refuses it.
- `discovery` ignores an answer that does not repeat the invoke ID of the request. Some devices are reported to send another one.
- `discovery` uses IPv4 only, and texts in ASCII only.
- `discovery.Responder` and `Server.ServeRoutes` do not add routes to a `server.Server`: who may connect is fixed when it is made.
- A device may confirm that it removed a route and keep it: list the routes to be sure.
- `ams.ParseHeader` does not check the data length against the input or a limit; the caller must.

- `tmc` does not know what a device runs. Two builds of a project can have the same names with other layouts.
- `tmc` gives symbols without an index group and offset, and leaves out methods, properties, initial values, and attributes other than `TcEncoding`.
- `tmc` reads UTF-8 and ISO-8859-1. It refuses files of more than 64 MiB, with more than a million elements for types, members, symbols and the like, with a name of more than 4096 bytes, or whose types and symbols take more than 128 MiB, where every use of a type counts with its name. The largest file seen has 350 KB, and the longest type name 87 bytes.
- `tmc` refuses a file that declares a type with the name of an elementary type, or one that starts with `ARRAY`, `POINTER TO` or `REFERENCE TO`, and one with a document type declaration.

- **A `snapshot` is not from one moment.** The variables are read one command after the other, and nobody has published that a PLC answers even one sum command in one cycle.
- `snapshot` does not keep pointers, references and interfaces, nor bytes that no member explains, such as the hidden address at the start of a function block. It takes such a structure member by member.
- `snapshot.Take` and `Validate` read by address and check the revision of the program before and after. `Restore` writes by handle. With `ByAddress` and a device without handles it writes by address, and an online change between the last check and the write can put a value into another variable.
- A sum command does not say how many bytes the device had for a value. Only a single read shows `snapshot` a value that is too short.
- `Snapshot.Restore` was not tested with a TwinCAT device. It writes values, and does not make them last: TwinCAT writes persistent data to disk when it stops, or when the program asks for it.
- **An archive of `bootproject` is not from one moment.** The files are read one after the other. The directories are listed again at the end, and a change that leaves size and time as they were is not noticed.
- **`Archive.Restore` cannot make a directory**, because no request for it is published. When the device does not have one, make it on the device first. It deletes nothing either: a file that only the device has stays, and can matter for the next start.
- `Archive.Restore` is not atomic, and was not tested with a TwinCAT device. When it is cut off, the directory has files of two projects. The files have the time at which they were written, and not the one in the archive.
- An archive of `bootproject` has no path with a part that Windows takes for a device (`CON`, `PRN`, `AUX`, `NUL`, `COM1` to `COM9`, `LPT1` to `LPT9`, also with an extension) or that has the form of a short name (`PROGRA~1`). What a device does with such a path is not documented, so this is a precaution: such a file of a device is named in the archive as left out, and an archive with one is refused.
- The checksums of an archive find damage, and do not prove who made it. It can have know-how and secrets of a plant, and is not encrypted.
- `bootproject` looks at the state of TwinCAT before each file, and not while one is written. A start in that moment can still find files of two projects. The checks find most changes, and are no lock.
- **A complete restore of `bootproject` is no proof that the directory is that of the archive.** Files that only the device has stay there. The archive that `Backup` gets before the first change has the files that are replaced, so restoring it leaves the files that the restore made new.
- The check before each write of a restore cannot be one step with the write. A program that changes in between is not noticed until the next one.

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
- Types were tested with those of the ads-interop fixtures, and with tables that another project recorded from TwinCAT 2.11 and 3.1.4026. Subranges were not read from another implementation. Unions, bit members, a `VARIANT`, a property and an oversampling array were read and written by the .NET client at the server here, unions and bits by ads-client too. No server of another implementation can declare them, so `client` was tested with them against the server here only.
- Of the route table over ADS, `Device.Routes` was tested with Beckhoff's package SystemServer. `AddRoute` and `RemoveRoute` were tested only against handlers written here. The layout comes from two open-source implementations.
- Adding a route over UDP was tested against a server that checks the user but keeps no route. That shows that the messages are right, not that a TwinCAT device installs the route.
- Search was tested on loopback, not with a broadcast on a network.
- Files were tested with AdsLib and ads-rs as clients of the server here, and with a server of ads-interop that keeps files. That one was written by the same author from the same sources, so it says little about TwinCAT. No test shows what a TwinCAT device does when a disk is full, when a file is in use, or when a connection ends in the middle.
- WriteControl was tested with servers that only store the state, and that ignore the data.
- The server lists the elementary types that its symbols and types name, as TwinCAT 3 does, but without the GUID and the display attributes that a TwinCAT 3 device has for them: see [docs/STANDARDS.md](docs/STANDARDS.md). PLC4X and the .NET client look elementary types up in the type table; a device without such entries, as TwinCAT 2, is read by them as bytes.
- The unit of the times of a notification is 100 ns, as in AdsLib and the .NET packages. Another page of Beckhoff says 1 ms, no TwinCAT device was asked, and no recording answers it: see [docs/STANDARDS.md](docs/STANDARDS.md#observed).
- No independent server gives an error for a single item of a sum read. The client is tested with answers of TwinCAT 2.11 and 3.1.4026 that another project recorded.
- `SumOpen` as a whole was tested only against the server of this module. No reference server has both sum commands and entries of symbols: against ads-rs, handles, the write by handle and its errors were tested one by one.
- Method calls were tested with Beckhoff's .NET packages in both directions, and with ads-client against the server here. What a device answers to a wrong input length, or to a call after an online change, is not known.
- Certification: none.

### Platforms

- The tests run on Linux, amd64 and arm64, in CI. The interoperability tests run on both too.
- The root module is compiled, and not run, for linux/arm (32 bit), darwin/arm64 and windows/amd64 (`make cross`). The nested modules `adsmqtt` and `adsserial` are not part of that.
- On Windows nothing was run. That includes the code of `server.Files` that is only for Windows.
- The tests of `adsserial` with a pseudo-terminal exist for Linux and macOS only. A real serial port was not used on any system.
- No time is guaranteed. The cycle of a notification, a time limit and a response time in a report depend on the scheduler of Go, the garbage collector, the operating system and the network. go-ads is no real-time software, and the times in its tests are virtual ones.

## Limits and timeouts

Every bound that a peer can reach, with its default, where it is set, and what happens at it. A limit that is reached costs the one who reached it an answer or its connection; it does not take what others hold. `0` in a limits type means the default.

### Client

| Limit | Default | Set with | At the limit |
|---|---|---|---|
| Data of a frame | 16 MiB | `client.Limits.FrameData` | A request that is longer is not sent (`ErrLimit`, `ErrNotSent`); a frame that is longer ends the connection |
| Requests that wait for an answer | 256 | `Limits.Requests` | The next one is not sent (`ErrLimit`, `ErrNotSent`) |
| Subscriptions, symbol handles | 1024, 4096 | `Limits.Subscriptions`, `Limits.Handles` | The next one is not sent |
| Entries of a symbol table, of a type table | 1,000,000 each | `Limits.Symbols`, `Limits.Types` | The table is refused (`ErrLimit`) |
| Depth of types, parts of a value | 64, 1,000,000 | `Limits.TypeDepth`, `Limits.TypeValues` | The type or the value is refused |
| Memory of a type table | 4 MiB and four times its entries | `Limits.TypeMemory`, `adscodec.TypeLimits.Memory` | The table is refused (`ErrLimit`) |
| Memory of the types of one symbol, when the client reads them one by one | 4 MiB | `Limits.TypeMemory` | The symbol is refused (`ErrLimit`). Like a type table, this is what a call returns or a subscription of a session keeps, and it is not counted against `Limits.Memory`, which bounds requests, answers and samples on their way. It is counted as an upper bound of what is kept: `adscodec.DataType.Memory` of each entry, with the room of its lists and what the allocator rounds up, and 776 bytes on a 64-bit machine for its place among the others. So a definition keeps no more than the limit, taken or refused, and all that the client allocates until then is at most 8 times the limit and 8 MiB. `TestDefinitionMemory` measures the entries that keep the most for their bytes, as many as the limit takes: with the default, 5 entries with 16,000 attributes without a text keep 2.9 MB of 17.7 MB allocated, and a symbol with more of them is refused with 3.5 MB kept and 25.2 MB allocated at most (6.0 times the limit, on linux/386); with a limit of 16 MiB, 14.8 MB kept and 98.9 MB allocated at most |
| Items of a sum command | 500 | `Limits.SumItems` | Not sent |
| Block, size and listing of files | 64 KiB, 1 GiB, 100,000 entries | `Limits.FileBlock`, `Limits.FileBytes`, `Limits.FileEntries` | The transfer or the listing ends with `ErrLimit` |
| Memory of requests, answers and queued samples | 64 MiB | `Limits.Memory` | A request is not sent; samples are dropped and counted in `Stats.SamplesLost` |
| Time of a request | 5 s | `client.WithRequestTimeout`, or the context | `ErrTimeout` with `ErrOutcomeUnknown` once it may have left |
| Time of one frame to arrive or to leave | 10 s | `client.WithFrameTimeout` | The connection ends |
| Log records that wait | 64 | fixed | Dropped, counted in `Stats.LogDropped` |
| Wait before a session connects again | 1 s, doubled up to 30 s, shortened at random by up to half | `client.Reconnect` | |
| Lost connections that wait for handlers | 4 | `client.MaxUnfinished`, fixed | The session does not connect again until one has ended |
| Time for the answer to a subscription that a session makes again | the request timeout | `client.WithRequestTimeout` | The subscription is `SubscriptionUnanswered`, and is made on the next connection |

### Server and router

| Limit | Default | Set with | At the limit |
|---|---|---|---|
| Data of a frame | 16 MiB | `server.Limits.FrameData` | The connection ends, `LimitReached` |
| Connections, with those in a TLS handshake | 64 | `Limits.Connections` | The next one is closed, `ConnectionRefused` |
| TLS handshakes at a time | 16 | `Limits.Handshakes` | The next connection is closed, `ConnectionRefused` |
| Clients of a device on all connections | 1024, a quarter for one connection | `Limits.Clients` | The request is refused with `CodeNoMemory`, `LimitReached`; who holds nothing makes room |
| Subscriptions, symbol handles of a connection | 1024, 4096 | `Limits.Subscriptions`, `Limits.Handles` | The request is refused with a device code, `LimitReached` |
| Items of a sum command | 500 | `Limits.SumItems` | Refused |
| Name of a symbol, a type or a member | 65,535 bytes: what the 16 bits for the length of a name in an entry can say (`server.MaxNameLength`). TwinCAT sets no limit for an identifier | fixed | `AddSymbols`, `AddSymbol` and `AddTypes` refuse it |
| Name in a request for a part of a symbol, or over a pointer | 4096 bytes | fixed | Not found. The symbol that the name begins with is found with one look for each `.`, `[` and `^` in the name, 4096 at most, whatever the names of the symbols are; each step behind it costs the same, whatever its type has: the same allocations for a type of 2 and of 1000 members, and for a type name of 7 and of 60,000 bytes (`TestStepCostsTheSameForEachType`) |
| Steps of such a name behind its symbol (members, indexes, pointers), and pointers among them | 64, 16. Beckhoff documents no limit; these are of this module | fixed | Not found. The costliest name that is found allocates 12 KB (measured: 51 allocations and 12,272 bytes for a name of 3920 bytes with 64 steps), and a test bounds it at 16 KiB: 8 MiB for a sum of 500 such names (`TestStepsOfNameHaveLimit`) |
| Memory of the index of the names of symbols | 47 bytes for a piece of a name with one piece behind it, 103 for one of many behind the same piece (measured on 64 bits; a piece ends before each `.`, `[` and `^`) | fixed | A test bounds them at 64 and 128 bytes (`TestNameIndexMemory`). A name of 65,535 bytes has 65,535 pieces at most |
| Handlers that run, abandoned ones included | 32 | `Limits.Handlers` | `CodeBusy`, counted in `Stats.HandlersBusy` |
| Memory of requests, answers and subscriptions | 64 MiB | `Limits.Memory` | The request is refused with `CodeNoMemory` |
| Time of a handler | 3 s | `server.WithHandlerTimeout` | `CodeTimeout` to the client; the handler keeps its slot until it returns (`Stats.HandlersLate`) |
| Access decisions that run, late ones included | 32 | `Limits.Handlers` | The request waits for a place, at most for the time of a decision; then refused, `ErrDecisionBusy`, `Stats.AuthorizerBusy` |
| The same for one source address, for one connection | 8, 4: a quarter and an eighth of the places, at least 1 | `Limits.Handlers` | For the address as above; a connection that has its share with decisions that did not return is refused at once |
| Time of an access decision, the wait for its place included | 5 s | `server.WithAuthorizerTimeout` | Refused, `ErrDecisionTimedOut`; the decision keeps its place until it returns |
| Time of one frame | 10 s | `server.WithFrameTimeout` | The connection ends. It is also the time of a TLS handshake |
| Time to the first frame of a connection | none | `server.WithFirstFrameTimeout` | The connection ends, `LimitReached`, `Stats.FirstFrameLate` |
| Shortest cycle of a notification | 10 ms | `server.WithMinCycle` | A shorter one that is asked for becomes this one |
| Events that wait: changes, refused connections, refused requests and limits, all others | 512, 128, 128, 384 | fixed | Dropped, counted for each class in `Stats`. The full queue of 1152 events holds 2 MiB at most (measured: 1.84 MB with every text of every event at its limit, `TestEventQueueMemory`) |
| Text of an event: `Reason`, and each name in `Secure` | 256 bytes | fixed | Cut, with `…` at the end; control characters and bytes that are no UTF-8 are written as escapes |
| Events about connections, programs and routes of one source address that wait | 48: an eighth of the 384 | fixed | Counted in `Stats.SourceEventsUnlisted`. The next event of that source says how many were left out, or a `LimitReached` with `CauseEventLimit` behind its last one. Connections without an address (programs on a Unix socket, a `PeerConn`) are one source |
| Events of refused connections | 32 a second | fixed | Counted in `Stats.RefusedUnlisted`, and the next event says how many were left out. The number is kept until the queue takes an event that says it |
| Events of refused requests of a connection | 32 a second | fixed | Counted in `Stats.RequestsUnlisted`, and the next such event of the connection says how many were left out. The number is kept until the queue takes an event that says it; the `ConnectionClosed` of the connection has what is left |
| Log records that wait | 256 | fixed | Dropped, counted in `Stats.LogDropped` |
| Routes that logins of Secure ADS added | 1024 | fixed | The one that was used longest ago and has no connection goes, with a `RouteForgotten` event; without one, the login is refused |
| Certificates that logins added for one NetID | 8 | fixed | The one that was used longest ago goes |
| Calls of `secure.Server.Login` at a time | 8 | fixed | The login is refused |
| Time of a call of `secure.Server.Login` | 5 s, or half of what the handshake has left | fixed | The login is refused; the call keeps its place until it returns |
| Failed logins of an address | 5 a minute, for 1024 addresses | fixed | Refused without a call of the function |
| Open files, unfinished listings of a connection | 64, 16 | `server.FileOptions.Open`, `Searches` | Refused |
| Bytes of a file, of the directory; files in it | 1 GiB, 4 GiB, 10,000 | `FileOptions.FileBytes`, `TotalBytes`, `TotalFiles` | The write is refused |
| Requests that wait for a local program | 1024, forgotten after a minute when there are more | fixed | The oldest are forgotten |
| Wait for a device that requests are forwarded to | 2 s, and 1 s before it is tried again | `server.Forwarding.Timeout` | `CodeTimeout` or a code that says that it cannot be reached |
| Subscriptions of a forwarded connection that have ended and are remembered | 16,384 | fixed | No sample waits for the answer to a subscription any more |

### Discovery, MQTT and serial lines

| Limit | Default | Set with | At the limit |
|---|---|---|---|
| Time of a search or a request over UDP | 3 s | `discovery.WithTimeout` | The search ends; a route request is `ErrOutcomeUnknown` |
| Devices of a search | 1024 | `discovery.WithMaxDevices` | The rest is left out |
| Time of a route handler of a responder | 5 s | `discovery.WithHandlerTimeout` | The request is refused; while the handler runs on, route requests get `CodeBusy` |
| MQTT: data of a frame, bytes that wait, clients of a device | 16 MiB, 32 MiB, 64 | `adsmqtt.Limits` | The message is dropped, with an event and a counter |
| MQTT: time to connect and for a message to leave; keep-alive | 5 s; 10 s | `adsmqtt.Config.Timeout`, `KeepAlive` | The connection to the broker ends |
| MQTT: events that wait for the function of the application | 64, and room for the end of the connection | fixed | Dropped and counted |
| MQTT: time that `Close` waits for the function of `Events` of the configuration, and the logger | 5 s, and no longer than the context of a `Shutdown` | `adsmqtt.EventsPatience`, fixed | `Close` and `CloseContext` of the listener of `adsmqtt.Listen` return `adsmqtt.ErrEventsRunning`; the call that runs may still finish, and no other is made, of the logger either. `Close` and `Shutdown` of a client of `adsmqtt.Dial`, `Shutdown` of a server and `adsmqtt.Serve` wait as long and do not return that error: what was not delivered is counted in `EventsDropped` of the counters |
| Serial: data of a frame | 255 bytes with the AMS header | the protocol | `adsserial.ErrTooLong`, the connection ends |
| Serial: time for a confirmation, repeats | 1 s, 0 | `adsserial.Config.AckTimeout`, `Repeats` | `adsserial.ErrNoAcknowledge`, the connection ends |
| Serial: frames that the client or the server has not read | 256 | fixed | The next one is not confirmed |

### Files and recordings

What reading a file takes of memory goes by its bytes and by what it has in number. Each kind of entry has a limit, and a file is checked against all of them, and for the exact names of its format and for being JSON at all, where its bytes are: nothing is made of a file that is refused there. The tests named here build the files that take the most for their bytes, what a file can have at most with each entry as short as it can be written, measure them and fail above the bound.

A snapshot has 100,000 types and members at most (`snapshot.MaxTypes`), members 64 deep, 200,000 variables (`snapshot.MaxVariables`), 1,600,000 small parts (values of enumerations, attributes, dimensions and the programs that wrote while it was taken, all together) and `snapshot.MaxFile` bytes, which is 256 MiB.

| What | Bound, in bytes | The most that was measured | With the limits of a file at most |
|---|---|---|---|
| A snapshot file that `snapshot.Read` refuses before it decodes it: too many of a kind, members too deep, another name than the format has, a name twice, no JSON | The bytes of the file and 64 KiB, when the reader says how much it has, as a reader of bytes does with `Len`. From another reader: three times the bytes and 64 KiB, and never more than twice the bytes and 4 MiB | 99 % of the bound: the file itself and 6 to 22 KB, for files of 0.6 to 9.6 MB | 256 MiB and 64 KiB |
| All that `snapshot.Read` allocates for a file that it decodes, taken or refused then | 2 MiB + 12 × bytes + 1,536 × types and members + 512 × variables + 192 × small parts | 71 % of the bound for 100,000 types (3.9 MB: 144 MB with the race detector, 132 MB without); 70 % for 2,000 types with names of 4 KB (8.3 MB: 73 MB); 60 % for one type with 99,999 members written as `{}` (300 KB: 95 MB) and for 200,000 variables written as `{}` (600 KB: 67 MB); 52 % for 1,600,000 values of enumerations (19 MB: 282 MB) | 3.6 GiB, of which 3.1 GiB are for the 256 MiB of the file; 1.3 GiB for a file of 64 MiB |
| What a `Snapshot` keeps | 1 MiB + 3 × bytes + 512 × types and members + 256 × variables + 128 × small parts | 84 % of the bound for 100,000 types (53.7 MB); 66 % for those long names (17.7 MB) and for 50,000 types with a member each (39.7 MB); 61 % for the values of enumerations (160 MB) | 1.04 GiB, of which 768 MiB are for the 256 MiB of the file |
| The manifest of an archive that `bootproject.Read` refuses before it decodes it, for the same reasons | What reading it out of the archive takes, as from a reader that does not say how much it has, and 256 KiB | 6.2 MB for a manifest of 3 MB | 68 MiB for a manifest of 32 MiB |
| All that `bootproject.Read` allocates for a manifest that it decodes | 512 KiB + 8 × bytes + 768 × files, directories and files that changed | 36 % of the bound for 10,000 files with names of 200 letters (2.7 MB: 10.8 MB); 24 % for 10,000 files written as `{}` (30 KB: 2.0 MB) | 286 MiB: a manifest has 32 MiB, 10,000 files, 10,000 directories and 20,000 files that changed at most |
| What an `Archive` keeps of its manifest | 2 × bytes + 256 × those entries | 30 % of the bound for the long names (2.4 MB) | 74 MiB. The files themselves are kept as they are, `bootproject.MaxBytes` at most, and reading each takes at most three times its bytes and 64 KiB |

The bounds are for every configuration that the tests run in: Go 1.26 and 1.27, darwin/arm64, linux/amd64, linux/arm64 and linux/386, with and without the race detector and the coverage of all packages. The measurements are sums of all allocations (`runtime.MemStats.TotalAlloc`) and what is in use after a collection (`HeapAlloc`); what is in use at one time lies between the two. The most that was measured is of the configuration where it was the most: `TestReadMemory` of `snapshot` and of `bootproject`, `TestRead` of `internal/exactjson`.

A `Recording` keeps 4 MiB and 16 times the bytes of its ADS messages at most, and making one allocates 4 MiB and 48 times the bytes of its file at most in all, most of it in lists that grow; for a `Recorder`, the file is the one that it would write, which is no larger than the recorder. With `capture.MaxFile` of 64 MiB that is 1.0 GiB kept and 3.1 GiB allocated in all. Half of what is kept is for the parts of sum commands and the subscriptions, which the table below limits, and half for the exchanges: a request without data has 32 bytes, and its exchange keeps about 290. `TestRecordingTakesMemoryOfItsSize` measures requests without data, samples of subscriptions that nothing asked for, and both together in three proportions, from a recorder and from its file. The most that is kept is 11.1 times the messages, for as many samples as requests (0.96 MB of messages in a file of 3.2 MB: 10.6 MB kept, 97 MB allocated); the most that is allocated is 42 times the file, for the report of a recorder with the race detector (130 MB at the default size), and 39 times without it (121 MB, and 952 MB for the largest recorder with 24.5 MB).

| Limit | Default | Set with | At the limit |
|---|---|---|---|
| Size of a file that `capture` reads | `capture.MaxFile` | fixed | `Read` returns an error |
| Frames that a `capture.Recorder` keeps | 4 MiB, up to `capture.MaxRecorder` | `capture.NewRecorder` | The oldest go, counted in `Quality.Dropped` |
| Parts of sum commands and subscriptions of a `Recording` | `capture.MaxItems`, and the memory that they take: 4 MiB and 8 times the bytes of the ADS messages, where a subscription counts as 512 bytes and a part as 96 | fixed | Left out, counted in `Quality.LeftOut`: the recording is not `Complete` |

The second bound is there because a sample takes 8 bytes of a frame, and a subscription many times that in a `Recording`. A recorder of 4 MiB that is full of samples for subscriptions without a request keeps about 73,000 subscriptions in its report. `TestItemsTakeMemoryOfTheRecording` measures a recording of 4.8 MB of messages with 600,000 such samples: 83,463 subscriptions are kept in 9.0 MB, under the bound of 42.7 MB for them. A recording with the requests of its subscriptions has room for all of them: a request and its answer are longer than a subscription counts for.

