# ADR 0012: Programs on a local router, a first route, and a device that restarts

- Status: Proposed. Replaces point 9 of [ADR 0008](0008-router-and-reconnection.md), and point 13 of [ADR 0010](0010-secure-ads-transport.md) in part
- Date: 2026-12-27

## Context

go-ads reaches a device only from a machine of its own, with a route that somebody made before. Three things are missing: running next to a TwinCAT router on the same machine, getting the first route, and noticing that TwinCAT restarted while the connection stayed. Other implementations have them.

### What Beckhoff specifies

| What | Source |
|---|---|
| The first two bytes of the AMS/TCP header are reserved and must be 0 | [AMS/TCP header](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/115846283.html) |
| The same two bytes, as `AmsTcpHeaderFlags`: 0x0000 an AMS command, 0x0001 close a port (`AMS_TCP_PORT_CLOSE`), 0x1000 connect a port (`AMS_TCP_PORT_CONNECT`), 0x1001 a note of the router (`AMS_TCP_PORT_ROUTER_NOTE`). Two more ask for the NetID and the kind of runtime, without their numbers | Documentation in the package [Beckhoff.TwinCAT.Ads.Abstractions](https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads.Abstractions) 8.0.123 |
| The router has a channel for programs on its machine: TCP, by default on 127.0.0.1, or a Unix socket. By default nobody else may use it | [Beckhoff.TwinCAT.Ads.TcpRouter](https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads.TcpRouter) |
| A route with a user and a password: the target adds a route for the client's certificate on the first connection. Self-signed routes need the fingerprint of the target. TwinCAT refuses Secure ADS over 127.0.0.1 | The same |
| Ports 32768 to 65535 are for clients, and a client gets one when it first uses the router | [TE1000](https://download.beckhoff.com/download/document/automation/twincat3/TwinCAT_3_ADS_INTRO_EN.pdf), section 3 |

The page and the package contradict each other only at first sight: the page describes frames between machines, the package also those on one machine. ADR 0008 did not know the second source, and left the registration out for that reason.

### What we measured

The documentation does not have the length of each field, nor the answer of an error. We sent frames to the router of the .NET packages, 8.0.123. All numbers are little endian, behind the 2 bytes above and a length of 4 bytes.

| Frame | Request | Answer |
|---|---|---|
| 0x1000 connect | port, 2 bytes; 0 for any | NetID, 6 bytes, and port, 2 bytes. **All zero when the port is taken.** There is no error code |
| 0x0001 close | port, 2 bytes | 4 bytes, 0 |
| 0x1002 NetID | nothing, or 4 bytes | NetID, 6 bytes |
| 0x1003 kind of runtime | 4 bytes | 4 bytes; 1 there |
| 0x1001 note | – | 4 bytes, without a request: 0 when the router stops. ads-client also names 1 for started and 2 for removed |

- One connection can have several ports.
- A request whose source is not a port of the connection gets no answer.
- A port stays taken for a while after its connection ended without a close.
- ads-rs, ads-client and ads-async send the same bytes. No TwinCAT router was tested.

### From the source of other implementations only

| What | Source |
|---|---|
| The path `/run/ams/tcsyssrv.ams.sock` on TwinCAT/BSD and Beckhoff RT Linux | tcads-rs |
| Login: flags 0x10, 0x20, 0x40, 0x80 and 0x100 in the identification of ADR 0010, then the user and the password, each with a zero. Only with self-signed certificates | AdsLib |
| Bits 8 to 11 of the flags of the system service count its starts, and are never 0 when supported | AdsLib |
| Another field of the same answer is an index of the starts | ads-client |
| A device can send samples of an earlier connection from the same address. ads-client and ads-async delete those notifications | ads-client, ads-async |

A capture of a real device has 4 as the index and 0 as the flags. So neither counter alone is enough.

## Decision

### A client on a local router

1. `client.WithRegistration(port)` makes `Dial` ask the router for a port, 0 for any. The address in the answer is that of the client. It cannot be used together with `WithLocalAddr` or `WithTLS`: `Dial` fails.
2. `Dial` takes `unix:` and a path as an address. `client.LocalRouterAddress` says where the router of this machine is expected: the socket above when it exists, or else 127.0.0.1:48898. `Dial` itself never tries a second address.
3. `Close` gives the port back, and waits for the answer for a short time only.
4. A note that the router stopped or was removed ends the connection, with an error of its own. A `Session` then connects and registers again. Frames other than AMS commands stay a framing error on a connection without registration.
5. `Client.Device` replaces nothing. The NetID of the machine is that of `Client.LocalAddr`.

### A server on a local router

6. `Server.Register` connects a server to a router and serves there under its port. The NetID has to be the one of the router. The router decides who may send, so the routes of the server do not apply, and a server that has some is refused, as in ADR 0008, point 3.
7. All clients then come over one connection. Handles, subscriptions and open files belong to the AMS address of a client, not to the connection. One client cannot use or release those of another.

### Our router for local programs

8. `Router.ServeLocal` takes a listener for programs on this machine: a Unix socket, or TCP on a loopback address. Anything else is an error. It is a listener of its own, because who connects there needs no route. Who may open the socket is decided by the permissions of its file.
9. A registered program is reached like a device of the router, by local programs and by clients with a route. A port that is taken, by a device or a program, is refused with zeros. The ports that the router chooses are 32768 and above.
10. A request must have a port of its connection as its source, and an answer too. Anything else is dropped and counted. When the connection ends, its ports are free at once.
11. The router still forwards nothing to other machines.

### The first route, with a password

12. `client.RegisterSecure` is a function of its own: it connects once with TLS, sends the user and the password, reads the answer, and closes. `Dial` never sends a password, also not that of a session.
13. The password leaves only after the certificate of the target matched a fingerprint of the caller. Without a fingerprint nothing is sent.
14. The target may have changed when no answer comes. That is "outcome unknown", and is not repeated. A refused login is an error that matches `secure.RefusedLogin`.
15. A server accepts a login only with `secure.Server.Login`, a function of the application that gets the user, the password, the NetID and the fingerprint. It returns whether the client becomes a peer. There is no default, and go-ads keeps no password. Failed logins are limited for each address.

### Connect by address

16. The new package `connect` joins what exists: ask for the NetID, connect, read the state of the system service. When that gets no valid answer, and only when the caller gave a route to add, it adds the route once and connects again.
17. Without that route it changes nothing, and the error says that a route is probably missing. "Probably": a device without a route closes the connection or stays silent, which can have other reasons.
18. The answer for the NetID is not authenticated. The rule for a password in clear stays: `discovery.InsecureSendPasswordInClear`, or a login over TLS (point 12).

### A device that restarts

19. `Session.WatchRestarts` reads the state of the system service of a device again and again, every 2 s by default. It is off unless asked for: it is traffic that the caller did not write.
20. A restart is a change of the index, or of the counter in the flags when both values are not 0. The subscriptions of that device then get a `Gap` and are made again, as in ADR 0008, point 17.
21. A device that does not have this state gives an error to the caller. When a request of the watch gets no answer, and nothing else came over the connection since, the session gives the connection up.
22. `Session.Restart` asks a device to restart in run or config mode and waits until a counter changed and the state is reached. It reads the state first. If the device has no counter, it sends nothing. The request is sent once. The end of the wait is not a failure of the restart, and the error says so.

### Notifications of an earlier connection

23. `client.WithPruning` deletes a notification at the device when a sample comes for a handle that nobody here has. It is off by default: another program with the same AMS address would lose its own.
24. A sample can arrive before the answer that has its handle. So nothing is deleted while a subscription at that device is being made. Each handle is tried once.

### Names

25. The flags of a route and of the system state get names, and `discovery.Device` the description and the full host name. A bit without a name stays visible as a number.

## Consequences

- A program can run on the TwinCAT machine itself, and several programs share one router.
- Any program on the machine that can open the local channel can send as any free port. That is how the channel of TwinCAT works; ADS has no users.
- Points 7 and 10 need the address of the client in the tables of the server.
- An SSH tunnel or proxy that ends at a loopback listener makes everybody at its other end a local program. The documentation says it.
- Everything here is experimental: the bytes come from a package, a measurement and other implementations, not from a protocol specification.

## Tests

- .NET: a client and a server of go-ads on the .NET router, and a .NET client and server on ours, over TCP and a Unix socket. ads-rs and ads-client on ours.
- Login: AdsLib and .NET against go-ads, and go-ads against .NET. The right password adds a peer, a wrong one does not, and with a wrong fingerprint no password leaves.
- Registration: a taken port, an answer of zeros, too short or cut, a note at any time, the end during the registration.
- Two clients with equal handles over one connection. A program that sends as another.
- Restart: each counter alone, both, a counter that wraps, one that goes from 0 to a value, a device that goes silent. With virtual time.
- Pruning: a sample before the answer of its own subscription, and two programs.
- Connect: nothing is sent to change a device unless the caller gave a route.

## Alternatives

- **Register whenever the address is 127.0.0.1.** A tunnel to a remote device has that address too.
- **One listener that takes loopback connections for local ones**, as the .NET router does. Then the source address is the only protection, on a port that is open to the network.
- **A login in `Dial`.** Every reconnection would send the password, and could change the device.
- **Watching restarts always.** A device without a system service, such as a small controller, would see requests that fail every two seconds.
- **Pruning by default**, as in ads-client. It breaks a second program, and the reason is hard to find.
