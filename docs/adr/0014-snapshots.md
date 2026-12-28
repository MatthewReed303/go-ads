# ADR 0014: Snapshots of persistent variables

- Status: Accepted (maintainer, 2026-12-28)
- Date: 2026-12-28

## Context

Persistent variables hold what a machine has learned and what was set at commissioning: offsets, limits, recipes, counters. People save them before a download, move them to a new controller, and look for what somebody changed. [TwinCatAdsTool](https://github.com/fbarresi/TwinCatAdsTool) does this with a window. No library or command-line tool we read does.

It needs no new bytes on the wire. A symbol says whether it is persistent (the flag 0x1), and reading, types, sums and the check for a changed program are there. What is missing is a file, and rules for a restore, which writes to a machine.

## Decision

### What it is

1. A package `snapshot` in go-ads, experimental, and `adsctl snapshot save`, `inspect`, `diff`, `validate` and `restore`. Everything but `restore` only reads.
2. A snapshot has the symbols with the persistent flag. A caller can give a pattern instead, or leave some out. When a structure is not persistent as a whole and one of its members is, the member is taken by its own name.
3. The values are not from one moment, unless they fit in one sum command, and even then no source says that a PLC answers it in one cycle. The file says how many commands it took. With `Consistent`, everything is read a second time and compared; what differs is named. It is not repeated until it fits.

### The file

4. JSON, with a version. It has the time, the tool, the device (NetID, port, name, version), the revision of the program, and for each variable the name, type, size, value and bytes.
5. Both the value and the bytes, because each does what the other cannot. The value is for people and for `diff`. The bytes are exact for a REAL, for a text that is not valid, and for a part that no type describes. A file in which they contradict each other is refused.
6. The description of every type that a value uses is in the file. So `inspect` and `diff` need no device, and a restore can tell whether a type is still the same: the same size alone does not say it.
7. A pointer, a reference and an interface are listed as left out, with the reason. An address from before means nothing after a restart.
8. SHA-256 of the content finds a damaged file. It proves nothing about who made it.
9. A snapshot can have what is secret in a plant. It is written readable for its owner only, and its values are never in a log.
10. A file is input from a stranger: size, number of variables, depth of types and length of names have limits, and unknown fields are an error.

### A restore

11. `validate` compares each variable with the device and writes nothing. It says `same`, `differs`, `missing`, `type changed`, `read-only` or `left out`.
12. A restore does the same first, for **all** variables, and stops before the first byte when one is missing or has another type. The caller can allow to leave these out, by name or all. A variable of another type is never converted.
13. It writes only what differs. The list is shown, and `--yes` is needed.
14. It is for the device that the snapshot is from. Another NetID needs a consent of its own (`--other-device`): that is how a new controller gets its values, and how a wrong one is hit by mistake.
15. The state of the PLC is shown. In Run, the program can change a value right after the write, or work with half of them. A restore in Run needs a consent of its own (`--while-running`). go-ads never stops or starts the PLC for it.
16. The revision of the program is checked before each sum command. When it changed, nothing more is sent. A device that does not tell about changes needs the consent that a method call needs.
17. Nothing is sent twice. After a write without a valid answer, nothing more is sent. The result has one of `written`, `refused`, `not sent` or `unknown` for each variable.
18. At the end each written variable is read again: `verified`, or `differs now`. The second is no failure of the write, for the program may have changed it.
19. There is no undo. Before the first write, `adsctl` saves the values that it is about to replace in a second file, and refuses to go on without it. It is a snapshot like any other.

### What stays out

20. The file `Port_851.bootdata` of TwinCAT, which has the persistent data on disk. Its format is not published. `W2`, the backup of the boot project, copies it as it is.
21. That TwinCAT writes persistent data to disk after a restore. It does that when it stops, or when the program asks for it. A restore says so and does not claim that the values outlive a power failure.
22. A schedule, a history, a merge of two files. A snapshot is a file: version control and `cron` do that.

## Consequences

- A snapshot of a large program has many types. They are stored once each.
- `diff` between two files works without a device, so a review of a change needs no access to the machine.
- The refusals make a first restore longer: a type that changed stops all of it. That is the case in which values land in the wrong member.

## Tests

- Save, compare and restore against our own server, and save and restore against the .NET server of ads-interop, which is not our code.
- A connection that is cut at every request of a restore: what the result says is compared with what the server has.
- A program that changes between `validate` and the first write, and between two sum commands.
- Files that are cut, changed, too large, or made by hand, and a fuzz test of the reader.
- **Not tested: a TwinCAT device**, so also not that a value outlives a restart there.
