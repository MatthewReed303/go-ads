# Security policy

## Reporting a vulnerability

Do not open a public issue. Report it in a [private advisory](https://github.com/otfabric/go-ads/security/advisories/new) or to **security@otfabric.io**, with a description, the steps to reproduce it and the affected version.

## Supported versions

| Version | Supported |
|---|---|
| Latest release | Yes |
| Older releases | No |

## Threat model

Plain ADS has no encryption and no authentication of a peer. Anyone who can reach the port of a device can use it, within what the device's routes allow. Keep it on a protected network.

What the server does about it:

- It lets nobody in until the application names a client with `WithRoute`: an AMS NetID and the IP address it connects from. Both can be forged by someone on the network path. `InsecureAllowAnyClient` turns the check off.
- It listens on loopback unless it gets another address.
- A symbol is read-only unless it was added as `Writable`, by whichever command a client tries to write it, sum commands included. Index groups and WriteControl need a handler.
- `WithEvents` reports connections and changes, without their data.
- `WithAuthorizer` lets the application refuse single requests: see [Access decisions](#access-decisions).

Every limit and timeout, with its default and what happens at it, is in one place: [LIMITATIONS.md](LIMITATIONS.md#limits-and-timeouts).

### Access decisions

ADS has no users and no rights. `server.WithAuthorizer` adds a place where the application decides about each request, before the server or a handler acts on it: `func(ctx context.Context, req server.AccessRequest) error`, where nil allows and any error refuses. Without it, everything is as before: who has a route may do what the symbols and handlers permit.

**It cannot be stronger than what the transport knows about the sender.** `AccessRequest.Identity` says what that is:

| `Identity` | What is known | What it is worth |
|---|---|---|
| `IdentityClaimed` | Plain ADS over TCP: the source NetID that the peer wrote into the frame, and the remote IP address | Nothing is proved. Both can be forged by someone on the network path or at the address of a route. A decision by NetID separates clients that cooperate, and is no defence against one that does not |
| `IdentityVerified` | Secure ADS: `Secure` has the NetID of the peer's router and the fingerprint of its certificate, both verified in the handshake | The peer holds the key of a certificate that `secure.Server` trusts for that NetID. The AMS port, and a NetID behind that router, are still claimed. A user from `Login` is not kept: a login adds a route for a certificate, and later connections are known by the certificate |
| `IdentityTransport` | `PeerConn`: the listener of another transport named the NetID | What that transport proves. A broker or a serial line proves nothing about an AMS address |
| `IdentityLocal` | A program on the same machine, or the router of the machine | The operating system decided who could connect |

The classes are read, write, control, subscribe, file, method and route change. What they mean exactly:

- A class is what the request asks of the server, not what a handler of the application does with it. A read of an index group with a handler is a read.
- A sum command (0xF080 to 0xF086) is decided item by item. The function is not asked about the sum, but about every item, in order and before the first one is carried out, as if the item had been sent alone: with the class, the command, the index group, the index offset and the length of the request that carries the item alone. `AccessRequest.Sum` has the index group of the sum. An item that is refused has the code of the refusal in its place in the answer and no effect, and the other items are carried out. So a write to the index group that adds a route is a route change inside a sum as outside of it, at a device of this server, and the call of a method by its handle is a method call. All items of one sum share one place among the decisions and one `WithAuthorizerTimeout`: an item without a decision at that time is refused. A sum of reads without return codes (0xF080 with the index offset 0) cannot say which item was refused, and is refused as a whole.
- A route change and a request to the files are asked as such where this server carries them out: at a device of this server, at any AMS port, by the same table that gives the request to `ServeRoutes` or `ServeFiles`. The index groups that add, remove and switch a route are a route change there also when the device has no `ServeRoutes`.
- A request that a router forwards to a device on another machine, or to a program on its own, is classed by what the router can read of it, and has `Forwarded` set. A method call is a write there, as its handle means nothing to the router. The router carries nothing of such a request out, and changes no route of its own: the index groups of routes and of files are a route change and a request to the files only at the system service of the target (AMS port 10000), where Beckhoff has them. At any other port of that device or program they are what it makes of them, which the router cannot know: a write to them is asked as a write, and who refuses route changes only lets it pass to the device or program, which decides. A program on the machine of the router that sends a request to a device on another machine is asked about as a client is, with `IdentityLocal`. A request that the router cannot read is refused without a call and is not passed on, to a device on another machine and to a program alike: a sum with more items than `Limits.SumItems`, a sum that is cut off or otherwise malformed, a sum inside a sum, and a command that is none. The rules of `Router.Forward` are checked first. A sum is decided item by item there as well: the device does not get an item that was refused, and the client has its code in the answer. A program on the machine of the router gets its frames unchanged, so a sum for it with an item that is refused is refused as a whole. Without an authorizer the router does not read what it passes to a program.
- Notifications that a device sends, and answers, are not requests and are not asked about.
- A request for a port or a device that is not there, and one that is malformed, gets its own answer without a call, and does nothing: it is neither carried out nor passed on.
- One function of the server turns a request into its questions and their verdict, for every destination (a device of the process, a device on another machine, a program of the machine) and every way in (TCP, Secure ADS, a `PeerConn`, a program). A request that it cannot class has the verdict "refused": there is no way past it for a request that was not asked about.

The function only restricts: read-only symbols, the permissions of files and the rules of forwarding hold whatever it returns. It fails closed: a panic, an answer after `WithAuthorizerTimeout` (5 seconds), the end of the connection or no place for the decision refuse the request with `CodeAccessDenied`. It runs on its own goroutine without a lock of the server. While it runs, the requests behind it on the same connection wait, so a slow decision delays that client and no other.

A decision keeps one of `Limits.Handlers` places (32) until the function returns, also when it returns after its time. One source, an IPv4 address or an IPv6 network of 64 bits, has a quarter of the places (8) and one connection an eighth (4), at least one each. A connection that holds its share, which it can only with decisions that did not return in time, is refused without a call. Every other request waits for a place of its address and then of the server, in the order of coming, and at most for the time of `WithAuthorizerTimeout` together with the decision. So one client with many connections and a slow function fills its own share and waits there: a client at another address still finds 24 places. `Stats.AuthorizerBusy` counts the requests that got no place, and `AuthorizerWaited` those that had to wait. Clients behind one address (a NAT, or the programs of one machine) share the places of that address, and so do the connections of a `PeerConn`, which have none. A refusal is a `RequestRefused` event.

### Secure ADS

`client.WithTLS` and `server.WithTLS` encrypt the connection, and both sides prove who they are. It was tested with software of Beckhoff, and not with a TwinCAT router: try it with yours before you rely on it ([LIMITATIONS.md](LIMITATIONS.md#secure-ads)). The cryptography is that of the Go standard library.

- TLS 1.2 and 1.3, or 1.3 only with `TLS13Only`. TLS 1.3 is the recommended setting.
- Each side verifies the certificate of the other one, by its SHA-256 fingerprint or by a CA that you name. The CAs of the operating system are not used. Both ways check the dates. With a CA, the certificate also has to have the expected name and purpose. `AllowLegacyCommonName` takes a common name instead, and only from CAs without name constraints. No option turns this off, and no certificate is trusted because it is the first.
- Get a fingerprint over a channel that you trust. One in an answer over UDP proves nothing.
- Nothing falls back to plain ADS. A server with TLS answers nothing without it.
- The server ties each NetID to a certificate (`Peers`), and ends a connection with a request from another NetID. Who has a certificate still needs a route, and each write the permission it needed before.
- `client.RegisterSecure` sends a user and a password once, and only after the certificate matched a fingerprint that the caller gave. `Dial` never sends one. A server takes a login only with `secure.Server.Login`, which decides; after 5 failures within a minute, a source (an IPv4 address or an IPv6 network of 64 bits) is refused without asking, and a good login does not clear that count. The server remembers 1024 sources: one more takes the place of the one with the fewest failures. So who has fewer than 1024 addresses cannot reset the count of a source that is refused, and nobody keeps others from logging in; who has more is not held to the limit of each. Who it lets in is trusted as long as the server keeps its route. A server keeps 1024 routes from logins. With that many, a login that needs another route takes the place of the one that was used longest ago and has no connection, and is refused only when every route has a connection. So a peer with a valid login can make the server forget routes of others that are not connected, by logging in with many NetIDs: those log in again with their next connection, and `Stats.RoutesForgotten` counts them. Let `Login` count what it lets in when a user may choose many NetIDs.
- `secure.Login` prints as "redacted". No log record, event, error or counter has a user or a password.
- Beside the certificate there is no authorization unless the application adds it with `WithAuthorizer`: every peer can do what a client with a route can do.
- `secure.Server.Login` runs on its own goroutine for at most 5 seconds. A call that panics or is late refuses the login, and at most 8 run at a time: further logins are refused meanwhile, and peers with a known certificate are not affected.
- A login adds a route and a certificate. A server keeps 1024 such routes and 8 certificates for a NetID. When the routes are full, a new login replaces the one that was used longest ago and has no connection; a route never goes while its peer is connected. Routes of `WithRoute` and `Peers` are not counted and never replaced.
- `Limits.Handshakes` and `WithFrameTimeout` bound what an unknown client can hold.
- AdsLib does not compare the name in a certificate when it trusts a CA. For such a client, everyone with a certificate of that CA can be the device. Use a CA for this purpose only, or fingerprints.

### Programs on the same machine

- `Router.ServeLocal` gives every program that can connect to its listener a free AMS port, without a route. It takes only a Unix socket or a loopback address. The permissions of the socket decide who that is; on loopback it is every user of the machine. An SSH tunnel or a proxy that ends there makes everybody at its other end a local program.
- The router checks that a program sends only from its own ports. What a client holds ends with its port, and never belongs to the next owner of that port.
- `Server.Register` trusts the router of the machine to decide who may send requests.

### Forwarding

`Router.Forward` lets clients use a device with the rights of the router. A device gives a route full access, so what a client may do is up to the rules here:

- Nothing is forwarded without a rule that names the target, the clients and the ports. There are no wildcards. A client without a rule gets the same answer as for a device that does not exist.
- `Observe` permits a list of operations and refuses all others, also index groups that the package does not know. **It is no guarantee that the device stays as it is**: handles and subscriptions take up room there, and what a read does is up to the device.
- Port 10000 (`adscodec.PortSystemService`) has the files, the registry and the start of programs. Name it in a rule only for clients that may do all of that. The router refuses the index groups of files whose form is not known, as it does not know where they have the handle of a file: see [LIMITATIONS.md](LIMITATIONS.md).
- The rules hold as long as a client cannot reach the device by itself. That is for the firewall to prevent.
- Whoever controls the router controls the devices behind it, and sees every value. Secure ADS on both sides is not end-to-end.
- A client of plain ADS is known by its NetID and IP address, which can be forged. `ForwardRule.SecureOnly` asks for a certificate.
- The log of the device names the router. Which client it was is in the events: `ForwardRefused`, and `ChangeDone`, `ChangeRefused` and `ChangeUnknown` for whatever may change the device.
- One hop only. Two routers that name each other are noticed, and a ring of three is not: it goes on until the limits stop it.

### ADS over MQTT

With the module [adsmqtt](adsmqtt/README.md#who-can-be-trusted), the boundary is the broker with its rules. A broker does not say who published a message. **Its logins and the rights to its topics do not prove the AMS address of a sender**: whoever may publish to the topic of a device can send it commands in the name of every client that `server.WithPeer` lets in. TLS protects the way to the broker, and not the messages from the broker. A message can be delivered twice, and a write is then done twice.

### Others

Discovery and routes over UDP (package `discovery`):

- A request for a route carries the user name and password of the device in clear. `AddRoute` sends nothing without `InsecureSendPasswordInClear`, whatever the password is. It never sends to a broadcast, multicast or network address, and sends one datagram only.
- `Route` and `RouteRequest` do not show the password when they are formatted, logged or encoded as JSON.
- `connect.Dial` asks for the NetID over UDP, so whoever can answer in the place of the device decides where the password of `Options.Route` goes. `Options.NetID` refuses a device by its NetID, which can be forged too. It changes nothing without `Options.Route`.
- An answer proves nothing about its sender. A random invoke ID only keeps out those who have not seen the request.
- `Responder` listens on loopback unless it gets another address, and refuses every route without a handler. Its answers can be larger than a request, so do not offer it to an untrusted network.

Files (`client.Files`, `server.Files`):

- A file in the boot directory of a TwinCAT device can become the program that runs after the next start. Only the routes of the device protect it.
- The client does not confine a path: the device resolves `..` and variables such as `%TC_INSTALLPATH%`. Check a path that comes from outside before you use it. A name in a listing that has a separator is an error, as it could lead somewhere else on the machine of the client.
- A server has no files until the application calls `ServeFiles`. The directory is opened with `os.Root`: neither `..` nor a symbolic link leads out of it, and only regular files are used. Writing and deleting have to be permitted one by one. A name with a control character is refused, as one with a colon or `..` is.
- Another program that may write to the same directory of the device can change a temporary file between its check and its rename.

Bytes from the network are untrusted input. Lengths are checked against limits before memory is allocated, wrong framing ends the connection, and every decoder, the request path of the server and the responder have a fuzz target. The limits of connections, handlers and memory are for the whole client or server; a client with a route can still use them up.
