# ADR 0012: Programs on a local router, a first route, and a device that restarts

- Status: Accepted (maintainer, 2026-12-27, with four amendments: shared ownership, what a restart ends, the first route, and pruning). Replaces point 9 of [ADR 0008](0008-router-and-reconnection.md), and point 13 of [ADR 0010](0010-secure-ads-transport.md) in part
- Date: 2026-12-27

## Context

go-ads reaches a device only from a machine of its own, with a route that somebody made before. Three things are missing: running next to a TwinCAT router on the same machine, getting the first route, and noticing that TwinCAT restarted while the connection stayed. Other implementations have them.

### What Beckhoff specifies

| What | Source |
|---|---|
| The first two bytes of the AMS/TCP header are reserved and must be 0 | [AMS/TCP header](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/115846283.html) |
| The same two bytes, as `AmsTcpHeaderFlags`: 0x0000 an AMS command, 0x0001 close a port (`AMS_TCP_PORT_CLOSE`), 0x1000 connect a port (`AMS_TCP_PORT_CONNECT`), 0x1001 a note of the router (`AMS_TCP_PORT_ROUTER_NOTE`). Two more ask for the NetID and the kind of runtime, without their numbers | Documentation in the package [Beckhoff.TwinCAT.Ads.Abstractions](https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads.Abstractions) 8.0.123 |
| The router has a channel for programs on its machine: TCP, by default on 127.0.0.1, or a Unix socket. By default nobody else may use it | [Beckhoff.TwinCAT.Ads.TcpRouter](https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads.TcpRouter) |
| The socket is `/run/ams/tcsyssrv.ams.sock` on Linux and `/var/run/ams/tcsyssrv.ams.sock` on TwinCAT/BSD | Documentation in Beckhoff.TwinCAT.Ads.Abstractions |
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
- A port stays taken after its connection ended without a close: it was not free again 25 s later.
- **What a registered server learns about its clients.** A notification to a port that its client gave back comes back with the error 0x6 in the AMS header. When the client ended without giving it back, nothing comes. There is no other message about a client.
- The router gives the next number to each client, so a port comes back only after all others.
- ads-rs, ads-client and ads-async send the same bytes. No TwinCAT router was tested.

### Who can take part in a login

The router of the .NET packages accepts connections with a shared CA only: its documentation says so for `AdsSecureServer`, as ADR 0010 has it. It can send a login, and it cannot receive one. AdsLib is a client only. So **no independent server that accepts a login is known to us**, and the tests below say what that leaves open.

### From the source of other implementations only

| What | Source |
|---|---|
| Login: flags 0x10, 0x20, 0x40, 0x80 and 0x100 in the identification of ADR 0010, then the user and the password, each with a zero. Only with self-signed certificates | AdsLib |
| Bits 8 to 11 of the flags of the system service count its starts, and are never 0 when supported | AdsLib |
| Another field of the same answer is an index of the starts | ads-client |
| A device can send samples of an earlier connection from the same address. ads-client and ads-async delete those notifications | ads-client, ads-async |

A capture of a real device has 4 as the index and 0 as the flags. So neither counter alone is enough.

## Decision

### A client on a local router

1. `client.WithRegistration(port)` makes `Dial` ask the router for a port, 0 for any. The address in the answer is that of the client. It cannot be used together with `WithLocalAddr` or `WithTLS`: `Dial` fails.
2. `Dial` takes `unix:` and a path as an address. `client.LocalRouterAddress` says where the router of this machine is expected: the first of the sockets above that exists, or else 127.0.0.1:48898. `Dial` itself never tries a second address.
3. `Close` gives the port back, and waits for the answer for a short time only.
4. A note that the router stopped or was removed ends the connection, with an error of its own. A `Session` then connects and registers again. Frames other than AMS commands stay a framing error on a connection without registration.
5. `Client.Device` replaces nothing. The NetID of the machine is that of `Client.LocalAddr`.

### A server on a local router

6. `Server.Register` connects a server to a router and serves there under its port. The NetID has to be the one of the router. The router decides who may send, so the routes of the server do not apply, and a server that has some is refused, as in ADR 0008, point 3.

### Our router for local programs

7. `Router.ServeLocal` takes a listener for programs on this machine: a Unix socket, or TCP on a loopback address. Anything else is an error. It is a listener of its own, because who connects there needs no route. Who may open the socket is decided by the permissions of its file.
8. A registered program is reached like a device of the router, by local programs and by clients with a route. A port that is taken, by a device or a program, is refused with zeros. The ports that the router chooses are 32768 and above, one after the other, so that a number comes back as late as possible.
9. The router still forwards nothing to other machines.

### Who owns what, on a connection of several clients

