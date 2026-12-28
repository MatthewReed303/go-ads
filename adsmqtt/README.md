# adsmqtt

ADS over an MQTT broker for [go-ads](../README.md), as TwinCAT has it from build 4022 on. **Experimental**, and not tested with a TwinCAT device: see [the evidence](../INTEROPERABILITY.md). It is a Go module of its own, because it needs an MQTT library and go-ads has no dependencies.

```bash
go get github.com/otfabric/go-ads/adsmqtt
```

| | |
|---|---|
| `Dial`, `DialSession` | A `client.Client` or `client.Session` for all devices on the network |
| `Serve`, `Listen` | Serves a `server.Server` or `server.Router` |
| `Discover` | What the stations of the network say about themselves |
| `Config` | The broker, the network name, the own AMS NetID, TLS, login and limits |

```go
cfg := adsmqtt.Config{Address: "broker.example", Network: "Line1", NetID: myNetID, TLS: &adsmqtt.TLS{Roots: roots}}
c, err := adsmqtt.Dial(ctx, cfg)
if err != nil {
	return err
}
defer c.Close()
n, err := client.Read[int32](ctx, c.Device(ams.Addr{NetID: plcNetID, Port: 851}), "Main.counter")
```

## Who can be trusted

**A broker does not say who published a message.** The AMS address of the sender is what the sender claims. A login at the broker, and the rights to its topics, say who is connected to the broker. They do not prove who that is in ADS.

- Everybody who may publish to `<network>/<NetID>/ams` of a device can send it commands, in the name of every client that it lets in with `server.WithPeer`.
- Everybody who may publish to `<network>/<NetID>/ams/res` of a client can answer in the name of every device.
- Everybody who may publish to `<network>/<NetID>/info` can claim that a station is gone, which ends connections.
- The broker, and whoever controls it, reads and can change everything. TLS protects the way to the broker only.

So the boundary is the broker with its rules. Give each program a login of its own, and rights to no more than it needs. For Mosquitto, and tested with it, with a device `192.0.2.1.1.1` and one client `192.0.2.20.1.1`:

```text
user plc
topic read      Line1/192.0.2.1.1.1/ams/#
topic read      Line1/+/info
topic readwrite Line1/192.0.2.1.1.1/info
topic write     Line1/192.0.2.20.1.1/ams/res

user station20
topic read      Line1/192.0.2.20.1.1/ams/#
topic read      Line1/+/info
topic readwrite Line1/192.0.2.20.1.1/info
topic write     Line1/192.0.2.1.1.1/ams
```

A rule that lets everybody publish to `Line1/+/ams/#` lets every device speak in the name of every other one.

With two or more clients that may write to the same device, the device cannot tell them apart. Give a device only clients that you would trust with each other's rights.

## What arrives

Messages have quality of service 0 and are not retained, and the session at the broker is a clean one. A broker then has no reason to deliver a command later or twice. **It is no guarantee**: a broker, a bridge between brokers or somebody on the network can deliver a message twice, and a write is then done twice. Nothing here happens exactly once.

- A request without an answer has an unknown outcome (`client.ErrOutcomeUnknown`). That the broker took it says nothing about the device.
- Nothing is sent again by this module, and the MQTT library neither connects again nor keeps messages for later.
- When the connection to the broker is lost, that of the client ends. `DialSession` makes another one, and only its subscriptions come back.
- The same happens when a device that the client used says that it is gone. All devices of one `Client` share its connection: use a client for each device to keep them apart.
- A device that comes back starts anew, with no handles or subscriptions.
- **Not every device leaves a last will.** Beckhoff's .NET package does not, and nobody hears that such a server has gone: requests end with the timeout, and subscriptions are silent. When it starts again it says that it is online, and then the connections of its clients end. In the 5 seconds after another station came online this is not taken for a start, because stations without retained messages publish their document again then. To notice a loss sooner, read the state of the device now and then, or subscribe with `adscodec.TransCyclic`.

## Limits

- The NetID of each program has to be its own. Two programs with the same one, also on the same computer, get each other's messages, and when one goes, the connections of both end.
- A station has one NetID. A `server.Router` with devices of several NetIDs, or one that forwards, is reached for the NetID of the `Config` only.
- `InsecureAllowAnyClient` with MQTT means everybody who may publish.
- A client that goes without a document holds one of `Limits.Peers` places until the device ends its connection to the broker. The clients of this module leave a last will, and those of the .NET package do not.
- No pre-shared key for TLS, because Go has none, and no option to skip the check of the name in a certificate.
- A device with `NoRetain` is found by a new station that publishes its document, and not by `Discover`, which publishes nothing.
