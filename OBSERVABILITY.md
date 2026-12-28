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

`client.SessionSubscription.Stats` has, over all connections, `subscribed` (times it was made at the device), `samples` and `gaps` (given to the handler), `unknown` and `unanswered` (see `SessionSubscription.State` below), and `lost` (samples that were dropped by the queue or the memory limit). `SessionSubscription.State` says where a subscription is now. A subscription that waits for an answer that does not come is `SubscriptionUnanswered` after the request timeout: nothing else reports it, as the handler got its `Gap` when the interruption began. How many samples are missing in a gap is not known, and `lost` does not have them. `samplesLost` in `total` can be higher than the sum of all `lost`: it also has subscriptions that ended.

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
| `unauthorized` | Requests refused at `WithAuthorizer`, by its answer or because it failed |
| `authorizerFailed` | Those of them where it panicked, was late, had no free place or lost its connection |
| `panics` | Functions of the application that panicked or ended their goroutine: a handler, the authorizer, `secure.Server.Login`, the function of `WithEvents`. Also a fault on a goroutine of a connection, which ends that connection |
| `limitsReached` | Refusals because of a limit of connections, handshakes, memory, clients, handles, subscriptions, handlers or learned routes |
| `firstFrameLate` | Connections closed by `WithFirstFrameTimeout` |
| `routesForgotten` | Routes from logins that made room for a newer one |
| `refusedUnlisted` | Refused connections without an event of their own, because more than 32 were refused in that second. The next event has their number |
| `eventsDropped` | Events of changes (`ChangeDone`, `ChangeRefused`, `ChangeUnknown`) lost because the function of `WithEvents` was slow, or that came after the last goroutine of the server had ended |
| `refusedEventsDropped` | The same for `ConnectionRefused` |
| `securityEventsDropped` | The same for every other event |
| `logDropped` | Log records lost because the logger was slow |
| `connections`, `handlers`, `authorizers`, `memory` | Now |

No counter has a label, and no name in it comes from a peer: the set is fixed. A router counts for all its devices.

`discovery.Responder.Stats` has `requests`, `ignored` (datagrams that were no valid request), `answers`, `routeRequests`, `routesRefused`, `handlerBusy`, `handlerLate`, `panics` and `logDropped`.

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

## Log records of the server

`server.WithLogger` takes a `*slog.Logger`, for a server or a router. The default logs nothing. The messages and the names of the attributes are fixed, and part of the API:

| Level | Message | Attributes |
|---|---|---|
| Info | `ads server: listening` | `address` |
| Info | `ads server: connection accepted` | `conn`, `remote`, `identity` (`claimed`, `verified`, `transport`, `local`); with Secure ADS `netid` and `fingerprint` |
| Warn | `ads server: connection refused` | `cause`, `conn`, `remote`, `suppressed` |
| Info | `ads server: connection closed` | `conn`, `remote`, `cause` |
| Info | `ads server: route added` | `conn`, `remote`, `netid`, `fingerprint`: a login that `secure.Server.Login` accepted |
| Warn | `ads server: authorizer failed` | `cause`, `conn`, `remote`, `suppressed` |
| Warn | `ads server: limit reached` | `cause`, and `conn` and `remote` when it was that of a connection; `suppressed` |
| Warn | `ads server: accept failed` | `suppressed` |
| Error | `ads server: callback panicked` | `callback`: `handler`, `authorizer`, `login`, `events`, `connection` or `notifications` |
| Info | `ads server: shutting down`, `ads server: closed` | |

`conn` is the number that events have as `ConnID`. `cause` is the text of a `server.Cause`. A Warn record comes at most once a second for each message and cause, and `suppressed` says how many were left out since the one before. A request that the authorizer refuses is an event and a counter, and no record: it can come as often as a client likes.

No record has a value, the name of a symbol or a file, a user, a password, a key, a certificate, a frame, the text of an error or the value of a panic. `fingerprint` is the SHA-256 of a certificate, which is not a secret.

`discovery.WithLogger` does the same for a `Responder`:

