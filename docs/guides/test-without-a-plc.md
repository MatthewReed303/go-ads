# Test without a PLC

A simulated PLC for a program in any language: it has the names, types and start values of a TwinCAT project, and its values change as you say. You need no TwinCAT and no controller. You need Docker, or Go 1.26 or later, to start it.

## Start it

There is a small project to begin with, a tank that fills and drains. The container image of [adsctl](https://github.com/otfabric/adsctl/blob/main/docs/container.md) has it:

```bash
docker run --rm --name plc -p 127.0.0.1:48898:48898 ghcr.io/otfabric/adsctl:0.24.0 \
  serve --listen 0.0.0.0:48898 --project /example/Tank.tmc --scenario /example/scenario.json \
  --project-writable --insecure-allow-any-client
```

It lets in every client that reaches the port, so publish that on `127.0.0.1` only. [Who gets in](https://github.com/otfabric/adsctl/blob/main/docs/container.md#who-gets-in) has the other ways, with Secure ADS among them. Another image tag is another version, and a tag is never replaced: in CI, [name its digest](https://github.com/otfabric/adsctl/blob/main/docs/container.md#in-ci) too.

The same with Go, from this repository:

```bash
git clone https://github.com/otfabric/go-ads
cd go-ads
go run ./examples/twin -serve -listen 127.0.0.1:48898
```

Both run until you press Ctrl+C, and are the same PLC:

| Your client needs | Value |
|---|---|
| IP address and TCP port | `127.0.0.1`, 48898 |
| AMS address of the PLC | `127.0.0.1.1.1`, port 851 |
| AMS NetID of its own | any: this example lets every client in |

## Read and write

This is Python with [pyads](https://github.com/stlehmann/pyads), on Linux or macOS:

```python
import pyads

pyads.open_port()
pyads.set_local_address("192.0.2.20.1.1")
plc = pyads.Connection("127.0.0.1.1.1", 851, "127.0.0.1")
plc.open()
print(plc.read_by_name("Main.fbTank.fLevel", pyads.PLCTYPE_LREAL))
plc.write_by_name("Main.nBatches", 7, pyads.PLCTYPE_UDINT)
print(plc.read_by_name("Main.nBatches", pyads.PLCTYPE_UDINT))
plc.close()
```

It prints the level, which is another one each time, and 7. Any client that connects to an address over TCP itself works the same way. A client that needs the AMS router of an installed TwinCAT, as some do on Windows, cannot reach the example without one.

## Say what the values do

[scenario.json](../../examples/twin/scenario.json) has all of it. Change the file and start the program again.

A value over time is a signal:

<!-- examples/twin/scenario.json -->
```json
    {"symbol": "Main.fbTank.fLevel", "form": "sine", "min": 20, "max": 80, "period": "60s"},
```

The forms are `constant`, `steps`, `ramp`, `sine`, `toggle`, `counter` and `noise`. Noise is the same in every run: it depends on its `seed`. What a client writes to such a symbol stays until the next cycle, 100 ms here. All other symbols keep what a client writes.

A method answers what the file says, whatever the client sends:

<!-- examples/twin/scenario.json -->
```json
    {"symbol": "Main.fbTank", "method": "Drain", "return": true}
```

And something goes wrong at a time that you know:

<!-- examples/twin/scenario.json -->
```json
    {"name": "tank busy", "kind": "refuse", "code": "0x708", "symbols": ["Main.fbTank#Drain"], "from": "20s", "until": "30s"},
    {"name": "slow network", "kind": "delay", "delay": "2s", "operations": ["read"], "from": "40s", "until": "50s"},
    {"name": "service", "kind": "stop", "from": "2m", "until": "130s"},
    {"name": "power cut", "kind": "restart", "from": "5m"}
```

After a restart the time begins at zero, so this one comes every five minutes. `Main.nBatches` is in `"persistent"` and keeps its value; all others have their start values again. The package documentation of [twin](https://pkg.go.dev/github.com/otfabric/go-ads/twin#Scenario) has every field. A name or a value that does not fit the project is an error before anything runs, and says which one.

## Use your own project

TwinCAT writes a `.tmc` file when it builds a PLC project, in the folder of that project. Put it and a scenario in a directory `plc`, add `-v "$PWD/plc:/plc:ro"` to `docker run`, and name `/plc/Plc.tmc` and `/plc/scenario.json`. With Go, put them in place of the two files of the example. A scenario with `{"version": 1}` alone is one: the PLC then has the start values of the project, and nothing changes but by a client.

The file has the names of your machine and its parts. Look at who can read a repository or a CI log before you put it there.

## In Go

A Go program needs no second process. [examples/twin](../../examples/twin/main.go) makes the PLC and the client in one, and moves the time itself: 50 seconds pass in a few milliseconds, with the same values in every run. A task in Go can also let one value depend on another, which a scenario cannot:

<!-- twin/example_test.go -->
```go
	if _, err := device.Every("tank", 100*time.Millisecond, func(s *twin.Step) error {
		level := twin.Get[float64](s, "Main.fLevel")
		if twin.Get[bool](s, "Main.bFill") {
			level += 0.5
		}
		twin.Set(s, "Main.fLevel", level)
		twin.Set(s, "Main.bFill", level < 3)
		return nil
	}); err != nil {
		log.Fatal(err)
	}
```

## What it does not show

- **It runs no PLC code.** Nothing happens because of the project but that it has these names, types and start values.
- It says whether your program works with these types and survives these faults. It does not say that your program works with your machine.
- Nothing here was compared with a running TwinCAT. [INTEROPERABILITY.md](../../INTEROPERABILITY.md) says what was tested, and with what.
- As started here, the simulated PLC has no encryption and no login: every client that reaches its address reads and writes everything. Keep it on `127.0.0.1` or in a network of its own.

Next: [Test connection failures and recovery](test-failures-and-recovery.md), or, for Go, [Generate type-safe Go code from TwinCAT projects](generate-go-code.md).
