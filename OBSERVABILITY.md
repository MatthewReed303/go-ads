# Observability

Nothing is logged or reported unless the application asks for it.

## Counters

`Stats` of a client, a server and a router returns a snapshot with JSON names. It has no labels; the application adds its own. There is no metrics hook: an application that wants metrics reads `Stats` at its own rate.

| Client | Meaning |
|---|---|
| `requests`, `answers`, `notifications` | Traffic |
| `samplesLost` | Samples dropped by full notification queues or the memory limit |
| `malformed` | Frames that were dropped or ended the connection |
| `unmatched` | Late answers, and samples nobody waits for |
| `pruned`, `pruneFailed` | Notifications of earlier connections that were deleted at the device, or could not be (`WithPruning`) |
| `compatibility` | Frames accepted because of `WithCompatibility` |
| `logDropped` | Log records lost because the logger was slow |
| `pending`, `subscriptions`, `handles`, `memory` | Now |

`client.Session.Stats` has `connections` (made, the first included), `failedAttempts`, `subscriptions`, and `total`: the counters above, added up over every connection, however short. The last four and `pending` are what is in use now. The counters of a `Client` begin again with each connection.

`client.SessionSubscription.Stats` has, over all connections, `subscribed` (times it was made at the device), `samples` and `gaps` (given to the handler), and `lost` (samples that were dropped by the queue or the memory limit). How many samples are missing in a gap is not known, and `lost` does not have them. `samplesLost` in `total` can be higher than the sum of all `lost`: it also has subscriptions that ended.

| Server | Meaning |
|---|---|
| `accepted`, `refused` | Connections |
| `requests`, `notifications` | Traffic |
| `malformed` | Frames that were refused, dropped or ended a connection |
| `delayed` | Samples put off because the client was slow or the memory limit was reached |
| `unrouted` | Frames of local programs, and of devices that requests are forwarded to, that were dropped: with another source than theirs, or for somebody who is gone or does not read |
| `compatibility` | Requests accepted because of `WithCompatibility` |
| `handlersBusy` | Requests refused because every handler slot was taken |
| `handlersLate` | Handlers that returned after their request had ended |
| `eventsDropped` | Events lost because their function was slow or panicked, or that came after the last goroutine of the server had ended |
| `connections`, `handlers`, `memory` | Now |

## Traffic of the client

`client.WithRecorder` keeps the last frames in memory, for the moment when something goes wrong (experimental):

```go
r := capture.NewRecorder(0) // the last 4 MiB
s, err := client.DialSession(ctx, address, client.Reconnect{}, client.WithRecorder(r))
// later, after an error
for _, t := range r.Recording().Traffic() {
	fmt.Println(t.Device, t.Operation(), t.Requests, t.Errors, t.Times.Median, t.Times.Max)
}
_, err = r.WriteTo(file) // for Wireshark, with the values in it
```

It needs no rights. It is tested with TCP and with TLS. With MQTT and a serial line it was tried once by hand and has no test in the repository: see the [ADR](docs/adr/0020-live-tracing.md). The report has names, addresses, sizes, times and errors. **Only the file has the values that were read and written, also those that TLS protected.** Neither has a login. The file says that it is reconstructed: it is no recording of a network, and its times are those in the program, with the network, TLS and the transport in them. `Quality.Dropped` counts the frames that are gone, and `Quality.Complete` tells whether anything is missing. The [ADR](docs/adr/0020-live-tracing.md) says what the times mean.

## Log records of the client

`client.WithLogger` takes a `*slog.Logger`. Every record has the attributes `router` and `local`.

| Level | Message | Other attributes |
|---|---|---|
| Info | `ads client: connected` | |
| Info | `ads client: disconnected` | `reason` |
| Warn | `ads client: dropped: <kind>` | `reason`, `suppressed`: how many of this kind were not logged. At most one of a kind each second |
| Warn | `ads client: not released on the device` | `reason`: a handle or subscription that may still exist on the device |

## Events of the server

With Secure ADS, a failed handshake is a `ConnectionRefused` event with the reason, and counts in `Refused`. The reason can hold the NetID and the names that an unknown client sent.

`server.WithEvents` takes a function that gets the security-relevant facts, in order: `ConnectionAccepted`, `ConnectionRefused`, `ConnectionClosed`, `ChangeDone` and `ChangeRefused`, and for local programs `ProgramRegistered`, `ProgramRefused` and `ClientEnded`. For devices on other machines there are `DeviceConnected`, `DeviceLost`, `ForwardRefused` with the reason, and `ChangeUnknown`: a request that may have changed the device, and was not answered. `RouteAdded` is a peer that `secure.Server.Login` let in. No event, error, log record or counter has a user name or a password. A `server.Router` has the counters and events for all its devices. An event names the connection, the addresses of the client and the device, the command, the index group and offset, and the return code. It never has the data. A method call is a change, also one without inputs; it has the index group 0xF005 and the handle as offset. When its handler returned something that does not fit, the event has a reason. A sum command gives one event for each item that changes something, or one with the index group of the command when it is refused or fails as a whole. A change that a handler finishes after `Close` is reported too: wait for `Done` of the server or router to have every event.

`Clients` of a server or router lists who holds handles, subscriptions and files, and when each last sent a request.

The logger and the event function run on goroutines of their own behind a bounded queue. A slow one loses records and delays nothing else.
