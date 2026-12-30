# ADR 0023: The feature set and the API are frozen, on the way to v1.0.0

- Status: Accepted (maintainer, 2026-12-30), with the two changes under "Conditions"
- Date: 2026-12-30

## Context

The goals that the roadmap set are reached: a client, a server and a router, what the references can do as far as public evidence allows, tests with independent implementations, a hardening round, simulated devices, generated code, and counters for metrics systems. More functions that nobody asked for would cost upkeep, and give nothing back.

## Decision

1. **The feature set is frozen since v0.31.0.** A new feature begins with somebody who needs it: see the [backlog](../ROADMAP.md#backlog). Repairs, security fixes, newer dependencies and contributions go on.
2. **The exported API is frozen too.** Until v1.0.0 it changes only when a defect or a security problem cannot be repaired without that.
3. **v1.0.0 is that API**, with a promise and without a new function.
4. **No mark is added or taken away.** Since v0.28.0 no package is marked as experimental. What each feature was tested with stays in [FEATURE-STATUS.md](../FEATURE-STATUS.md), what is not known in [LIMITATIONS.md](../../LIMITATIONS.md), and transactions stay internal. A stable API says nothing about a test with a device: none was made, and none is a condition.

## What v1.0.0 promises

| Stays | May change in a minor version |
|---|---|
| Every exported name of the packages in the [README](../../README.md). The release workflow compares them, and refuses a release that breaks one | Packages under `internal`, `examples`, `e2e` and `interop` |
| Which error `errors.Is` and `errors.AsType` find | The text of an error and of a log record |
| The JSON names in `Stats`, and the names, units and kinds of [metrics](0022-metrics.md) | New ones beside them |
| Files that a version wrote can be read by later ones: snapshots, archives of a boot project, scenarios | What a later version writes, with another version number in the file |
| The defaults of limits and timeouts, unless a security problem needs another | |

The nested modules `adsmqtt` and `adsserial` have versions of their own and stay below v1.

**What a device does differently is a defect here**, and its repair may change behaviour, as the [assumptions](../GAP-ANALYSIS.md#4-assumptions) say. Such a change is listed under "Breaking", as the engineering standard asks.

## The review of the API

Done on 2026-12-30. All names were reviewed for v0.28.0, where three were changed to follow the [rules of names](../../API.md#names). This time everything that came after it was read, and all 14 packages were searched for what cannot be changed later.

| Found | What follows |
|---|---|
| Code of tests and examples could be imported: `e2e/generated`, `examples/recovery`, `examples/typed/tank`, and the helpers in `interop`. v1.0.0 would have promised it | Moved to `internal` packages |
| The rules of names said that `Metrics` is not used, which v0.31.0 changed | The rule is corrected |
| `twin.Twin.Close` takes a context and waits. Elsewhere `Close` ends at once, and `Wait` waits | Kept, and written into the rules of names |
| 16 methods have no comment. They are `String`, `Error` and `Unwrap` | Kept |
| Many structures can be compared with `==`. A field with a slice, a map or a function would end that | They get no such field. A new function or type has it |
| Applications can implement `server.PeerConn`, `adscodec.TypeTexter` and `adscodec.ValueWalker` | They get no new method |
| No exported name shows a type of an internal package, and none is deprecated | |

## Conditions

The roadmap had five conditions for v1.0.0. This is where they stood on 2026-12-30:

| Condition | State |
|---|---|
| go-ads has the union of the references, audited | **Met.** The [matrix](https://github.com/otfabric/ads-interop/blob/main/docs/FUNCTIONALITY.md#where-go-ads-stands) lists for each feature the place in the source of each reference. It has no feature that is missing and could be implemented. Each was read in its pinned version, and on 2026-12-30 that was the newest of each ([check](https://github.com/otfabric/ads-interop/actions/runs/52686746168)) |
| The API is the one to keep, and one release changed nothing in it | **Met** by the review above. v0.31.0 only added |
| Every feature that a reference has in the other role is tested with one | **Not met.** For 25 features of the client and 35 of the server the matrix has tests of our own only, though a reference has at least a part of the other side |
| A run of eight hours with 100 connections and 10,000 subscriptions | **Not met.** The soak test has other numbers: some clients in each round, for two hours each night |
| What is known about each feature is said | **Met** in [FEATURE-STATUS.md](../FEATURE-STATUS.md) |

The third and the fourth say how much was tried, and not whether the API stays. **So the maintainer changed both on 2026-12-30:**

- The third is no condition any longer. The 60 features stay visible in the matrix as tested here only, and are closed when a test is written for another reason.
- The fourth is replaced by the soak test of two hours, which has to pass in all three modules on the commit that is released. The eight hours with that load were not tried.
