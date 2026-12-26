# ADR 0009: Remote files, and what a failure says about them

- Status: Proposed
- Date: 2026-12-26

## Context

The system service of TwinCAT, AMS port 10000, reads and writes files of the device: recipes, logs, boot projects. It is the most powerful thing that ADS offers after a control command. A file in the boot directory can become the program of the next start, and nothing but a route protects it.

This record decides which operations go-ads has, and what each failure says about the file. Nothing is implemented until it is accepted.

### What Beckhoff specifies

| What | Source |
|---|---|
| The index groups: open 120, close 121, read 122, write 123, seek 124, tell 125, delete 131, rename 132, time 400, start a process 500 | [Constants of Tc2_System](https://infosys.beckhoff.com/content/1033/tcplclib_tc2_system/31084171.html) |
| Find 133, state of the system service 240 | `AdsDef.h` of [AdsLib](https://github.com/Beckhoff/ADS) |
| The mode is one of read (1), write (2) or append (4), with or without plus (8), and one of binary (0x10) or text (0x20). Every other combination is wrong. Without binary or text, a setting of the operating system decides | [FB_FileOpen](https://infosys.beckhoff.com/content/1033/tcplclib_tc2_system/30977547.html) |
| **Opening for writing empties a file that exists.** Append writes at the end, always, and creates the file when there is none | FB_FileOpen |
| 0x703: wrong mode or path type. 0x70C: file not found, or a wrong name or path. 0x716: no free file handle | FB_FileOpen |
| The end of a file is a read that returns 0 bytes. A shorter answer than requested is not the end | [FB_FileRead](https://infosys.beckhoff.com/content/1033/tcplclib_tc2_system/30980619.html) |
| **A write that fails, for example on a full disk, gives no error.** Only the number of bytes written is smaller, and the position in the file is undefined after it | [FB_FileWrite](https://infosys.beckhoff.com/content/1033/tcplclib_tc2_system/30986763.html) |
| Path types: 1 is a path as given, 4 is the boot directory, 2 the same with `.wbp` added. The others are reserved | [E_OpenPath](https://infosys.beckhoff.com/content/1033/tcplclib_tc2_system/31070475.html) |
| A path has at most 255 characters and is local to the device, not a network path | Constants, FB_FileOpen |
| A search has to be read to its end or aborted, or the device keeps its resources | [FB_EnumFindFileEntry](https://infosys.beckhoff.com/content/1033/tcplclib_tc2_utilities/34982539.html) |

An older interface with the groups 100 to 102 is [specified on the wire](https://infosys.beckhoff.com/content/1033/tcadscommon/12555463307.html), but only for TwinCAT 2. Files opened that way cannot be used with the functions above (0x70E).

### What we know from source code only

Beckhoff publishes the meaning of these functions and not their bytes. Beckhoff's own AdsLib (commit `8642936`) and ads-rs have them, and agree unless noted:

| Request, always ReadWrite | Index offset | Data | Answer |
|---|---|---|---|
| Open | Mode, path type in bits 16 and up | Path, without a zero at the end | Handle, 4 bytes |
| Close | Handle | None | None |
| Read | Handle | None | The bytes |
| Write | Handle | The bytes | None is asked for, **so the number of bytes written is not known** |
| Delete | Flags | Path | None |
| Rename (AdsLib only) | Flags | Old path, zero, new path, zero | None |
| Find, first | Path type, not shifted | Pattern | Handle, then the fields of a Windows `WIN32_FIND_DATA`, 322 bytes together. ads-rs asks for 324 |
| Find, next | Handle | None | As above, 0x70C at the end |

The test script that Beckhoff has for AdsLib runs against a target with TwinCAT. It writes, appends, reads, renames, deletes and lists. It also expects that a rename **fails** when the new name exists, unless the flag to overwrite (0x100) is set.

### What we found neither specification nor code for

- The bytes of seek, tell, creating and removing a directory, and aborting a search.
- Whether a write can return the number of bytes, and in which form.
- What the flags 0x40, 0x80 and 0x200 mean. AdsLib calls them `ENSURE_DIR`, `ENABLE_DIR` and `OVERWRITE_RENAME`.
- The encoding of paths.
- What happens to open files when the connection ends.
- Whether renaming over a file is atomic, and when data is on the disk.
- The bytes of the time service. A page has its numbers, another a structure of 16 bytes, and none connects the two.

## Decision

### Scope

1. v0.13.0 has: open, read, write, append, close, delete, rename and list. It has the state of the system service (group 240), whose 16 bytes three implementations agree on, and the target description (group 700), as text and marked as observed.
2. Seek, tell, directories and the time are not in it, and the documentation says so. We send no request whose bytes we would have to guess.
3. **Left out on purpose:** starting a process, the registry, e-mail, changing the NetID, the number of CPU cores, and shutting down the operating system. They do not belong in a file API and get no convenience function.
4. The functions belong to a type of their own, `client.SystemService`, made with `Client.SystemService(netID)`. It always uses port 10000, so a file request never goes to a PLC by mistake.
5. Files are **experimental** in v0.13.0: the bytes come from code, and no TwinCAT device was tested.

### Opening and handles

6. An application chooses one of three intentions: read, create, or append. The library makes the mode from it, and always adds binary. Text mode would change line ends and lengths. The raw flags are not in the API.
7. The path type is sent as 1 or 4, in bits 16 and up. `.wbp` (2) and the reserved ones are refused. AdsLib sends 1 for rename but 0 for open and delete. We follow the published list, which has no 0.
8. A path is refused, and nothing sent, when it is empty, longer than 255 bytes, has a control character or anything outside ASCII. `*` and `?` are allowed in a list only. go-ads already does the same with texts of route requests. Names in a listing are given as bytes and as text, because the device may have names that we cannot send.
9. **A path is not confined.** The device resolves `..` and variables such as `%TC_INSTALLPATH%`. The library cannot know where a path ends up, and does not claim to.
10. A missing directory is an error. Creating it is an option (0x40), because a typing error would otherwise make a new tree.
11. A `File` belongs to one connection. After it ends, each call returns an error and sends nothing, as for symbol handles (ADR 0002). `client.Session` does not open files again. The device may keep the file open; we do not know.
12. A `File` sends one request at a time, since the position in the file is at the device.
13. **After any failed or unanswered read or write, the `File` can only be closed.** The position is then unknown: another read could skip bytes, and another write leave a hole.
14. `Close` is sent even if the context of the caller has ended, with the request timeout of the client. When opening was not answered, the device may have opened the file. Its handle is unknown, so nothing can close it. The error says so.

### Failure

15. Nothing is repeated, not even a read (ADR 0002). There is no resuming of a transfer.
16. Every error of a change says what is known about the target file:

    | State | Meaning |
    |---|---|
    | `Unchanged` | Nothing was sent, or the device refused before it changed anything |
    | `Changed` | The device confirmed a part of the change, but not all of it |
    | `Unknown` | A request that can change the file was sent and not answered |

    The error also has the operation, the path, the temporary path if there is one, and the number of bytes that the device acknowledged. That number is an upper limit and no proof, see FB_FileWrite above.
17. An ADS error is no proof that nothing happened, except where Beckhoff says so. For open, 0x703, 0x70C and 0x716 count as `Unchanged`. Any other code for a change gives `Unknown`.

### Writing a whole file

18. `WriteFile` never opens the target file for writing, because that alone destroys the old content. It does this:

    1. It creates a new file in the same directory, with a random name that it first looks for.
    2. It writes, and closes the file.
    3. **It reads the new file back and compares every byte.** This is the only way to notice a write that failed without an error.
    4. It renames the new file to the target name.

19. Without the option `Overwrite`, the rename has no overwrite flag, and the device refuses when the target exists. That is better than looking first, because nobody can create the file in between.
20. What a failure leaves behind:

    | Failure | Target file | Temporary file |
    |---|---|---|
    | Up to the comparison, also a lost connection | `Unchanged` | Deleted with one attempt if the connection still works. Otherwise it may be there, and the error names it |
    | The bytes differ | `Unchanged` | As above, `ErrFileContent` |
    | Rename refused | `Unchanged` if a listing then shows the temporary file with its size, otherwise `Unknown` | Kept, and named |
    | Rename not answered | `Unknown` | May be there. **Nothing is deleted**, because it can be the only copy |

21. The comparison shows what the device returns. It does not show that the data survives a loss of power, nor that the rename is atomic. The documentation claims neither.
22. The comparison doubles the traffic. The option `CompareSizeOnly` uses the size from a listing instead, and its documentation says what it does not notice.

### Append, delete and rename

23. `AppendFile` changes the target file directly. There is no safe form of it, so an error after opening is `Changed` or `Unknown`, and part of the data can be in the file. It compares the size before and after. Another writer at the same time makes that fail, which is right: the content is not what the caller expects.
24. `DeleteFile` first looks at the path, and refuses a directory. It then sends the flag 0x80, as the tools of AdsLib and ads-rs both do. We do not know whether a device would delete a directory with it, so the check stays until we do. Between the check and the request the path can change.
25. `Rename` replaces a file only with `Overwrite`. It has the state `Unknown` when it was not answered: a second attempt could fail with 0x70C although the first one worked.

### Reading and listing

26. `ReadFile` writes to an `io.Writer`, and holds one block in memory. It ends at 0 bytes, and not at a short answer.
27. It compares size and time of the last change before and after, and the number of bytes received. If they differ it returns `ErrFileChanged`: the caller has a mixture of two states. An option allows it for logs that grow.
28. Looking for a free temporary name, the check for a directory, and comparing sizes and times need a listing. When the device refuses it, that is an error before anything is changed. The option `WithoutListing` leaves these checks out. It does not turn off the comparison of the bytes in point 18.
29. Limits (ADR 0004): block size, bytes of one file, open files, entries of a listing. A device that never sends an end cannot keep the client busy for ever.
30. A listing is read to its end, because we cannot abort a search. When a limit or the context ends it earlier, the error says that the device may keep the search open.
31. `.` and `..` are left out. A name with a separator is an error, because a caller may use it for a local path. The library does not walk through directories.

### Server

32. A server has no files unless the application gives it a store. The one that comes with the library is a directory opened with `os.Root`, so that neither `..` nor a symbolic link leads out of it. It is read-only unless an option says otherwise.
33. Open files and searches belong to one connection, have a limit (0x716) and are closed with it. A wrong mode gets 0x703, an unknown handle 0x703, and a request that is not in point 1 gets 0x701.
34. A write that the store cannot do completely gets an ADS error. TwinCAT reports success there, and copying that would only hide it. For tests, the reference server in `ads-interop` can do it the way of TwinCAT.

### adsctl

35. adsctl follows in a release of its own: `file list`, `read`, `write`, `append`, `delete` and `rename`. All that change something need `--yes`. `write` and `rename` need `--overwrite` to replace a file, and so does `read` for the local one. An incomplete download never gets the final local name.

## Consequences

- A failed upload does not damage the file that was there, up to the rename. That costs a second transfer and space for two files on the device.
- A temporary file can stay behind. The library removes it when it can, and otherwise names it.
- No transfer is resumed. Large files over a bad connection start again, by decision of the application.
- Files with names outside ASCII can be listed, but not opened, until the encoding is known.

## Tests

- Each request and answer as bytes, against what AdsLib and ads-rs send. Hostile lengths and names, fuzz targets for the listing, the state and the target description.
- The connection cut before, during and after each request of `WriteFile`, `AppendFile`, `DeleteFile` and `Rename`. For each case the test checks the state in the error against the files that are really there. **`Unchanged` must never be wrong.** `Unknown` may be too careful.
- A device that writes less and reports success, changes a byte, has no space, no free handle, a file that grows while it is read, a listing without end, and a file that never ends.
- Interoperability: `adstool` of AdsLib and ads-rs as clients of our server, with the steps of Beckhoff's own test script. This is evidence from other implementations for the bytes of the server.
- The other direction is weak. The only independent server is the one in the tests of ads-rs: one file, always the same bytes, no list and no rename. Our client is therefore documented as tested against our own server, and not as independently verified. Its requests are compared with those that AdsLib sends.

## Questions for a TwinCAT device

They go to D10 of [GAP-ANALYSIS.md](../GAP-ANALYSIS.md) and hold up no release: whether a write returns its number of bytes, whether path type 0 and 1 are the same, the meaning of 0x40, 0x80 and 0x200, delete with 0x80 on a directory, the encoding of paths, open files after a lost connection, rename over a file that is open, and how to abort a search.

## Alternatives

- **Writing the target file directly**, as AdsLib and ads-rs do. It is one request less, and the old file is lost at the first one.
- **Trusting the answer of a write.** Beckhoff says that a failure has no error code, and no known request shows the number of bytes.
- **`os.File` or `io/fs` as the interface.** They have no place for "outcome unknown", and code written for local files would repeat or ignore exactly the errors that matter here.
- **Guessing seek and tell** from the functions of C. A wrong position overwrites the wrong part of a file.
- **The TwinCAT 2 interface.** It is the only one specified on the wire, and even returns the number of bytes written. No page says that TwinCAT 3 still has it, and no implementation we know uses it.
- **Only reading in v0.13.0.** It would be the safest start. But writing is where the rules of this record are needed, and they are best reviewed together.
