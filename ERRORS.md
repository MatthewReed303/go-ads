# Errors

Every error is wrapped; test for it with `errors.Is`.

## A request of the client

A failed request matches `client.ErrNotSent`, `client.ErrOutcomeUnknown` or an `adscodec.ReturnCode`:

| Error | What the device did |
|---|---|
| `client.ErrNotSent` | Nothing: no byte of the request was sent |
| `client.ErrOutcomeUnknown` | Unknown: it may have carried the request out. Read back before you repeat a write |
| an `adscodec.ReturnCode`, such as `adscodec.CodeSymbolNotFound` | It answered with this code |

A sum command has two levels: the error of the call is for the command as a whole, and `adscodec.SumResult.Err` for one item. Check both.

The reason comes with the first two:

| Error | Returned when |
|---|---|
| `client.ErrTimeout` | A time limit passed; matches `context.DeadlineExceeded` too |
| `context.Canceled` | The context of the call was cancelled |
| `client.ErrClosed` | The client was closed, before or during the call |
| `client.ErrConnectionLost` | The connection ended without `Close` |
| `client.ErrInvalidAnswer` | The answer does not fit the request, or cannot be decoded |
| `client.ErrLimit` | A limit of the client was reached |
| `client.ErrSkipped` | With `WithSingleRequests`: this item was not sent, because one before it had no answer or could not be sent. It is part of a `*client.ItemsError`, and does not match `ErrNotSent`, since others were sent |
| `client.ErrNoHandle` | `Open` or `SumOpen` failed when it asked for the handle: the device answered with the `adscodec.ReturnCode` that comes with it. This is no proof that the device has no handles: the symbol can be unknown, access can be refused, or the device has no sum commands, when `SumOpen` fails as a whole. A code without this error is about the entry of the symbol, for which the device gave a handle. After a timeout, the device may have given a handle |
| `client.ErrHandleClosed` | The symbol handle was closed |
| `client.ErrStaleTypes` | The program of the device has changed (`client.Revision`): read it again. A device without a counter of online changes does not cause it after one: see `Revision.HasOnlineChanges`. Once anything found that with a `Types`, with `Device.Revision` or when a table was read, everything that uses a table from before returns it: read them again and open the symbols again. A write returns it with `client.ErrNotSent`. The exception is a device that refused the write itself with `adscodec.CodeSymbolVersionInvalid`: then the write was sent, and the error has that code and not `client.ErrNotSent` |
| `client.ErrProgramChanged` | The program of the device changed while `Device.Revision` read its revision: ask again. `Types` and `Types.Check` return it with `client.ErrStaleTypes` |
| `client.ItemsError` | Some of several variables failed, and the others did not. `Errors` has one for each, nil when it is done; `errors.Is` looks at all of them. An error of `ReadMany`, `WriteMany`, `OpenMany`, `CloseMany`, `ReadAll` or `WriteAll` that is not an `ItemsError` is for all variables. For a write that `client.ErrNotSent` matches, nothing was written |
| `client.ErrRestarted` | The device started again, and what was used is from before: a handle, a variable, a type table, an open file. With `client.ErrNotSent`, nothing was sent; open it again. With `client.ErrOutcomeUnknown`, the request was on its way when the restart was seen. Only a `Session.WatchRestarts` or `Session.Restart` finds it out |
| `client.ErrNotConfirmed` | A function that can stop a machine was called without `Confirm: true`; comes with `client.ErrNotSent` |
| `client.ErrSlavesChanged` | The slaves of an EtherCAT master, or their order, were not the same before and after their states were read. There is no list; read it again |
| `client.ErrInvalidated` | Not an error of a request: the reason of a `Gap` when the device ended a subscription of a `Session` and the connection stayed |
| `client.ErrNoOnlineChangeDetection` | A method was not opened, because the device does not tell about online changes; comes with `client.ErrNotSent`. See `client.AllowUndetectedOnlineChange` |

`client.Dial` with `WithRegistration`, and `Session.WatchRestarts` and `Restart`, also give:

