# ADR 0021: A device from a TwinCAT project, and Go code for it

- Status: Accepted (maintainer, 2026-12-30), with amendments to points 1 to 3, 5 to 8, 10, 13, 16, 19 and 20, and with "Limits" and "What survives"
- Date: 2026-12-30

## Context

Whoever writes a program for a PLC often has no PLC: it is in a plant, or does not exist yet, and a CI job never has one. The `.tmc` file of the project is there as soon as somebody builds it.

`tmc.Parse` and `Server.AddSymbols` make a server from it since v0.21.0, and `adsctl serve --project` does the same without Go. It has the names, types and sizes, and that is where it ends: every value is zero, nothing changes unless a client writes, no method answers, and nothing fails. A program that was only tested against that was tested for the best case.

On the other side, a Go program writes its structs by hand ([ADR 0011](0011-values-as-go-types.md)). They are compared with the device when a symbol is opened, so a mistake is found at the first start. The compiler could find it earlier, and nobody would have to type 40 members.

The three `.tmc` files in `tmc/testdata` have two things that `tmc` does not read:

| In the file | Example | Today |
|---|---|---|
| Start values, of symbols, members and types | `<Default><Value>1234</Value>`, `<Bool>true</Bool>`, `<String>hallo</String>`, and a list of `<SubItem>` with `.iMajor` or `[0]` | Left out |
| Methods that a client may call | `<Name RpcEnable="plc" VTableIndex="4">`, with the direction of each parameter | Left out |

One start value of an `LREAL` is written `1,23`, with a comma.

## Decision

### What the file says

1. **`tmc` reads start values and methods.** `File` gets the start values as bytes for `Server.SetValue`, and `DataType.Methods` those with `RpcEnable`. A method without it cannot be called over ADS and is left out.
2. **What is not understood is listed, and no zero in silence.** Each start value that is not used gets an entry with the symbol, the member, the text of the file and one reason: a form that is not known, a member that is not there, a type that does not fit, out of range, or a text that is too long. A number may have a point or one comma as its decimal sign; with both, or with more than one, it is not understood. A symbol with such an entry has its other start values, and a zero where the entry is.
3. **Which start value counts:** that of the symbol, else that of the member in the structure that has it, else that of the type of the member, else zero. It is decided for each elementary value on its own, so a symbol that gives one member leaves the others to their types. Values of a scenario or a program come after all of these.

### The twin

4. **A new package `twin`** has a device made from a project: `twin.New(file, options)` gives a server with the start values. It uses the public API of `server`, and a program can go on with that server. The core stays without dependencies.
5. **Behaviour is Go code, called in a cycle.** `Every(period, func(*twin.Step) error)` is a task: it reads and sets values by name or as Go types. **What a step sets is applied at its end, all of it or nothing.** A read, a sum of reads and the samples of one cycle see the state before the step or the one after it, and never a part. That needs a new function in `server`, which checks every value before it changes the first. A step that returns an error, panics or ends its goroutine applies nothing, and its task does not run again until the program starts it. An event has the reason, and the other tasks go on. A step that takes longer than its period is not run twice at once: the periods that it missed are left out and counted. After its time budget its context ends, and what it sets afterwards is not applied.
   A client can write while a step runs. What the step sets goes over it, and what it does not set stays as the client wrote it.
6. **Simple behaviour needs no Go.** A scenario, in JSON, gives values a form over time: constant, steps, ramp, sine, toggle, counter, and noise with a seed. It gives methods fixed results and says when a fault comes. **A method that is declared and has neither a handler nor a result is refused** with `CodeServiceNotSupported`, as in `server`: nothing makes up a result. `adsctl serve` takes it beside `--project`.
7. **Two kinds of time.** In *simulated time* a test moves the clock, tasks that are due together run in the order in which they were added, and noise has a seed. The values after each step and the order of the events are then the same in every run. In *real time*, as in `adsctl serve`, the values are a function of the time since the start, but which of them a client sees depends on when it asks, and two clients can come in any order. Only the first is called deterministic.
8. **A twin is no PLC.** It runs no PLC code, and does not derive behaviour from a project. Its device name says that it is simulated, unless the program sets another.

