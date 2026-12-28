# ADR 0016: ADS over MQTT

- Status: Accepted, with four amendments of the maintainer: who is trusted for the source address (6 to 9), what the delivery promises (4, 5, 13), interoperability with losses (Tests), and no dependency for others (18)
- Date: 2026-12-28

## Context

With ADS over MQTT, TwinCAT routers do not connect to each other. Each connects to an MQTT broker, and all with the same network name can talk. Two open implementations have it, aioads and tc-otel, and Beckhoff has it in TwinCAT from build 4022 and in a package for .NET. None of the other references in ads-interop has it. It is gap G14.

ADR 0001 decided that a transport with a dependency is a nested module, and that ours would be the first.

### What is specified

From Beckhoff's manual [ADS-over-MQTT](https://download.beckhoff.com/download/document/automation/twincat3/ADS-over-MQTT_en.pdf), 1.6.0:

| Subject | What it says |
|---|---|
| Topics | `<network>/<NetID>/info` for the search, `<network>/<NetID>/ams` and `<network>/<NetID>/ams/res` for communication |
| Subscriptions | A router subscribes to its own `/ams/#`, and to `<network>/+/info` |
| Requests | Go to the `/ams` of the target |
| Responses | Are received on `/ams/res`. Whose is not quite clear; we read: that of the one who asked |
| Search | A retained message with an XML document, `<info><online name="…" osVersion="…" osPlatform="…" tcVersion="…">true</online></info>` |
| `NoRetain` | Without retained messages, a new router publishes its document, and every other one publishes its own again |
| `Unidirectional` | Incoming ADS messages are blocked |
| Security | TLS to the broker, with certificates or a pre-shared key. On the broker everything is readable, and whoever takes over one device can send every command to the others |

It does not say what is in a message, which quality of service it has, how a router says that it goes, or where a notification goes.

### What was measured

On 2026-12-28, with Beckhoff's package `Beckhoff.TwinCAT.Ads.AdsOverMqtt` 7.0.172, the server and the client of its [Docker sample](https://github.com/Beckhoff/TF6000_ADS_DOTNET_V5_Samples), each with a NetID of its own, and Mosquitto 2. Every message at the broker was recorded. **This is Beckhoff's .NET code, not a TwinCAT router.**

| Question | Observed |
|---|---|
| Content of a message | One AMS frame: the header of 32 bytes and the data. No AMS/TCP header |
| Topic of a request | `/ams` of the target |
| Topic of a response | **`/ams` of the one who asked, not `/ams/res`** |
| Topic of a notification | `/ams` of the subscriber |
| Subscription | Its own `/ams/#`. In this run it did not subscribe to `/info` |
| Quality of service, retained | 0, and not retained. The document is not retained either |
| Document | `<info><online name='…'>true</online></info>`, without the versions, with single quotes |
| Going away | No last will. In this run both were stopped from outside, and neither published anything |

So the sources differ about the response: the manual has `/ams/res`, and aioads listens only there; .NET sends to `/ams`. Both routers of Beckhoff subscribe to `/ams/#`, and get either.

## Decision

### Frames and topics

1. One MQTT message is one AMS frame without the AMS/TCP header. A message that is shorter than a header, or whose length field does not fit exactly, is dropped and counted.
2. We subscribe to our own `/ams/#`, and take requests, responses and notifications from `/ams` and `/ams/res` alike. The state flags of the header say what a frame is, not its topic. Other topics below `/ams` are ignored.
3. We send as the manual says: requests and notifications to `/ams` of the receiver, and responses to `/ams/res` of the one who asked. aioads needs this. That the .NET client takes an answer there is a condition of the release, tested and not assumed.
4. Quality of service 0, not retained, as observed. A higher one could deliver a write twice (1), or after its caller has given up (1 and 2). A retained request would run again at each start of its device. A message that arrives with the retained flag on `/ams` is dropped, and that is an event. **This makes a second execution less likely, and does not rule it out.** A broker, a bridge between brokers or a third party can deliver a frame twice, and a receiver cannot tell. Nothing here is called "exactly once".
5. For the same reason the MQTT session is a clean one: a broker must not keep commands for a device that is away and deliver them later.