| Error | Returned when |
|---|---|
| `client.ErrPortRefused` | The local router did not give the port, most likely because another program has it. It says no reason |
| `client.ErrPortKept` | `Client.Shutdown` and `Session.Shutdown`: the router did not confirm that it took the port of `WithRegistration` back before the context ended, or within a second. The connection is closed and nothing of the client is left; the router frees the port when it sees the end of the connection. The error of the context is in it when the context ended first. It can come together with the error for subscriptions that a device may have kept |
| `client.ErrRouterStopped` | The local router said that it stops. It comes with `client.ErrConnectionLost`. A client whose own write failed first has `client.ErrConnectionLost` alone |
| `client.ErrNoRestartCounter` | The device does not count its starts, so a restart could not be seen. `Restart` sent nothing then |

`Subscription.Err` also gives:

| Error | The subscription ended because |
|---|---|
| `client.ErrOverflow` | its queue was full, with `FailOnOverflow` |
| `client.ErrHandler` | its handler panicked or called `runtime.Goexit` |

`SessionSubscription.Err` gives these, `client.ErrStaleTypes` when the symbol has another type or size, when anything inside its type changed, or when the device does not describe the type completely, or `adscodec.CodeSymbolNotFound` when its name is gone. A lost connection does not end it. `Session.Client` fails with `client.ErrNotSent` and the reason while there is no connection.

