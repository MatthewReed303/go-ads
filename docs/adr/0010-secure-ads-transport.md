# ADR 0010: Secure ADS: what goes over the wire, TLS 1.2 next to 1.3, and who is trusted

- Status: Accepted (maintainer, 2026-12-27), with the amendments of the review. Point 13 is in part replaced by [ADR 0012](0012-routes-and-connections.md)
- Date: 2026-12-27
- Replaces the table of versions in [ADR 0005](0005-secure-ads-tls.md), point 1, and the `*tls.Config` of its point 2. The rest of that record stays, also what is needed before support is claimed.

## Context

ADR 0005 was written without knowing what the two sides say to each other after the TLS handshake. Since 13 December 2026 Beckhoff's AdsLib has a client for Secure ADS, which shows it. It also shows that the default of ADR 0005, TLS 1.3 only, would not reach a TwinCAT router with its default settings.

### What Beckhoff specifies

All from the [Secure ADS manual](https://download.beckhoff.com/download/document/automation/twincat3/Secure_ADS_EN.pdf), version 1.2:

| What | Chapter |
|---|---|
| TCP port 8016, from TwinCAT 3.1 build 4024.0, between ADS routers | 2 to 4 |
| The connection has TLS 1.2 | 2 |
| Self-signed certificates: each side checks the fingerprint of the other. Those that TwinCAT makes are valid from 2000 to 2061 | 5.3, 6.2 |
| A new route with self-signed certificates needs a login on the target, sent encrypted | 6.2 |
| Certificates of a shared CA: the common name has to be the name that the connection is made to, unless `IgnoreCn` is set | 6.4 |
| Pre-shared keys: an identity and a password | 6.3 |
| A route can be unidirectional: the other side sends no requests then | 5.1, 6.1 |
| `SecureOnly` refuses plain ADS | 6.5 |

The [documentation of Beckhoff.TwinCAT.Ads.TcpRouter](https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads.TcpRouter/8.0.123), a router for systems without TwinCAT, adds what Beckhoff verified with TwinCAT 3.1.4026:

- **With TLS 1.2, TwinCAT takes only `TLS_DHE_RSA_WITH_AES_256_CBC_SHA256` and `TLS_DHE_RSA_WITH_AES_128_CBC_SHA256` by default.**
- It has either TLS 1.2 or TLS 1.3, not both. `<Version>tlsv1.3</Version>` in `<RemoteConnections><Server><Tls>` of `StaticRoutes.xml` selects TLS 1.3. `tlsv1_3` is ignored.
- It refuses Secure ADS over 127.0.0.1.

That router has Secure ADS itself since version 8.0.96:

| Authentication | Incoming | Outgoing |
|---|---|---|
| Shared CA | Yes | Yes |
| Self-signed, by fingerprint | No | Yes |
| Pre-shared key | No | No |

The manual does not have the cipher suites, how a fingerprint is made, or what follows the handshake.

### What we know from source code only

[AdsLib at `8642936`](https://github.com/Beckhoff/ADS/blob/86429369ae9ab01c51ab12c551fb72a7a7caa398/AdsLib/TlsSocket.h), a client only and in no release yet:

- It offers TLS 1.2 and TLS 1.3, and lets the target choose.
- The fingerprint is the SHA-256 of the certificate.
- With a shared CA, AdsLib does not check the name.
- Right after the handshake the client sends a `TlsConnectInfo` and the target answers with one. Then AMS frames follow, **without the AMS/TCP header**: only the length in the AMS header says where one ends.

`TlsConnectInfo` is little endian and has 64 bytes, and more when the length says so:

| Offset | Bytes | Meaning |
|---|---|---|
| 0 | 2 | Length of all of it |
| 2 | 2 | Flags: answer 0x1, AMS allowed 0x2, server info 0x4, own file 0x8, self-signed 0x10, IP address 0x20, ignore the common name 0x40, add a route 0x80, always check the password 0x100 |
| 4 | 1 | Version, 1 |
| 5 | 1 | Error: 1 version, 2 the certificate does not match the host name, 3 unknown certificate, 4 unknown user or wrong password |
| 6 | 6 | AMS Net ID of the sender |
| 12, 13 | 1, 1 | Length of the user name and of the password, each with its zero |
| 14 | 2 | Length of the host name with its zero, when it has more than 32 bytes; at most 1024 |
| 16 | 16 | Reserved |
| 32 | 32 | Host name, with a zero. The rest of a longer one follows, then user name and password |

A connection carries AMS only when the answer has no error, and both the flags 0x1 and 0x2.

### What we found neither specification nor code for

- Whether a router closes the connection when a frame has the Net ID of another device.
- What the flags 0x4 and 0x8 do.

## Decision

### Versions and cipher suites

1. TLS 1.2 and 1.3 are offered by default, and an option allows only TLS 1.3. TLS 1.2 has only the ECDHE cipher suites with AEAD of `crypto/tls`.
2. **go-ads cannot connect to a TwinCAT router with its default settings.** Both sides have no cipher suite in common, because Go has none with DHE. This is a known limit and not a risk:

   | Router | go-ads |
   |---|---|
   | TwinCAT 3.1.4026 with default settings (TLS 1.2) | No |
   | TwinCAT configured for TLS 1.3 | Expected to work, not tested |
   | TLS 1.2 with a cipher suite in common | Yes |
   | Pre-shared keys | No |

   The documents recommend TLS 1.3 on the device and say how to set it. The error of a failed handshake points there.
3. No cryptography of our own, no OpenSSL and no other dependency in the core module. Older cipher suites are looked at again, separately, when there is enough demand.

### Three identities

4. They are kept apart, in the code and in the documents:

   | Identity | What it is for |
   |---|---|
   | TLS certificate | Proves which router is at the other end |
   | Net ID of the router, in `TlsConnectInfo` | Names that router |
   | Net ID and port of the target, in each AMS frame | The device behind the router |

5. Who proved to be a router may not speak for every Net ID. A server has a list of the routers it knows, each with a Net ID and what its certificate has to be. It takes only frames whose source is the Net ID of that connection. The routes and permissions that the server had before still count, after that.
6. A client gets the Net ID of the router to look at. It does not compare it with the target, which can be another device behind the router.

### Certificates

7. The application chooses one of two modes, and there is no default. Both sides always present a certificate.

   | Mode | What is verified |
   |---|---|
   | Fingerprint | The SHA-256 of the certificate itself, not of one above it, and its validity dates. Several fingerprints can be given, to replace a certificate |
   | Shared CA | The chain up to the given CA and no other, the validity dates, the intended usage, and the name |

8. The name is the host of the address unless the application gives another. The names in the certificate (SAN) count. Beckhoff's examples make certificates with a common name only, which Go ignores. `AllowLegacyCommonName` accepts that, and only when the certificate has no SAN extension: a common name never outweighs a SAN that does not match. It also needs a chain in which no certificate has name constraints: `crypto/x509` checks those for SANs only, so with them a common name could be one that the CA may not certify.
9. A new certificate is never trusted by itself, and no option turns verification off.
10. The library makes the `tls.Config`. The application gives the certificate, whose key can be in hardware, and whom it trusts. So no setting of a `tls.Config` can weaken the verification.
11. There is no session resumption: each connection is verified in full.

### After the handshake

```mermaid
flowchart TD
    A["TCP connection, port 8016"] --> B["TLS handshake"]
    B --> C["Certificate verification"]
    C --> D["TlsConnectInfo, request and answer"]
    D --> E["Identity of the router, and what it may do"]
    E --> F["AMS header and data"]
    C -->|Failure| G["Connection closed"]
    D -->|Failure| G
    E -->|Failure| G
```

12. `TlsConnectInfo` is decoded strictly: version, direction, flags, length, length and end of the host name, and the error. Lengths are checked before memory is used. AdsLib is more lenient, and that is not copied.
13. go-ads sends no user name, password or flag to add a route, and a server refuses a request that has them. Adding a route changes the device and gives away a login, so that would be a function of its own, with a record of its own.
14. No AMS frame leaves before the answer was accepted.
15. The records of TLS say nothing about where an AMS frame begins or ends.

### What a failure says about a request

16. `ErrNotSent` keeps its meaning: the request was not transmitted. `crypto/tls` can report zero bytes when a part of the encrypted record has left, so the transport counts the bytes below TLS. If any left during the write, the outcome is `ErrOutcomeUnknown`.
17. Nothing is repeated, as before: no write, and no method call.

### Server

18. TLS belongs to the listener, so it works the same for one device and for several behind a router. The server has a Net ID as a router.
19. The default address is port 8016 on the loopback interface.
20. The number of handshakes at the same time is limited. One time limit covers TLS and the exchange after it. Closing the server ends the handshakes that are running.
21. A listener with TLS does not answer plain ADS. Neither side ever falls back to it, and no route is added.
22. Private keys are never logged.

### API

23. `client.WithTLS` and `server.WithTLS`, both experimental. With it, `Dial` takes port 8016 when the address has none, and `DialSession` connects again the same way.
24. **Secure ADS is one more transport** under the interface of [ADR 0001](0001-packages-and-transport.md), and no second implementation of ADS.

## Evidence that v0.15.0 needs

| Client | Server | Authentication |
|---|---|---|
| go-ads | Beckhoff's TcpRouter | Shared CA |
| Beckhoff's TcpRouter | go-ads | Shared CA |
| Beckhoff's TcpRouter | go-ads | Fingerprint |
| go-ads | Server of the unit tests of AdsLib | Fingerprint |
| AdsLib | go-ads | Fingerprint |
| AdsLib | go-ads | Shared CA |
| go-ads | go-ads | Both |

- As much of the existing tests as the other side supports runs over Secure ADS: device information and state, symbols and types, reads and writes, handles, sum commands, notifications, method calls, files, and concurrent requests.
- Failures: certificates, identities, frames in parts and several at once, time limits, and a connection that ends at every step. The outcome that go-ads reports is compared with what happened at the server.
- **The [server in the unit tests of AdsLib](https://github.com/Beckhoff/ADS/blob/86429369ae9ab01c51ab12c551fb72a7a7caa398/AdsLibUnitTest/main.cpp) is a test double.** It shows that the bytes fit. It is no reference for which clients a server has to refuse.
- A result with Beckhoff's TcpRouter is none with TwinCAT. The points of ADR 0005 have to be recorded with a real router before Secure ADS is called ready for production. They do not hold up v0.15.0.

## Consequences

- Who wants to reach a TwinCAT router has to set it to TLS 1.3 first. That changes the setting for all its Secure ADS connections.
- With fingerprints, the certificate of the client has to be trusted on the device first, by hand.
- With TLS 1.2, whoever listens sees the certificates of both sides. With TLS 1.3 not.

## Alternatives

- **TLS 1.3 by default, and an option for 1.2**, as in ADR 0005. The version is negotiated, and an attacker cannot lower it unnoticed, so the option would protect nothing.
- **A TLS implementation with DHE and CBC.** It would reach TwinCAT with default settings. It also adds security code that we would have to maintain, or a dependency.
- **Adding the route in the same step**, as AdsLib and TcpRouter can. A function that connects would then change the device and send a password.
- **No check of the name with a shared CA**, as AdsLib does. Any device with a certificate of the CA could then stand in for the PLC.
- **Taking a `*tls.Config` of the application**, as in ADR 0005. Too many of its settings can turn off what this record decides.
- **Waiting for a device.** Only the claim of support needs one.
