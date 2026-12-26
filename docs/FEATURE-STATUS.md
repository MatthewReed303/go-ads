# Feature status

Levels: **tested** (in this repository), **independently verified** (against an implementation not written here, see [INTEROPERABILITY.md](../INTEROPERABILITY.md)). Nothing is certified, and nothing was tested against a TwinCAT runtime.

| Feature | Client | Server |
|---|---|---|
| ReadDeviceInfo, ReadState | independently verified | independently verified |
| Read, Write, ReadWrite | independently verified | independently verified |
| WriteControl | independently verified; what a device does with the data was not tested | independently verified, without data |
| Symbol table, handles, access by name | independently verified | independently verified |
| Conversion of elementary types and strings, times and dates too | independently verified at the limits of each type | independently verified, same |
| Notifications on change | independently verified | independently verified |
| Cyclic notifications | independently verified; the unit of the time not with TwinCAT | independently verified, same |
| Several samples in a frame, maximum delay | tested | tested |
| Notifications of the symbol version (0xF008) | tested | independently verified |
| Notifications in context | sent, not tested with a device | refused |
| Allow list of clients | n/a | independently verified for clients with a route; refusal tested |
| Sum read (0xF080) | independently verified; with a failing item against recorded answers of devices only | independently verified, with a failing item too |
| Sum write (0xF081), sum read-write (0xF082) | independently verified, with a failing item too | independently verified, with a failing item too |
| Sum read with lengths (0xF083) | tested | independently verified, with a failing item too |
| Sum read with only the bytes read (0xF084) | tested | independently verified, with a failing item too |
| Sum add and delete notification (0xF085, 0xF086) | not implemented | not implemented |
| Type table (0xF00E) | independently verified; a table recorded from TwinCAT 3.1.4026 too | independently verified |
| One type by name (0xF011), one value by name (0xF004) | tested | independently verified for the value |
| Reading structures, arrays, enumerations and aliases | independently verified, types of the fixture | independently verified, same |
| Writing them | independently verified, types of the fixture | independently verified, same |
| Reading and writing nested structures, and arrays with two dimensions | independently verified | independently verified |
| Reading unions, bit members, subranges and addresses | tested, with recorded types | n/a |
| Parts of a symbol by name, such as `Main.motor.speed` | independently verified: the device finds them | independently verified |
| Method calls, experimental | independently verified, methods of the fixture | independently verified, same |
| Transactions applied by the PLC program, experimental, contract version 0 | tested, with the reference server and a program of ads-interop, not with TwinCAT | internal reference server, for tests |
| Reconnection, with subscriptions by name | independently verified for a lost connection; a program that stops or changes: tested, not with TwinCAT | n/a |
| Several devices behind one address | independently verified | independently verified |
| Registration with a local TwinCAT router | not implemented | n/a |
| Identification (UDP) | independently verified | independently verified |
| Search by broadcast (UDP) | tested on loopback | tested on loopback |
| Adding a route with a password (UDP) | independently verified, refusal too | independently verified, refusal too |
| Route table over ADS: list, add, remove | the list independently verified, with Beckhoff's package SystemServer; add and remove tested | with handlers of the application only |
| Files, experimental: open, read, close | independently verified, with one file that never changes | independently verified, also what is on the disk |
| Files, experimental: write a whole file, append, delete | tested, with the file server of ads-interop, whose files are our own code; AdsLib reads the content back | independently verified, also what is on the disk |
| Files, experimental: rename, with and without replacing | the same | independently verified with AdsLib, also what is on the disk |
| Files, experimental: list a directory | tested, with the same server | independently verified |
| State of the system service (index group 240) | tested, with the same server | with handlers of the application; read by Beckhoff .NET |
| Target description (700) | independently verified, with Beckhoff's package SystemServer | with handlers of the application only |
| Position in a file, directories, time of the device | not implemented | not implemented |
| ADS over MQTT, Secure ADS | not implemented | not implemented |
