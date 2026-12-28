# Release notes of adsmqtt

The tags of this module are `adsmqtt/vX.Y.Z`. It needs the version of go-ads in its `go.mod`.

## v0.1.0

**Status:** draft
**Previous release:** none

ADS over MQTT for go-ads, client and server, as [ADR 0016](../docs/adr/0016-ads-over-mqtt.md) describes it. Experimental.

- `Dial` and `DialSession` for a client, `Serve` and `Listen` for a device, and `Discover` for a search.
- TLS with your own authorities and a client certificate, or a login. Plain text only when it is asked for.
- When a device goes or starts again, the connection of its clients ends, and no old handle reaches it. A `client.Session` subscribes again.
- Who published a message is not known. Read [who can be trusted](README.md#who-can-be-trusted) before you use it.

Tested with Beckhoff's .NET packages 7.0.172 in both directions, with aioads 0.1.0 as a client, and with the broker Mosquitto 2.1.4: [INTEROPERABILITY.md](../INTEROPERABILITY.md#ads-over-mqtt). **Not tested with a TwinCAT device.**

---
