# Release notes of adsmqtt

The tags of this module are `adsmqtt/vX.Y.Z`. It needs the version of go-ads in its `go.mod`.

## v0.1.0

**Status:** draft
**Previous release:** none

ADS over MQTT for go-ads, client and server, as [ADR 0016](../docs/adr/0016-ads-over-mqtt.md) describes it. Experimental.

- `Dial` and `DialSession` for a client, `Serve` and `Listen` for a device, and `Discover` for a search.
- TLS with your own authorities and a client certificate, or a login. Plain text only when it is asked for.
- Who published a message is not known. Read [who can be trusted](README.md#who-can-be-trusted) before you use it.

**Not tested with a TwinCAT device.**

---
