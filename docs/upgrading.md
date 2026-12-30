# Upgrading

What to change in your code for each release that broke something, newest first. It is taken from the "Breaking" parts of [RELEASE.md](../RELEASE.md), which has the full notes and the reasons. A release that is not here needs no change.

Since v1.0.0 the API stays compatible ([ADR 0023](adr/0023-api-freeze.md#what-v100-promises)). A program on v0.30.0 or v0.31.0 needs no change for it. A name in the column "Before" is gone from the code: do not look for it in [API.md](../API.md).

Nested modules: `adsmqtt` v0.1.0 and `adsserial` v0.1.0 are the first releases of these modules, so nothing is to migrate.

## v0.30.0

- One connection holds at most a quarter of `server.Limits.Memory` for its subscriptions, and one source at most a half. One more is refused with `CodeNoMemory`. A device with few clients that subscribe to large values may need a higher limit.
- `tmc.Parse` gives a function block its methods that a client may call. `Types.Encode` refuses such a block as a whole, as it does with the types of a device: write its members one by one.

## v0.21.0

The server changed how it behaves. No signature changed.

- A symbol that is a part of another one shares its bytes. With `Main.motor` and `Main.motor.speed`, a write to one changes both. Before, `AddSymbol` gave the second one bytes of its own.
- `AddSymbol` refuses such a member when its type or size is not that of the member in the structure, when the type of the structure has no such member or is not described, and when the structure is added after its member. `AddSymbols` takes both in any order.
- The innermost symbol decides whether clients can write a byte. A read-only member stops a write to its structure as a whole.
- A name with a method stands for the same instance for good. A call with an old handle never gets 0x711 for another one.

What to do: add the structure before its members, or use `AddSymbols`. Check tests that expected a member with a value of its own.

## v0.19.0

| Before | Now |
|---|---|
| `MethodCodec.EncodeResult(returned, outputs)`, `DecodeResult(b)` | `EncodeResult(inputs, returned, outputs)`, `DecodeResult(inputs, b)`. Pass the encoded inputs, or nil for a method where `Counted` is false |
| An `EnumValue` compared with `==` | It has attributes now. Compare name and value |
| A handler for index group 0x4020, 0x4021 or 0x4025 | The server answers these itself. Use `Server.AddArea` |

## v0.18.0

| Before | Now |
|---|---|
| `adscodec.SystemState.Flags` is a `uint16` | An `adscodec.SystemFlags`: convert it, or use its methods `Names` and `Starts` |
| `adscodec.RouteEntry.Flags` and `RouteFlagTemporary` are a `uint32` | An `adscodec.RouteFlags`, with a method `Names` |

A constant without a type compiles as before.

The server also behaves differently:

- Handles, subscriptions and open files belong to the AMS address of a client, and no more to its connection. Clients that share a connection cannot use or release those of each other. A client that changes its address in one connection loses sight of its handles.
- `server.Limits.Clients` is new: 1024 addresses that use a device, and a quarter of them on one connection.

## v0.17.0

One generic API replaces the untyped functions of `client`. With `any` as the type, values, checks and errors are the same as before.

| Before | Now |
|---|---|
| `d.ReadValue(ctx, name)` | `client.Read[any](ctx, d, name)` |
| `d.WriteValue(ctx, name, v)` | `client.Write[any](ctx, d, name, v)` |
| `d.ReadTyped(ctx, types, name)` | `client.Read[any](ctx, types, name)` |
| `d.WriteTyped(ctx, types, name, v)` | `client.Write[any](ctx, types, name, v)` |
| `d.OpenTyped(ctx, types, name)` | `client.Open[any](ctx, types, name)` |
| The type of a typed handle | `*client.Variable[any]` |

- `client.Read` and `client.Write` with a `Device` read the type table when the symbol needs it. Before, a structure gave `adscodec.ErrUnsupportedType`.
- Better than `any` is the type itself, such as `client.Read[int16]`. A type that cannot hold every value of the symbol is refused with `adscodec.ErrMapping`.
- Update to v0.17.1 or later: in v0.17.0, `ReadMany` could return zeros as values.

## v0.10.0

- **Dates and times are no numbers any more.** `TIME`, `LTIME`, `TIME_OF_DAY` and `LTIME_OF_DAY` are read as `time.Duration`. `DATE`, `DATE_AND_TIME`, `LDATE` and `LDATE_AND_TIME` are read as `time.Time`, in UTC, which shows the clock of the device. Migrate code that expects a `uint64`, also in structures and arrays.
- A write takes these types, and numbers as before. It fails with `adscodec.ErrValue` when the type cannot hold the value exactly.
- What does not fit is still given as its number: see the notes of the release for the four cases.
- `Append` of `adscodec.DataType` and `Symbol` writes the GUID, when it is not zero.
- The server collects samples for the maximum delay that a client asks for, up to 4 KiB in a frame. Before, it sent each at once.

## v0.9.0

- A write of a number outside the bounds of a subrange fails with `adscodec.ErrValue`. When the bounds in the name of the type are not numbers, it fails with `adscodec.ErrUnsupportedType`.
- A `STRING` with the attribute `TcEncoding := 'UTF-8'` is read and written as UTF-8. Before, it was Latin-1. Text that is not ASCII is an error when the encoding is not clear, or when it is not valid UTF-8. To convert the bytes of a symbol yourself, use `adscodec.Types.DecodeSymbol` in place of `Types.Decode`, which knows only the type.
- A value of a type that extends another one has the inherited members. A write needs them. When the table does not describe the type that is extended, a read and a write fail with `adscodec.ErrUnsupportedType`.
- A program change makes every `client.Types` of the device stale that was read before.
- `adscodec.Symbol`, `DataType` and `Parameter` have a field with a slice. `==` does not compile for them any more, and neither does a literal without field names. The same holds for values of the handle types of `client`. Pointers to them, which the client returns, compare as before.
- `Append` of `adscodec.DataType` and `Symbol` writes the attributes, and fails for those that could not be read.

## v0.7.0

- A `Handle` does not convert values any more. Its four methods for typed and untyped values are removed. Open the symbol with its types instead. Since v0.17.0 that is `client.Open`: see above.
- The functions of a `Device` that convert values check the revision of the program. When the program changed, they return `client.ErrStaleTypes`, and no value, and nothing is written.
- They need a device that gives its symbol version. With one that answers 0x701, 0x702 or 0x704 to that, they fail. A `Handle` with `adscodec.DecodeValue` and `adscodec.EncodeValue` works there, without that protection.
- A `client.Types` becomes stale for good when anything that uses it finds that the program changed. `Types.Check` and every handle with it then fail with `client.ErrStaleTypes` and send nothing. Read the types again.

## v0.3.0

- Package `interop`, which supports the tests of this module: `Symbol.Data` is now `Fixture.Data`. No other package is affected.
