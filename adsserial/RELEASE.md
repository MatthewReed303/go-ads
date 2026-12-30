# Release notes of adsserial

The tags of this module are `adsserial/vX.Y.Z`. It needs the version of go-ads in its `go.mod`.

## v0.2.2

**Status:** draft

**Previous release:** v0.2.1

### Changed

- Requires go-ads v1.0.0, whose API stays compatible. A program that already uses go-ads v0.31.0 needs no change; from v0.29.0, [its notes](../RELEASE.md) for v0.30.0 have what changed.

---

## v0.2.1

**Date:** 2026-12-30

**Previous release:** v0.2.0

### Changed

- Requires go-ads v0.29.0. Its breaking changes apply to a program that uses it: see its release notes.

### Fixed

- A `Close` of a listener during another one returns when the port has been closed.

### Documentation

- [README.md](README.md) says what happens when the line loses the reset with which a connection begins: the first request fails, is not carried out, and the next connection works. A new test shows it.

---

## v0.2.0

**Date:** 2026-12-29
**Previous release:** v0.1.0

A hardening round: no new protocol functionality. It needs go-ads v0.28.0. The module is not marked as experimental any longer. No other implementation has ADS over a serial line, and it was **not tested with a TwinCAT device**.

### Added

- **`Config.Logger`**: a `*slog.Logger` with two records, that a port is taken over and that its connection ended, with the kind of the cause. They are written on a goroutine of their own.
- **`Config.Counters`** (`Counters`, `Counters.Stats`, `Stats`): connections and lost ones, frames sent, sent again and given up, frames received, duplicates, discarded frames and resets. [OBSERVABILITY.md](../OBSERVABILITY.md#the-transports-in-modules-of-their-own) has both.
- **An example program**, `examples/serial`, with a test.

### Fixed

- **A frame that is sent again is taken once.** The numbers of the frames that came belong to the line: the next connection of a listener or of a `client.Session` on the same line has them, until a reset or the time `Config.Idle` without frames. Before, a new connection could take a repeated frame for a new one, and carry a request out twice. A program that starts again does not know them.
- A frame is not sent again after a reset of the other end, which then would not know that it has it.
- `Close` of a listener closes the port without a lock held.

Tested with itself, also over a pseudo-terminal, and with the example of Beckhoff's specification.

---

## v0.1.0

**Date:** 2026-12-28
**Previous release:** none

ADS over a serial line for go-ads, client and server. Experimental.

- `Dial` and `DialSession` for a client, and `Listen` for a device.
- `Port` opens the port with go-serial, on Linux, macOS, Windows and the BSDs. Any other line comes with a function of your own.
- The frames, checksums included, are those of the example in Beckhoff's specification.
- A frame that is not confirmed ends the connection. It is sent again only with `Config.Repeats`, because a device could carry out a request twice.
- A request or an answer has 223 bytes of data at most.

Tested with itself, also over a pseudo-terminal. No other implementation has it, and it was **not tested with a TwinCAT device**.

---
