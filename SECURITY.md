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
- Beside the certificate there is no authorization: every peer can do what a client with a route can do.
- `Limits.Handshakes` and `WithFrameTimeout` bound what an unknown client can hold.
- AdsLib does not compare the name in a certificate when it trusts a CA. For such a client, everyone with a certificate of that CA can be the device. Use a CA for this purpose only, or fingerprints.

### Others

Discovery and routes over UDP (package `discovery`):

- A request for a route carries the user name and password of the device in clear. `AddRoute` sends nothing without `InsecureSendPasswordInClear`, whatever the password is. It never sends to a broadcast, multicast or network address, and sends one datagram only.
- `Route` and `RouteRequest` do not show the password when they are formatted, logged or encoded as JSON.
- An answer proves nothing about its sender. A random invoke ID only keeps out those who have not seen the request.
- `Responder` listens on loopback unless it gets another address, and refuses every route without a handler. Its answers can be larger than a request, so do not offer it to an untrusted network.

Files (`client.Files`, `server.Files`):

- A file in the boot directory of a TwinCAT device can become the program that runs after the next start. Only the routes of the device protect it.
- The client does not confine a path: the device resolves `..` and variables such as `%TC_INSTALLPATH%`. Check a path that comes from outside before you use it. A name in a listing that has a separator is an error, as it could lead somewhere else on the machine of the client.
- A server has no files until the application calls `ServeFiles`. The directory is opened with `os.Root`: neither `..` nor a symbolic link leads out of it, and only regular files are used. Writing and deleting have to be permitted one by one.
- Another program that may write to the same directory of the device can change a temporary file between its check and its rename.

Bytes from the network are untrusted input. Lengths are checked against limits before memory is allocated, wrong framing ends the connection, and every decoder, the request path of the server and the responder have a fuzz target. The limits of connections, handlers and memory are for the whole client or server; a client with a route can still use them up.
