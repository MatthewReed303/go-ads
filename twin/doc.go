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
//
// # What goes wrong
//
// A [Fault] happens to requests of clients: they are refused, late or not answered, or
// their connection ends. [Twin.Stop] and [Twin.Start] change the state of the PLC, and the
// tasks and the time of the twin stand still in between. [Twin.Restart] gives it the start
// values again, but for the symbols in [Options].Persistent, ends the connections and
// begins the time at zero. [Twin.OnlineChange] gives it another project; what has the same
// name and type keeps its value. A scenario can do all but the last.
//
// The symbols and types that a program added to [Twin.Server] itself are gone after a
// restart or an online change: add them again. Handlers stay.
package twin