### Who sent it

6. **A broker does not say who published a message.** The source in the AMS header is a claim, and with it goes the check that a route has over TCP: a NetID together with an IP address. This is the largest difference to the other transports. **A login at the broker, and the rights to its topics, authenticate a connection to the broker. They do not authenticate the AMS source address.** The trust boundary is therefore the broker with its rules, and everyone who may publish to the topic of a device:

   | Who | What the receiver knows |
   |---|---|
   | The broker | With TLS, that it is the right one. It can read, change, drop and invent every frame |
   | Another client of the broker | Nothing, unless the rules of the broker let only one login publish to a topic. A rule for topics limits **where** somebody sends, and not **as whom** |
   | The AMS source address | A claim of the one who published |

   These lines are in SECURITY.md and in the documentation of the module.
7. A client matches a response by target, source and invoke ID, as over TCP. That finds mistakes. It does not protect against someone on the same network name who guesses.
8. A server on MQTT takes the NetIDs that may use it, and refuses all others. There is no default that takes everyone. The documentation says that this is protection only if the broker binds each login to its topics, and shows the rules for Mosquitto. For `+/ams/#`, which Beckhoff's example allows to everyone, it says what that means: every device can speak in the name of every other.
9. `Unidirectional` is what a client is anyway: it answers no request.

### Connection to the broker

10. TLS with the certificate authority of the caller, and a client certificate if there is one. The name is always checked: the setting `IgnoreCn` is not offered. Without TLS, the caller has to say so by name, because the login would go in the clear.
11. A pre-shared key is not supported. `crypto/tls` has none, and we write no cryptography of our own. It is listed as a limitation.
12. The login never appears in an error, an event or a log.
13. When the connection to the broker is lost, the ADS connection ends, with "outcome unknown" for what was sent. The outcomes are those of the core: not sent, unknown, and acknowledged. A frame that was handed to the broker is not "sent and received": without the answer of the device it is unknown. The MQTT library must not connect again by itself, and must not queue. `client.Session` does that, with all its rules (ADR 0008).
14. That the broker is there says nothing about the device. A client learns that a device is gone from its document, if it publishes one, or from a timeout. A request to a device that has published nothing is sent, because the document is optional in practice.

### Search

15. `Discover` subscribes to `<network>/+/info` for a time that the caller sets, and returns what it saw: NetID from the topic, name and versions from the document, and whether it says that it is there. The result is a claim of whoever published it, as with UDP. It never adds a route and never opens a connection.
16. The document is input from a stranger: limits for its size, its depth and the length of its names, no entities, both kinds of quotes. Unknown attributes are ignored.
17. Our server publishes its document, retained, and one with `false` when it ends. A last will does that when it is cut off. An option publishes without retaining and answers to a new document. That answer has a limit in time, so that two devices cannot make each other publish without end.

### Shape

18. A nested module `github.com/otfabric/go-ads/adsmqtt`, with a version of its own, tags `adsmqtt/vX.Y.Z`, experimental. The core module keeps no dependency.
19. **No transport interface is exported for it.** The core already takes a `net.Conn` from the caller: `client.WithDialer` and `server.Serve(net.Listener)`. The module gives both sides one that carries frames of AMS/TCP inside the process, and turns each into a message. ADR 0001 expected to export the interface here. This does without, and keeps the core free to change it.
20. The core needs one addition: a server has to accept a peer that has no IP address, by the NetID that the listener vouches for. It is an option of its own, so that no TCP server can get it by mistake.
21. A connection for each peer on the server side, inside one connection to the broker. Limits for the number of peers and the bytes that wait hold for all together. When the queue is full, frames are dropped and counted. A client then has "outcome unknown", as with every lost message.
22. The MQTT library is chosen before the code, by these conditions: MQTT 3.1.1, automatic reconnecting and queueing can be turned off, a write reports whether it left, a limit for the size of a message, a licence that fits, maintained, and few dependencies. `eclipse/paho.mqtt.golang` is the first to be examined. If none fits, the subset we need (connect, subscribe, publish with quality 0, ping) is small enough to write, and that needs the maintainer's word.
23. Switching a route of a device on and off, at index group 808 of port 10000, is a write like others and belongs to the services of the system (ADR 0013), not to this module. It names the route as the manual says: `MQTT:<address>:<topic>` or `MQTT:<name>`.

