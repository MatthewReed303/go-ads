# ADR 0018: Axes of the NC, to look at and to stop, not to move

- Status: Accepted on 2026-12-28 by the maintainer, with the three kinds of functions below kept apart
- Date: 2026-12-28

## Context

The NC of TwinCAT moves axes. It is an ADS device of its own, at AMS port 500, and [Beckhoff documents its index groups](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/713061899.html) with offsets and types: the parameters, the state, the functions and the cyclic data of channels, groups, axes, encoders, controllers and drives, and of tables. Among the eight reference implementations none has more than the raw requests for it.

What people ask an NC from another computer is where the axes are, whether they are ready, and what is wrong with them. That needs many offsets, which a program has to copy from the documentation today.

## What the documentation says, and what not

| Part | Page | Known |
|---|---|---|
| Count and IDs of the axes, 0x1100 | [Ring 0 state](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/713067403.html) | Yes |
| Cycle times, 0x1000 | [Ring 0 parameters](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/713064843.html) | Yes |
| ID, name, type, cycle time and unit of an axis, 0x4000 + ID | [Axis parameters](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/713092619.html) | Yes |
| The structure with the state of an axis, 0x4100 + ID, offset 0 | [Axis state](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/713094155.html) | It has 256 bytes. The members of the first 176 are listed, and an ellipsis follows |
| Flags and modes of an axis, 0x4300 + ID | [Cyclic data](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/713098251.html) | Each flag at an offset of its own. Which bit of the state double word it is, the page does not say |
| Functions, 0x4200 + ID | [Axis functions](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/713096715.html) | Yes |
| Names for the numbers of the state of an axis | [Appendix](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/713138187.html) | For the movement and the type of an axis. Not for its mode, homing and coupling |

## Decision

**Three things are kept apart.** Looking at an axis is diagnostics, and changes nothing. A reset and a stop are ordinary control: somebody asks for each one, and it can fail or come late. The safety of a machine is neither, and nothing here is part of it.

1. `client.NC` and `client.Axis` read: the axes, their description, their state, and their flags. `Axis.WatchState` subscribes to the state.
2. **The flags are read one by one, at their offsets**, with one sum command, and not taken from the state double word: the documentation read for this has no numbers of the bits. `AxisState` has both double words as numbers. The flags of one answer need not be of the same cycle.
3. **Two functions are there: `Axis.Reset` and `Axis.Stop`.** Both are state-changing operations as in ADR 0013: sent once, never repeated, and without an answer the outcome is unknown. A reset can end a fault that kept a machine still. **A stop from another computer is no emergency stop and no safety function**, and no text, name or output may present it as one: it comes late or not at all.
4. **No function here moves an axis or changes a parameter**, and there will be none under this decision. A movement goes on when the connection has gone, and it needs interlocks that only the PLC program has: its place is a function block there, which a client can ask for with a variable or a method. Whoever wants to send the documented request has `Device.Write`.
5. The ID of an axis is from 1 to 255: more would be another index group. Everything else is refused before it is sent.
6. An answer shorter than what the documentation lists is an error. What follows after the known members is ignored.
7. `Server.ServeNC` is the other side, for tests and simulators. The application sets the state of each axis with `Server.SetAxis`, and the server holds it, so that clients can subscribe to it. It gives the structure, the flags, and the values that the documentation also has at offsets of their own. It moves nothing. Such a server has no `%M` for clients: the parameters of the axes 32, 33 and 37 have the index groups of the memory of a PLC.
8. The evidence is our own tests, until an independent implementation or a recording confirms it.

## Not chosen

- **All documented offsets as an API.** There are several hundred. `Device.Read` takes any of them.
- **The bits of the state double word from other sources.** The offsets give the same facts, documented.
- **Channels, groups, encoders, controllers, drives and tables.** The structure of an axis has what an operator needs of its encoder, controller and drive.
