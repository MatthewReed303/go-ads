# Test connection failures and recovery

How a client behaves when the PLC refuses, is silent, or goes away in the middle of an answer, as a test that runs in CI. A simulated PLC does these things when you ask it to, and the test needs no pauses and no luck.

## What can go wrong

| Kind in Go | In a scenario | What happens | What the client can know |
|---|---|---|---|
| `server.FaultRefuse` | `refuse` | An error code, and nothing is done | Not done |
| `server.FaultDelay` | `delay` | Done, and the answer comes late | Unknown, when it stopped waiting |
| `server.FaultSilence` | `silence` | Nothing is done, no answer | Unknown |
| `server.FaultLoseAnswer` | `lose answer` | Done, no answer | Unknown |
| `server.FaultDisconnect` | `disconnect` | Nothing is done, and the connection ends | Unknown |
| `server.FaultCutAnswer` | `cut answer` | Done, and the connection ends in the answer | Unknown |
| `Twin.Stop`, `Twin.Start` | `stop` | The PLC is in Stop, and values stand still | Its state |
| `Twin.Restart` | `restart` | Start values, but for persistent ones. Connections end | Handles and subscriptions are gone |
| `Twin.OnlineChange` | | Another project. What is the same stays | Types can be others |

**Silence and a lost answer look the same to a client, and only one of them did something.** That is the case to test first. A client that sends such a write again is right for a set point and wrong for "start one more".

## The code to test

This part of a client sets a number, and tries until it is set. When it does not know, it reads before it writes again:

<!-- examples/internal/recovery/recovery.go -->
```go
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return err
		case errors.Is(err, client.ErrOutcomeUnknown): // it may have been done: set looks first
		case errors.Is(err, client.ErrNotSent): // no connection
		case errors.Is(err, adscodec.CodeBusy): // refused for now
		default: // refused for good
			return err
		}
```

A `client.Session` connects again by itself. It never sends a request again: that is for your code to decide, as here.

## The test

It makes the PLC in the same process, from the project in [examples/twin](../../examples/twin/README.md), and gives it one fault at a time:

<!-- examples/internal/recovery/recovery_test.go -->
```go
	faults := []twin.Fault{
		{Name: "busy", Kind: server.FaultRefuse, Code: adscodec.CodeBusy, Times: 2},
		{Name: "no answer", Kind: server.FaultSilence, Operations: writes, Times: 1},
		{Name: "answer lost", Kind: server.FaultLoseAnswer, Operations: writes, Times: 1},
		{Name: "answer late", Kind: server.FaultDelay, Delay: time.Second, Operations: writes, Times: 1},
		{Name: "connection lost", Kind: server.FaultDisconnect, Operations: writes, Times: 1},
		{Name: "connection lost in the answer", Kind: server.FaultCutAnswer, Operations: writes, Times: 1},
	}
```

After it, the test asks the PLC and not the client what the value is:

<!-- examples/internal/recovery/recovery_test.go -->
```go
			if n := inPLC(t, plc); n != 7 {
				t.Errorf("the PLC has %d", n)
			}
			if n := plc.FaultCount(f.Name); n != uint64(f.Times) {
				t.Errorf("the fault happened %d times", n) // or the test shows nothing
			}
```

The second check matters as much as the first. A fault that never happened, because of a name or an operation that does not fit, gives a green test.

[The whole test](../../examples/internal/recovery/recovery_test.go) also has a restart, and a refusal that must not be tried again.

## Which requests

A fault is for every request, or for fewer: `Symbols` and `Operations` say for which, `Source` for which client, `From` and `Until` when, and `After` and `Times` for how many requests of each client. To open a handle is a read, also when a write follows.

`After: 5, Times: 1` is the sixth request. Prefer a symbol and an operation where you can: a client that sends one request more in its next version would then meet the fault somewhere else.

## Keep it the same in every run

- **Make the fault do the waiting, not a pause.** A test that sleeps, and then expects something, fails on a slow machine.
- `twin.Options.Simulated` stops the clock of the PLC. It moves in `Twin.Advance` alone, so a fault with `From: time.Minute` begins when the test says so.
- A client has a real clock. A delay of an answer, a timeout of a request and a wait before the next connection pass in real time, also then. Make them short in the client under test, and allow the whole of it much more time than it needs.
- To see that a client gives up at the right time, let the event of the fault tell the test that it happened (`twin.Options.Events`), as [examples/twin](../../examples/twin/main.go) does.

## A client in another language

Put the faults in a [scenario](test-without-a-plc.md#say-what-the-values-do), with `"times"` and `"operations"` as above, and start the simulated PLC beside the tests. In real time, use `"after"` and `"times"` rather than `"from"` and `"until"`: a count does not depend on how fast the machine is.

## What it does not show

These are faults of a request and of a connection over TCP. No packets are lost, no router stands between, and the simulated PLC did not learn from a TwinCAT how it behaves under them. What a device does in the same place can differ: [LIMITATIONS.md](../../LIMITATIONS.md) says what is known.
