# Contributing to go-ads

You need Go 1.26 or later, [golangci-lint](https://golangci-lint.run/) and [govulncheck](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck).

1. Create a branch and make the change, with tests.
2. Run `make check`, and `make fuzz` when a decoder changed.
3. Open a pull request against `main` that says what changed, why, and how it was tested.

## Rules

- Start every Go file with `// SPDX-License-Identifier: MIT`.
- No dependencies outside the standard library, and no cgo.
- A wire field comes from a source named in [docs/STANDARDS.md](docs/STANDARDS.md). Test it with bytes from that source or a capture, not with the encoder's own output.
- Every decoder of untrusted input has a fuzz target.
- Update the document that owns the topic in the same change.

## Features

The feature set is frozen, and the [backlog](docs/ROADMAP.md#backlog) waits for people who need something in it. Open an issue that says what you want to do with it, with which device or software, and what you do today without it. If there is an issue already, add your case: that counts more than a vote. Whoever wants to write it, says so there before starting, so that the API can be agreed on.

A repair, a correction of the documentation, or a test for behaviour that you saw needs no such issue.

## Recordings and reports

The project has no TwinCAT device. What yours does is worth a lot, also when it only confirms something:

- **A recording** (pcap, pcapng, or a `.cap` of the TwinCAT ADS Monitor) of anything that is in none of [ours](testdata/captures/README.md): it becomes a test. Say which device and version it is from, and that the project may publish it. It can hold names, addresses, texts and passwords of your network: record a test setup, and look through it first.
- **A report** that something works or does not, with the output of `adsctl info`, the version, and what you did. [What is assumed](docs/GAP-ANALYSIS.md#4-assumptions) has the questions that a device answers.
- **A test** for behaviour that you saw.

Only use devices that are yours to test, and none that controls something.

Contributions are licensed under the [MIT License](LICENSE).