| Level | Message | Attributes |
|---|---|---|
| Info | `ads discovery: listening` | `address` |
| Info, Warn | `ads discovery: route request` | `remote`, `netid`, `result` (`added` at Info, `refused` at Warn), `suppressed` |
| Warn | `ads discovery: route handler failed` | `remote`, `netid`, `cause` (`late`, `busy`), `suppressed` |
| Error | `ads discovery: callback panicked` | `callback`: `route handler` |
| Info | `ads discovery: closed` | |

Each of the records with `suppressed` comes at most once a second. None has the name, the address, the user or the password of a route request.

## Events of the server

An event has `Cause`, a value that says why: `server.CauseNoRoute`, `CauseLogin`, `CauseCertificate`, `CauseHandshake`, `CauseConnectionLimit`, `CauseHandshakeLimit`, `CauseRouteLimit`, `CauseFirstFrame`, `CauseMalformed`, `CauseForeignSource`, `CauseTransport`, `CauseClosed`, `CauseAuthorizer`, `CauseAuthorizerFailed` and the limits. `Reason` stays a text for people.

| Event | Says |
|---|---|
| `ConnectionAccepted` | `Identity`: how the peer is known. With Secure ADS `Secure` has what was verified: the NetID of its router (also in `Source`), the SHA-256 fingerprint of its certificate, the verified name when a CA was used, and the common name, serial number and end of validity of the certificate. The common name is what the certificate says, and proves nothing by itself |
| `ConnectionRefused` | `Cause`. After a handshake that got as far as a certificate, `Secure` has what the peer showed, which was not accepted: `Identity` stays empty |
| `ConnectionClosed` | `Cause` |
| `RouteAdded` | `Secure`, as above |
| `RequestRefused` | A request that `WithAuthorizer` refused: `Operation`, `Identity`, the addresses, the command, the index group and offset, the `Code` that the client got, and as `Cause` `CauseAuthorizer` or `CauseAuthorizerFailed` |
| `LimitReached` | `Cause` names the limit. At most one in a second for each limit, with `Suppressed` |

`adscodec.CommandName` gives the name of the `Command` of an event. Neither an event nor a log record has the certificate itself, a key, a user or a password.

The events have three classes, each with its own room in the queue and its own counter of losses: changes (512), refused connections (128), and everything else (384). Refused connections are also limited to 32 events in a second; `Suppressed` of the next one and the counter `refusedUnlisted` have the rest. So somebody without a route cannot push out the events of admitted clients, nor those of refusals and limits.

A function of `WithEvents` that panics loses that event and gets the next one; the counter `panics` has it.

With Secure ADS, a failed handshake is a `ConnectionRefused` event with the reason, and counts in `Refused`. The reason can hold the NetID and the names that an unknown client sent.

`server.WithEvents` takes a function that gets the security-relevant facts, in order: `ConnectionAccepted`, `ConnectionRefused`, `ConnectionClosed`, `ChangeDone` and `ChangeRefused`, and for local programs `ProgramRegistered`, `ProgramRefused` and `ClientEnded`. For devices on other machines there are `DeviceConnected`, `DeviceLost`, `ForwardRefused` with the reason, and `ChangeUnknown`: a request that may have changed the device, and was not answered. `RouteAdded` is a peer that `secure.Server.Login` let in. No event, error, log record or counter has a user name or a password. A `server.Router` has the counters and events for all its devices. An event names the connection, the addresses of the client and the device, the command, the index group and offset, and the return code. It never has the data. A method call is a change, also one without inputs; it has the index group 0xF005 and the handle as offset. When its handler returned something that does not fit, the event has a reason. A sum command gives one event for each item that changes something, or one with the index group of the command when it is refused or fails as a whole. A change that a handler finishes after `Close` is reported too: wait for `Done` of the server or router to have every event.

`Clients` of a server or router lists who holds handles, subscriptions and files, and when each last sent a request.

The logger and the event function run on goroutines of their own behind a bounded queue. A slow one loses records and delays nothing else.
