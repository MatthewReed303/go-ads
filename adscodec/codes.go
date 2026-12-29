// SPDX-License-Identifier: MIT

package adscodec

import "fmt"

// ADS command IDs, in the Command field of the AMS header.
const (
	CmdReadDeviceInfo     uint16 = 1
	CmdRead               uint16 = 2
	CmdWrite              uint16 = 3
	CmdReadState          uint16 = 4
	CmdWriteControl       uint16 = 5
	CmdAddNotification    uint16 = 6
	CmdDeleteNotification uint16 = 7
	CmdNotification       uint16 = 8
	CmdReadWrite          uint16 = 9
)

// CommandName returns the name of an ADS command as Beckhoff writes it, such as
// "ReadWrite", or "Command(n)" for a number that is none.
func CommandName(command uint16) string {
	names := [...]string{CmdReadDeviceInfo: "ReadDeviceInfo", CmdRead: "Read", CmdWrite: "Write", CmdReadState: "ReadState", CmdWriteControl: "WriteControl",
		CmdAddNotification: "AddNotification", CmdDeleteNotification: "DeleteNotification", CmdNotification: "Notification", CmdReadWrite: "ReadWrite"}
	if command == 0 || int(command) >= len(names) {
		return fmt.Sprintf("Command(%d)", command)
	}
	return names[command]
}

// State flags of the AMS header.
const (
	FlagResponse uint16 = 0x0001
	FlagCommand  uint16 = 0x0004
)

// Index groups of the symbol services.
const (
	GroupHandleByName uint32 = 0xF003 // ReadWrite: name to handle
	GroupValueByName  uint32 = 0xF004 // ReadWrite: name to value
	// The JSON data interface (TF6020), and the JSON document of a device.
	GroupJSON       uint32 = 0xF070 // ReadWrite: a request to the answer
	GroupJSONGet    uint32 = 0xF071 // Read: all of it; ReadWrite: a path to that part
	GroupJSONSet    uint32 = 0xF072 // Write: path, member and value, each with a zero behind it
	GroupJSONDelete uint32 = 0xF073 // Write: path and member, each with a zero behind it
	GroupJSONLength uint32 = 0xF074 // Read: 4 bytes, the length with the zero behind it
	// GroupProperty is in the entry of a symbol without an address, such as a property of a
	// function block: it is read and written by its name or a handle.
	GroupProperty      uint32 = 0xF019
	GroupValueByHandle uint32 = 0xF005 // Read, Write, notifications: the offset is the handle
	GroupReleaseHandle uint32 = 0xF006 // Write: the data is the handle
	GroupInfoByName    uint32 = 0xF007 // ReadWrite: name to index group, offset and size
	GroupSymbolVersion uint32 = 0xF008 // Read: a byte that changes with the symbol table, but not with an online change
	GroupInfoByNameEx  uint32 = 0xF009 // ReadWrite: name to [Symbol]
	GroupSymbolUpload  uint32 = 0xF00B // Read: every [Symbol]
	GroupUploadInfo    uint32 = 0xF00C // Read: the first 8 bytes of [UploadInfo]
	GroupTypeUpload    uint32 = 0xF00E // Read: every [DataType]
	GroupUploadInfo2   uint32 = 0xF00F // Read: [UploadInfo]
	GroupTypeByName    uint32 = 0xF011 // ReadWrite: name to [DataType]
	GroupDeviceState   uint32 = 0xF100 // Read, notifications: [DeviceState] at offset 0, its second half at offset 2
)

// State is the ADS state of a device.
type State uint16

// ADS states.
const (
	StateInvalid      State = 0
	StateIdle         State = 1
	StateReset        State = 2
	StateInit         State = 3
	StateStart        State = 4
	StateRun          State = 5
	StateStop         State = 6
	StateSaveConfig   State = 7
	StateLoadConfig   State = 8
	StatePowerFailure State = 9
	StatePowerGood    State = 10
	StateError        State = 11
	StateShutdown     State = 12
	StateSuspend      State = 13
	StateResume       State = 14
	StateConfig       State = 15
	StateReconfig     State = 16
	StateStopping     State = 17
	StateIncompatible State = 18
	StateException    State = 19
)

var stateNames = [...]string{
	"Invalid", "Idle", "Reset", "Init", "Start", "Run", "Stop", "SaveConfig", "LoadConfig", "PowerFailure",
	"PowerGood", "Error", "Shutdown", "Suspend", "Resume", "Config", "Reconfig", "Stopping", "Incompatible", "Exception",
}

// String returns the name of the state, such as "Run".
func (s State) String() string {
	if int(s) < len(stateNames) {
		return stateNames[s]
	}
	return fmt.Sprintf("State(%d)", uint16(s))
}

// TransMode says when a device sends a notification.
type TransMode uint32

