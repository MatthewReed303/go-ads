// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"time"

	"github.com/otfabric/go-ads/adscodec"
)

// confirmed refuses an operation that the caller did not confirm.
func confirmed(op string, yes bool) error {
	if yes {
		return nil
	}
	return fmt.Errorf("%s: %w: %w", op, ErrNotSent, ErrNotConfirmed)
}

// changing is the error of an operation that changes a state.
func changing(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", op, noAnswer(err))
}

// ProductVersion reads the version of TwinCAT. This is experimental: one other
// implementation, tcads-rs, is all that is known about the request.
func (s *SystemService) ProductVersion(ctx context.Context) (adscodec.ProductVersion, error) {
	return readAs(ctx, s.d, "product version", adscodec.GroupProductVersion, 0, adscodec.ProductVersionLen, adscodec.ParseProductVersion)
}

// Platform reads the platform of the device, such as the name of its processor
// architecture. ads-rs is the source of this request and of the one of [SystemService.Project].
func (s *SystemService) Platform(ctx context.Context) (string, error) {
	return s.text(ctx, "platform", adscodec.GroupTargetDescription, adscodec.OffsetTargetPlatform)
}

// Project reads the name of the TwinCAT project that is active.
func (s *SystemService) Project(ctx context.Context) (string, error) {
	return s.text(ctx, "project", adscodec.GroupTargetDescription, adscodec.OffsetTargetProject)
}

// HostName reads the name of the computer. Beckhoff names the request and not its
// answer, which was seen in recordings.
func (s *SystemService) HostName(ctx context.Context) (string, error) {
	return s.text(ctx, "host name", adscodec.GroupHostName, 0)
}

// Time reads the clock of the device, in UTC. The answer was on its way, so it is a little
// late. This is experimental: tcads-rs is the only source of the request, and of those of
// [SystemService.LocalTime] and [SystemService.SetTime]. No other program was tested with it.
func (s *SystemService) Time(ctx context.Context) (time.Time, error) {
	return readAs(ctx, s.d, "time", adscodec.GroupTime, adscodec.OffsetTimeUTC, adscodec.FileTimeLen, adscodec.ParseFileTime)
}

// LocalTime reads what the clock of the device shows, in the time zone of the device. That is
// not known here: the result says UTC, as with the dates of a PLC. This is experimental; see
// [SystemService.Time].
func (s *SystemService) LocalTime(ctx context.Context) (time.Time, error) {
	return readAs(ctx, s.d, "local time", adscodec.GroupTime, adscodec.OffsetTimeLocal, adscodec.FileTimeLen, adscodec.ParseFileTime)
}

// SetTime says how [SystemService.SetTime] sets the clock.
type SetTime struct {
	Time time.Time // the moment, whatever its time zone is
	// Local sends what Time shows in its own time zone, as the local time of the device.
	Local   bool
	Confirm bool // has to be true: programs, logs and certificates go by the clock
}

// SetTime sets the clock of the device. A program that measures with it sees a jump. This is
// experimental: tcads-rs is the only source of the request.
func (s *SystemService) SetTime(ctx context.Context, to SetTime) error {
	const op = "set the time"
	if err := confirmed(op, to.Confirm); err != nil {
		return err
	}
	offset, t := adscodec.OffsetTimeUTC, to.Time
	if to.Local {
		offset, t = adscodec.OffsetTimeLocal, time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
	}
	b, err := adscodec.AppendFileTime(nil, t)
	if err != nil {
		return fmt.Errorf("%s: %w: %w", op, ErrNotSent, err)
	}
	return changing(op, s.d.Write(ctx, adscodec.GroupTime, offset, b))
}

// maxText is the most that is read of a text. One that fills it may have been cut.
const maxText = 1 << 10

