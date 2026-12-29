# Testing

| Command | What it does | In CI |
|---|---|---|
| `make check` | What the pull request gate runs for the root module and `adsmqtt`. It leaves out fuzzing, cross-compilation, `make serial`, the interoperability tests and the run on arm64 | |
| `make test` | Every test without a build tag, with the race detector | Yes |
| `make e2e` | The client against the server on loopback TCP; part of `make test` | Yes |
| `make examples` | Builds the programs of [examples](examples/README.md) and runs their tests, which compare the output of each with a simulated device; part of `make check`. `make mqtt` and `make serial` do the same for theirs | Yes |
| `make test-386` | The tests of the three modules as linux/386, where `int` has 32 bits, without the race detector; needs a linux/amd64 host | Yes |
| `make test-large` | The tests of `snapshot` and `bootproject` with `ADS_LARGE_FILES_REQUIRED` set: files with as much as each limit allows, and with one more. Without the race detector; `GOOS` and `GOARCH` are those of the caller; needs 2 GiB of memory | Yes: on amd64, on arm64 and as linux/386 |
| `make test-slow` | The tests that have a clock or a connection, each package on a quarter of a processor (`SLOW_CPUS`), in Docker. A test does not depend on how fast the machine is: it waits for a signal and not for a time, a step that has to succeed has 30 s or more or is tried again with more time, and work is measured in time of the processor and not by the clock. | Yes |
| `make soak` | Client and server under load for `SOAKTIME` (2 minutes by default) in each of the three modules, with the race detector: see [Soak test](#soak-test) | Yes, for 10 seconds; 2 hours in the Nightly workflow |
| `make fuzz` | Every fuzz target for `FUZZTIME` (10 s by default) | Yes; 5 minutes each in the Nightly workflow |
| `make coverage-check coverage-pkg-check` | The coverage gates: 90 % in total, 80 % per package | Yes |
| `make cross` | Compiles for the supported platforms, 32-bit ARM included | Yes |
| `make mqtt` | Vet, lint, govulncheck, tests and the coverage gate of the module `adsmqtt`, against a broker in the test process; part of `make check` | Yes |
| `make serial` | The same for the module `adsserial`. Not part of `make check` | Yes |
| `make interop` | Against other implementations, in Docker | Yes, on amd64 and arm64; also every night |
| `make mqtt-interop` | The same for `adsmqtt`, with a broker, in Docker | Yes |
| `make captures-verify` | Traffic recorded from devices: checksums, decoding and replay, without a network; part of `make test` | Yes, on amd64 and arm64 |
| `make captures-extended` | The same with recordings that are not in the repository. Needs the network, tshark 5.0.1 and Docker. Wireshark also reads all recordings as they are, and has to find the same messages | Every night |
| `make captures-generate` | Makes `testdata/captures` again from the originals, and refuses to change what is there. Needs the same | No |

No test needs hardware.

Two variables change what a test does when something is missing:

- `INTEROP_REQUIRED`: when it is set, the interoperability tests fail without Docker or without the images. When it is not set, they are skipped. `make interop` and `make mqtt-interop` set it.
- `ADS_LARGE_FILES_REQUIRED`: when it is set, the tests that need the memory of the largest files run, on every platform, also where an address has 32 bits: `TestReadFileNearTheLimit` of `snapshot` reads a file of 248 MB, 92 % of `snapshot.MaxFile`, where an address has 64 bits, and one of 32.0 MB, 95 % of `snapshot.MaxFile32`, on every platform, and holds them to the bounds of [LIMITATIONS.md](LIMITATIONS.md#files-and-recordings) (the file near the default limits, and `TestReadFileWithAllThatTheDefaultLimitsAllow`, run without the switch); `TestValuesTakeWorkOfTheirText` reads its files whole, and not with a quarter of their elements; and `TestEveryLimitAtItAndOneOver` of `snapshot` and of `bootproject` also read a file of exactly `snapshot.MaxFile` bytes and values of exactly 64 MiB where an address has 64 bits, and an archive whose files have exactly `bootproject.MaxBytes`, each with one byte more as well. They need 2 GiB of memory to spare. When it is not set, these are skipped and say so, and with the race detector or with coverage, where reading takes many times as long, `TestReadMemory` of `snapshot` reads files with a sixteenth of what a file can have of each kind, `TestValuesTakeWorkOfTheirText` with a thirty-second part of its elements, against the same bounds, and `TestEveryLimitAtItAndOneOver` of `snapshot` leaves out the files with exactly the most of types, variables and small parts, which the runs without either read, and reads those at the default limits; without either `TestReadMemory` reads the whole ones in any case. `make test-large` sets it, and CI runs that on amd64, on arm64 and as linux/386.
- `ADS_INTEROP_ADAPTERS`: a list of adapters, separated by commas, in place of the references of `make interop` and `make mqtt-interop`. A test that needs one that is not in the list is skipped and says which; that is a choice, and no missing prerequisite, so `INTEROP_REQUIRED` does not make it fail. The adapter `otfabric` is this module in a container (`ads-interop-otfabric`). It has no pinned image: `ADS_INTEROP_OTFABRIC_IMAGE` has to name one, and a run fails without. It serves in place of Beckhoff's .NET image when that is not in the list. **A run of this module against `otfabric` compares the stack with itself. It is internal evidence, and no interoperability with an independent implementation.** The entries of `differences` are for the references; what `otfabric` does otherwise is in `own/go-ads/*.tsv` of ads-interop. The workflow **Self-interop** (`.github/workflows/self-interop.yml`) runs both suites this way against `ads-interop-otfabric:latest`, on amd64 and arm64. It is started by hand, is no required check, and pins nothing.
- `ADS_CAPTURES`: the directory with the recordings that are not in the repository. `make captures-extended` fetches them and sets it. Only the tests with the build tag `captures` read it, and they fail without the recordings.

### Soak test

`make soak SOAKTIME=2h` repeats rounds in which clients come, work and go, against a device that stays:

- `TestSoak` of `e2e`: six clients over TCP, one of them with TLS, read and write values, files and large blocks, call methods, subscribe, cancel requests and ask for names that are not there. Half of them lose the connection with handles, subscriptions and requests open. A session loses its connection in every round and goes on with its subscription.
- `TestSoakMQTT` of `adsmqtt`: four clients and a session on a broker that drops everybody in every round.
- `TestSoakSerial` of `adsserial`: a client on a line that loses frames and confirmations.

Every value that is read is compared with the one that was written. After each round nothing of the clients is left at the device, and there are no more goroutines and open files than after the first round. At the end, the median of the live heap in the last third of the rounds is at most 512 KiB above that in the first third. A leak that is smaller than that over the whole run is not found.

The run prints its seed; `ADS_SOAK_SEED` repeats the choices of a round, but not the timing. With `ADS_SOAK_REPORT`, a directory, each test writes a line of CSV per round: operations, heap, stacks, goroutines and files. The Nightly workflow keeps these files as the artifact `soak`. Its input `soaktime` makes a run longer, up to 5 hours.

`TestSoak` also runs in `make test`, for three rounds. The other two have the build tag `soak`, and `make soak` gives them the core of the same commit instead of the release that their `go.mod` names.

When a fuzz target fails, Go writes the input to `testdata/fuzz/<target>` in the directory of the package. Commit that file: every later `go test` runs it. The Nightly workflow keeps such inputs as the artifact `fuzz-failures`.

The constants of `adscodec` are compared with a copy of Beckhoff's `AdsDef.h` in [adscodec/testdata/beckhoff](adscodec/testdata/beckhoff/README.md). The Nightly workflow runs `make adsdef-upstream`, which compares that copy with Beckhoff's current file.

The files in [tmc/testdata](tmc/testdata/README.md) are `.tmc` files of public projects; the README there gives source and licence. `TestExpansion`, `TestAliasChain` and `TestBudget` check that a small file cannot take much memory, and `TestForgedNames` that a file cannot give a type the name of another one.

`TestMethodCallChecks` lets each request of a method call fail in turn, and `TestMethodCallOutcome` tries what a device can answer: the error always matches exactly one of the three outcomes.

`TestMethodRunsOnce` calls a method that counts how often it ran, and loses, cuts or changes the answer on the way. The count is 1 in each case, also an hour later.

`server/safety_test.go` has the cases in which a method could get something else than the client sent: addresses that only a flag tells about, types that are added later, and ambiguous names. The handlers fail the test when they run. The requests are also sent without the checks of the client.

`TestMethodCodec` compares inputs and results with [adscodec/testdata/methods](adscodec/testdata/methods/README.md), the output of an encoder that shares no code with this module.

`TestFileFaults` takes every operation that changes a file, and lets each of its requests fail in turn: lost before it is sent, carried out without an answer, refused, cut and so on. It compares what the error says with the files on the disk. `TestLargeFileMemory` moves 64 MiB with a small budget of memory. Other tests let the device report a success and store less, or something else. `TestFileHandlesReserved` has eight requests at a time for the last free handle, and looks whether the refused ones left their files alone.

`TestRestoreCut` of `snapshot` ends the connection at each request of a restore in turn, once before the device has it, and once after the device carried it out, so that only the answer is lost. It compares what the result says of each variable with what the device then has. `FuzzRead` checks that a file that is accepted is written the same again.

The test of the same name in `bootproject` does this for each request of a restore of files, and also looks for files that nobody named.

`internal/transaction/model` has model-based tests, a pattern for other protocols with states. They test the model in Go, not a PLC:

- A sequence of steps is a string of bytes, one byte for each step and its argument. Steps are requests, repeated and lost messages, late answers, cycles, online changes, crashes, restarts and changes of the generation.
- After every step, all invariants are checked against a separate account of what was assigned, and of the receipt each record was made for. It never uses the records or conclusions under test.
- `TestModelShort` runs every sequence of four steps, for 17 steps and four beginnings. `TestModelLong` runs 10,000 random ones with fixed seeds, each with its own choice of steps, and fails when an answer, a state or an outcome was never reached. `FuzzModel` uses the same bytes.
- A sequence that fails is shortened and printed with the names of its steps. Add it to the seeds of `FuzzModel`.

`TestConcurrent` runs requests, cycles and changes of the generation at the same time.

`internal/transaction/reference` is tested through `client`, over a network in memory: a lost answer that a second process settles with the stored receipt, online changes, restarts, full records, and four clients at once. Client and server are both from this module, so this is no evidence of interoperability.

`internal/transaction` is tested against that reference server, and for answers that break the contract against handlers of the test. Every check of a result also checks that its error matches exactly the outcome it stands for. `TestRandom` runs several clients with stored receipts, lost calls and answers, short time limits, online changes, restarts and ends of generations, and compares what they say with what the variables held after each cycle. `FuzzReceipt` reads stored receipts.

The interoperability tests have a second program, which shares no code with the model. `sameAnswers` gives both the same random requests and events and compares every answer. After each step it also compares the description, the values and how often they were assigned: the same values assigned twice would not show otherwise. In the end it asks for every identity that was ever sent, also the changed ones. A difference means that one of them is wrong, or that the record leaves something open. The first review of that program found three such cases.

The type tables in [adscodec/testdata/types](adscodec/testdata/types/README.md) were recorded from a TwinCAT 3.1.4026 runtime and from a TwinCAT CE 2.11 by another project, and from Beckhoff's .NET server. The README there gives source and licence.

## Levels

| Level | What runs | Where |
|---|---|---|
| Unit and codec tests | One package, with bytes or a scripted peer on the other side | next to the code, such as `adscodec`, `ams`, `tmc` and the `_internal_test.go` files |
| Internal end-to-end tests, in memory | The client of this module against its server or router, on `internal/pipe` in a `testing/synctest` bubble | `server`, `client`, and the modules `adsmqtt` (with a broker in the test process, in real time) and `adsserial` (a line in memory) |
| Internal end-to-end tests, on kernel sockets | The same on loopback TCP, UDP and a Unix socket, with bounded waits for conditions | `e2e`, `snapshot`, `bootproject`, `connect`, `discovery` |
| Own-stack container tests | This module in a container against itself | none in this repository: it has no workflow for that, and the levels above run without a container |
| Interoperability tests | Against independent implementations, in Docker | `interop`, and `make mqtt-interop`: see [Interoperability tests](#interoperability-tests) |
| Recorded traffic | Replays of what devices and tools of Beckhoff sent | `testdata/captures`: see [Recorded traffic](#recorded-traffic) |

Both ends of an internal end-to-end test are from this module, so it shows that they agree and what state each is in afterwards, and is no evidence of interoperability. These tests compare both sides: the bytes that the device has, what `Clients` and `Stats` of the server, the router, the client and the session say, the events, and the exact error. A write that fails is told to be not sent or of unknown outcome, and a handler that counts says whether that was true.

The table names the test files of this kind for each way to connect and each transport.

| Topology | TCP | Secure ADS | MQTT | Serial line |
|---|---|---|---|---|
| Client and server | `server/server_test.go`, `server/behaviour_test.go`, `server/cancel_test.go`, `server/release_test.go`, `server/typed_test.go`, `e2e/e2e_test.go` | `server/secure_test.go`, `server/transports_test.go`, `server/slow_test.go`, `e2e/sockets_test.go` | `adsmqtt/adsmqtt_test.go`, `adsmqtt/e2e_test.go` | `adsserial/adsserial_test.go`, `adsserial/table_test.go`, `adsserial/e2e_test.go` |
| Router with devices and programs of its machine | `server/router_test.go`, `server/local_test.go`, `server/slow_test.go` | `server/topology_test.go` | `adsmqtt/e2e_test.go` | `adsserial/e2e_test.go` |
| Several clients and devices at the same time | `server/topology_test.go` | `server/topology_test.go` | `adsmqtt/e2e_test.go`: one client and two devices, and several goroutines at one device | `adsserial/e2e_test.go`: one client and three devices; a line has one peer |
| Router that forwards to another machine | `server/forward_test.go`, `server/cancel_test.go`, `server/slow_test.go`, `e2e/sockets_test.go` | `server/session_test.go`, `e2e/sockets_test.go` | `adsmqtt/e2e_test.go` | `adsserial/e2e_test.go` |
| Registration at the router of the machine | `server/local_test.go`, `server/claim_test.go`, `e2e/sockets_test.go` on a Unix socket | does not apply: a program needs no TLS | does not apply | does not apply |
| Session that connects again | `client/session_test.go`, `server/session_test.go`, `e2e/sockets_test.go` | `server/secure_test.go`, `server/session_test.go` | `adsmqtt/adsmqtt_test.go` | `adsserial/adsserial_test.go`, `adsserial/e2e_test.go` |

`server/behaviour_test.go` is one table of cases that runs over TCP and both kinds of Secure ADS; `adsmqtt` and `adsserial` have a copy of it, and a test that fails when the copies differ.

## Recorded traffic

[testdata/captures](testdata/captures/README.md) has 16 recordings with 5,495 AMS messages and 32 discovery datagrams, among them all of a Beckhoff CX1020. The README there says where they are from, what was changed, what each test compares, and which differences are expected. The tests replay them in memory, against the client and the server.

They show how go-ads reads what a device sent, and that it sends what a tool of Beckhoff sent. They do not show what a device does with a request that nobody recorded, nor that the server means the same as a device: most of its answers in the replay are given to it. That is no test with a device. The README has [what each kind of test shows](testdata/captures/README.md#what-each-kind-of-test-shows), and how many messages are the same bytes when they are encoded again.

To add a recording: check its terms, take out what is personal or secret, and add it to `manifest.json`, or to `extended.json` when it cannot be distributed. The tests then fail until their numbers have it.

## Interoperability tests

`make interop` uses the published images of ads-interop v0.14.0, pinned by digest in `interop/interop_test.go`. A reference client that answers otherwise than expected needs an entry in `differences` in `interop/reference_test.go`. An entry names every case it is for and the whole outcome, for a write with all bytes of the device that changed. Each of those cases has to run and to differ in that way: a case that passes, does not run, or differs in another way fails the test. These variables name other images, for example the `:dev` images that the Makefile of ads-interop builds (target `images`): `ADS_INTEROP_<ADAPTER>_IMAGE`, with the name of the adapter in capitals and `_` for `-`, such as `ADS_INTEROP_BECKHOFF_DOTNET_IMAGE` or `ADS_INTEROP_AIOADS_IMAGE`. The tests use the Docker networks 10.214.0.0/24 to 10.217.0.0/24.

`make mqtt-interop` does the same for the module `adsmqtt`, with a broker: [INTEROPERABILITY.md](INTEROPERABILITY.md#ads-over-mqtt). It uses the images `ads-interop-beckhoff-dotnet-mqtt` and `ads-interop-aioads` of the same release. The same kind of variable names another image there, also `ADS_INTEROP_BECKHOFF_DOTNET_MQTT_IMAGE` and `ADS_INTEROP_MOSQUITTO_IMAGE`, and its networks are 10.218.x.0/24. `make mqtt` has the tests without Docker, against a broker in the test process.

## Time and goroutines

Tests of `client`, `server` and `internal/transport` run in a `testing/synctest` bubble on `internal/pipe`, a network in memory. Time limits are exact and take no real time, and a goroutine left at the end fails the test. The certificates of their tests come from `internal/testcert` and are valid from 1986 on, because a bubble starts in the year 2000. `e2e` runs on real TCP and `discovery` on real UDP, both on loopback; they use `internal/leakcheck`.

## Coverage policy

Coverage counts every package except `e2e`, `interop`, `internal/pipe`, `internal/leakcheck`, `internal/measure`, `internal/testcert`, `internal/simplc` and `internal/cmd`, which are test code and tools for it, and the programs of `examples`. `internal/capture`, which reads the recorded traffic, counts.

## Contract test matrix

Rows of the lifecycle and concurrency standards of otfabric/engineering. Long-lived types: `client.Client`, `client.Subscription`, `client.Session`, `client.SessionSubscription`, `server.Server`, `server.Router`.

| Row | Client | Server |
|---|---|---|
| L1 Close twice | `TestClose` | every test (`run`) |
| L2 Concurrent Close | `TestClose` | `TestLoad` (e2e): Close while clients close |
| L3 Close during a blocked read | `TestClose` | every test (`run`) |
| L4 Close during a write | `TestBlockedWrite` | `TestSlowClient` |
| L5 Close during a handshake | n/a: ADS has none. Dial is cancelled in `TestDialFails` | n/a |
| L6 Cancel a pending request | `TestCancelAndLateAnswer`, `TestCancelBetweenHandoverAndClaim`, `TestNotSentIsNeverSent` | n/a: the server sends no requests |
| L7 Late answer | `TestCancelAndLateAnswer` | n/a |
| L8 Answer after reconnect | `TestSession`, `TestSessionRepeatsNothing`, and "session" in `TestInterop` for samples | n/a |
| L9 Callback calls a method | `TestHandlers` | `TestReentrantAndRepeatedTimeouts` |
| L10 Callback calls Close | `TestHandlers` | `TestCloseWithHandlers` |
| L11 Slow callback | `TestDropOldestAlone`, `TestBlockedLogger` | `TestHandlers`, `TestBlockedEvents` |
| L12 Queue at capacity | `TestDropOldest`, `TestFailOnOverflow` | `TestSlowClient`, `TestBlockedEvents` |
| L13 Concurrent sessions | n/a: one connection | `TestLoad` (e2e), `TestSlowClient` |
| L14 Failure during start | `TestDialFails` | `TestNewRefused`, `TestAcceptErrors` |
| L15 Shutdown | `Shutdown` removes the subscriptions at the device: `TestSessionShutdownInSubscribe`. It does not drain: `Wait` waits for application code | `TestShutdown`, `TestShutdownCutShort`, `TestShutdownAndClose`, `TestShutdownIdle`, `TestShutdownRouter` |
| L16 Close racing reconnect | `TestSessionCloseInDial`, `TestSessionEnd` | n/a |
| C1 Callback blocks | `TestCloseWithBlockedHandler`, `TestDropOldestAlone` | `TestHandlers` |
| C2, C3 Callback calls the library | `TestHandlers` | `TestReentrantAndRepeatedTimeouts` |
| C4 Callback calls Close | `TestHandlers` | `TestCloseWithHandlers` |
| C5 Every slot occupied | n/a: a subscription has its own goroutine | `TestHandlers` |
| C6 Repeated timeouts | n/a: handlers have no time limit. Across reconnects of a session, `TestSessionUnfinishedConnections` | `TestReentrantAndRepeatedTimeouts`, `TestAuthorizerFails` |
| C7 Late result | n/a: handlers return nothing | `TestHandlers`, `TestLateChangeEvent`, `TestChangeEventAfterClose` |
| C8 Observer blocks or fails | `TestBlockedLogger` | `TestBlockedEvents` |
| C9 Store fails after a commit | n/a: nothing is stored | n/a |
| C10 Panic, `runtime.Goexit` | `TestHandlers`, `TestSessionHandler` | `TestHandlers`, `TestAuthorizerFails`, `TestEventFunctionPanics`, `TestReaderPanics`, `TestLoginFunctionFails` |
| C11 Close with an abandoned callback | `TestCloseWithBlockedHandler` | `TestCloseWithHandlers` |
| C12 Cost without a callback | `TestRequestAllocations` pins the allocations of a request with no logger and no recorder | `TestRequestAllocations` of package server: no events, no logger, no authorizer |

`discovery.Responder` has no connections, sessions or queues, so only these rows apply:

| Row | Test |
|---|---|
| L1 Close twice, L3 Close during a blocked read | `TestResponderLifecycle`, `TestResponderListen` |
| L15 Shutdown | `TestResponderShutdown`, `TestResponderShutdownCutShort` |
| C1 Callback blocks, C5 the slot occupied, C6 Repeated timeouts, C11 Close with an abandoned callback | `TestResponderHandlerIsLate`, `TestResponderLifecycle` |
| L14 Failure during start | `TestResponderListen`, `TestResponderIgnoresAndRefuses` |
| C8 Observer, C10 Panic | `TestResponderLog`, `TestAddRoute` |
| L10, C4 Callback calls Close or Shutdown | `TestResponderEndedByItsHandler` |

The transports in modules of their own are a `net.Conn` or a `net.Listener` under a client or a server, whose rows hold for them through `behaviour_test.go` of each module. Their own rows:

| Row | adsmqtt | adsserial |
|---|---|---|
| L1 Close twice, L3 Close during a blocked read | `TestEventsEndBeforeClose`, `TestServeEnds` | `TestEnds`, `TestListener` |
| L11 Slow callback, L12 Queue at capacity, C1, C8, C11 | `TestEventsAreIsolated`, `TestEventsEndBeforeClose`, `TestCloseWithEventsThatDoNotReturn` | It calls no function of the application but the logger, on a goroutine of its own (`TestLogAndMetrics`), which `Close` does not wait for (`TestCloseWithLoggerThatDoesNotReturn`) |
| L10, C4 Callback calls Close | `TestCloseFromEvents` | n/a |
| C10 Panic | `TestEventsAreIsolated` | n/a |
| L16 Close racing reconnect | `TestRecovery` | `TestSession` |

Every function of the application that the library calls, and how it is kept apart:

| Function | Goroutine | Time limit | A panic |
|---|---|---|---|
| `server.Handler`, `MethodHandler`, the services of the system | A handler slot of `Limits.Handlers` | `WithHandlerTimeout`; one that is late keeps its slot | Counted, `CodeDeviceError` to the client |
| `server.WithAuthorizer` | A handler slot | `WithAuthorizerTimeout`; refused when late | Counted and logged, refused |
| `server.WithEvents`, `server.WithLogger` | One of their own, behind a queue | None: what has no room is dropped and counted | Counted; the next event is delivered |
| `secure.Server.Login` | One of 8 places | 5 s, or half of the handshake | Refused |
| `discovery.RouteHandler` | One of its own, one at a time | `discovery.WithHandlerTimeout` | Counted and logged, refused |
| Handlers of `client.Subscription` and `client.SessionSubscription` | One for each subscription | None: `Close` does not wait for them, `Wait` does | The subscription ends with `ErrHandler` |
| `client.WithLogger` | One of its own, behind a queue | None: dropped and counted | Caught: that record is lost |
| `adsmqtt.Config.Events`, `Logger` | One for each connection to the broker, behind a queue | None: dropped and counted | Counted and logged; the next event is delivered |
