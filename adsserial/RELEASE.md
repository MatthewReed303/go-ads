# Release notes of adsserial

The tags of this module are `adsserial/vX.Y.Z`. It needs the version of go-ads in its `go.mod`.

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