10. A **logical client** is a complete AMS address, NetID and port, on one connection. Handles, subscriptions, open files and running requests belong to a logical client and a device. This holds for every connection, not only for a registered one. One client cannot use, release or end anything of another, and a number of another one is answered like a number that never existed.
11. Our router checks the complete address. A request must have the NetID of the router and a port of its connection as its source, and so must an answer. Anything else is dropped and counted: it is not passed on, and changes nothing. A client with a route cannot use the NetID of the router at a program: 0x723.
    A program sees only the address of its clients, so point 10 cannot hold there for two connections that use one address. While the first one is there, a request of the second to a program gets 0x708, busy, and the session of go-ads tries again. Devices of the router are not concerned.
12. A registration has a number that is not used again. When it ends, because the port was given back or the connection ended, everything of its logical client ends: handles, subscriptions, files, and the requests that run. An answer that comes later is dropped. It never reaches the next owner of the same port, because the router remembers for each request which registration sent it, and not only the address.
13. When a registered *program* ends, requests that wait for its answer are answered with 0x6. When a *client* ends that may have a notification at a program, the router tells the program with the frame of a returned notification, once for each client and before any request of the next client with this address. *Amended:* the router tells the program about every client that it got a request of, since a handle, a file or a notification made with a sum command is kept there as well, and the router does not read them. A notification that comes later is dropped.
14. The limits for connections, memory, handles, subscriptions and files hold for the router as a whole or for a connection, as before, and are not multiplied by the number of logical clients. That number has a limit too, and one connection can have a quarter of it, and of the requests that wait for one program: it must not lock out all others. At a device, a client that holds nothing makes room. At a program, no address makes room while its connection is there, since the router does not know what the program has for it: a full table refuses new clients, and never gives the address of one to another.
15. **An external router does not tell when a client ends.** What we know there:

    | Event | Our router | An external router |
    |---|---|---|
    | A client gives its port back | At once | With the next notification to it: 0x6 comes back, and everything of that client ends |
    | The connection of a client breaks | At once | Never |
    | A client has only handles or files | At once | Never |
    | The router stops | – | A note, or the end of the connection: everything of all clients ends |

    So a registered server can keep what a crashed client left. The limits bound it. `Server.Clients` lists the logical clients with what they hold and when they last sent something, and `Server.ReleaseClient` ends one: the application can know more than the protocol tells. go-ads releases nothing because of silence, since a client that only listens is silent, too.

### The first route, with a password

16. `client.RegisterSecure` is a function of its own: it connects once with TLS, sends the user and the password, reads the answer, and closes. `Dial` never sends a password, also not that of a session.
17. The password leaves only after the certificate of the target matched a fingerprint of the caller. Without a fingerprint, or with another certificate, the operation ends there: nothing is sent, nothing else is tried, and no option changes that.
18. The caller names the device it means, by NetID. The target says its own in its answer, which is after the login. When it is another one, the call ends with an error that says that the route exists and at which device, and returns no connection.
19. The target may have changed when no answer comes. That is "outcome unknown", and is not repeated. A refused login is an error that matches `secure.RefusedLogin`.
20. A server accepts a login only with `secure.Server.Login`, a function of the application that gets the user, the password, the NetID and the fingerprint, and decides. There is no default. Failed logins are limited, and a good one does not clear the count of an address.
21. **The application keeps the new peers.** The server trusts one that was accepted until it is closed. It writes nothing to a disk: `Login` has all that is needed to do so, and `secure.Server.Peers` takes it at the next start.
22. A user name and a password never get into a log, an event, an error, a statistic or a capture. The type that has them prints as redacted in every format of `fmt`, `log/slog` and JSON, or as a number in a field that is not exported, where `fmt` calls no method. The buffer with them is cleared after use, as far as Go allows it.

### Connect by address

23. The new package `connect` joins what exists: ask for the NetID, connect, read the state of the system service. When that gets no valid answer, and only when the caller gave a route to add, it adds the route once and connects again.
24. **A failure of the verified identity ends the operation.** Only the failures that a missing route has lead to point 23: a connection that ends before the first answer, or silence. An untrusted certificate, a refused identification, a wrong NetID and an answer that cannot be read do not.
25. The route is added at the device that was asked for. The caller can give its NetID, and then another one ends the operation before anything is sent that changes a device. Without it, the device that answered first is the one: when the NetID is another one after the route was added, that is an error.
26. Adding the route and connecting afterwards are two outcomes. The error says which one failed, and what is known about the route: not added, added, or unknown. A route that was added stays there: removing it could take the route that somebody else needs.
27. Without a route to add it changes nothing, and the error says that a route is probably missing. "Probably": the same can have other reasons.
28. The answer for the NetID over UDP is not authenticated. The rule for a password in clear stays: `discovery.InsecureSendPasswordInClear`, or a login over TLS (point 16).

### A device that restarts

