# ADR 0017: Archives of the boot project

- Status: Accepted, with three refinements of the maintainer: what a success says (19), what a recovery archive can bring back (14), and what the checks of the state are (17)
- Date: 2026-12-28

## Context

The boot directory of a TwinCAT device has the program that runs after the next start, its configuration, and the file with the persistent data. People copy it before they change a machine, and put it back when the change was wrong. [janwilmans/beckhoff](https://github.com/janwilmans/beckhoff) makes a ZIP of it. No library we read has more than single files.

It needs no new bytes on the wire: `BootFiles` lists, reads and writes files below the boot directory ([ADR 0009](0009-files-and-system-service.md)). What is missing is going through directories, a file that shows whether it is whole, and rules for a restore. That is the most dangerous thing this module offers: it replaces the program of a machine.

## Decision

### The archive

1. A package `bootproject`, experimental, and `adsctl project backup`, `inspect`, `diff`, `validate` and `restore`. Everything but `restore` only reads from the device.
2. An archive is a ZIP, so that any tool opens it. `manifest.json` in it has a version, the time, the tool, the device (NetID, name, version), and for each file its path, size, time of change and SHA-256. The files are below `boot/`, byte for byte.
3. **An archive is never called consistent.** The files are read one after the other. A file that changes while it is read is an error of that file. At the end the directories are listed again, and what is new, gone or changed is named.
4. A file that could not be read is in the manifest with the reason, and the archive is not complete. A name that no request can carry (not printable ASCII, or too long) is such a file.
5. The checksums find damage. They prove nothing about who made the archive.
6. An archive can have know-how and secrets of a plant. It is written readable for its owner only.
7. An archive is input from a stranger. There are limits for its size, for each file as it unpacks, for the number of files and the depth. A path that is absolute, has `..`, a drive, a `:` or a backslash, is there twice, or differs from another one only in case, is refused, and so is a file that the manifest does not have. Nothing is unpacked to the disk by its path.

### A restore

8. `validate` compares each file with the device by its content and writes nothing: `same`, `differs`, `missing`, `only there` or `not in the archive`.
9. A restore does the same first, for all files, and sends nothing that changes the device before all of it is known.
10. **An incomplete archive is not restored**, unless the caller leaves out each missing file by its name.
11. **A directory that the device does not have stops the restore.** No published source has a request that makes one, and none is guessed.
12. It is for the NetID that the archive is from. Another one needs a consent of its own: that is how a replaced controller gets its project, and how a wrong one is hit by mistake.
13. The state of the system is shown. In Run, TwinCAT can write its own files, such as the persistent data when it stops, over those that were restored. A restore in any state but Config needs a consent of its own. go-ads never changes the state for it.
14. **Before the first change, the caller gets an archive of the files that are about to be replaced.** The function for it has to be given, as in [ADR 0014](0014-snapshots.md), point 25. `adsctl` writes that archive to disk, reads it back, and has no flag to leave it out. **It is no complete way back.** It has the files that were replaced. Files that the restore made new were not there before, so it does not have them, and restoring it leaves them on the device, as nothing is deleted. The result of the restore names them.
15. It writes only what differs or is missing, each file as `WriteFile` does: to a temporary name, read back, compared, then renamed.
16. **Nothing is deleted.** A file that only the device has is reported, since it can matter for the next start, and stays.
17. The state and the NetID's restart index are read before each file. When one of them changed, nothing more is sent. This finds most starts and changes, and not each: it is a check, not a lock. The state can change right after it, or while a file is written, and the device does not promise anything for the time in between.
18. **It is not atomic.** After the first file without a certain result, nothing more is sent, and nothing is sent twice. Each file has `written`, `refused`, `not sent` or `unknown`, and the path of a temporary file that may be left.
19. It is a success only when every file that had to be written is there and was read back. With anything else the result says that the directory has files of two projects, and that TwinCAT should not be started before that is repaired. **A success does not say that the directory is that of the archive.** Files that only the device has are still there: `validate` lists them.
20. **It never restarts TwinCAT**, and says that the project is used from the next start.

### What stays out

21. What is in the files. Their formats are not published.
22. A restore of one part by default. The caller can leave files out by name, and the result lists them.
23. Licences and the configuration outside the boot directory.

## Tests

- Backup, comparison and restore with our own server, and with the .NET server of ads-interop as far as it has files.
- A connection cut at every request of a restore: what the result says is compared with what the server has.
- A directory that is missing, a file that changes while it is read, and one that appears between the two listings.
- A recovery archive that cannot be written: nothing is sent.
- Archives that are cut, changed, too large, or have hostile paths, and a fuzz test of the reader.
- **Not tested: a TwinCAT device.** That holds up no release.