Typed reads and writes also return the errors of the [codecs](#codecs). Those found before the value is read or written come with `client.ErrNotSent`: the symbol was looked up, and its value was not touched. A write makes requests before it, to check the types and, for one of a `Device`, to open the symbol. When one of those fails, nothing was written: the error matches `client.ErrNotSent` and the cause, such as `client.ErrTimeout` or an `adscodec.ReturnCode`, but never `client.ErrOutcomeUnknown`. Its text says which step failed. So for a write, look at `ErrNotSent` before the return code.

### Method calls

A method call runs code in the PLC. The error of `MethodHandle.Call` matches exactly one of these:

| Error | What is known about the call |
|---|---|
| `client.ErrNotSent` | The method did not run: the inputs do not fit, a check before the call failed, or the context ended before the request was sent |
| `client.ErrOutcomeUnknown` | The request was sent, and no success came back. The method may have run. With an `adscodec.ReturnCode`, the device answered with that. No code is an exception, not even `CodeSymbolNotFound`: none is documented to mean that the method did not run |
| `client.ErrMethodResultUnavailable` | The device answered with a success, but the result cannot be returned: it does not fit, or the program changed or may have changed since. The cause comes with it. Do not treat this as a call that failed |

After the last two, look at the state of the machine before you call again. `Device.CallMethod` gives the same errors, and `client.ErrNotSent` when it cannot open the method. An error of the release of the handle does not change the outcome. An error number or `FALSE` that the method returns is a result and not an error.

`Device.OpenMethod` calls nothing. It also returns `adscodec.ErrNoMethod`, `adscodec.ErrUnsupportedType` for a method that cannot be called safely, and `adscodec.ErrMalformed` for a name with `#` or two methods with the same name. All come with `client.ErrNotSent`.

### Files

An error of `Files.WriteFile`, `AppendFile`, `DeleteFile` and `RenameFile` is a `*client.FileError`. Its `FileReport.Target` is about the file that you named, and more than one request can stand behind it:

| Target | What is known |
|---|---|
| `client.FileUnchanged` | No request was sent that can change the file, or the device refused it with a code that is published to mean that it was not carried out |
| `client.FileChanged` | The file was changed, by this operation or at the same time |
| `client.FileUnknown` | A request that can change the file was sent, and its effect is not known. **An ADS error does not prove that nothing happened** |

So go by `FileReport.Target` here, and not by `client.ErrNotSent`: that is about the last request only. Nothing is repeated. After `FileUnknown`, look at the file before you try again.

| Error | Returned when |
|---|---|
| `client.ErrFileContent` | What the device gives back is not what was sent |
| `client.ErrFileChanged` | The size or the time of the file changed while it was read. What was written to the `io.Writer` can be a mixture of two states |
| `client.ErrFileExists` | The new name exists, and `Overwrite` was not set |
| `client.ErrDirectory` | The path is a directory |
| an `adscodec.ReturnCode` that matches `adscodec.CodeNotFound`, from `List` | The directory of the pattern is not there. An empty directory, or a pattern without a match, is an empty list and no error |
| `client.ErrSearchOpen` | A listing ended before its last entry. The device may keep it open: no request that ends it is known |
| `client.ErrFileOpen` | Opening or closing a file was not confirmed, so the device may keep it open |

## Secure ADS

`client.Dial` gives these with `client.WithTLS`. No request was sent then. `client.DialSession` returns them for its first connection. After a loss, the session tries again whatever the error is.

| Error | Returned when |
|---|---|
| `secure.ErrConfig` | The settings cannot work: no certificate, nothing to trust, or both ways at once. `server.New` and `server.NewRouter` return it too |
| `secure.ErrUntrusted` | The certificate of the router is not the expected one, is not valid now, or has another name |
| `secure.ErrNoCommonTLS` | The two sides have no version of TLS or no cipher suite in common. A TwinCAT router with its default settings: see [LIMITATIONS.md](LIMITATIONS.md#secure-ads) |
| `secure.ErrRefused` | The router refused after the handshake, or allows no ADS. It comes with a `secure.Refusal` when the router gave a reason: `RefusedVersion`, `RefusedName`, `RefusedCertificate`, `RefusedLogin` |
| `secure.ErrMalformed` | What the router sent after the handshake is not valid |

`client.RegisterSecure` sends a user and a password. Its error matches one of these:

| Error | What is known about the route |
|---|---|
| `client.ErrNotSent` | The login was not sent, and there is no new route. The cause comes with it, such as `secure.ErrUntrusted` |
| `secure.ErrRefused` | The router refused: `secure.RefusedLogin` is a wrong user or password |
| `client.ErrOtherDevice` | The route was added, and **at another device** than the one you named. The text has its NetID |
| `client.ErrOutcomeUnknown` | The login was sent, and no valid answer came. The route may exist: try `client.Dial` |

With TLS 1.3 a server can refuse the certificate of the client after the client has finished its part. That is an error of the connection, with the alert of TLS in its text.

A connection that breaks later gives a request the same errors as without TLS. `client.ErrNotSent` then means that not one byte of it was handed to the network, encrypted or not. When some of it was, the error is `client.ErrOutcomeUnknown`.

## Discovery

The errors of package `discovery` have the same meaning as those of the client with the same name: `ErrNotSent`, `ErrOutcomeUnknown`, `ErrTimeout`, `ErrInvalidAnswer`, `ErrLimit`. They are values of their own.

| Error | Returned when |
|---|---|
| `discovery.ErrPasswordInClear` | `AddRoute` was called without `InsecureSendPasswordInClear`; comes with `ErrNotSent` |
| `discovery.ErrInvalidAnswer` | The answer cannot be decoded; comes with `ErrOutcomeUnknown`. For `AddRoute`, read the text: it may point to a wrong password |
| `discovery.ErrClosed` | `Serve` or `ListenAndServe` ended because of `Close`, or was called after it |
| an `adscodec.ReturnCode` | The device refused the route: 0x704 is a wrong user name or password |

A route handler answers with the `adscodec.ReturnCode` that its error wraps, and with `adscodec.CodeDeviceError` for any other error or a panic.

## Connect by address

Every error of `connect.Dial` is a `*connect.Error`. `Stage` says which step failed and `Route` what is known about the route: not added, added, or unknown. `Err` is the error of `client` or `discovery`.

| Error | Returned when |
|---|---|
| `connect.ErrRouteMissing` | The device ended the connection or stayed silent before its first answer. It has probably no route for this client; a device that is starting, or a firewall, does the same |
| `client.ErrOtherDevice` | The device has another NetID than `Options.NetID`, or its router does not know the NetID |

Only `ErrRouteMissing` makes `Dial` add the route of its options. With Secure ADS, a certificate that is not trusted and a refusal never do.

## Server

| Error | Returned when |
|---|---|
| `server.ErrClosed` | `Serve` or `ListenAndServe` ended because of `Close`, or was called after it |
| `server.ErrDevice` | `Router.Add` cannot take the device, or `Router.Remove` does not have it |
| `server.ErrForwarding` | `Router.Forward` cannot take the target or a rule, or `Router.StopForwarding` does not have it |
| `adscodec.CodeBusy` from a program at `Router.ServeLocal` | Another connection uses the same AMS address there: choose another one with `client.WithLocalAddr`. Or the program has too many requests of this connection |
| `server.ErrPortRefused` | `Server.Register`: the router did not give the port. `Router.ServeLocal` or `Router.Add`: a program or device has it |
| `server.ErrRouterStopped` | `Registration.Err`: the router said that it stops |
| `server.ErrRegistry` | A key or value cannot be in a `Registry`, is not there, or a limit is reached |
| `server.ErrSymbol` | A symbol cannot be added, does not exist, or has another size |
| `server.ErrType` | A type cannot be added; none of the call was |
| `server.ErrDecisionFailed` | Never returned. The reason of a `RequestRefused` event when the `Authorizer` panicked or ended its goroutine |
| `server.ErrDecisionTimedOut` | The same, when it did not allow the request within `WithAuthorizerTimeout` |
| `server.ErrDecisionEnded` | The same, when the connection or the server ended before it answered |
| `server.ErrDecisionBusy` | The same, when the request got no place for its decision: its connection had its share of `Limits.Handlers` with decisions that did not return, or none came free in the time of a decision |

A request that an `Authorizer` refuses is answered with `adscodec.CodeAccessDenied`, or with the `adscodec.ReturnCode` that its error wraps. A decision that fails in one of the four ways above is always answered with `adscodec.CodeAccessDenied`. A request that was malformed, for an unknown port or for a server that shuts down has its own answer, and the authorizer is not asked. During `Shutdown` a new request gets `adscodec.CodeTargetPortNotFound`, the answer for a request that was not carried out.

A write to a symbol that is not `Writable` is answered with its `Symbol.Refusal`, and with `adscodec.CodeInvalidAccess` (0x704) when it has none. A refusal is a documented error of a device (0x701 to 0x73F): `AddSymbol` takes no other code. For a write that touches several symbols, the innermost one that refuses gives the code, a member before its structure.

A `Handler` that returns an `adscodec.ReturnCode`, wrapped or not, sends it to the client: that is how a handler of `HandleChange`, `HandleSymbol` or `HandleMethod` chooses the code of a refusal. Any other error becomes `adscodec.CodeDeviceError`: its text stays in the server. The same holds for a `MethodHandler`. When what that returned does not fit the declaration, the client also gets `adscodec.CodeDeviceError`, and the event has the reason.

## Codecs

| Error | Returned when |
|---|---|
| `tmc.ErrStartForm`, `tmc.ErrStartPlace`, `tmc.ErrStartValue` | Why a start value of a `.tmc` file is not used: in `Unused.Err`, and not an error of the call |
| `tmcgen.ErrName`, `tmcgen.ErrPattern`, `tmcgen.ErrLimit` | Two names that are one in Go, or a name that Go does not have; a pattern that no symbol fits; more code than `Options.Size` |
| `twin.ErrScenario` | A scenario that is not valid, or does not fit the project: from `ParseScenario` or `New`, before anything runs |
| `twin.ErrTask`, `twin.ErrLimit`, `twin.ErrClosed` | A task that cannot be added or started; more than `Limits` allows; a twin after `Close` |
| `twin.ErrFault` | A fault that is not valid, or whose symbols nothing fits: from `SetFault`, `ParseScenario` or `New` |
| `twin.ErrPanic`, `twin.ErrBudget`, `twin.ErrStopped`, `twin.ErrReplaced` | Why a step did not end: a panic or `runtime.Goexit`; too long; `Stop` or `Close`; a restart or an online change of the twin during it. Nothing of it was applied |
| `adscodec.ErrMalformed` | The data does not have the layout it should have, or a `.tmc` file for `tmc.Parse` is not valid |
| `adscodec.ErrUnsupportedType` | The type cannot be converted: it is not described, extends a type that is not, or `Types.Encode` cannot write it safely. Also a `STRING` that is not ASCII when its encoding is not clear |
| `adscodec.ErrValue` | The value does not fit the type or is outside its subrange, or a member or an element is missing |
| `adscodec.ErrMapping` | The Go type cannot hold the values of the type of the symbol, or a field or a member has no counterpart. The text names each. The client returns it with `client.ErrNotSent`, before anything is read or written. Also for a write of a struct with `ads:",partial"` |
| `adscodec.ErrTypeLimit` | Types nest too deeply, a value has too many parts or bytes, or a type table would take more memory than its size allows (`ParseDataTypes`, and `NewTypes` with `TypeLimits.Memory`), or has more types and members than `TypeLimits.Entries`; `Device.Types` returns it with `client.ErrLimit` |
| `adscodec.ErrNoMethod` | The type does not list the method |
| `ams.ErrInvalidAddress` | The text is not a canonical AMS NetID or `<NetID>:<port>` address |
| `ams.ErrShortHeader` | Fewer than `ams.HeaderLen` bytes were given |

## Snapshots

| Error | Returned when |
|---|---|
| `snapshot.ErrFile` | The file is no snapshot, was damaged or changed, or contradicts itself. Also for a `Snapshot` in memory that no file could have, such as one with a value of the wrong length |
| `snapshot.ErrLimit` | The file or the snapshot is larger than the package takes. Together with `snapshot.ErrFile` when its types nest too deeply or inherit too many members |
| `snapshot.ErrNotFound` | A pattern matches no variable |
| `snapshot.ErrNotRestorable` | Some variables cannot be restored, and were not left out. `*snapshot.ProblemsError` has each with its reason. `NoHandle` is for one that the device does not open by its name |
| `snapshot.ErrOtherDevice` | The snapshot is of another AMS address, NetID or port |
| `snapshot.ErrState` | The PLC is in a state that the caller did not agree to. In the middle of a restore it comes with a result |
| `snapshot.ErrBackup` | There is no function for the values that are replaced, or it failed |
| `snapshot.ErrOverlap` | Two variables of the snapshot share bytes, and contradict each other or share only some |

`Snapshot.Restore` returns no result as long as nothing was written. With a result, it says what happened to each variable, also when there is an error.

`*adscodec.NotificationLengthError` reports a stream length that does not fit the frame. When it is 4 too small, the error of the client names the option that accepts it.

## Serial lines

Of the module [adsserial](adsserial/README.md):

| Error | Returned when |
|---|---|
| `adsserial.ErrNoAcknowledge` | The other end did not confirm a frame, and the connection ended. Whether it carried out the request is not known, unless the error is also `client.ErrNotSent` |
| `adsserial.ErrTooLong` | A frame has more than `adsserial.MaxData` bytes of data. The connection ended. `Limits.FrameData` prevents it |

## MQTT

Of the module [adsmqtt](adsmqtt/README.md):

| Error | Returned when |
|---|---|
| `adsmqtt.ErrConfig` | The configuration cannot work, with what is wrong in the text: `Dial`, `Listen` and `Serve` return it |
| `adsmqtt.ErrEventsRunning` | `Close` or `CloseContext` of the listener of `Listen` returned while the function of events of its configuration, or the logger, had not returned for the last event: after `EventsPatience`, or when the context ended. Everything else is closed, and that one call may still run. A client of `Dial`, `Shutdown` of a server and `Serve` do not return it |

## Recordings

| Error | Returned when |
|---|---|
| `capture.ErrFormat` | The file is no pcap, pcapng or Network Monitor file, is damaged, or is larger than `capture.MaxFile` |

## Boot projects

| Error | Returned when |
|---|---|
| `bootproject.ErrArchive` | The file is no archive, was damaged or changed, contradicts itself, or has a path that no boot directory can have |
| `bootproject.ErrLimit` | There are more files or bytes than the package takes |
| `bootproject.ErrNotFound` | A file to leave out is not there |
| `bootproject.ErrNotRestorable` | Some files cannot be restored, and were not left out. `*bootproject.ProblemsError` has each with its reason, such as `NoDirectory` |
| `bootproject.ErrOtherDevice` | The archive is of another NetID |
| `bootproject.ErrState` | TwinCAT is not in Config, does not tell about its starts, or changed its state or started again meanwhile |
| `bootproject.ErrBackup` | There is no function for the files that are replaced, they could not be read, or the function failed |
| `bootproject.ErrChanged` | Something else changed a file during the restore |

`Archive.Restore` returns no result as long as nothing was sent that changes the device. With a result, it says what happened to each file.
