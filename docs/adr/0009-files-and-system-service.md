# ADR 0009: Remote files, and what a failure says about them

- Status: Accepted (maintainer, 2026-12-26), with the amendments of the review. Point 3 is replaced by [ADR 0013](0013-services-of-the-system.md)
- Date: 2026-12-26

## Context

The system service of TwinCAT, AMS port 10000, reads and writes files of the device: recipes, logs, boot projects. It is the most powerful thing that ADS offers after a control command. A file in the boot directory can become the program of the next start, and nothing but a route protects it.

This record decides which operations go-ads has, and what each failure says about the file.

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
| Find, first | Path type, not shifted | Pattern | Handle, then a Windows `WIN32_FIND_DATA`, 324 bytes with the 2 of its padding. ads-rs asks for all, AdsLib for 322 |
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
5. Files have a mark in the documentation of v0.13.0: the bytes come from code, and no TwinCAT device was tested. A test with a device is what ends that, and no condition for v0.13.0. Amended by the maintainer on 2026-12-27: v1.0.0 ends it, with a stable API and the evidence said beside it. Amended by the maintainer on 2026-12-29: no part of go-ads has a mark of its own for its maturity from v0.28.0 on.

### Opening and handles

6. The API has whole operations and **no handle of a file**: read, write, append, delete, rename, list. So nobody can empty a file by opening it, or go on writing at a position that is no longer known. The library always adds binary to the mode, because text mode would change line ends and lengths. The raw flags are not in the API.
7. The path type is sent as 1 or 4, in bits 16 and up. `.wbp` (2) and the reserved ones are refused. AdsLib sends 1 for rename but 0 for open and delete. We follow the published list, which has no 0.
8. A path is refused, and nothing sent, when it is empty, longer than 255 bytes, has a control character or anything outside ASCII. `*` and `?` are allowed in a list only. go-ads already does the same with texts of route requests. Names in a listing are given as bytes and as text, because the device may have names that we cannot send.
9. **A path is not confined.** The device resolves `..` and variables such as `%TC_INSTALLPATH%`. The library cannot know where a path ends up, and does not claim to.
10. A missing directory is an error. The client never sends the flag 0x40, because its meaning is not established.
11. An operation belongs to one connection and ends with it. `client.Session` does not go on with it on the next one. The device may keep the file open; we do not know.
12. Within an operation there is one request at a time, since the position in the file is at the device.
13. **After any failed or unanswered read or write, the handle is only closed.** The position is then unknown: another read could skip bytes, and another write leave a hole.
14. The handle is closed even if the context of the caller has ended, with the request timeout of the client. When opening was not answered, the device may have opened the file. Its handle is unknown, so nothing can close it. The error says so.

### Failure

15. Nothing is repeated, not even a read (ADR 0002). There is no resuming of a transfer.
16. Every change reports what is known about the target file:

    | State | When |
    |---|---|
    | `Unchanged` | It failed before a request was sent that can change the target, or the device refused with a code of point 17 |
    | `Changed` | A change of the target is positively established |
    | `Unknown` | A request that can change the target was sent, and its effect cannot be established |

17. **An ADS error alone does not prove that the target is unchanged.** Only refusals count whose published meaning is that the request was not carried out: 0x6 and 0x7 (the target was not reached), 0x701 and 0x702 (the service or the index group is not supported), and for open also 0x703, 0x70C and 0x716. Every other code of a request that can change the target gives `Unknown`, and for rename and delete that includes 0x70C.
18. The report keeps apart what was sent, what was acknowledged and what was verified: the number of bytes of each, the method of verification, the state of the target, and the temporary path if one may be left. An acknowledged byte is one for which the device sent no error. It is neither named nor documented as written.

### Writing a whole file

19. `WriteFile` never opens the target file for writing, because that alone destroys the old content. It is a **verified staged upload, not an atomic replacement**:

    1. It chooses a name with 128 random bits from `crypto/rand` in the same directory, and looks that nothing has it.
    2. It creates that file, writes, and closes it.
    3. It reads the file back, and compares its length and SHA-256 with those of the bytes that were sent. This is the only way to notice a write that failed without an error. The digest is made of the blocks as they are sent, and the input is not read twice.
    4. It renames the new file to the target name.

