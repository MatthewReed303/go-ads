# ADR 0011: Values of the PLC as Go types

- Status: Accepted (maintainer, 2026-12-27)
- Date: 2026-12-27

## Context

A value of the PLC came as `any`, and a structure as `map[string]any`. The application converted each member itself, and a misspelt name or a wrong type showed when the program ran. The .NET packages, tcads-rs and in part pyads and AdsLib fill a structure of the language. AdsLib and pyads copy bytes over a layout that the caller wrote by hand, and nothing compares it with the device.

go-ads has the type table, a check for program changes, and a codec that refuses what it cannot write safely ([ADR 0006](0006-remote-method-calls.md), point 6). The mapping can use all three. No new bytes go over the wire.

The types and sizes are those of Beckhoff's [data types](https://infosys.beckhoff.com/content/1033/tc3_plc_intro/2529388939.html) and of the type table of the device.

Before v1.0.0 the API may change where that makes it simpler. So there is one way to access a value by name, and not an old and a new one.

## Decision

### Interface

1. Three generic functions replace `ReadValue`, `WriteValue`, `ReadTyped`, `WriteTyped`, `OpenTyped` and `TypedHandle`. They are functions, because a method in Go 1.26 cannot have a type parameter:

   ```go
   type Motor struct {
       Speed float64
       On    bool `ads:"bEnabled"`
       Steps [4]int16
   }

   speed, err := client.Read[float64](ctx, plc, "Main.motor.speed")
   err = client.Write(ctx, types, "Main.motor", motor)

   v, err := client.Open[Motor](ctx, types, "Main.motor")
   motor, err = v.Read(ctx)
   err = v.Write(ctx, motor)
   ```

   With `any` as the type they give and take what the untyped functions did. Tools such as adsctl need that, because they do not know the types when they are compiled.

2. The second argument is a `Source`: the `*Types` that the application keeps, or the `*Device`. A device reads what the symbol needs for this one call: nothing for an elementary type, and the type table for others. `Types` belongs to its device, so the two can no longer be mixed up.

3. The codec has the mapping without a connection. `adscodec.Bind` takes a table, a symbol and a Go type, and returns what converts between them. `Variable.Subscribe` uses it for samples.

### Checked before anything is sent

4. The Go type is compared with the type table when the symbol is opened. A type that does not fit is refused then, with `ErrNotSent` and `adscodec.ErrMapping`. The error names the path of each member that does not fit, up to ten. No value has to be there for it, so a mistake shows at the first start and not with the first large number.

5. The memory of a Go struct is never laid over the bytes, and `unsafe` is not used. Each member is found by its name in the table and converted at the offset that the device says. So the order of the fields, padding and `pack_mode` do not matter.

### What fits

6. A Go type fits when it can hold **every** value of the PLC type:

   | PLC | Go |
   |---|---|
   | `BOOL`, a single bit | `bool` |
   | Integers, `BYTE` to `LWORD` | An integer type that has the whole range. `UINT` fits `uint16` and `int32`, and not `int16`. `int` and `uint` count as 32 bits, so that a program does not depend on its platform |
   | `REAL` | `float32`, `float64` |
   | `LREAL` | `float64` |
   | `STRING`, `WSTRING` | `string` |
   | `TIME`, `LTIME`, `TIME_OF_DAY`, `LTOD` | `time.Duration`, or an unsigned integer for the number |
   | `DATE`, `DATE_AND_TIME`, `LDATE`, `LDT` | `time.Time` in UTC, or an unsigned integer for the number |
   | An enumeration, a subrange, an alias | As its base type |
   | An array | A Go array of the same length, or a slice. More dimensions are nested |
   | A structure, a union | A struct |
   | Anything | `any` |

   A named Go type fits as the type under it does, so `type State int16` works for an enumeration.

7. Where the bytes hold a value that the Go type cannot, such as an `LTIME` of 300 years in a `time.Duration`, the read is an error and nothing is cut.

8. When writing, each value is checked against the PLC type: range, bounds of a subrange, length of a text, number of elements of a slice. A `float64` for a `REAL` is rounded, and one that is too large is refused.

### Names

9. A field stands for the member with the name in its tag, or else with its own name. Upper and lower case do not matter, as in the PLC. Two that fit each other are an error. `ads:"-"` leaves a field out. The fields of an embedded struct count as fields of the outer one, which fits a structure that extends another.

10. A field without a member is an error. **A member without a field is an error too**, unless the struct says that it is a part:

    ```go
    type Speeds struct {
        _     struct{} `ads:",partial"`
        Speed float64
    }
    ```

    Such a struct can be read and not written: the missing members would become zero. `Variable.Writable` tells that before there is a value.

### Refused

11. Everything that `Types.Encode` refuses cannot be written this way either: addresses, unions, function blocks, types with bytes that no member explains. They can be read. A Go pointer, map, channel, function or interface other than `any` fits nothing.

12. Text keeps the rules of v0.16.0: when the encoding is not known, a text that is not ASCII is an error.

### Many at once

13. `ReadMany`, `WriteMany` and `OpenMany` take names, and `ReadAll` and `WriteAll` take open variables of different types. They use the sum commands within `Limits.SumItems` and the largest frame, and check the revision of the program once and not for each. Each variable has its own error in an `ItemsError`.

14. Reads are split over as many commands as they need, and the documentation says that the values are then not from one moment. **A write is one command or none.** When the items do not fit, it is refused: a part of them could be written and the rest not. A write with an unknown outcome is not sent again.

15. Some members of a structure are written as a sum of these members, and a range of an array as a sum of its elements (`Elements`). The structure is never read, changed and written back, because the PLC can change the others in between.

16. A device without sum commands gives its error. The client does not send single requests instead: the caller has to choose that, with G54 in v0.19.0.

### Search

17. `Types.Find` matches names against a pattern such as `Main.*.speed`, also inside structures, and `Main.motors[*].on` inside arrays. It uses the tables, and sends nothing for each name.

### Evidence

18. A fuzz target compares structs with the codec that exists: for any bytes both have to agree, in both directions. The structures and arrays of ads-interop are read from and written to the .NET server as Go types. A benchmark compares the memory with `map[string]any`.

## Consequences

- A program that used the old functions has to change. RELEASE.md has a table for it. The behaviour with `any` is the same.
- A change of the PLC program that adds a member stops a program with a whole struct, when it opens the symbol again. That is the purpose for a write. For a read, `partial` accepts it.
- `reflect` is used when a symbol is opened, and to set fields. A structure is decoded without an allocation when the texts in it did not change. No code is generated. Code from a `.tmc` file (O2) can make the structs later, and needs no other API.

## Alternatives

- **Keep the untyped functions beside the generic ones.** Twice the API for the same requests, checks and errors, and `any` as the type does the same.
- **Take the device and the types as two arguments.** The types already know their device, and a pair that does not belong together was an error at run time.
- **Fields without a member are left alone, as `encoding/json` does.** A misspelt name would read as zero, and nobody would notice.
- **Missing members are read from the device before a write.** Another task can change them in between.
- **The memory of the struct as the layout**, as AdsLib and pyads do. Fast, and wrong without an error as soon as one side is changed or packed differently.
- **A Go type that fits only this value**, such as `int16` for a `UINT` that is small today. It would fail in production with the first large value.
- **Split a large write over several commands.** After an error in the second one, the first one is already done.
