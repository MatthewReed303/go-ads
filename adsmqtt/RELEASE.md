# Release notes of adsmqtt

The tags of this module are `adsmqtt/vX.Y.Z`. It needs the version of go-ads in its `go.mod`.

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
- `golang.org/x/sync` v0.25.0, which Eclipse Paho needs.

---

## v0.2.0

**Date:** 2026-12-29
**Previous release:** v0.1.0

A hardening round: no new protocol functionality. It needs go-ads v0.28.0. The module is not marked as experimental any longer. It was not tested with a TwinCAT device.

### Breaking

- **The function of `Config.Events` no longer runs on the goroutine that receives.** It runs on one goroutine for each connection to the broker, behind a queue of 64 events; the end of the connection has room of its own. A slow function delays events and nothing else, events over the queue are dropped and counted, and a panic in it is recovered and counted. A program that relied on an event being delivered before the next frame has to wait for it.
- **`Close` of a connection or a listener returns after the function of `Config.Events` has returned for the end of the connection**, and waits 5 seconds for it at most (`EventsPatience`). `Close` of the listener of `Listen` then returns `ErrEventsRunning`. No call of the function or of the logger begins after a `Close` has returned. The function may call `Close` itself: that call does not wait for it.

### Added

- **`CloseContext(ctx)`** of a connection and of a listener waits until its context ends, and no longer. `Shutdown` of a client or a server closes with it. The time is that of the call: one whose context has ended takes nothing from a `Close` elsewhere.
- **`Config.Logger`**: a `*slog.Logger` with fixed messages and attributes. No record has the login at the broker, a topic, the name of a station or the reason of an event, and those of dropped messages and of peers come once a second for each cause at most.
- **`Config.Counters`** (`Counters`, `Counters.Stats`, `Stats`): connections and lost ones, frames sent and received, messages dropped and why, stations that left, events dropped and panics. Several configurations can share one. [OBSERVABILITY.md](../OBSERVABILITY.md#the-transports-in-modules-of-their-own) has both.
- **An example program**, `examples/mqtt`, with a test that runs it against a broker in the same process.

### Changed

- golang.org/x/net v0.65.0.

### Fixed

- While one document of a station waits to be published again, no second one waits behind it, whatever the number of reasons.

Tested with the same references as v0.1.0, in the interoperability suite against the pinned images of ads-interop: [INTEROPERABILITY.md](../INTEROPERABILITY.md#ads-over-mqtt).

---

## v0.1.0

**Date:** 2026-12-28
**Previous release:** none

ADS over MQTT for go-ads, client and server, as [ADR 0016](../docs/adr/0016-ads-over-mqtt.md) describes it. Experimental.

- `Dial` and `DialSession` for a client, `Serve` and `Listen` for a device, and `Discover` for a search.
- TLS with your own authorities and a client certificate, or a login. Plain text only when it is asked for.
- Clients and devices publish a document that says that they are there, and leave a last will.
- When a device says that it goes, or its last will does, the connections of its clients end, and no handle from before is used again. A `client.Session` subscribes again.
- **For a device without a last will this is a best effort.** Beckhoff's .NET server is one: it only says that it is online, when it has started again. That is not taken for a start in the 5 seconds after a station came, the client itself included. [The README](README.md#what-arrives) says what to do.
- `Close` returns when the broker has confirmed the last word of the station, or after 250 ms. A client with the same AMS NetID can then connect at once.
- The event `Connected` says that a station has completed its setup and that the broker has acknowledged its subscriptions. It promises neither the delivery of a message nor that the other side is there.
- Who published a message is not known. Read [who can be trusted](README.md#who-can-be-trusted) before you use it.

Tested with Beckhoff's .NET packages 7.0.172 in both directions, with aioads 0.1.0 as a client, and with the broker Mosquitto 2.1.4: [INTEROPERABILITY.md](../INTEROPERABILITY.md#ads-over-mqtt). **Not tested with a TwinCAT device.**

---
