# ADR 0010: Secure ADS: what goes over the wire, TLS 1.2 next to 1.3, and who is trusted

- Status: Proposed
- Date: 2026-12-27
- Replaces the table of versions in [ADR 0005](0005-secure-ads-tls.md), point 1. The rest of that record stays, also what is needed before support is claimed.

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

The manual does not have the cipher suites, how a fingerprint is made, or what follows the handshake.

### What we know from source code only

[AdsLib at `8642936`](https://github.com/Beckhoff/ADS/blob/86429369ae9ab01c51ab12c551fb72a7a7caa398/AdsLib/TlsSocket.h), a client only and in no release yet:

- **TwinCAT has TLS 1.2 by default, and TLS 1.3 when it is configured, never both.** AdsLib offers both.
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

- Which cipher suites a TwinCAT router takes with TLS 1.2. Beckhoff's .NET sample lists only DHE with CBC, which Go does not have.
- Whether a router closes the connection when a frame has the Net ID of another device.
- What the flags 0x4 and 0x8 do.
- A server for use: none of the seven adapters of ads-interop answers on port 8016. The [unit tests of AdsLib](https://github.com/Beckhoff/ADS/blob/86429369ae9ab01c51ab12c551fb72a7a7caa398/AdsLibUnitTest/main.cpp) have a small one, made for them. It shows what Beckhoff expects of a client, and is no router.

## Decision

### Versions and cipher suites

1. TLS 1.2 and 1.3 are both offered by default. TLS 1.2 has only the ECDHE cipher suites with AEAD of `crypto/tls`. An application can require TLS 1.3.
2. Nothing else is offered, also not after a failed handshake. DHE, CBC and pre-shared keys stay deferred, as in ADR 0005. When a router has only those, the error says that no version or cipher suite was found in common, as far as the TLS alert tells.

### Trust

3. The application chooses one of two modes, and there is no default:

   | Mode | The client verifies | The server verifies |
   |---|---|---|
   | Self-signed | The SHA-256 fingerprint of the target | The fingerprint of the client, for the Net ID that it gives |
   | Shared CA | The chain, the validity, and the name | The chain and the validity, and the name that belongs to the Net ID |

4. Both sides always present a certificate.
5. With a shared CA the application gives the name it expects. It is compared with the names of the certificate and, because TwinCAT uses it, with the common name, which Go ignores. Accepting every certificate of the CA has an option with a name that says so. AdsLib always does that: any device with a certificate of the CA could then stand in for the PLC.
6. For a fingerprint, the validity of the certificate does not count: the fingerprint names exactly one.
7. There is no session resumption, so each connection is verified in full.

### After the handshake

8. `TlsConnectInfo` is decoded strictly, with limits. An error of the target has a Go error of its own for each code. An answer without 0x1 or 0x2 ends the connection.
9. No AMS frame leaves before the answer was accepted. The time limit of the connection attempt covers TCP, TLS and this exchange.
10. The Net ID in the answer is available to the application. It is not compared with the target, because a router can have several devices behind it.
11. A server takes AMS frames of a connection only from the Net ID that was verified for it.
12. go-ads does not send the flags to add a route, nor a user name or password. That changes the device and gives it a login, so it is a function of its own, with a record of its own. Until then the route is made on the device.

### API

13. `client.WithTLS` and `server.WithTLS`, both experimental. With `WithTLS`, `Dial` uses port 8016 when the address has none, `DialSession` connects again the same way, and a failure never leads to plain ADS.
14. A server with TLS does not answer plain ADS on that listener.
15. The transport is one more implementation of the interface of [ADR 0001](0001-packages-and-transport.md). No dependency is added.
16. Private keys, and what is known of a certificate beyond its fingerprint, are never logged.

### Evidence

17. In the tests of go-ads, without a device: both modes with both versions, every error code, a wrong fingerprint, a wrong name, an expired certificate, no certificate, a connection that ends at every step, frames in parts, reconnection, and a check of the bytes that a failure sends no AMS frame at all. The decoder has a fuzz target.
18. In ads-interop, with Beckhoff's code and OpenSSL, in both modes: AdsLib as a client of the go-ads server, and the go-ads client with an adapter made from the server in the unit tests of AdsLib. These are the only independent implementations that we know.
19. **That server is a test double and no router.** What it accepts is what the authors of AdsLib expect. The documents say so, and no result with it is given as one with TwinCAT.
20. It is called an experimental TLS transport until the points of ADR 0005 are recorded with a real router.

## Consequences

- A TwinCAT router with its default settings can be reached if it takes one of the ECDHE cipher suites with AEAD. Whether it does is not known.
- With self-signed certificates, the certificate of the client has to be trusted on the device first, by hand.
- TLS 1.2 with these cipher suites has forward secrecy and authenticated encryption. It shows the certificates of both sides to whoever listens, unlike TLS 1.3.

## Alternatives

- **TLS 1.3 by default, and an option for 1.2**, as in ADR 0005. Every user with default settings on the device would fail first, and then set the option without gaining anything: the version is negotiated, and an attacker cannot lower it without being noticed.
- **Adding the route in the same step**, as AdsLib can. It saves a step on the device, but a function that connects would then change the device and send a password.
- **No check of the name with a shared CA**, as AdsLib does. Simple, and weaker than what the manual describes.
- **Waiting for a device.** Nothing in this record needs one to be built and tested. Only the claim of support does.
