// SPDX-License-Identifier: MIT

// Package tmcgen writes Go code from the .tmc file of a TwinCAT project: a struct for
// each structure, a type with constants for each enumeration, and a typed name for each
// symbol. So the compiler finds a name or a type that is not there.
//
//	file, err := tmc.Parse(b, tmc.Options{})
//	code, err := tmcgen.Generate(file, tmcgen.Options{Package: "plc"})
//	err = os.WriteFile("plc/plc.go", code.Source, 0o644)
//
// A program then says
//
//	speed, err := plc.MainMotorSpeed.Read(ctx, types)
//
// The code has what a value means: the lengths of texts, the bounds of arrays and ranges,
// and the names of enumerations. The client compares it with the device before it reads or
// writes a value. That says that the types fit, and not that the device runs this project.
//
// The same file and options give the same code, byte for byte. The command
// "adsctl generate go" does this for a file, for go:generate.
package tmcgen
