# ADR 0020: The traffic of a running client

- Status: Accepted (maintainer, 2026-12-28). The maintainer asked for it with the acceptance of ADR 0019, and gave the requirements in points 1, 2, 4, 6, 7, 9 and 11
- Date: 2026-12-28

## Context

An error in a plant is rare, and nobody records at that moment. Recording on the network needs rights, does not see into TLS, and is not there for a serial line or the memory of a program. ADR 0019 left out a trace of one's own traffic, with the same report as for a file.

## Decision

1. **`capture.Recorder` keeps the last traffic in memory, and `client.WithRecorder` gives it that of a client.** `Recorder.Recording` returns the report of ADR 0019, and `Recorder.WriteTo` a pcapng file for Wireshark. Without the option nothing is kept. It is experimental.
2. **No function of the application is called.** A callback for each frame could stop the protocol, or would need a queue that loses frames. A program asks the recorder when it wants, as after an error. The connection waits only while a frame is copied into memory, or the list of frames is: never for a report, a file or a disk.
3. **There is one way to a report.** `Recording` writes the file and reads it. So the numbers of the packets in both are the same, and a report cannot say something else than the file.
4. **The memory is limited**: 4 MiB unless told otherwise, 32 MiB at most, so that a file can always be read again. The oldest frames go, and `Quality.Dropped` counts them. `Quality.Complete` tells whether anything is known to be missing, for a file too.
5. **Requests that give a handle or a subscription stay longer**, with their answers, in a quarter of the memory. Without them a report after some hours has numbers in place of names.
6. **What it has is what the client gave to its connection and took from it**: before TLS, and without the framing of MQTT or a serial line. A request is recorded before it is written, so a request without an answer may not have left the machine. The time of an answer is that when all of it was read. **So a time here is that of the application**: it has the network, TLS, the transport and the device in it, and cannot tell them apart. Only a recording on the network says what the network needed. `Recording.Reconstructed` tells which of the two a report is about, and a program that prints times has to say so.
7. **The file says that it is reconstructed, and no recording of a network.** The comment of the file says so, which Wireshark shows in its properties; the application is `go-ads capture.Recorder`; and the interface has the name of the transport, such as `go-ads TLS over tcp`, `go-ads mqtt` or `go-ads serial`. go-ads reads that again. The TCP connections in it are made up, from 127.0.0.1 to 127.0.0.2, with checksums of zero. The real ones have nothing that the report needs, and invented addresses that look real would mislead. The report has none.
8. A recorder can be that of several clients, and of each connection of a `Session`. Each has its number.
9. **It has values of the plant, and with TLS it has what TLS protects.** So it is off by default, `Recorder.Recording` has no bytes of requests and answers, and only `WriteTo`, which a program has to call, gives them away. That file is as secret as the data. Names, addresses, sizes and errors are in the report. It has no login of go-ads: that of a route request is a datagram of package `discovery`, and that of Secure ADS comes before the first frame. A password that a program writes to a variable is a value.
10. A frame that a client would read past, since its memory limit has no room, is read as a whole with a recorder: one at a time, and at most `Limits.FrameData`.
11. **Wireshark has to find in the file what the report says**, for each transport: the same frames with their addresses, command, direction and size, nothing malformed, and no error of TCP.

## Not in it

- A recorder for the server. The same hook fits there, and comes when somebody has a use for it.
- Writing to a disk while the client runs. A program can call `WriteTo` from time to time.

## Tests

- A client with a server, with names, errors and subscriptions over two connections, and the file read again.
- Point 11 with tshark 5.0.1: each night for TCP and TLS. For MQTT and a serial line it was done once, on 2026-12-28, with the files of the tests of `adsmqtt`, which use a broker and the server of Beckhoff's .NET packages (5 files, 949 frames), and of `adsserial` (3 files, 693 frames). Those modules use a released go-ads, so their own tests of it come after v0.27.0.
- Thousands of requests with little memory: the names stay, what is dropped is counted, and the file has the size it may have.
- Frames that the client does not take, and one that ends in the middle.
- All tests of `client`, `server`, `snapshot` and `bootproject` were run once with a recorder on each client: they pass as without one.
