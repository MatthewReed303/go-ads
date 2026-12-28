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

### Secure ADS

`client.WithTLS` and `server.WithTLS` encrypt the connection, and both sides prove who they are. This is experimental, and was not tested with a TwinCAT router: do not rely on it in production ([LIMITATIONS.md](LIMITATIONS.md#secure-ads)). The cryptography is that of the Go standard library.

- TLS 1.2 and 1.3, or 1.3 only with `TLS13Only`. TLS 1.3 is the recommended setting.
- Each side verifies the certificate of the other one, by its SHA-256 fingerprint or by a CA that you name. The CAs of the operating system are not used. Both ways check the dates. With a CA, the certificate also has to have the expected name and purpose. `AllowLegacyCommonName` takes a common name instead, and only from CAs without name constraints. No option turns this off, and no certificate is trusted because it is the first.
- Get a fingerprint over a channel that you trust. One in an answer over UDP proves nothing.
- Nothing falls back to plain ADS. A server with TLS answers nothing without it.
- The server ties each NetID to a certificate (`Peers`), and ends a connection with a request from another NetID. Who has a certificate still needs a route, and each write the permission it needed before.
- `client.RegisterSecure` sends a user and a password once, and only after the certificate matched a fingerprint that the caller gave. `Dial` never sends one. A server takes a login only with `secure.Server.Login`, which decides; after 5 failures within a minute, an address is refused without asking, and a good login does not clear that count. Who it lets in is trusted until the server is closed. A server keeps 1024 routes from logins and forgets none before that: with that many, a login that needs another route is refused, so let `Login` count what it lets in when a user may choose many NetIDs.
- `secure.Login` prints as "redacted". No log record, event, error or counter has a user or a password.
- Beside the certificate there is no authorization: every peer can do what a client with a route can do.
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
- Port 10000 (`adscodec.PortSystemService`) has the files, the registry and the start of programs. Name it in a rule only for clients that may do all of that.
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
- A server has no files until the application calls `ServeFiles`. The directory is opened with `os.Root`: neither `..` nor a symbolic link leads out of it, and only regular files are used. Writing and deleting have to be permitted one by one.
- Another program that may write to the same directory of the device can change a temporary file between its check and its rename.

Bytes from the network are untrusted input. Lengths are checked against limits before memory is allocated, wrong framing ends the connection, and every decoder, the request path of the server and the responder have a fuzz target. The limits of connections, handlers and memory are for the whole client or server; a client with a route can still use them up.
