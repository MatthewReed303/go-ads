# Release notes of adsmqtt

The tags of this module are `adsmqtt/vX.Y.Z`. It needs the version of go-ads in its `go.mod`.

## Unreleased

For the next release of this module, which needs go-ads v0.28.0. It gets its version and its date when it is tagged.

- The module is not marked as experimental any longer. It was not tested with a TwinCAT device.
- The time that `Close` and `CloseContext` of a connection or a listener have for the function of `Config.Events` is that of the call: a call whose context has ended takes nothing from a `Close` elsewhere, and `Shutdown` of a client or a server of go-ads v0.28.0 closes with its own context.
- No call of the function of `Config.Events` or of the logger begins after a `Close` has returned, also when the `Close` gave up waiting for one that runs.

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
