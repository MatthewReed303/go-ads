# ADR 0014: Snapshots of persistent variables

- Status: Accepted (maintainer, 2026-12-28, with eight amendments: the identity of a device, compatible types, variables that overlap, incomplete snapshots, consistency, the state before each command, verification, and the recovery file)
- Date: 2026-12-28
- Amended: 2026-12-28, after the review of the implementation (points 11, 13, 16a, 20, 22 and 25), and once more after v0.22.0 (point 16a)

## Context

Persistent variables hold what a machine has learned and what was set at commissioning: offsets, limits, recipes, counters. People save them before a download, move them to a new controller, and look for what somebody changed. [TwinCatAdsTool](https://github.com/fbarresi/TwinCatAdsTool) does this with a window. No library or command-line tool we read does.

It needs no new bytes on the wire. A symbol says whether it is persistent (the flag 0x1), and reading, types, sums and the check for a changed program are there. What is missing is a file, and rules for a restore, which writes to a machine.

## Decision

### What it is

1. A package `snapshot` in go-ads, experimental, and `adsctl snapshot save`, `inspect`, `diff`, `validate` and `restore`. Everything but `restore` only reads.
2. A snapshot has the symbols with the persistent flag. A caller can give a pattern instead, or leave some out. When a structure is not persistent as a whole and one of its members is, the member is taken by its own name. A variable that is a part of another one in the snapshot is not taken twice: its bytes are there already.
3. **A snapshot is never called atomic, consistent or from one moment**, also when one sum command read it: no source says that a PLC answers that in one cycle. The file says how many commands it took, and when the first and the last were sent. With `ReadTwice`, everything is read a second time and compared; what differs is named. It is not repeated until it fits.

### The file

4. JSON, with a version. It has the time, the tool, the device (NetID, port, name, version), the revision of the program, and for each variable the name, type, size, value and bytes.
5. Both the value and the bytes, because each does what the other cannot. The value is for people and for `diff`. The bytes are exact for a REAL, for a text that is not valid, and for a part that no type describes. A file in which they contradict each other is refused. Since v0.28.0 the value is optional in a file: `Write` writes it for every variable whose bytes its type describes, and a file without it is read without a conversion, since reading must not cost more than the bytes of the file say, and the bytes are what is compared and restored. With the text or without it the bytes have the size that the variable says, and that of its type where the table of the file has the type; `Validate` and `Restore` never read the text. `Read` has default limits for a small device since then, and `ReadWithin` reads up to the most.
6. The description of every type that a value uses is in the file. So `inspect` and `diff` need no device, and a restore can tell whether a type is still the same: the same size alone does not say it.
7. A pointer, a reference and an interface are listed as left out, with the reason. An address from before means nothing after a restart.
8. A snapshot says whether it is complete. A variable that could not be read, or that the caller left out, is in it with its reason and without a value.
9. SHA-256 of the content finds a damaged file. It proves nothing about who made it.
10. A snapshot can have what is secret in a plant. It is written readable for its owner only, and its values are never in a log.
11. A file is input from a stranger: size, number of variables, depth of types and length of names have limits, and unknown fields are an error. The limit of the bytes of all values holds when a snapshot is taken too, before the first one is read. A value with fewer bytes than its variable is no value. A snapshot that was made in memory gets the same checks before it is compared or restored.

### A restore

12. `validate` compares each variable with the device and writes nothing. It says `same`, `differs`, `missing`, `type changed`, `type unknown`, `read-only`, `not in the snapshot` or `left out`.
13. A restore does the same first, for **all** variables, and stops before the first byte when one of them cannot be restored. The caller can leave such variables out, each by its name or pattern. There is no flag for all of them at once. A variable that cannot be opened by its name is one of these.
14. **An incomplete snapshot is not restored**, unless the caller leaves out what is missing in the same way.
15. **A type is the same when its whole layout and meaning are**: the kind, size and data type; each member with its name, order, offset, size, type and flags; the bounds of each dimension; the names and values of an enumeration; the encoding of a text; the bounds of a subrange; and all of this for each type inside. A name alone, or a size, is not enough. A comment is no difference. A variable of another type is never converted.
16. **Variables that overlap are written once.** Two names can be the same bytes: a structure and its member, the members of a union, or two variables at one address. Names and types show the first two, and the addresses that the device gives now show the third. When both are in the file, the larger one is written; when their bytes in the file contradict each other, nothing is written at all.
16a. **A variable is written by a handle, which the device gave for its name**, and not by its index group and offset. An address does not say whose it is, and after an online change it can be that of another variable; a handle is refused. A device that gives no handles needs a consent of its own for addresses (`--allow-unverified-addresses`). That consent does not choose addresses, it allows them. Handles come first all the same. The addresses are used only when the device answers for every variable to be written that it does not have the service (0x701 or 0x702); a device without the sum command for it is asked for one handle after the other. After a refused access, a missing answer or any other error, and when it gives a handle for only some, nothing is written. This is decided once, before the first write, and the result says which it was.
17. It writes only what differs. The list is shown, and `--yes` is needed.
18. **It is for the device that the snapshot is from: the whole AMS address, NetID and port.** Another NetID or another port needs a consent of its own (`--other-device`): that is how a new controller gets its values, and how a wrong one, or the second PLC of the same one, is hit by mistake.
19. The state of the PLC is shown. In Run, the program can change a value right after the write, or work with half of them. A restore in Run needs a consent of its own (`--while-running`). go-ads never stops or starts the PLC for it.
20. **Before each request that writes, the state of the PLC and the revision of the program are read again.** That is a sum command, or a single request for each variable with a device that has no sum commands. When the revision changed, or the PLC is in a state that was not agreed to, nothing more is sent. The device can still change between that check and the write, which no check can prevent. A device that does not tell about changes needs the consent that a method call needs.
21. Nothing is sent twice. After a write without a valid answer, nothing more is sent. The result has one of `written`, `refused`, `not sent` or `unknown` for each variable.
22. **`written` says that the device acknowledged the write, and not that the value is there.** After each request, each variable in it is read again by the same handle, and has one of `verified`, `differs now` or `not verified` next to its outcome. The program may have changed a value since, so `differs now` does not say that the write failed.
23. **A restore is a success only when every variable that it had to write is `written` and `verified`.** With anything else, the result says that it is not, and `adsctl` ends with an exit code other than 0, also when each write was acknowledged.

### Recovery

24. There is no undo. Before the first write, `adsctl` saves the values that it is about to replace in a second file, on disk and read back, and refuses to go on without it. No flag turns that off. It is a snapshot like any other.
25. **In the API, the caller has this duty.** A restore takes a function that gets the snapshot of the values that are about to be replaced, after all checks and before the first write. They are read by handle for this, after the comparison. An error from it ends the restore with nothing sent. It has to be given: a caller that wants no recovery file says so by a value with a name of its own, and not by leaving out an argument. What the function does with the snapshot, and whether that lasts, is up to the caller, and the documentation says so.

### What stays out

26. The file `Port_851.bootdata` of TwinCAT, which has the persistent data on disk. Its format is not published. `W2`, the backup of the boot project, copies it as it is.
27. That TwinCAT writes persistent data to disk after a restore. It does that when it stops, or when the program asks for it. A restore says so and does not claim that the values outlive a power failure.
28. A schedule, a history, a merge of two files. A snapshot is a file: version control and `cron` do that.

## Consequences

- A snapshot of a large program has many types. They are stored once each.
- `diff` between two files works without a device, so a review of a change needs no access to the machine.
- The refusals make a first restore longer: a type that changed stops all of it. That is the case in which values land in the wrong member.

## Tests

- Save, compare and restore against our own server, and save and restore against the .NET server of ads-interop, which is not our code.
- A connection that is cut at every request of a restore: what the result says is compared with what the server has.
- A program that changes between `validate` and the first write, and between two sum commands, and a PLC that goes to Run between them.
- Each difference of a type that point 15 names, one at a time.
- A structure with its member, a union and two variables at one address, in both orders, with bytes that agree and that do not.
- A device that acknowledges a write and keeps the old value.
- Each request that writes is looked at on the wire: by handle, and one check of the state and the revision for each, with and without sum commands.
- A device that gives fewer bytes than a variable has, and one that gives no handles.
- A recovery file that cannot be written: nothing is sent.
- Files that are cut, changed, too large, or made by hand, and a fuzz test of the reader.
- **Not tested: a TwinCAT device**, so also not that a value outlives a restart there. That holds up no release.