func (s *SystemService) text(ctx context.Context, op string, group, offset uint32) (string, error) {
	return readAs(ctx, s.d, op, group, offset, maxText, func(b []byte) (string, error) {
		b, _, ended := bytes.Cut(b, []byte{0})
		if !ended && len(b) == maxText {
			return "", fmt.Errorf("%w: a text without an end in %d bytes", adscodec.ErrMalformed, maxText)
		}
		return string(b), nil
	})
}

// StartProgram says which program [SystemService.StartProgram] starts. Texts are
// ASCII, as no source tells the encoding.
type StartProgram struct {
	Path      string
	Directory string // where it runs; the device decides when it is empty
	Arguments string
	Hidden    bool // without a window
	Confirm   bool // has to be true: the program can do anything on the device
}

// StartProgram starts a program on the device. The device tells whether it started
// it, and not what became of it. This is experimental: the request comes from the source
// of AdsLib.
func (s *SystemService) StartProgram(ctx context.Context, p StartProgram) error {
	const op = "start a program"
	if err := confirmed(op, p.Confirm); err != nil {
		return err
	}
	b, err := adscodec.ProgramStart{Path: p.Path, Directory: p.Directory, Arguments: p.Arguments}.Append(nil)
	if err != nil {
		return fmt.Errorf("%s: %w: %w", op, ErrNotSent, err)
	}
	offset := uint32(0)
	if p.Hidden {
		offset = adscodec.OffsetStartHidden
	}
	return changing(op, s.d.Write(ctx, adscodec.GroupStartProgram, offset, b))
}

// ShutDown says how [SystemService.ShutDown] ends the operating system.
type ShutDown struct {
	Restart bool          // start again afterwards
	After   time.Duration // whole seconds that the device waits before
	Confirm bool          // has to be true: every program on the device ends, also the PLC
}

// ShutDown asks the device to shut down or restart its computer. Without an error the
// device took the request, and no more is known. With [ErrOutcomeUnknown] it may do
// it all the same: it can go down before it answers. To start only TwinCAT again, use
// [Session.Restart]. This is experimental: one other implementation, tcads-rs, is all
// that is known about the request.
func (s *SystemService) ShutDown(ctx context.Context, how ShutDown) error {
	const op = "shut down the computer"
	if err := confirmed(op, how.Confirm); err != nil {
		return err
	}
	seconds := how.After / time.Second
	if how.After < 0 || how.After%time.Second != 0 || seconds > math.MaxUint32 {
		return fmt.Errorf("%s: %w: %w: a wait of %v is not in whole seconds", op, ErrNotSent, adscodec.ErrValue, how.After)
	}
	mode := adscodec.DeviceStateShutDown
	if how.Restart {
		mode = adscodec.DeviceStateRestart
	}
	return changing(op, s.d.WriteControl(ctx, adscodec.StateShutdown, mode, binary.LittleEndian.AppendUint32(nil, uint32(seconds))))
}

// SharedCores says how [SystemService.SetSharedCores] divides the processor cores.
type SharedCores struct {
	Count   uint32 // cores that the operating system uses too; the others are for TwinCAT only
	Reset   bool   // give all of them back to the operating system, in place of Count
	Confirm bool   // has to be true: with too few cores the operating system may not work
}

// SetSharedCores sets the number of processor cores for the operating system, from the
// next start of the computer on. [Realtime.Settings] reads it. This is experimental: the
// request comes from the source of AdsLib.
func (s *SystemService) SetSharedCores(ctx context.Context, c SharedCores) error {
	const op = "set the shared cores"
	if err := confirmed(op, c.Confirm); err != nil {
		return err
	}
	n := c.Count
	if c.Reset {
		n = math.MaxUint32
	}
	if (n == 0 || n == math.MaxUint32) && !c.Reset || c.Reset && c.Count != 0 {
		return fmt.Errorf("%s: %w: %w: one core or more, or Reset", op, ErrNotSent, adscodec.ErrValue)
	}
	return changing(op, s.d.Write(ctx, adscodec.GroupSharedCores, 0, binary.LittleEndian.AppendUint32(nil, n)))
}