20. No request is known that creates a file only if there is none. So between looking and creating, another program could make a file with the same random name, and it would be overwritten. That is very unlikely and not impossible. When there is evidence for such a request, the library will use it.
21. Without the option `Overwrite`, the rename has no overwrite flag, and the device refuses when the target exists. The library never deletes the target to make a rename succeed, and never falls back to writing it directly.
22. What a failure leaves behind:

    | Failure | Target file | Temporary file |
    |---|---|---|
    | Creating the temporary file was not answered, or refused with a code outside point 17 | `Unchanged` | It is not certain whose file it is. **Not deleted**, and named |
    | After that and up to the comparison | `Unchanged` | It is ours: deleted with one attempt if the connection still works. If that is not confirmed, named |
    | The content differs (`ErrFileContent`) | `Unchanged` | As above |
    | Rename refused with a code of point 17 | `Unchanged` | As above |
    | Rename refused with another code, or not answered | `Unknown` | **Not deleted**, because it can be the only copy, and named |

    That the temporary file is still there says nothing about the target, so nothing is concluded from it.
23. The comparison shows what the device returns. It does not show that the data survives a loss of power. The documentation says so.
24. The comparison doubles the traffic. The option `VerifySizeOnly` takes the size from a listing instead, and its documentation says what it does not notice. There is no option without any verification.

### Append, delete and rename

25. `AppendFile` changes the target file directly. There is no safe form of it. It looks up the size before. Afterwards it reads the file, and compares the length and the digest of what follows the old size with what was sent; `VerifySizeOnly` works as above. After an error it looks up the size once more, if the connection still works: a different size is `Changed`, anything else is `Unknown` once a write was sent. Another writer at the same time makes it fail, which is right: the content is not what the caller expects.
26. `DeleteFile` deletes one file. It first looks at the path, always, and refuses a directory. Nothing deletes recursively. It then sends the flag 0x80, as the tools of AdsLib and ads-rs both do. Between the check and the request the path can change.
27. `RenameFile` looks at the old path first, and refuses a directory. It replaces a file only with `Overwrite`. When it was not answered it is `Unknown`: a second attempt could fail with 0x70C although the first one worked.

### Reading and listing

28. `ReadFile` writes to an `io.Writer`, and holds one block in memory. It ends at 0 bytes, and not at a short answer.
29. It compares size and time of the last change before and after, and the number of bytes received. If they differ it returns `ErrFileChanged`: the caller has a mixture of two states. The option `AllowGrowing` leaves that out, for logs. Added in the hardening round of 2026-12-28: a server that answers 0x701 or 0x702 to the search is read without the comparison. Point 30 stays as it is for everything that changes a file.
30. Uploads, appending and deleting need a listing for their checks. When the device refuses it, they fail before anything is changed. **No option turns a check off** except `VerifySizeOnly` and `AllowGrowing`.
31. Limits (ADR 0004): block size, bytes of one file, entries of a listing. A device that never sends an end cannot keep the client busy for ever.
32. A listing is read to its end, because we cannot abort a search. When a limit or the context ends it earlier, the error says that the device may keep the search open.
33. `.` and `..` are left out. A name with a separator is an error, because a caller may use it for a local path. The library does not walk through directories. Added in the hardening round of 2026-12-28, with the evidence in [STANDARDS.md](../STANDARDS.md): a list of a directory that is not there is an error and not an empty list. The device answers 0x70C to both, so `List` asks for the directory itself when nothing was listed, as AdsLib does. The server lists no `.` and `..`, as the TwinCAT target of AdsLib's test.

### Server