### Faults

9. **Faults are what a client has to survive in a plant**, by name, for a symbol, a pattern or the whole device:

   | Fault | What the client sees |
   |---|---|
   | Refused | An ADS error of choice |
   | Slow, or silent | An answer late, or never |
   | **Done, and the answer lost** | A write or a method that took effect, with a timeout |
   | Connection lost | It ends, at once or in the middle of an answer |
   | Stop | ADS state Stop, and later Run |
   | Restart | Handles and subscriptions are gone, persistent values stay, all others have their start values |
   | Online change | A second `.tmc` file: new layouts, another version of the symbol table |

10. A fault begins by a call, at a time, or at the nth request that it fits, and ends in the same way. An event tells of each, so that a test can check that the fault really came. In real time "the nth request" is counted for one client, so that others do not change it.
11. **Every fault is something that ADS can do.** Malformed frames are for the fuzz tests of this repository.

### Go code from the file

12. **A new package `tmcgen`** writes one Go file from a `tmc.File`: a struct for each structure with `ads` tags that have the names of the PLC, a named integer type with constants and `String` for each enumeration, and a typed name for each symbol:

    ```go
    speed, err := plc.MainMotorSpeed.Read(ctx, device)   // float64
    motor, err := plc.MainMotor.Open(ctx, types)         // *client.Variable[plc.Motor]
    ```

    A typed name is `client.Symbol[T]`, a new small type that calls the functions of ADR 0011.
13. **The generated code has to fit the device, and does not prove which build it runs.** The checks of ADR 0011 and the revision of the program are used, and no others are invented:
    - Before a value is read or written, the generated type is compared with the type table of the device. Requests for that table come before a refusal; the read or write of the value does not.
    - The generated types also carry what a Go type alone cannot say: names and values of an enumeration, both bounds of an array, the length and encoding of a text, and the range of a subrange. A difference there is refused as well, since the same number could mean something else.
    - After a restart, an online change or a new connection it is compared again.
    - **A project that changed and still fits is accepted**: a new symbol, a moved member, another type that is not used. For a structure that is read and not written, `partial` accepts more members.
    - A device gives no identity of its build that could be verified. The documentation says "fits", and not "the same build".
14. **The same file gives the same code**, byte for byte: sorted, formatted, without a date or a path. So a change of the project is a diff that can be read.
15. **Names.** `ST_Motor` becomes `STMotor`, `bEnabled` becomes `BEnabled`: only what Go needs is changed, and no prefix is guessed away. When two become the same, that is an error with both names, and an option renames one.
16. What cannot be written after ADR 0011 (function blocks, unions, pointers) can only be read. Their typed name is a `client.ReadOnlySymbol[T]`, which has no `Write`, so the compiler finds the mistake; the checks at run time stay for all others. Read-only by the flags of the symbol is only known to the device, and is checked there. A type without a known layout is left out and listed in the output.
17. By default the code has all symbols that the file has for ADS. A pattern chooses fewer, with the types that they need.
18. `adsctl generate go --project Plc.tmc` writes it, for `go generate`.

### The container

19. **One image, `ghcr.io/otfabric/adsctl`, from the repository adsctl.** It is a product for users, apart from the image of ads-interop, which is a tool for our own tests.
    - The binary of the release and nothing else, for Linux on amd64 and arm64, built the same way each time, from a base with a pinned digest.
    - The tag is the version of adsctl and is never replaced; the notes have the digest.
    - No root, no shell, and it works with a read-only file system. The project and the scenario are read-only files.
    - A readiness check, `adsctl serve --check`, for `HEALTHCHECK` and for a job that has to wait. SIGTERM ends it in order.
20. **It lets nobody in by itself.** As with `adsctl serve`, the clients are named with `--route`, or `--insecure-allow-any-client` is given. The documentation has CI jobs with a pinned digest, and says that **a route is no authentication**: an AMS NetID and an address are claims. Only Secure ADS proves who a client is, and there is an example with it too.

### What survives