## Consequences

- An application without MQTT downloads no MQTT library, and its `go.sum` has none. A check in CI keeps the go.mod of the core free of it.
- A write can be lost without anybody noticing before the timeout. "Outcome unknown" is more frequent here than over TCP.
- Security depends on the rules of the broker, which this module cannot see. It can only say so.
- What we claim is interoperability with Beckhoff's .NET package and aioads. Whether TwinCAT answers on `/ams` or `/ams/res` does not matter to us, because of point 2.

## Tests

- ads-interop gets a broker, Beckhoff's server and client, and aioads. Our client against the .NET server, our server against the .NET client and aioads. All values, sums, notifications and errors that these support. What one of them does not support is listed, and never counted as passed.
- The same pairs with losses: the broker stops and starts again, a peer is cut off in the middle of a request and of a subscription, and a `client.Session` opens again. No write is repeated, every one without an answer is "outcome unknown", and values arrive again after the session is new.
- The recording of the measurement above, with the names removed, as a test of the decoder.
- A broker in the test process that loses, repeats and reorders messages, sends retained ones and ends in the middle of a write. A write arrives at most once from us.
- A second publisher that answers with a wrong source, a wrong invoke ID, or before the device.
- Fuzzing of the document and of the frames.

## Alternatives

- **Quality of service 1 or 2**, so that nothing gets lost. The broker would then deliver a command when its caller no longer waits for it.
- **Answers to `/ams`, as .NET does.** aioads would not see them, and the manual says otherwise.
- **Subscribing to `+/ams/res`**, as tc-otel does. It shows the traffic of all others and needs more rights at the broker. The measurement gives no reason for it.
- **MQTT in the core module.** ADR 0001.

## What the implementation showed

- **The library is `eclipse/paho.mqtt.golang` 1.5.2.** Reconnecting, queueing and persistent sessions are off, the size of a message is limited, and it is under the EPL 2.0 or the EDL 1.0. One condition of 22 holds in part only: a message that it drops because the connection was lost a moment before is a success to it. So the module calls a request "not sent" only when the library never got it, and "outcome unknown" otherwise.
- **Notifications go to `/ams/res`**, other than point 3 says. aioads listens nowhere else, the manual says nothing about them, and every known receiver of Beckhoff reads `/ams/#` and gets both. A client here takes them from either topic.
- **A client publishes its document too**, retained like that of a device, and a last will. The manual has every station that connects do that, and does not say whether a router answers one that it has not heard of. Without the end, a device would keep the handles and subscriptions of a client that has gone, because there is no connection whose end it could see. With `NoRetain`, a device answers the document of a new client with its own.
- **A late last will** can come from a program that ended before, and would look like the end of the one that runs now. A session keeps its client ID, so that the broker sends the will before it takes the new connection. A device publishes its document again, and a client ends its connection, since devices may have dropped what they kept for it.
- **When a device goes, the connections of the clients that used it end**, as point 14 needs. One client for several devices loses all of them at once.
- **A device without a last will tells only that it is online, when it starts again.** Beckhoff's .NET server is one. An old handle could then be that of another symbol. So the connection of a client that had an answer from a device ends when the device comes online again. One that comes soon after a station that came, the client itself included, proves nothing, because `NoRetain` makes everybody publish again, and is not taken for a start. So this is a best effort and no guarantee.
- **The .NET server sends the first sample before the answer with its handle.** The client of the core dropped it. It now keeps it until the answer is there.
- A search publishes nothing. So it does not find a device with `NoRetain`.