// Transmission modes.
const (
	TransCyclic   TransMode = 3 // every cycle
	TransOnChange TransMode = 4 // when the value differs at the end of a cycle
	// The same, looked at in the context of the task that the value belongs to.
	TransCyclicInContext   TransMode = 5
	TransOnChangeInContext TransMode = 6
	// TransCyclicContext is every cycle in the context of task 0. The modes up to 31 are for
	// tasks 1 to 15; see [Symbol.Context]. Beckhoff's .NET package has these numbers.
	TransCyclicContext TransMode = 16
)

// ReturnCode is an ADS or AMS return code. Every value but 0 is an error, and
// errors.Is finds one in a chain: errors.Is(err, adscodec.CodeSymbolNotFound).
type ReturnCode uint32

// Return codes this module uses or tests for. A device may send others.
const (
	CodeOK                     ReturnCode = 0
	CodeTargetPortNotFound     ReturnCode = 0x006
	CodeTargetMachineNotFound  ReturnCode = 0x007
	CodeHostUnreachable        ReturnCode = 0x01B // there is no connection to the device: the request was not sent
	CodeDeviceError            ReturnCode = 0x700
	CodeServiceNotSupported    ReturnCode = 0x701
	CodeInvalidIndexGroup      ReturnCode = 0x702
	CodeInvalidIndexOffset     ReturnCode = 0x703
	CodeInvalidAccess          ReturnCode = 0x704
	CodeInvalidSize            ReturnCode = 0x705
	CodeInvalidData            ReturnCode = 0x706
	CodeNotReady               ReturnCode = 0x707
	CodeBusy                   ReturnCode = 0x708
	CodeNoMemory               ReturnCode = 0x70A
	CodeInvalidParameter       ReturnCode = 0x70B
	CodeNotFound               ReturnCode = 0x70C
	CodeExists                 ReturnCode = 0x70F
	CodeSymbolNotFound         ReturnCode = 0x710
	CodeSymbolVersionInvalid   ReturnCode = 0x711
	CodeInvalidState           ReturnCode = 0x712
	CodeTransModeNotSupported  ReturnCode = 0x713
	CodeInvalidNotifyHandle    ReturnCode = 0x714
	CodeNoMoreHandles          ReturnCode = 0x716
	CodeDeviceTimeout          ReturnCode = 0x719
	CodeInvalidArrayIndex      ReturnCode = 0x721
	CodeSymbolNotActive        ReturnCode = 0x722 // after an online change, for example: open the symbol again
	CodeAccessDenied           ReturnCode = 0x723
	CodeClientTimeoutElapsed   ReturnCode = 0x745
	CodeInvalidResponseContent ReturnCode = 0x754
)