| | Restart | Online change |
|---|---|---|
| Persistent values | Stay, when the type is the same | Stay, when the type is the same |
| Other values | Start values | Stay, when name and type are the same; otherwise the start values of the new project |
| Handles | Gone | Those of symbols that are the same stay; the others are refused as invalid |
| Subscriptions | Gone, and so is the connection | As the handles. One that ends tells its client |
| Version of the symbol table | Another | The same; `OnlineChangeCnt` of `_AppInfo` counts (corrected, see below) |
| Tasks | Begin again, with the clock at zero | Go on. One whose symbols are gone or have another type stops, with an event |
| Methods | Handlers stay | Handlers stay where the signature is the same; the others are refused |
| Faults | Those that a program set stay | Stay |

Correction of 2026-12-30: this table had another version of the symbol table after an online change. Beckhoff documents that the version (index group 0xF008) stays, and that `TwinCAT_SystemInfoVarList._AppInfo.OnlineChangeCnt` tells the change. The twin does that.

"The same type" means the same layout and the same meaning, as in point 13. No type is converted. What the pinned references and recordings show of a real online change goes before this table where they differ, and it is a model of the twin and no claim about TwinCAT.

### Limits

21. Every input has a limit with a default, an error of its own, and a test at the limit and one over it that measures memory and work: start values and methods of a project (within those of `tmc` for memory), the size of a scenario, its signals, steps and faults, tasks and values that one step sets, waiting events, symbols and names in generated code, and the size of the file that is written.
22. A step runs outside the locks of the server and has a budget of time. A twin has a `Close` that waits for its tasks, and leaves no goroutine, timer or connection behind.

## Not in it

- Execution of PLC code, physics, or a model of a machine.
- A recording as a server (O7). It can use the clock and the faults later.
- Typed method calls in the generated code, and code in other languages. They come when somebody has a use for them.
- NC, I/O and the services of the system in a scenario. A Go program has the functions of `server` for them.

## Tests

- Start values: each form in the three files, and the values that the published PLC sources of these projects have, where there are any. No device was at hand to compare with.
- The clients of ads-interop that others wrote read and subscribe to a twin with changing values, and call the method `Addition` of Beckhoff's .NET sample.
- Each fault with the client of go-ads: a write or method with an unknown outcome is never sent again. With independent clients, what they do is recorded, and is no error of ours.
- In simulated time a scenario gives the same values and events in each of 100 runs, on a quarter of a processor too.
- Clients that read, read sums and subscribe while steps change several values at once never see a part of a step. A step that fails at any point changes nothing.
- Each cell of "What survives", and each limit.
- Generated code: compared with a kept copy for the three files, compiled, vetted, and used against a twin of the same file. Twins of changed files refuse it before a value is read or written, for each kind of difference in point 13, and accept each change that fits.
- Fuzz targets for start values, scenarios and names in the generator: any file that `tmc` accepts gives code that compiles, or an error.

## Steps

One release, v0.30.0, in three pull requests, so that each can be reviewed alone:

1. `tmc` with start values and methods, `client.Symbol`, and `tmcgen`.
2. `twin` with tasks and scenarios, and values that appear together.
3. Faults, and three guides: "Test without a PLC" for any language, "Go code from a TwinCAT project", and "Test lost connections and recovery".

Then adsctl with `generate go`, `serve --scenario` and the image, and after that the tests with independent clients in ads-interop and the matrix.

**The first thing a new user runs** is an example that is there already: a small `.tmc` file and a scenario that may be passed on, in the repository and in the image. No TwinCAT is needed for it. The file is written for this purpose, and its README says that TwinCAT did not make it.

## Alternatives

- **Only more options for `adsctl serve`.** Go programs could not test with it in one process and with a clock of their own.
- **A script language for behaviour.** A dependency, or a language of our own. Go is there for what a scenario cannot say.
- **All of it in `server`.** It answers requests, and stays small when it does not know about time and scenarios.
- **Faults through a proxy between client and server.** It can cut and delay. It cannot restart a device, refuse one symbol, or know that a write took effect.
- **Generated code that decodes the bytes itself.** Faster, and wrong without an error when the device has another build.
- **The image in go-ads or ads-interop.** go-ads publishes no binaries, and the images of ads-interop are for its tests.
