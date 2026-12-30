# ADR 0021: A device from a TwinCAT project, and Go code for it

- Status: Proposed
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
2. **What is not understood is listed, and no zero in silence.** A start value in another form, for a member that is not there, or out of the range of its type goes into a list with its name and the reason. A number may have a point or one comma as its decimal sign, and with both it is not understood.
3. The start value of a symbol goes before that of a member of its type, and that before the one of the type.

### The twin

4. **A new package `twin`** has a device made from a project: `twin.New(file, options)` gives a server with the start values. It uses the public API of `server`, and a program can go on with that server. The core stays without dependencies.
5. **Behaviour is Go code, called in a cycle.** `Every(period, func(*twin.Step) error)` is a task: it reads and sets values by name or as Go types. The values of one step appear together: a read, also a sum, sees all of them or none, which needs a new function in `server`. A step that fails or panics stops that task, and the twin says so.
6. **Simple behaviour needs no Go.** A scenario, in JSON, gives values a form over time: constant, steps, ramp, sine, toggle, counter, and noise with a seed. It gives methods fixed results and says when a fault comes. `adsctl serve` takes it beside `--project`.
7. **The same input gives the same run.** Time comes from a clock that a test can replace, noise needs a seed, and tasks that are due together run in the order in which they were added. So a scenario in CI does not fail once in a while.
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

10. A fault begins by a call, at a time, or at the nth request that it fits, and ends in the same way. An event tells of each, so that a test can check that the fault really came.
11. **Every fault is something that ADS can do.** Malformed frames are for the fuzz tests of this repository.

### Go code from the file

12. **A new package `tmcgen`** writes one Go file from a `tmc.File`: a struct for each structure with `ads` tags that have the names of the PLC, a named integer type with constants and `String` for each enumeration, and a typed name for each symbol:

    ```go
    speed, err := plc.MainMotorSpeed.Read(ctx, device)   // float64
    motor, err := plc.MainMotor.Open(ctx, types)         // *client.Variable[plc.Motor]
    ```

    A typed name is `client.Symbol[T]`, a new small type that calls the functions of ADR 0011.
13. **It adds no way around the checks.** The generated types are compared with the device when a symbol is opened. Code from another build of the project is refused before anything is sent.
14. **The same file gives the same code**, byte for byte: sorted, formatted, without a date or a path. So a change of the project is a diff that can be read.
15. **Names.** `ST_Motor` becomes `STMotor`, `bEnabled` becomes `BEnabled`: only what Go needs is changed, and no prefix is guessed away. When two become the same, that is an error with both names, and an option renames one.
16. What cannot be written after ADR 0011 (function blocks, unions, pointers) can only be read, and the comment of the type says so. A type without a known layout is left out and listed in the output.
17. By default the code has all symbols that the file has for ADS. A pattern chooses fewer, with the types that they need.
18. `adsctl generate go --project Plc.tmc` writes it, for `go generate`.

### The container

19. **One image, `ghcr.io/otfabric/adsctl`, from the repository adsctl**, with the released binary and nothing else: `serve`, for the CI of programs in any language. It runs without root, on amd64 and arm64, and has the version of adsctl as its tag, which is never replaced.
20. **It lets nobody in by itself.** As with `adsctl serve`, the clients are named with `--route`, or `--insecure-allow-any-client` is given. The documentation has a CI job with each.

## Not in it

- Execution of PLC code, physics, or a model of a machine.
- A recording as a server (O7). It can use the clock and the faults later.
- Typed method calls in the generated code, and code in other languages. They come when somebody has a use for them.
- NC, I/O and the services of the system in a scenario. A Go program has the functions of `server` for them.

## Tests

- Start values: each form in the three files, and the values that the published PLC sources of these projects have, where there are any. No device was at hand to compare with.
- The clients of ads-interop that others wrote read and subscribe to a twin with changing values, and call the method `Addition` of Beckhoff's .NET sample.
- Each fault with the client of go-ads: a write or method with an unknown outcome is never sent again. With independent clients, what they do is recorded, and is no error of ours.
- A scenario gives the same values and events in each of 100 runs, on a quarter of a processor too.
- Generated code: compared with a kept copy for the three files, compiled, vetted, and used against a twin of the same file. A twin of a changed file refuses it.
- Fuzz targets for start values, scenarios and names in the generator: any file that `tmc` accepts gives code that compiles, or an error.

## Steps

One release, v0.30.0, in three pull requests, so that each can be reviewed alone:

1. `tmc` with start values and methods, `client.Symbol`, and `tmcgen`.
2. `twin` with tasks and scenarios, and values that appear together.
3. Faults, and a guide "Test without a PLC".

Then adsctl with `generate go`, `serve --scenario` and the image, and the scenarios in ads-interop.

## Alternatives

- **Only more options for `adsctl serve`.** Go programs could not test with it in one process and with a clock of their own.
- **A script language for behaviour.** A dependency, or a language of our own. Go is there for what a scenario cannot say.
- **All of it in `server`.** It answers requests, and stays small when it does not know about time and scenarios.
- **Faults through a proxy between client and server.** It can cut and delay. It cannot restart a device, refuse one symbol, or know that a write took effect.
- **Generated code that decodes the bytes itself.** Faster, and wrong without an error when the device has another build.
- **The image in go-ads or ads-interop.** go-ads publishes no binaries, and the images of ads-interop are for its tests.