34. A server has no files unless the application gives it a directory. It is opened with `os.Root`, so that neither `..` nor a symbolic link leads out of it.
35. Reading, writing and deleting are three permissions, and only reading is the default. A rename needs the one for writing.
36. A rename without the overwrite flag never replaces a file, also when another program creates it at that moment. The server makes a hard link, which fails when the name exists, and then removes the old name. Where the file system has no hard links, it refuses. **It does not look first and then rename.**
37. Files in use are protected: one writer, or any number of readers. Another open, a rename or a delete of such a file gets 0x708 (busy). The server compares files and not names, so that two names of one file are noticed.
38. Open files and searches belong to one connection and are closed with it. There are limits for them, for the size of a file, and for the bytes and the number of files in the directory.
39. A wrong mode, path type or handle gets 0x703, no free handle 0x716, and a service that is not in point 1 gets 0x701. Text mode is refused, because the library would have to change line ends. The flag 0x40 is accepted, since both other clients always send it, but the server creates no directory: a missing one is 0x70C.
40. A write that cannot be done completely gets an ADS error. TwinCAT reports success there, and copying that would only hide it.

### adsctl

41. adsctl follows in a release of its own: `file list`, `read`, `write`, `append`, `delete` and `rename`. All that change something need `--yes`. `write` and `rename` need `--overwrite` to replace a file, and so does `read` for the local one. An incomplete download never gets the final local name.

## Consequences

- A failed upload does not damage the file that was there, up to the rename. That costs a second transfer and space for two files on the device.
- A temporary file can stay behind. The library removes it when it is certainly its own, and otherwise names it.
- A device without listings, or without rename, gets no uploads.
- No transfer is resumed. Large files over a bad connection start again, by decision of the application.
- Files with names outside ASCII can be listed, but not opened, until the encoding is known.

## Tests

- Each request and answer as bytes, against what AdsLib and ads-rs send. Hostile lengths and names, fuzz targets for the listing, the state and the target description.
- The connection cut before, during and after each request of `WriteFile`, `AppendFile`, `DeleteFile` and `RenameFile`. For each case the test checks the state in the error against the files that are really there. **`Unchanged` must never be wrong.** `Unknown` may be too careful.
- A device that writes less and reports success, changes a byte, has no space, no free handle, a file that grows while it is read, a listing without end, and a file that never ends. The tests compare the files that are there, not the return codes.
- Many operations on one file at once, a rename against a file that appears at that moment, and large files with bounded memory.
- Interoperability: `adstool` of AdsLib and ads-rs as clients of our server, with the steps of Beckhoff's own test script. This is evidence from other implementations for the bytes of the server.
- The other direction is weak. Beckhoff's `SystemServer` package for .NET (8.0.123) answers port 10000 and has the target description, but nothing in it or its documentation points to files. The only independent server with files is the one in the tests of ads-rs: one file, always the same bytes, no list and no rename. Uploads are tested against a second server with files, written apart from go-ads for `ads-interop`. Both come from the same maintainer, so our client is documented as tested, and not as independently verified. Its requests are compared with those that AdsLib sends.

## Questions for a TwinCAT device

The questions go to D10 of [GAP-ANALYSIS.md](../GAP-ANALYSIS.md) and hold up no release: whether a write returns its number of bytes, whether path type 0 and 1 are the same, the meaning of 0x40, 0x80 and 0x200, whether a file can be created only if there is none, delete with 0x80 on a directory, the encoding of paths, open files after a lost connection, rename over a file that is open, and how to abort a search.

## Alternatives

- **Writing the target file directly**, as AdsLib and ads-rs do. It is one request less, and the old file is lost at the first one.
- **Trusting the answer of a write.** Beckhoff says that a failure has no error code, and no known request shows the number of bytes.
- **`os.File` or `io/fs` as the interface.** They have no place for "outcome unknown", and code written for local files would repeat or ignore exactly the errors that matter here.
- **Guessing seek and tell** from the functions of C. A wrong position overwrites the wrong part of a file.
- **The TwinCAT 2 interface.** It is the only one specified on the wire, and even returns the number of bytes written. No page says that TwinCAT 3 still has it, and no implementation we know uses it.
- **Only reading in v0.13.0.** It would be the safest start. But writing is where the rules of this record are needed, and they are best reviewed together.
