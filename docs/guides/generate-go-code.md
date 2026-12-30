# Generate type-safe Go code from TwinCAT projects

Go code for the types and symbols of a PLC project, from the `.tmc` file that TwinCAT writes when it builds the project. A name that is not there, or a wrong type, then does not compile.

## What you get

For a structure and a symbol of it, the code has this:

<!-- examples/typed/internal/tank/tank.go -->
```go
// STTankSettings is ST_TankSettings.
type STTankSettings struct {
	FLow     float64       `ads:"fLow,type=LREAL"`
	FHigh    float64       `ads:"fHigh,type=LREAL"`
	TTimeout time.Duration `ads:"tTimeout,type=TIME"`
	SName    string        `ads:"sName,type=STRING(19)"`
}
```

<!-- examples/typed/internal/tank/tank.go -->
```go
	MainStSettings                  = client.NewSymbol[STTankSettings]("Main.stSettings", "STRUCT")
```

and a program says:

<!-- examples/typed/main.go -->
```go
	settings, err := tank.MainStSettings.Read(ctx, types)
	if err != nil {
		return err
	}
	settings.FHigh = 90
	if err := tank.MainStSettings.Write(ctx, types, settings); err != nil {
		return err
	}
```

An enumeration is a type with a constant for each name. A function block can be read, and has no `Write`: that is an error of the compiler, not of the PLC.

## Make it

With [adsctl](https://github.com/otfabric/adsctl/blob/main/docs/commands.md#generate-go) v0.24.0 or later it is one command, and nothing to copy:

```bash
adsctl generate go --project Plc.tmc --out plc/plc.go
```

Without it, a program of your own does the same. [examples/typed/gen](../../examples/typed/gen/main.go) reads the file, calls `tmcgen.Generate`, and writes the code. Copy it, and let `go generate` run it:

<!-- examples/typed/main.go -->
```go
//go:generate go run ./gen -in ../twin/Tank.tmc -package tank -out internal/tank/tank.go
```

The same file gives the same code, byte for byte. Keep the code in your repository, and let a test say when it is old:

<!-- examples/typed/main_test.go -->
```go
	if !bytes.Equal(b, code.Source) {
		t.Error("internal/tank/tank.go is not the code of the project: run go generate")
	}
```

**Look at what was left out.** `Code.Omitted` lists what has no code, such as interfaces, with the reason. The program above prints it.

`Options.Symbols` takes patterns such as `Main.*`, for a program that needs a few names of a large project. `Options.Rename` gives a Go name where two names of the PLC would be one in Go.

## When the PLC is another one

The client compares the types with those of the device each time it opens a symbol. Where they differ, it returns `adscodec.ErrMapping` before it reads or writes a value, and says what differs. That is so for another length of a text, other bounds of an array or a range, another member, and other names of an enumeration.

That the types fit does not say that the device runs this build of the project, or that a value still means the same. Make the code again whenever the project was built with changes in its types.

## Try it without a PLC

`go run ./examples/typed` serves the project as a simulated device and uses the code with it. [Test without a PLC](test-without-a-plc.md) says how to give that device values that change.
