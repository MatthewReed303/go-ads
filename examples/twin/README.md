# A tank

A small TwinCAT project to try things with, and what happens in it.

- [Tank.tmc](Tank.tmc) describes the types, the symbols and one method of a PLC project. **It was written by hand for go-ads. TwinCAT did not make it**, and there is no PLC program behind it. It has the same form as the files that TwinCAT makes, and is short enough to read. It says nothing about how TwinCAT lays out or names things. Files of real projects are in [tmc/testdata](../../tmc/testdata/README.md).
- [scenario.json](scenario.json) says what the values do: the level goes up and down, a method answers, and four things go wrong.
- [main.go](main.go) serves both.

You may use and change all of them, under the [licence](../../LICENSE) of this repository.

```bash
go run ./examples/twin                                  # moves the time by itself, and shows what a client sees
go run ./examples/twin -serve -listen 127.0.0.1:48898   # runs until it is interrupted, for any ADS client
```

[Test without a PLC](../../docs/guides/test-without-a-plc.md) begins here.
