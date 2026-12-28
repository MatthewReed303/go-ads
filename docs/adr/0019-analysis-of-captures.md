# ADR 0019: What a recording of ADS traffic says

- Status: Proposed. The maintainer put the analysis of recordings first among the features that other implementations lack
- Date: 2026-12-28

## Context

When an ADS connection fails or is slow, somebody records it, and then reads single frames in Wireshark. That shows the fields of a frame, and not the answers people look for: who talks to whom, which request had no answer, which variable a handle stands for, how long the device took, and what changed right before the error. Beckhoff's TF6010 records traffic. None of the eight reference implementations explains a recording. PLC4X can play one into a driver, and reports nothing about it.

go-ads has a reader for pcap, pcapng and Network Monitor files (`internal/capture`). It puts TCP streams together and pairs requests with answers. It was compared with Wireshark, frame by frame, for every recording in `testdata/captures`. It is for our tests only.

## Decision

1. A package `capture`, experimental. `capture.Read` gives a `Recording` with the exchanges and subscriptions, and `Recording.Traffic` what they say together. It reads a file, opens no connection, and needs no rights. The reader stays where it is, and is used by both.
2. **What the file does not have is said, and not guessed.** `Recording.Quality` has the packets that were not read with their reason, gaps, directions that end in a message, requests without an answer, answers without a request, and samples of subscriptions from before the recording.
3. **A request without an answer is not called lost.** It can have been answered after the end of the recording. The time of the request and the end of the recording are both there, to judge that.
4. **Times are those of the place of the recording.** From the last packet of a request to the last packet of its answer. Recorded at the client, the network is in it, and at the device it is not. Nothing in the file says which it was, and the documentation says that. The clock of a recording can jump: a negative time is counted and is in no statistics.
5. **Names for what has one.** A request for a handle has the name in it, and its answer the handle. From then on the handle has that name, for the same device, port and client, until it is released, or the same number is given again. The same for the notification of a variable. A handle from before the recording stays a number.
6. The subcommands of a sum command are taken apart, with the result of each. An error in one of them is an error in the report, though the command itself has none.
7. **adsctl leaves values out unless they are asked for**, since a recording has data of a plant. Names, addresses and errors are always there. A program that uses the package gets the bytes of each request and answer, and decides itself.
8. **The login of a route request never leaves the package**, not even with values. No content of a datagram does. `Recording.Logins` names the packets, because the file itself then is a secret. A password that a program keeps in a variable, a file or the registry is a value like any other: point 7 is the protection.
9. Traffic in TLS counts among the packets without ADS, and nothing in it is read. There is no option for keys.
10. A file is input from a stranger. The reader takes 64 MiB at most, and what is kept for each message, handle and sample is limited by that. The parts of sum commands, which are small in the file and larger here, have a limit of their own, and what did not fit is counted.
11. `adsctl capture summary` and `list`, with JSON. `list` has one line for each exchange, with the number of its frame, to find it in Wireshark, and can show only those that failed, had no answer or were slow. Text from the file is escaped, as text from a device is.

## The statistics

For each pair of a client and a device port, and for each command and index group: how many requests, answers and errors, the bytes in both directions, and the times as minimum, median, 95th and 99th percentile, and maximum. Percentiles come from all values and not from an estimate: a recording is at most as large as the reader takes. With fewer than 20 values there is no 95th percentile, and with fewer than 100 no 99th.

## Not in it

- Recording. tcpdump, Wireshark and TF6010 do that, and need rights that this should not ask for.
- A trace of one's own traffic while a program runs. It comes next, with the same report: a hook in the client gives what the file gives here.
- Sending a recording again to a device. It would repeat writes.
- Advice on how to repair a plant. The report has facts and where they are in the file.

## Tests

- Every recording in `testdata/captures`: the numbers against those of the manifest, which was compared with Wireshark.
- Recordings that the tests make themselves, with a gap, a repetition, a handle that is given twice, a clock that jumps, and an error inside a sum command.
- One recording with a login: its password is in no output, with every option.
- A fuzz test of the whole way from the file to the statistics.
