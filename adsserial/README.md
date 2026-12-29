# adsserial

ADS over a serial line for [go-ads](../README.md), as [Beckhoff specifies it](https://infosys.beckhoff.com/content/1033/tcadscommon/12441287435.html). No other implementation has it, and no device was asked. It was tested with itself, over a pseudo-terminal, and with the example in the specification. It is a Go module of its own, because it opens ports with [go-serial](https://github.com/otfabric/go-serial) and go-ads has no dependencies.

```bash
go get github.com/otfabric/go-ads/adsserial
```

The module requires go-ads v0.29.0 or later, and its tests run on v0.29.0.

| | |
|---|---|
| `Port` | Opens a serial port with go-serial |
| `Open` | Your own function, for anything else that carries bytes |
| `Dial`, `DialSession` | A `client.Client` or `client.Session` |
| `Listen` | A listener for the `Serve` of a `server.Server` or `server.Router` |
| `Config` | Addresses, times, and whether a frame is sent again |
| `MaxData` | The longest data of a request or an answer: 223 bytes |

```go
port := adsserial.Port(serial.Config{Address: "/dev/ttyUSB0", BaudRate: serial.Baud38400})
c, err := adsserial.Dial(ctx, port, adsserial.Config{}, client.WithLocalAddr(local))
if err != nil {
	return err
}
defer c.Close()
n, err := client.Read[int32](ctx, c.Device(ams.Addr{NetID: plcNetID, Port: 851}), "Main.counter")
```

A device lets in the one client at the other end with `server.WithPeer`:

```go
ln, err := adsserial.Listen(ctx, port, adsserial.Config{}, clientNetID)
if err != nil {
	return err
}
err = s.Serve(ln)
```

## What to know

- **The speed and the format have to be those of the other end.** The specification names none.
- **Everybody on the line can do what the client can.** There is no login and no encryption, and the line does not prove who is there.
- **A frame that is not confirmed ends the connection**, with `ErrNoAcknowledge`. Whether the other end carried out the request is not known then. Beckhoff describes that a frame is sent several times, but not that a receiver throws away one that it already has. A device that does not would carry out a write or a method call twice, so a frame is sent again only when `Config.Repeats` says so. This package throws a repeated frame away as long as it knows its number: a listener and a client keep the number for the next connection on the line, and a program that starts again does not. A frame is not sent again after a reset of the other end, which says that it knows no number any more: the connection ends with `ErrNoAcknowledge` then.
- **The first request of a connection can fail when the line lost its first frame.** A connection begins with a reset, which nothing confirms. When it is lost, the other end goes on with the numbers of the connection before, and does not carry the first request out: the error is `ErrNoAcknowledge` or `client.ErrTimeout`, and says that the outcome is unknown. The next connection works. The reset is not sent again with the request, as the request could then be carried out twice.
- `Config.Logger` and `Config.Counters` give log records and counters of the line, such as frames that were sent again or came twice; [OBSERVABILITY.md](../OBSERVABILITY.md#the-transports-in-modules-of-their-own) lists them.
- **Long answers do not fit.** Beckhoff has not published how a longer packet is divided. Symbols and types are read one by one, and whole tables only when they are small. Values of more than about 200 bytes cannot be read in one request. The client gets an error, and the connection stays.
- `client.WithLimits` replaces the limit that `Dial` sets: set `FrameData` to `MaxData` there.
- The times for a confirmation (1 s) and for a line without frames (10 s) are choices of this module. The specification says that there are such times, and not how long they are.
- The checksum is a CRC-16 whose parameters the specification does not name. They were found with the two checksums of its example: see [STANDARDS.md](../docs/STANDARDS.md#serial-lines).