29. `Session.WatchRestarts` reads the state of the system service of a device again and again, every 2 s by default. It is off unless asked for: it is traffic that the caller did not write.
30. A restart is a change of the index, or of the counter in the flags when both values are not 0.
31. A device has a **generation** in each client: a number for its NetID, which is that of all its ports. A confirmed restart begins the next one. Other devices behind the same router keep theirs.
32. What belongs to an earlier generation is of no use any more. This holds for symbol handles, method handles, type tables, what is known about the revision and the text of the program, open files, and variables of `client.Open`. Each use ends with an error that matches `ErrRestarted`, before anything is sent: `ErrNotSent`. Closing one sends nothing, since the device may have given its number to somebody else.
33. A request that is on its way at that moment ends as "outcome unknown", also a read. Its answer is dropped, and cannot belong to a request of the next generation.
34. Nothing is restored except subscriptions of a session. They get a `Gap` before the first new sample, and the name and type are compared again, as in ADR 0008, points 14 to 17. A handle for writing is never opened again, and a change is never repeated.
35. A restart shows only at the next look. Between the restart and that, the device itself refuses old handles, or does not. The documentation says so.
36. A device that does not have this state gives an error to the caller. When a request of the watch gets no answer, and nothing else came over the connection since, the session gives the connection up.
37. `Session.Restart` asks a device to restart in run or config mode and waits until a counter changed and the state is reached. It reads the state first. If the device has no counter, it sends nothing. The request is sent once. The end of the wait is not a failure of the restart, and the error says so.

### Notifications of an earlier connection

38. `client.WithPruning` deletes a notification at the device when a sample comes for a handle that nobody here has. It is off by default, and only for an application that is **the only user of its AMS address**: another program with the same one would lose its own. The documentation of the option says it first.
39. A sample can arrive before the answer that has its handle. While a subscription at that device is being made, or one was given up without an answer, nothing is deleted there.
40. It is bounded: one request at a time, each handle once in a connection, and a limited number of handles that are remembered. What is over the limit is dropped and counted, as without the option. It uses no place of the requests of the application, and its failure is counted only.
41. A handle is deleted on the connection and in the generation of the device in which its sample came. When either ended, it is forgotten.

### Names

42. The flags of a route and of the system state get names, and `discovery.Device` the description and the full host name. A bit without a name stays visible as a number.

## Consequences

- A program can run on the TwinCAT machine itself, and several programs share one router.
- Any program on the machine that can open the local channel can send as any free port. That is how the channel of TwinCAT works; ADS has no users.
- A server that several clients reach over one connection now separates them. Before, the .NET router could be such a connection, and its clients shared their handles.
- An SSH tunnel or proxy that ends at a loopback listener makes everybody at its other end a local program. The documentation says it.
- Everything here is experimental: the bytes come from a package, a measurement and other implementations, not from a protocol specification.

## Tests

- .NET: a client and a server of go-ads on the .NET router, and a .NET client and server on ours, over TCP and a Unix socket. ads-rs and ads-client on ours.
- Registration: a taken port, an answer of zeros, too short or cut, a note at any time, the end during the registration.
- Ownership: two clients with equal numbers over one connection, a program that sends as another or with another NetID, a port that gets a new owner while a request of the old one runs, a client that is gone with and without a word, the limits with many clients.
- Restart: each counter alone, both, a counter that wraps, one that goes from 0 to a value, a device that goes silent. Two devices behind one router, of which one restarts, with each kind of handle, a file and a write on its way. With virtual time.
- Login, with what each pair shows:

  | Client | Server | What it shows |
  |---|---|---|
  | AdsLib, .NET | go-ads | Our server understands independent clients. The right password adds a peer, a wrong one does not |
  | go-ads | go-ads | The whole operation, each failure, and that no password leaves before the certificate matched |
  | go-ads against the bytes that AdsLib sends for the same input | – | Our client sends what an independent one does |

  **That an independent server accepts the login of go-ads is not shown**, as there is none. The functionality matrix says so.
- Pruning: a sample before the answer of its own subscription, two programs, more handles than the limit, a reconnection in between.
- Connect: nothing is sent to change a device unless the caller gave a route. Each failure of an identity ends it. Another NetID after the route was added.
- A search for a known user and password in all that is logged, counted, printed and returned as an error.

## Alternatives

- **Register whenever the address is 127.0.0.1.** A tunnel to a remote device has that address too.
- **One listener that takes loopback connections for local ones**, as the .NET router does. Then the source address is the only protection, on a port that is open to the network.
- **A login in `Dial`.** Every reconnection would send the password, and could change the device.
- **Watching restarts always.** A device without a system service, such as a small controller, would see requests that fail every two seconds.
- **Releasing a silent client** of an external router after some time. A client that only listens is silent, and would lose its subscriptions without a word.
- **Opening handles again after a restart.** The program can be another one, and a write would go to a variable that has the same name by chance.
- **Pruning by default**, as in ads-client. It breaks a second program, and the reason is hard to find.
