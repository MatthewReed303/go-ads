# Validation with TwinCAT devices

Tests for somebody who has a TwinCAT device, in the order in which their answers matter. **None of this was run yet.** The project has no device, and no release waits for this ([decision 2](GAP-ANALYSIS.md#decisions)). What a simulator or a recording showed is no result here.

The questions D1 to D13 are in [GAP-ANALYSIS.md](GAP-ANALYSIS.md#6-only-a-twincat-device-can-tell).

## Safety

- **Use a device that controls nothing.** The tests stop the PLC, change its program, call methods, change routes and write files. No drives, no outputs, no plant network.
- Make a backup of the boot project and of `StaticRoutes.xml` first, and have access to the device that does not need ADS.
- Use a network of its own. ADS has no encryption: a password for a route goes over it in clear, and is in the capture afterwards. Use a password that you change after the tests.
- Stop when a step has a result that is not listed, and write it down before you go on.

## What you need

| Set | Device | Answers |
|---|---|---|
| **A** | TwinCAT 3.1.4026 | Most of them. Start here |
| **B** | TwinCAT 3.1.4024 | The same steps again. Differences between A and B are results too |
| **C** | TwinCAT 2.11, a CX or a PC | The part [TwinCAT 2](#5-twincat-2) |

For A and B, a Windows PC with TwinCAT 3 is enough. Beckhoff's [licences for 7 days](https://infosys.beckhoff.com/content/1033/tc3_licensing/179888523.html) can be activated there, and renewed. Write down whether it was a PC, a virtual machine or a controller: times differ between them.

The other end is a second machine with [adsctl](https://github.com/otfabric/adsctl) v0.12.0 or later, and tshark or Wireshark. No TwinCAT router may run on it. Steps marked **Go** need a short program with this module, because adsctl does not have the operation; the function to call is named.

Set these for all commands, with your addresses:

```bash
export ADSCTL_HOST=192.0.2.10 ADSCTL_TARGET=192.0.2.10.1.1:851 ADSCTL_SOURCE=192.0.2.36.1.1
```

Record everything, one file for each part:

```bash
tshark -i eth0 -f 'tcp port 48898 or tcp port 8016 or udp port 48899' -w part1.pcapng
```

### The PLC program

One program for all parts. **It was written from the documentation and not compiled**: correct what the compiler refuses, and send the corrected version with the results. A task with a cycle of 10 ms calls `MAIN`.

```iecst
TYPE ST_Mixed : STRUCT  bFlag : BOOL;  fValue : LREAL;  nSmall : SINT;  nLarge : DINT;  sText : STRING(10);  END_STRUCT END_TYPE
TYPE ST_Base : STRUCT  nBase : DINT;  END_STRUCT END_TYPE
TYPE ST_Derived EXTENDS ST_Base : STRUCT  nOwn : DINT;  END_STRUCT END_TYPE
TYPE ST_Bits : STRUCT  b0 : BIT;  b1 : BIT;  b2 : BIT;  END_STRUCT END_TYPE
TYPE U_Value : UNION  nInt : DINT;  fReal : REAL;  END_UNION END_TYPE

{attribute 'pack_mode' := '1'}
TYPE ST_Packed : STRUCT  bFlag : BOOL;  fValue : LREAL;  END_STRUCT END_TYPE

FUNCTION_BLOCK FB_Base
VAR  nCalls : UDINT;  END_VAR

{attribute 'TcRpcEnable'}
METHOD PUBLIC Inherited : DINT
VAR_INPUT  nIn : DINT;  END_VAR
nCalls := nCalls + 1;  Inherited := nIn * 2;

FUNCTION_BLOCK FB_Test EXTENDS FB_Base

{attribute 'TcRpcEnable'}
METHOD PUBLIC Echo : ST_Mixed
VAR_INPUT   bFlag : BOOL;  fValue : LREAL;  nSmall : SINT;  nLarge : DINT;  END_VAR
VAR_OUTPUT  bSame : BOOL;  fTwice : LREAL;  END_VAR
nCalls := nCalls + 1;
Echo.bFlag := bFlag;  Echo.fValue := fValue;  Echo.nSmall := nSmall;  Echo.nLarge := nLarge;  Echo.sText := 'done';
bSame := bFlag;  fTwice := fValue * 2;

PROGRAM MAIN
VAR
    nCycle    : UDINT;            // counts every cycle
    nSet      : DINT;
    fbTest    : FB_Test;
    stMixed   : ST_Mixed := (bFlag := TRUE, fValue := 1.5, nSmall := -2, nLarge := 100000, sText := 'abc');
    stPacked  : ST_Packed := (bFlag := TRUE, fValue := 1.5);
    stDerived : ST_Derived := (nBase := 1, nOwn := 2);
    stBits    : ST_Bits := (b0 := TRUE, b2 := TRUE);
    uValue    : U_Value;
    nRange    : INT (1..5) := 3;
    sPlain    : STRING(20) := 'plain ä';
    {attribute 'TcEncoding' := 'UTF-8'}
    sUtf8     : STRING(20);       // set below with a UTF-8 literal, or by a write
    wText     : WSTRING(20) := "wide €";
    tTime     : TIME := T#1H30M;
    dtDate    : DT := DT#2026-12-31-15:36:55;
END_VAR
nCycle := nCycle + 1;
```

## 1. Reading, writing, times

Sets A, B. Before the steps: a route for this machine, made in the engineering tool.

| # | Do | Expected | Decides |
|---|---|---|---|
| 1.1 | `adsctl info --format json`; `adsctl symbols --format json` | Name, version, `Run`. Every variable of `MAIN` | The rest makes sense |
| 1.2 | `adsctl watch MAIN.nCycle --cyclic --cycle 100ms --duration 30s --format json` | About 300 samples, 100 ms apart by their own time, the value 10 higher each time | **D1.** One or two samples: the unit is 1 ms, and every subscription of this module is 10,000 times too slow |
| 1.3 | The same with `--cycle 10ms --max-delay 1s`; the summary at the end counts the samples | As many samples as cycles, arriving once in a second | **D1** for the maximum delay |
| 1.4 | `adsctl read` for every variable of `MAIN` but `fbTest` | The values of the declaration. `nBase` and `nOwn` both in `stDerived`; `b0` and `b2` true | **D6**: types, padding, inheritance, bits, union |
| 1.5 | `adsctl write MAIN.stMixed '{"bFlag":false,"fValue":-2.5,"nSmall":127,"nLarge":-7,"sText":"xyz"}' --yes`, and look at it in the engineering tool | The same five values there, and `stPacked` unchanged | **D6** for writes |
| 1.6 | `adsctl write MAIN.nRange 9 --yes` | Refused by adsctl. Then `adsctl write -g … -o … --type INT 9 --yes` with the address from `adsctl symbols` | Whether the device checks the bounds |
| 1.7 | `adsctl read -g 0xF00F -o 0 -l 64 --format json` | 64 bytes; bytes 28 to 31 are 1252 or 65001, bytes 32 to 35 the flags | **D13** |
| 1.8 | Set "UTF8 Encoding for STRING" in the project, build, download, and do 1.7 again. Read `MAIN.sPlain` | The flags have 4 more. The text comes out as `plain Ã¤` until G25 is closed, and right after it | **D13.** Without the flag on set B, only the caller can know |
| 1.9 | `adsctl sum read MAIN.nCycle 0x1:0x0:INT MAIN.nSet` | Two values and one error | **D7** |
| 1.10 | **Go**: `Device.ReadWrite` with 0xF080 for 500 and for 501 items, `Device.SumReadEx`, `Device.SumReadEx2` with a failing item in the middle | 500 work. The answer for 501 is not known | **D7** |

## 2. Changes of the program

Sets A, B. This part decides how safe typed writes are.

| # | Do | Expected | Decides |
|---|---|---|---|
| 2.1 | `adsctl read TwinCAT_SystemInfoVarList._AppInfo.OnlineChangeCnt`, and 0xF008 with `adsctl read -g 0xF008 -o 0 -l 1` | Both can be read. Note them, and again after each step below | **D2** |
| 2.2 | **Go**: keep a program running with `Device.OpenTyped` for `MAIN.stMixed`, a `Handle` for `MAIN.nSet`, and `Device.Subscribe` for 0xF008. Every second: `TypedHandle.Read`, `TypedHandle.Check`, `Handle.Read` | | |
| 2.3 | An online change of the code only | The counter goes up. `Check` gives `ErrStaleTypes`. The plain handle goes on | **D2** |
| 2.4 | An online change that puts a `DINT` in front of `fValue` in `ST_Mixed` | `ErrStaleTypes` before any value is shown wrong. What the plain handle gives: a value, 0x710 or 0x711 | **D2** |
| 2.5 | A download, with and without a change | 0xF008 changes. The plain handle is refused | **D2** |
| 2.6 | `adsctl watch MAIN.nCycle --reconnect --format json`, and meanwhile an online change, a download, stop and start of the PLC, restart of TwinCAT in Run mode, and the cable out for a minute | A gap each time, and new samples after it. Write down which cases send a sample without data | **D2, D3** |
| 2.7 | End `adsctl watch` with `kill -9`, connect again, and look in the capture for samples of the old subscription | How long they come | **D3** |
| 2.8 | `adsctl control stop --yes`, `run`, `reset`, each with `adsctl state` after it | The state that was asked for | **D9** |
| 2.9 | **Go**: `Device.Subscribe` with the group 0xF100, offset 0, 4 bytes, and 2.8 again. Then the modes `TransCyclicInContext` and `TransOnChangeInContext` for `MAIN.nCycle` | A sample for each change of the state. For the modes: samples, or an error code | G26, **D10** |

## 3. Method calls

Sets A, B. They leave the experimental state when all steps have the expected result on both.

| # | Do | Expected | Decides |
|---|---|---|---|
| 3.1 | `adsctl methods MAIN.fbTest --format json` | `Echo` with its inputs and outputs, callable. Is `Inherited` there too? | **D4** |
| 3.2 | `adsctl call 'MAIN.fbTest#Echo' bFlag=true fValue=1.5 nSmall=-2 nLarge=100000 --yes` | The four values and `done`, `bSame` true, `fTwice` 3. Another order or padding shows as wrong numbers | **D4**: the layout |
| 3.3 | `adsctl call 'MAIN.fbTest#Inherited' nIn=21 --yes` | 42 | **D4** |
| 3.4 | `adsctl read MAIN.fbTest.nCalls` before and after each call | One more for each call | At most once |
| 3.5 | **Go**: a handle of the method with 0xF003, then `Device.ReadWrite` with 0xF005 and one byte less than the inputs, and one more | An error code, and `nCalls` unchanged. If it counted, the method ran with wrong inputs | **D4** |
| 3.6 | **Go**: the same handle after an online change that swaps `nSmall` and `nLarge` | An error code. If it runs, the text on method calls in [LIMITATIONS.md](../LIMITATIONS.md) holds for TwinCAT too | **D4, D2** |
| 3.7 | Break point or a loop of a second in `Echo`, `--timeout 200ms` | `ErrOutcomeUnknown`, exit code as documented, and `nCalls` tells that it ran | The outcomes |

## 4. Transactions

Set A. There is no PLC code for them, and this is no test of the package `internal/transaction`: the five experiments come before that. The questions are those of [ADR 0007](adr/0007-plc-side-transactions.md#questions-for-a-device). The contract stays experimental with version 0 whatever comes out, until it was revised with the answers and an implementation in Structured Text ran on a device.

| # | Experiment | Good answer | If not |
|---|---|---|---|
| 4.1 | In `MAIN`, compare `_AppInfo.OnlineChangeCnt` and the compile time with those of the last cycle, and store both with `nCycle` and with a value that only the new program has | Both are new in the first cycle that has the new value | Decision 6 does not hold, and the record changes |
| 4.2 | A method with a large structure as input. A client calls it all the time while online changes swap two of its members, and the method stores the raw bytes of its header | The header is always whole; the call is refused, or arrives as sent | Decision 5: take the alternative with bytes and a length |
| 4.3 | The method sets a flag at its start and clears it at its end. The task looks at the flag at its start and its end, and the other way round, 100,000 calls. Then with the method on another core, if the device has one | Neither ever interrupts the other | Decision 12: a lock is needed |
| 4.4 | A function block with an array of records and one that is pending. Online changes: of the code, of the block with and without copy code, and one that initializes it again | Records and the pending one are as before, or all gone | The generation has to end there |
| 4.5 | Which of these change after a cold start, a warm start, a reset, a download, and a restore of an older boot project with persistent data: `_AppInfo` (compile time, counters), the restart index of `adsctl system state`, the time, a persistent counter | At least one value that is new after each, and that the program can read | Without it, such a program offers no transactions |

## 5. TwinCAT 2

Set C. `export ADSCTL_TARGET=…:801`. TwinCAT 2 has no methods, no counter of online changes and no Secure ADS. Leave out of the program what the compiler does not know: bits, unions with `EXTENDS`, `WSTRING`, and the function blocks.

| # | Do | Expected | Decides |
|---|---|---|---|
| 5.1 | 1.1 to 1.5, 1.7 and 1.9 | As there. `INT` variables have the type `INT16`; 0xF00F has 24 bytes or an error | **D1, D6, D7** |
| 5.2 | 2.1 and 2.2 | No counter: `TypedHandle.Revision().HasOnlineChanges` is false. `adsctl write` warns, and refuses with `--require-online-change-detection` | The documented limit |
| 5.3 | 2.4 to 2.7 | A changed layout after an online change is **not** noticed. Does the device refuse the old handle? | **D2, D3** |
| 5.4 | 1.2 with four variables of different sizes at once | Samples as declared. Four bytes too many in front, as one [recording](../testdata/captures/README.md) has them, are `malformed` in the summary | Whether that is one version or all |

## 6. Routes and discovery

All sets.

| # | Do | Expected | Decides |
|---|---|---|---|
| 6.1 | `adsctl discover`, and `adsctl discover 192.0.2.10` | The device in both, with the right NetID and version | Search with a real broadcast |
| 6.2 | `adsctl route list` | The routes of the engineering tool, with the end recognised | **D8** |
| 6.3 | `adsctl route add test 192.0.2.77.1.1 192.0.2.77 --yes`, `route list`, `adsctl route remove test --yes`, `route list`. Then with `--temporary` and a restart | There, gone; and gone after the restart | **D8** |
| 6.4 | Remove the route of this machine in the engineering tool, then `adsctl route add-with-password 192.0.2.10 --user … --insecure-send-password-in-clear --yes`, with a wrong password and with the right one | Wrong: `unknown` or refused. Right: `adsctl info` works. Write down which address the device stored | **D8** |
| 6.5 | On the machine with TwinCAT, record the loopback while a program with Beckhoff's AdsDll connects (`AdsPortOpenEx`) | The bytes of the registration, if it goes over TCP at all | **D12** |

## 7. Files and the system service

Sets A, B, and C for the first three steps. Everything happens in one new directory, `C:\adstest`. Do not touch the boot directory.

| # | Do | Expected | Decides |
|---|---|---|---|
| 7.1 | `adsctl system state`, `adsctl system description` | The version of TwinCAT, and an XML text | G12 |
| 7.2 | `adsctl file write 'C:\adstest\a.bin' a.bin --yes` with 0 bytes, 1 byte and 5 MB; `file read` each and compare; `file list 'C:\adstest\*'` | The same bytes, size and time, and no file `ads-…` left | **D10** |
| 7.3 | `file write` again without and with `--overwrite`; `file append`; `file rename` to a free name, and to a taken one without and with `--overwrite`; `file delete` | Refused without `--overwrite`, and the target unchanged. In the capture: does a rename without the flag 0x100 fail? | **D10** |
| 7.4 | A file with `ä` in its name, made on the device; `file list` | Which bytes the name has | **D10** |
| 7.5 | `kill -9` in the middle of a write of 200 MB, then delete the file in Explorer at once, and every minute | How long the device keeps it open | **D10** |
| 7.6 | A file that a program on the device has open, and a volume that is full | An error, and never a success. If a write reports a success and the size is wrong, adsctl has to notice | **D10** |

They leave the experimental state when 7.2, 7.3 and 7.6 have the expected result on A and B.

## 8. Secure ADS

Set A, then B. Go has none of the cipher suites that a router uses for TLS 1.2 by default, so set TLS 1.3 first, as in [LIMITATIONS.md](../LIMITATIONS.md#secure-ads).

| # | Do | Expected | Decides |
|---|---|---|---|
| 8.1 | A secure route in the engineering tool with the self-signed certificate of adsctl, and `adsctl info --tls-cert me.pem --tls-key me.key --tls-fingerprint … --tls13-only` with the fingerprint read on the device | Works, and shows the NetID and the fingerprint of the router | **D11** |
| 8.2 | The same with a certificate of a common CA, `--tls-ca` | Works | **D11** |
| 8.3 | A wrong fingerprint; another CA; a certificate that the router does not trust; a `--source` that belongs to another route | Refused each time. In the capture: no ADS in clear, and nothing on port 48898 | **D11** |
| 8.4 | 1.2, 1.4, 1.5, 3.2 and 7.2 over it, and 2.6 for an hour | As without TLS | **D11** |
| 8.5 | The router with its default settings, without 8.1's change | `tls_no_common_version`, and nothing in clear | The documented limit |
| 8.6 | A project on the device that reads from `adsctl serve --tls-cert`, with a secure route to it | Works | **D11** for the server |

Secure ADS leaves the experimental state when 8.1 to 8.4 have the expected result on A.

## What to send

Results are welcome as an issue or a pull request, also of single steps, and the unexpected ones most of all. A result counts for its device and version only.

- The device, the exact version of TwinCAT with its build, the operating system, and the version of adsctl or go-ads
- For each step: its number, *as expected* or what happened instead, and the output with `--format json`
- The captures, the corrected PLC program and the source of the Go programs

**Look through a capture before you send it.** It has the password of step 6.4, names of computers, NetIDs, the names of all variables, and what the engineering tool did at the same time. Leave out part 6 if in doubt.

A result goes to [FEATURE-STATUS.md](FEATURE-STATUS.md) as *seen on* that version, and its question in [GAP-ANALYSIS.md](GAP-ANALYSIS.md) is closed. Something that contradicts this module is a defect, and is repaired before anything new.