// codeTexts has a text for each code in
// https://infosys.beckhoff.com/content/1033/tc3_ads_intro/374277003.html.
var codeTexts = map[ReturnCode]string{
	CodeOK:                     "no error",
	CodeTargetPortNotFound:     "target port not found",
	CodeTargetMachineNotFound:  "target machine not found",
	CodeDeviceError:            "device error",
	CodeServiceNotSupported:    "service is not supported",
	CodeInvalidIndexGroup:      "invalid index group",
	CodeInvalidIndexOffset:     "invalid index offset",
	CodeInvalidAccess:          "reading or writing not permitted",
	CodeInvalidSize:            "parameter size not correct",
	CodeInvalidData:            "invalid parameter value",
	CodeNotReady:               "device is not ready",
	CodeBusy:                   "device is busy",
	CodeNoMemory:               "out of memory",
	CodeInvalidParameter:       "invalid parameter",
	CodeNotFound:               "not found",
	CodeExists:                 "object already exists",
	CodeSymbolNotFound:         "symbol not found",
	CodeSymbolVersionInvalid:   "symbol version invalid",
	CodeInvalidState:           "device is in an invalid state",
	CodeTransModeNotSupported:  "transmission mode not supported",
	CodeInvalidNotifyHandle:    "notification handle is invalid",
	CodeNoMoreHandles:          "no more handles",
	CodeDeviceTimeout:          "device has a timeout",
	CodeInvalidArrayIndex:      "invalid array index",
	CodeSymbolNotActive:        "symbol not active",
	CodeAccessDenied:           "access denied",
	CodeClientTimeoutElapsed:   "timeout elapsed",
	CodeInvalidResponseContent: "invalid response received",

	// The rest of the list.
	0x1:    "internal error",
	0x2:    "no real time",
	0x3:    "cannot allocate locked memory",
	0x4:    "mailbox full: too many ADS messages at once",
	0x5:    "wrong window message",
	0x8:    "unknown command ID",
	0x9:    "invalid task ID",
	0xA:    "no I/O",
	0xB:    "unknown AMS command",
	0xC:    "Win32 error",
	0xD:    "port not connected",
	0xE:    "invalid AMS length",
	0xF:    "invalid AMS NetID",
	0x10:   "TwinCAT 2 license level too low",
	0x11:   "no debugging available",
	0x12:   "port disabled: the system service is not started",
	0x13:   "port already connected",
	0x14:   "Win32 error in a synchronous call",
	0x15:   "timeout in a synchronous call",
	0x16:   "ADS error in a synchronous call",
	0x17:   "no index map for a synchronous call",
	0x18:   "invalid AMS port",
	0x19:   "router has no memory",
	0x1A:   "cannot send with TCP",
	0x1B:   "host unreachable",
	0x1C:   "invalid AMS fragment",
	0x1D:   "cannot send with TLS",
	0x1E:   "access denied by Secure ADS",
	0x500:  "router cannot allocate locked memory",
	0x501:  "router cannot change its memory size",
	0x502:  "router mailbox full",
	0x503:  "router debug mailbox full",
	0x504:  "unknown port type",
	0x505:  "router not initialized",
	0x506:  "port number in use",
	0x507:  "port not registered",
	0x508:  "no more ports",
	0x509:  "invalid port",
	0x50A:  "router not active",
	0x50B:  "router mailbox full of fragments",
	0x50C:  "timeout of a fragment",
	0x50D:  "port is being removed",
	0x709:  "invalid context: ADS used from another task",
	0x70D:  "syntax error in a file or a command",
	0x70E:  "objects do not match",
	0x715:  "client of the notification not registered",
	0x717:  "notification too large",
	0x718:  "device is not initialized",
	0x71A:  "interface query failed",
	0x71B:  "wrong interface requested",
	0x71C:  "invalid class ID",
	0x71D:  "invalid object ID",
	0x71E:  "request is pending",
	0x71F:  "request was aborted",
	0x720:  "warning",
	0x724:  "license missing",
	0x725:  "license expired",
	0x726:  "license exceeded",
	0x727:  "license invalid",
	0x728:  "license has an invalid system ID",
	0x729:  "license not limited in time",
	0x72A:  "license issued in the future",
	0x72B:  "license period too long",
	0x72C:  "exception at system start",
	0x72D:  "license file read twice",
	0x72E:  "invalid signature",
	0x72F:  "invalid certificate",
	0x730:  "public key of the OEM not known",
	0x731:  "license not valid for this system ID",
	0x732:  "demo license not allowed",
	0x733:  "invalid function ID",
	0x734:  "out of range",
	0x735:  "invalid alignment",
	0x736:  "license not valid for this platform level",
	0x737:  "has to run at passive level",
	0x738:  "has to run at dispatch level",
	0x739:  "has to run in real time",
	0x740:  "client error",
	0x741:  "invalid parameter in the client",
	0x742:  "polling list is empty",
	0x743:  "connection to the variable in use",
	0x744:  "invoke ID in use",
	0x746:  "Win32 error in the client",
	0x747:  "invalid timeout",
	0x748:  "port not open",
	0x749:  "no AMS address",
	0x750:  "internal error in a synchronous call",
	0x751:  "hash table full",
	0x752:  "key not in the hash table",
	0x753:  "no symbols in the cache",
	0x755:  "port for synchronous calls locked",
	0x756:  "request canceled",
	0x1000: "internal error of the real-time system",
	0x1001: "invalid timer period",
	0x1002: "task pointer is zero",
	0x1003: "stack pointer is zero",
	0x1004: "task priority in use",
	0x1005: "no more tasks",
	0x1006: "no more semaphores",
	0x1007: "no more queue entries",
	0x100D: "external sync interrupt exists",
	0x100E: "no external sync interrupt",
	0x100F: "cannot install the external sync interrupt",
	0x1010: "called in the wrong context",
	0x1017: "VT-x not supported",
	0x1018: "VT-x disabled in the BIOS",
	0x1019: "VT-x function missing",
	0x101A: "cannot enable VT-x",
	0x274C: "no connection: timeout",
	0x274D: "no connection: refused",
	0x2751: "no connection: host unreachable",
}

// Error describes the code, such as "ads: symbol not found (0x710)".
func (c ReturnCode) Error() string {
	if t, ok := codeTexts[c]; ok {
		return fmt.Sprintf("ads: %s (0x%X)", t, uint32(c))
	}
	return fmt.Sprintf("ads: error 0x%X", uint32(c))
}

// Documented reports whether the code is one of the return codes that Beckhoff
// has published, as this package knows them. A device can send others.
func (c ReturnCode) Documented() bool {
	_, ok := codeTexts[c]
	return ok
}

// Err returns nil for [CodeOK], and the code as an error otherwise.
func (c ReturnCode) Err() error {
	if c == CodeOK {
		return nil
	}
	return c
}
