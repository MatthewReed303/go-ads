# adsmqtt

ADS over an MQTT broker for [go-ads](../README.md), as TwinCAT has it from build 4022 on. **Experimental**, and not tested with a TwinCAT device: see [the evidence](../INTEROPERABILITY.md). It is a Go module of its own, because it needs an MQTT library and go-ads has no dependencies.

```bash
go get github.com/otfabric/go-ads/adsmqtt
```

The module requires go-ads v0.23.0 or later, and its tests run on v0.23.0. What go-ads added after that version, such as `client.WithRecorder`, was not tested with this module.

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
- After that a client starts anew: no handle or subscription from before is used again.
- **To connect again with the same NetID, call `Close` first**, also when the connection ended by itself. It returns when the broker has the last word of the client, or after 250 ms. A new client that hears it ends, because the devices then forget that NetID.
- A broker keeps no request for a device that is not there yet. A program that starts both can wait for the event `Connected` of the device. `Config.Events` gets five kinds of events: `Connected`, `Lost`, `PeerGone`, `Dropped` and `Limited`.
- The function of `Config.Events` runs on a goroutine of its own for each connection to the broker, so a slow one delays events and nothing else. `Close` returns after it has returned for the end of the connection, and neither the function nor the logger is called after a `Close` has returned. A `Close` waits 5 seconds for them at most (`EventsPatience`), and a `Shutdown` of a client or a server no longer than its context: that needs a go-ads after v0.27.0, whose `Shutdown` closes with `CloseContext`. With go-ads v0.23.0, which this module requires, `Shutdown` closes as `Close` does and waits those 5 seconds. The time is that of each call: a `CloseContext` whose context has ended takes nothing from a `Close` elsewhere, which still waits its own time. `Close` of the listener of `Listen` then returns `ErrEventsRunning`: that one call may still run. A client of `Dial`, `Shutdown` of a server and `Serve` do not return that error; what was not delivered is counted in `Stats.EventsDropped`. The function may call `Close` itself: that call does not wait for it, and no further event is delivered. It may also close the connection of one peer of a listener, which goes on with its events. `Config.Logger` and `Config.Counters` give log records and counters; [OBSERVABILITY.md](../OBSERVABILITY.md#the-transports-in-modules-of-their-own) lists them.
- **`Connected` says that a station has completed its own setup**: the broker has acknowledged its subscriptions. It promises no delivery, because a message with QoS 0 can always be lost. It also says nothing about the device at the other end: only an answer shows that it is there and has done something.
- **That a device started again is noticed for certain only when it, or its last will, says that it goes.** The devices of this module leave a last will. Beckhoff's .NET package does not, and nobody hears that such a server has gone: requests end with the timeout, and subscriptions are silent. When it starts again it says that it is online. A client that had an answer from it takes this for a new start and ends its connection, **as a best effort**: a message can be lost, and in the 5 seconds after a station came online, which also this client does when it connects, this is not taken for a start, because stations without retained messages publish their document again then. To notice a loss sooner, read the state of the device now and then, or subscribe with `adscodec.TransCyclic`.

## Limits

- The NetID of each program has to be its own. Two programs with the same one, also on the same computer, get each other's messages, and when one goes, the connections of both end.
- A station has one NetID. A `server.Router` with devices of several NetIDs, or one that forwards, is reached for the NetID of the `Config` only.
- `InsecureAllowAnyClient` with MQTT means everybody who may publish.
- A client that goes without a word holds one of `Limits.Peers` places until the device ends its connection to the broker. The clients of this module leave a last will, and those of the .NET package do not.
- No pre-shared key for TLS, because Go has none, and no option to skip the check of the name in a certificate.
- `Discover` publishes nothing, so it does not find a station with `NoRetain`, except by chance.

## Who is seen

A client is a station like a device. `Dial` publishes its document, and `Discover` finds it, as Beckhoff's manual has every station announce itself. The broker keeps the document, and one with `false` after the client has gone, for each NetID: give a program a fixed one.

With `NoRetain` the broker keeps nothing. A device then publishes its document again when a new station comes, so a new client gets to know it. It is no condition for a request: a client reaches a device whose document it has never seen.
