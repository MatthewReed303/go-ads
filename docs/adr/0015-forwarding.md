# ADR 0015: A router that forwards to other machines

- Status: Accepted, with four amendments of the maintainer: what a lost connection leaves behind (12, 17), one hop only (19), what Observe promises (6, 7), and outcomes (14 to 16). Later amendments are marked in the points: 9, 13 and 17
- Date: 2026-12-28

## Context

`server.Router` answers for devices in its own process (ADR 0008) and for programs of its own machine (ADR 0012). It passes nothing on to another machine. Two situations need that:

- Several programs of one computer want the same PLC, and the PLC keeps one TCP connection for each address (ADR 0002).
- The PLC is in another network, behind a computer that is in both.

[ads_forwarder_rs](https://github.com/birkenfeld/ads_forwarder_rs) and two other tools exist for this alone. ADR 0008 left it open, because a forwarding router lets a client reach devices that never gave it a route, with the rights of the gateway.

### What is specified

- The AMS header has the address of the [station the packet is intended for and of the one that sent it](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/115847307.html). It has no field for a station in between, and no count of hops.
- The return codes: [0x6 and 0x7](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/374277003.html) for a port and a machine that are not found, 0x1B for a host that cannot be reached, 0x723 for a denied access.
- An ADS route [is full access](https://download.beckhoff.com/download/document/automation/twincat3/ADS-over-MQTT_en.pdf). A device cannot give a client less.

### What is not specified

How a TwinCAT router passes a frame on to a third machine, and whose address the device then sees. We found no text about it and measured nothing. What follows is therefore a design of our own, which uses only what each side already accepts from a plain client and a plain server. It is not described as what TwinCAT does.

## Decision

### Whose address the device sees

1. **The gateway speaks for itself.** Towards a device it is one client, with one NetID, one route at the device and one connection. Each client behind it gets a source port of its own there. The gateway replaces the source address and the invoke ID on the way out, and puts the original ones back on the way in.
2. So the device sees who really connects to it, and needs one route: that of the gateway. What it does not see is the client behind it. The gateway reports that in its events.
3. Because each client has a port of its own, the device keeps its notifications and the locks of transactions apart, and a notification needs no table to find its client.

### Who may reach what

4. **Nothing is forwarded without a rule, and there is no rule for "everything".** For each target there is its NetID and how to reach it, and one or more rules. A rule names the clients, the ports at the target, and what these clients may do there. No wildcard, no default route, and no target learned from a search or from traffic.
5. A client is first checked against the routes of the router, as today: NetID and IP address, or its certificate. A route alone opens no target.
6. What a rule allows is one of two sets of operations:
   - **Observe**: ReadState, ReadDeviceInfo, notifications, Read and those ReadWrite groups that are known to change nothing: a handle by name, symbol information, and sum reads whose every part would be allowed alone. It is a list of permitted operations. Everything else is refused, an unknown group too.
   - **Full**: all commands.
7. **Observe is a restricted set of operations, and no guarantee that the target stays as it is.** Handles and notifications take up room there, and what a Read does at an index group is up to the device (ADR 0002). The groups of symbols, handles and process images pass; for others the rule has to name the group.
8. Port 10000 has the files, the registry and the start of processes. A rule has to name it like any other port, and the documentation says what it opens.
9. A target without a rule for this client gets 0x7, the same as a target that does not exist, so that a client cannot find out what is behind the gateway. *Amended:* this holds for every command, also for a Notification frame, which gets no answer in the other refusals. A port that the rule does not name gets 0x6, and a refused command 0x723.
10. A rule can demand that the client came over Secure ADS. The connection to the device can use Secure ADS on its own account. In between, the gateway sees everything in the clear: it is not end-to-end security.

### What clients cannot do to each other

11. A symbol handle belongs to the client that got it. The gateway remembers which, and refuses to read, write or release that of another with 0x723, also inside a sum. A transaction handle of one client means nothing for another in the same way.
12. When a client goes, the gateway deletes its notifications and releases its handles at the device. A source port is free when the device has answered all of that. When an answer is missing, or the connection ended before, the port is given out again only after every other one, which is after some 32000 clients. The port alone protects nobody even then: every handle of a symbol, a subscription or a file is translated (17), so a late sample or a handle that is still valid finds no client.
13. Limits hold for each client and for each device: requests in flight, bytes that wait, handles and notifications. A client that reads slowly loses its own connection and delays no other. *Amended:* a client is an address, and a connection can speak for many. Handles and notifications are also counted for the connection, all its addresses together and with what it has at devices in the process of the router: `Limits.Handles` and `Limits.Subscriptions` say "for each connection", and more source ports must not give more.

### When something is lost

14. **The gateway repeats nothing, and connects again only for a new request.** This holds for reads as well (ADR 0002). The three outcomes that a client of go-ads knows stay what they are: not sent, unknown, and acknowledged by the device.
15. A request that was not sent gets 0x1B: the device is not connected, or the request waited for longer than its caller is likely to. A command must not leave the gateway after its caller has given up. That, and the refusals of points 9 and 11, are the only times the gateway says that nothing happened.
16. A request of which a part may have been sent, and that has no answer, gets none from the gateway either. Every return code would say more than it knows. A client notices after its timeout, and one built on go-ads then reports "outcome unknown".
17. **When the connection to a device is lost, the gateway does not know what the device keeps.** Whether it releases handles and notifications is not specified, and they can outlive the connection. So the gateway does not claim that they are gone. It ends its own mapping, at one moment for all clients of that device: from then on no handle of before leads anywhere, also if the device would still take it. The clients get other source ports on the next connection, and a sample for an old one is dropped and counted. The numbers of handles that clients see are made by the gateway and never given twice, so that an old number cannot mean a new variable. *Amended:* never in the life of the router: the numbers go on when a forwarding is stopped and made again. Subscribers get a notification without data, which is how a device says that a subscription ended. An old handle gets 0x710, "symbol not found", until the client asks for the name again. The gateway does not restore them: only the client knows what it wants from a program that may have changed.
17a. **A client gets no sample before the answer to its subscription.** Beckhoff specifies no order, and a client may drop a sample with a handle that it does not know: its own .NET client does. A subscription on change would then have no value until the next change. The gateway keeps such samples, within a limit, and sends them after the answer.
18. A device that restarts while its connection stays is not hidden. Its codes pass through unchanged.

### Loops

19. **One hop: from a client through one gateway to the device.** Chains of gateways and other topologies are not supported. A rule for the NetID of the gateway itself, or of a device in its process, is refused. A frame for a target is refused when it comes from the NetID of that target, or from the IP address where the target is reached: it would go back to where it came from. This ends a loop between two gateways at the first frame. Loopback addresses are the exception, as they do not tell machines apart.
20. The header has no count of hops, so a gateway cannot see in general that a client is a gateway too. A ring of three that somebody configures would go on until the limits of point 13 stop it. The documentation says so.

### Shape

21. `Router.Forward(Forwarding) error` and `Router.StopForwarding(target)`, experimental. `adsctl serve --config` takes the same rules.
22. UDP is not forwarded: neither the search nor a request for a route. Credentials for a device never pass through the gateway.
23. Events say who was refused, and why, and who sent something that changes a device: client, target, command, index group and offset, return code. Never a value.

## Consequences

- Several programs can share one PLC without a TwinCAT router, each with its own handles and subscriptions.
- A client can get less than the full access that a route of the device gives. That holds only as long as it cannot reach the device directly. This belongs into the firewall, not into the gateway.
- Whoever controls the gateway controls the devices behind it.
- A log of the device names the gateway. To find the program, one needs the events of the gateway.
- Address translation for a TwinCAT route (`nat-route`) stays open. It is a setting of TwinCAT whose frames nobody describes.

## Tests

- Rules: every command and every group of the list, allowed and refused, alone and as a part of a sum. An unknown group. A test that fails when a new index group is added to `adscodec` and has no entry.
- Isolation: two clients that guess each other's handles. A client that goes with subscriptions, and the next one with its port. A slow client next to a fast one.
- Handles and subscriptions that the device keeps after the connection: a server that does not release them. No old handle, port or sample reaches another client, and none works again after the gateway has connected anew.
- Losses: a write in flight when the device goes arrives at most once and is never answered by the gateway.
- One hop: two gateways that name each other, a rule for the own NetID, and a ring of three that hits its limits.
- Interoperability: the clients of AdsLib, ads-rs, ads-client, pyads, PLC4X and .NET through the gateway, to the servers of go-ads, .NET and ads-async. In between is always our code, so this proves that both ends accept it. It does not prove that TwinCAT forwards the same way.
- If the router of the .NET package forwards between two routes, its frames are recorded and compared with point 1. A difference is written down here.

## Alternatives

- **Passing the source address through.** The device then needs a route for every client, with the address of the gateway. It sees each client, but it was told that this client is at an address where it is not. Two gateways in front of one device could not be told apart. It can be added as an option when somebody needs the client in the log of the device.
- **A NetID for each client**, as ads_forwarder_rs does. It adds a route on the device for each of them, on the fly and with its password. A gateway should not change the configuration of a device to be useful.
- **Rules with wildcards.** Short to write, and the way in which a gateway for one PLC becomes one for the plant.
- **Repeating reads after a loss.** ADR 0002.
- **0x745, timeout, for a lost request.** Clients read a return code as an answer of the device.

## What the implementation showed

- **The router of Beckhoff's .NET packages does not forward.** With a route to the client and one to the device, it answered 0x6 for the device, and opened no connection to it (2026-12-28, the server of ads-interop v0.11.0). So there is no frame to compare with point 1.
- Point 11, inside a sum: refusing the whole sum was the first form. The clients of .NET and ads (Rust) expect a return code for each item, as a device gives it. Now the items with a handle that is not the client's are left out, and the answer has 0x723 or 0x710 for them. The others are carried out. A sum whose answer has no return codes is refused as a whole.
- A handle in an answer can have more behind it. ads-client asks for it with room for the size and the type of the symbol.
