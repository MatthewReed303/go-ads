// SPDX-License-Identifier: MIT

// Package twin makes a simulated device from the .tmc file of a TwinCAT project, whose
// values change over time. Programs can be tested against it without a PLC.
//
//	project, err := tmc.Parse(file, tmc.Options{})
//	if err != nil {
//		return err
//	}
//	t, err := twin.New(project, twin.Options{Writable: true})
//	if err != nil {
//		return err
//	}
//	defer t.Close(ctx)
//	_, err = t.Every("motor", 10*time.Millisecond, func(s *twin.Step) error {
//		if twin.Get[bool](s, "Main.bEnabled") {
//			twin.Set(s, "Main.nCount", twin.Get[int16](s, "Main.nCount")+1)
//		}
//		return nil
//	})
//
// The device has the start values of the project. It runs no PLC code and derives no
// behaviour from the project: what the values do is said by tasks, which are Go
// functions, and by a [Scenario].
//
// # Steps
//
// A task runs in steps. What a step sets is applied at its end, all of it or nothing: no
// read, no sum of reads and no samples of one moment show a client a part of it. See
// [server.Server.SetValues] for sums that handlers take part in.
//
// # Time
//
// With [Options].Simulated, time passes only in [Twin.Advance], and the values and
// events are the same in every run. Otherwise it is the time since [New], and which of the
// values a client sees depends on when it asks.
package twin
