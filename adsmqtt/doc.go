// SPDX-License-Identifier: MIT

// Package adsmqtt carries ADS over an MQTT broker, as TwinCAT does from build 4022 on. It is
// experimental, and a module of its own, so that programs without it get no MQTT library.
//
// Everybody who uses the same broker and the same network name can talk. A client:
//
//	cfg := adsmqtt.Config{Address: "broker.example", Network: "Line1", NetID: myNetID, TLS: &adsmqtt.TLS{Roots: roots}}
//	c, err := adsmqtt.Dial(ctx, cfg)
//	if err != nil {
//		return err
//	}
//	defer c.Close()
//	plc := c.Device(ams.Addr{NetID: plcNetID, Port: 851})
//
// A device names the clients that it lets in with [server.WithPeer], and is served with
// [Serve].
//
// # Whom a receiver trusts
//
// A broker does not say who published a message. The AMS address of the sender is what the
// sender claims. A login at the broker, and its rights to topics, say who is connected to the
// broker, and not who that is in ADS: everybody who may publish to the topic of a device can
// speak in the name of every client that the device lets in. So [server.WithPeer] is a
// protection only when the broker lets nobody else publish there. The broker itself reads
// everything, and can change it.
//
// # What arrives
//
// Messages have the quality of service 0 and are not retained, and the session at the broker
// is a clean one. That keeps a broker from delivering a command late, and makes a second
// delivery unlikely. It does not rule it out: nothing here happens exactly once. A message
// that the broker took may be lost, so a request without an answer has an unknown outcome,
// as [client.ErrOutcomeUnknown] says. Nothing is sent again.
//
// [client.ErrOutcomeUnknown]: https://pkg.go.dev/github.com/otfabric/go-ads/client#ErrOutcomeUnknown
// [server.WithPeer]: https://pkg.go.dev/github.com/otfabric/go-ads/server#WithPeer
package adsmqtt
