// SPDX-License-Identifier: MIT

package snapshot

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
)

// Errors of a restore. With each of them, nothing was written.
var (
	// ErrNotRestorable reports variables that cannot be restored: see [Plan.Problems].
	ErrNotRestorable = errors.New("snapshot: some variables cannot be restored")
	// ErrOtherDevice reports a snapshot of another AMS address.
	ErrOtherDevice = errors.New("snapshot: it is from another device")
	// ErrState reports a PLC in a state in which the caller did not agree to a restore.
	ErrState = errors.New("snapshot: the PLC is not in a state for a restore")
	// ErrBackup reports that there is no function for the values that are replaced, or that
	// it failed.
	ErrBackup = errors.New("snapshot: the values that would be replaced were not saved")
	// ErrOverlap reports variables that are the same bytes and have other values.
	ErrOverlap = errors.New("snapshot: variables that share bytes contradict each other")
)

// Plan is how a snapshot compares with a device.
type Plan struct {
	Device  Device
	Program Program
	State   adscodec.DeviceState // when it was asked
	// Variables has every variable of the snapshot, in its order. Old is what the snapshot has, and
	// New is what the device has now.
	Variables []Difference

	symbols   []adscodec.Symbol // of the device; for those that are the same or differ
	types     *client.Types
	byAddress bool // the device has no handles, and the caller allows addresses
}

// Problems returns the variables that stop a restore. The caller can leave each of them out.
func (p *Plan) Problems() []Difference {
	var out []Difference
	for _, d := range p.Variables {
		if d.Status != Same && d.Status != Differs && d.Status != LeftOut {
			out = append(out, d)
		}
	}
	return out
}

// Validate compares every variable of the snapshot with the device, and writes nothing.
// except has patterns of variables of the snapshot to leave out, each as a whole. One that
// matches none is an error: it may be a slip of the pen. A snapshot that was made or changed in
// memory has to be what [Read] would take; if not, the error is that of Read.
func (s *Snapshot) Validate(ctx context.Context, d *client.Device, except []string) (*Plan, error) {
	if err := most.check(s); err != nil {
		return nil, err
	}
	out, err := s.leftOut(except)
	if err != nil {
		return nil, err
	}
	types, err := d.Types(ctx)
	if err != nil {
		return nil, err
	}
	info, err := d.Info(ctx)
	if err != nil {
		return nil, err
	}
	symbols, err := d.Symbols(ctx)
	if err != nil {
		return nil, err
	}
	p := &Plan{Device: device(d, info), Program: program(types.Revision()), Variables: make([]Difference, len(s.Variables)), symbols: make([]adscodec.Symbol, len(s.Variables)), types: types}
	find := finder(types.Table(), symbols)
	both := &tables{a: s.Types, b: types.Table()}
	whole := &checked{types: types.Table()}
	now := make([]Variable, len(s.Variables))
	for i, v := range s.Variables {
		x := &p.Variables[i]
		x.Name, x.Old, now[i].Missing = v.Symbol.Name, v.Data, "not asked"
		if out[i] {
			x.Status = LeftOut
			continue
		}
		if v.Missing != "" {
			x.Status, x.Detail = NoValue, v.Missing
			continue
		}
		y, ok := find(v.Symbol.Name)
		if !ok {
			x.Status = Missing
			continue
		}
		var unknown bool
		if x.Detail, unknown = both.difference(v.Symbol, y); x.Detail != "" {
			if x.Status = TypeChanged; unknown {
				x.Status = TypeUnknown
			}
			continue
		}
		if err := whole.check(y); err != nil {
			x.Status, x.Detail = TypeUnknown, err.Error()
			continue
		}
		p.symbols[i], now[i] = y, Variable{Symbol: y}
	}
	if _, err := read(ctx, d, now); err != nil {
		return nil, err
	}
	for i := range now {
		if x := &p.Variables[i]; x.Status == "" {
			x.compare(now[i])
		}
	}
	if p.State, err = d.State(ctx); err != nil {
		return nil, err
	}
	return p, types.Check(ctx)
}

// checked remembers what [adscodec.Types.CheckBytes] said about a type: that holds for every
// variable that has it, so a type is gone through once.
type checked struct {
	types *adscodec.Types
	known map[ofType]error
}

// check is that of CheckBytes, with the same errors.
func (c *checked) check(s adscodec.Symbol) error {
	if s.Flags&(adscodec.SymbolFlagReference|adscodec.SymbolFlagInterfacePointer|adscodec.SymbolFlagMethodDeref) != 0 {
		return c.types.CheckBytes(s) // the flag of the variable is why, and its name is in the error
	}
	key := ofType{s.Type, s.DataType, s.Size}
	err, ok := c.known[key]
	if !ok {
		if c.known == nil {
			c.known = map[ofType]error{}
		}
		err = c.types.CheckBytes(s)
		c.known[key] = err
	}
	return err
}

// ofType is what CheckBytes looks at in a variable that is no address.
type ofType struct {
	name     string
	id, size uint32
}

// compare compares the value of a variable whose type is the same.
func (x *Difference) compare(now Variable) {
	switch x.New = now.Data; {
	case now.Missing != "":
		x.Status, x.Detail = Missing, now.Missing
	case bytes.Equal(x.Old, now.Data):
		x.Status = Same
	case now.Symbol.Flags&adscodec.SymbolFlagReadOnly != 0:
		x.Status = ReadOnly
	default:
		x.Status = Differs
	}
}

func device(d *client.Device, info adscodec.DeviceInfo) Device {
	return Device{Addr: d.Addr(), Name: info.Name, Version: fmt.Sprintf("%d.%d.%d", info.Major, info.Minor, info.Build)}
}

// leftOut returns which variables of the snapshot match a pattern.
func (s *Snapshot) leftOut(except []string) ([]bool, error) {
	out := make([]bool, len(s.Variables))
	for _, pattern := range except {
		found := false
		for i, v := range s.Variables {
			// One symbol at a time, and only as a whole: its parts are never looked at.
			whole := []adscodec.Symbol{{Name: v.Symbol.Name}}
			for _, err := range (*adscodec.Types)(nil).Find(whole, pattern) {
				out[i] = err == nil
				found = found || out[i]
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, pattern)
		}
	}
	return out, nil
}

// finder returns a function that finds a symbol or a part of one by its name.
func finder(types *adscodec.Types, symbols []adscodec.Symbol) func(name string) (adscodec.Symbol, bool) {
	known := make(map[string]adscodec.Symbol, len(symbols))
	for _, s := range symbols {
		known[strings.ToLower(s.Name)] = s
	}
	opened := map[string]bool{}
	return func(name string) (adscodec.Symbol, bool) {
		name = strings.ToLower(name)
		if s, ok := known[name]; ok {
			return s, true
		}
		var path []string // the wholes that have to be opened, the shortest last
		for whole := range wholes(name) {
			if _, ok := known[whole]; ok && opened[whole] {
				return adscodec.Symbol{}, false // its parts are known, and name is not one
			}
			path = append(path, whole)
			if _, ok := known[whole]; ok {
				break
			}
		}
		for i, whole := range slices.Backward(path) {
			s, ok := known[whole]
			if !ok {
				continue // a name such as that of a program, which is no symbol
			}
			// Of an array only the element on the way: a device can have very many, and
			// the snapshot names the ones that it wants.
			if typ, _ := types.Composed(adscodec.DataType{Type: s.Type}); len(typ.Dimensions) > 0 {
				next := name
				if i > 0 {
					next = path[i-1]
				}
				if part, ok := types.Child(s, next[len(whole):]); ok && known[next].Name == "" {
					known[next] = part
				}
				continue
			}
			opened[whole] = true
			for part := range types.Children(s) {
				if key := strings.ToLower(part.Name); known[key].Name == "" {
					known[key] = part
				}
			}
		}
		s, ok := known[name]
		return s, ok
	}
}

// RestoreOptions has what a caller agrees to.
type RestoreOptions struct {
	// Except has patterns of variables to leave out: see [Snapshot.Validate].
	Except []string
	// Backup gets a snapshot of the values that are about to be replaced, after all checks
	// and before the first write. There is no undo: these values are gone when it does not
	// keep them. **That is the duty of the caller**, and so is that they last: go-ads does
	// not look at what the function does. An error from it ends the restore, with nothing
	// written. It is not optional. [NoBackup] is for a caller that wants none.
	Backup func(ctx context.Context, before *Snapshot) error
	// OtherDevice allows a snapshot of another AMS address, NetID or port.
	OtherDevice bool
	// WhileRunning allows a restore while the PLC is in Run. The program can then change a
	// value right after the write, or work with half of them.
	WhileRunning bool
	// UndetectedOnlineChange allows a device that does not tell about online changes. After one
	// that nothing reports, a value can end up in another variable.
	UndetectedOnlineChange bool
	// ByAddress allows writes to the index groups and offsets of the variables with a device
	// that has no handles. It does not choose them: each variable is opened by its name and
	// written by its handle, which a device refuses when the variable is gone. Only when the
	// device answers for every variable that it does not have that service (0x701 or 0x702),
	// the addresses are used. After any other error, such as a refused access or no answer,
	// nothing is written. An address does not say whose it is: after an online change between
	// the last check and the write, it can be that of another variable. The Detail of such a
	// variable in [Result].Plan says that it was reached by its address.
	ByAddress bool
}

// NoBackup is a [RestoreOptions].Backup that keeps nothing: what is replaced is lost.
func NoBackup(context.Context, *Snapshot) error { return nil }

// Outcome says what happened to one variable.
type Outcome string

// The outcomes of a write.
const (
	Written        Outcome = "written"  // the device acknowledged it
	Refused        Outcome = "refused"  // by the device
	NotSent        Outcome = "not sent" // because something before it went wrong
	OutcomeUnknown Outcome = "unknown"  // it was sent, and there is no valid answer
)

// Verification says what the device had when a variable was read again.
type Verification string

// The verifications. DiffersNow does not say that the write failed: the program may have
// changed the value since.
const (
	Verified    Verification = "verified"
	DiffersNow  Verification = "differs now"
	NotVerified Verification = "not verified"
)

// Write is what happened to one variable that had to be written.
type Write struct {
	Name         string
	Outcome      Outcome
	Verification Verification
	Err          error // why it was not written, or not verified
}

// Result is what a restore did.
type Result struct {
	Plan   *Plan
	Writes []Write // in the order in which they were sent
	// Covered has the variables whose bytes are in a larger one of Writes.
	Covered []string
}

// Complete reports whether every variable that had to be written is written and verified.
// Nothing else is a success.
func (r *Result) Complete() bool {
	return !slices.ContainsFunc(r.Writes, func(w Write) bool { return w.Outcome != Written || w.Verification != Verified })
}

// Restore writes the variables of the snapshot whose values differ. It validates the
// snapshot first, all of it, and writes nothing when one variable cannot be restored and is not left
// out, or when the caller did not agree to something that [RestoreOptions] names.
//
// It is not atomic. The variables are written by their handles with one request after the
// other: sum commands, or one for each variable with [client.WithSingleRequests]; see
// [RestoreOptions].ByAddress for a device without handles. Before each
// the state of the PLC and the revision of the program are read. When one of them
// changed, nothing more is sent. The device can still change between that and the write.
// Nothing is sent twice: after a write without a valid answer, the restore ends.
//
// After each request, what it wrote is read again. Without a result, nothing was written. With an
// error and a result, the result says what happened to each variable; the error is nil
// when all commands were answered, so ask [Result.Complete] too.
//
// That a value lasts is up to TwinCAT, which writes persistent data to disk when it stops, or
// when the program asks for it.
func (s *Snapshot) Restore(ctx context.Context, d *client.Device, o RestoreOptions) (*Result, error) {
	if o.Backup == nil {
		return nil, fmt.Errorf("%w: there is no function for them", ErrBackup)
	}
	if s.Device.Addr != d.Addr() && !o.OtherDevice {
		return nil, fmt.Errorf("%w: %s, and this is %s", ErrOtherDevice, s.Device.Addr, d.Addr())
	}
	p, err := s.Validate(ctx, d, o.Except)
	if err != nil {
		return nil, err
	}
	if list := p.Problems(); len(list) > 0 {
		return nil, &ProblemsError{list}
	}
	if err := o.agrees(p.State); err != nil {
		return nil, err
	}
	if p.Program.OnlineChanges == nil && !o.UndetectedOnlineChange {
		return nil, client.ErrNoOnlineChangeDetection
	}
	r := &Result{Plan: p}
	order, err := s.order(p, r)
	if err != nil || len(order) == 0 {
		return r.unlessFailed(err)
	}
	if err := p.before(ctx, d, order, o.ByAddress); err != nil {
		return nil, err
	}
	if list := p.Problems(); len(list) > 0 {
		return nil, &ProblemsError{list}
	}
	before, err := p.replaced(order)
	if err == nil {
		err = o.Backup(ctx, before)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBackup, err)
	}
	return r, s.write(ctx, d, p, o, order, r)
}

func (r *Result) unlessFailed(err error) (*Result, error) {
	if err != nil {
		return nil, err
	}
	return r, nil
}

// ProblemsError has the variables that stop a restore. It matches [ErrNotRestorable].
type ProblemsError struct{ Problems []Difference }

func (e *ProblemsError) Error() string {
	first := e.Problems[0]
	return fmt.Sprintf("%v: %d of them, such as %s: %s %s", ErrNotRestorable, len(e.Problems), first.Name, first.Status, first.Detail)
}

func (e *ProblemsError) Unwrap() error { return ErrNotRestorable }

// agrees reports whether the caller agreed to a restore in this state.
func (o RestoreOptions) agrees(state adscodec.DeviceState) error {
	switch state.ADS {
	case adscodec.StateStop:
		return nil
	case adscodec.StateRun:
		if o.WhileRunning {
			return nil
		}
	}
	return fmt.Errorf("%w: it is in %v", ErrState, state.ADS)
}

// replaced returns the values that the restore replaces, as a snapshot of the device.
func (p *Plan) replaced(order []int) (*Snapshot, error) {
	out := &Snapshot{Device: p.Device, Program: p.Program, Taken: Taken{By: "before a restore", Begin: time.Now().UTC()}}
	out.Taken.End = out.Taken.Begin
	for _, i := range order {
		out.Variables = append(out.Variables, Variable{Symbol: p.symbols[i], Data: p.Variables[i].New})
	}
	var err error
	out.Types, err = used(p.types.Table(), out.Variables)
	return out, err
}

// order returns the variables to write. Where several are the same bytes, it is only the
// largest one, and all have to agree.
func (s *Snapshot) order(p *Plan, r *Result) ([]int, error) {
	var all []int
	for i, x := range p.Variables {
		if x.Status == Same || x.Status == Differs {
			all = append(all, i)
		}
	}
	// By address, and the largest first of those that begin at the same one.
	place := func(i int) (group uint32, from, to uint64) { return bitsOf(p.symbols[i]) }
	slices.SortStableFunc(all, func(a, b int) int {
		g, from, to := place(a)
		h, at, end := place(b)
		return cmp.Or(cmp.Compare(g, h), cmp.Compare(from, at), cmp.Compare(end, to))
	})
	var out []int
	last := -1
	for _, i := range all {
		if last >= 0 {
			g, from, to := place(last)
			h, at, end := place(i)
			if g == h && at < to {
				if end > to || !agree(p.Variables[last].Old, at-from, p.Variables[i].Old, end-at) {
					return nil, fmt.Errorf("%w: %s and %s", ErrOverlap, p.Variables[last].Name, p.Variables[i].Name)
				}
				if p.Variables[i].Status == Differs {
					r.Covered = append(r.Covered, p.Variables[i].Name)
					if len(out) == 0 || out[len(out)-1] != last {
						out = append(out, last) // it was the same when it was read, and changes
					}
				}
				continue
			}
		}
		last = i
		if p.Variables[i].Status == Differs {
			out = append(out, i)
		}
	}
	return out, nil
}

// bitsOf returns the bits of the process image that a symbol has. An address of a bit is in
// the group of its byte.
func bitsOf(s adscodec.Symbol) (group uint32, from, to uint64) {
	at := uint64(s.Offset)
	switch s.Group {
	case adscodec.GroupMemoryBit, adscodec.GroupInput + 1, adscodec.GroupOutput + 1:
		return s.Group - 1, at, at + uint64(s.Size)
	}
	if n := s.Group - adscodec.GroupDataBit0; n < 8 {
		return adscodec.GroupData, 8*at + uint64(n), 8*at + uint64(n) + uint64(s.Size)
	}
	return s.Group, 8 * at, 8 * (at + uint64(s.Size))
}

// agree reports whether a part has the same bits as the whole has from a place on.
func agree(whole []byte, from uint64, part []byte, n uint64) bool {
	if from%8 == 0 && n%8 == 0 {
		return bytes.Equal(whole[from/8:][:n/8], part)
	}
	// It is one bit, and a value of one has it in the lowest place.
	return whole[from/8]>>(from%8)&1 == part[0]&1
}

// write sends the values, and reads them again.
func (s *Snapshot) write(ctx context.Context, d *client.Device, p *Plan, o RestoreOptions, order []int, r *Result) error {
	sizes := make([]adscodec.WriteRequest, len(order))
	r.Writes = make([]Write, len(order))
	for i, v := range order {
		sizes[i].Data = p.Variables[v].Old
		r.Writes[i] = Write{Name: p.Variables[v].Name, Outcome: NotSent, Verification: NotVerified}
	}
	parts, err := d.SumWriteParts(sizes)
	writes := r.Writes
	for _, n := range parts {
		if err = p.send(ctx, d, o, order[:n], writes[:n]); err != nil {
			break
		}
		order, writes = order[n:], writes[n:]
	}
	for i := range r.Writes {
		if w := &r.Writes[i]; w.Outcome == NotSent {
			w.Err = err
		}
	}
	return err
}

// send writes the variables of list with one request, and reads them again.
func (p *Plan) send(ctx context.Context, d *client.Device, o RestoreOptions, list []int, writes []Write) error {
	a, err := p.open(ctx, d, list)
	if err != nil {
		return err
	}
	defer a.close(ctx)
	state, err := d.State(ctx)
	if err != nil {
		return err
	}
	if err := o.agrees(state); err != nil {
		return err
	}
	// The check cannot be one step with the write: no device has a command for that.
	if err := p.types.Check(ctx); err != nil {
		return err
	}
	results, err := a.write(ctx)
	for i := range writes {
		if err != nil {
			writes[i].settle(err)
		} else {
			writes[i].settle(results[i].Err())
		}
	}
	if slices.ContainsFunc(results, func(x adscodec.SumResult) bool { return x.Code == adscodec.CodeSymbolVersionInvalid }) {
		err = fmt.Errorf("%w: %w", client.ErrStaleTypes, adscodec.CodeSymbolVersionInvalid)
	}
	return errors.Join(err, a.verify(ctx, writes))
}

// access is how a restore reaches some variables: by handles, or by their addresses when the
// device has none and the caller agreed to that.
type access struct {
	d     *client.Device
	types *client.Types
	at    []adscodec.Symbol
	data  [][]byte                // the values to write
	open  []*client.Variable[any] // nil by address
}

// open opens the variables of list. With an error, none is open. An [*client.ItemsError] says
// which could not be opened.
func (p *Plan) open(ctx context.Context, d *client.Device, list []int) (*access, error) {
	a := &access{d: d, types: p.types}
	names := make([]string, len(list))
	for i, v := range list {
		a.at, a.data = append(a.at, p.symbols[v]), append(a.data, p.Variables[v].Old)
		names[i] = p.symbols[v].Name
	}
	if p.byAddress {
		return a, nil
	}
	var err error
	a.open, err = client.OpenMany[any](ctx, p.types, names)
	if _, some := errors.AsType[*client.ItemsError](err); !some && lacksHandles(err) {
		// The device does not have that sum command, and maybe handles all the same.
		a.open, err = openEach(ctx, p.types, names)
	}
	if err != nil {
		a.close(ctx)
		return nil, err
	}
	errs := make([]error, len(list))
	for i, v := range a.open {
		if x, y := a.at[i], v.Symbol(); x.Size != y.Size || !strings.EqualFold(x.Type, y.Type) {
			errs[i] = fmt.Errorf("opened by its name it is %s with %d bytes, and it should be %s with %d", y.Type, y.Size, x.Type, x.Size)
			err = &client.ItemsError{Errors: errs}
		}
	}
	if err != nil {
		a.close(ctx)
		return nil, err
	}
	return a, nil
}

// openEach is [client.OpenMany] with requests for one variable each.
func openEach(ctx context.Context, types *client.Types, names []string) ([]*client.Variable[any], error) {
	out, errs, failed := make([]*client.Variable[any], len(names)), make([]error, len(names)), false
	for i, name := range names {
		out[i], errs[i] = client.Open[any](ctx, types, name)
		if errs[i] == nil {
			continue
		}
		if failed = true; !lacksHandles(errs[i]) {
			break // it is not a device without handles, so do not ask for the others
		}
	}
	if failed {
		return out, &client.ItemsError{Errors: errs}
	}
	return out, nil
}

// lacksHandles reports whether err is the answer of a device that does not have the service
// that gives handles. A refused access is not: the device can have it and refuse it to us.
func lacksHandles(err error) bool {
	code, ok := errors.AsType[adscodec.ReturnCode](err)
	return ok && errors.Is(err, client.ErrNoHandle) && (code == adscodec.CodeServiceNotSupported || code == adscodec.CodeInvalidIndexGroup)
}

// close releases the handles. What it returns changes nothing about the restore: a device
// that does not answer it releases them when the connection ends.
func (a *access) close(ctx context.Context) {
	_ = client.CloseMany(context.WithoutCancel(ctx), a.open)
}

// read reads the variables with one request.
func (a *access) read(ctx context.Context) ([]Variable, error) {
	var results []adscodec.SumResult
	var err error
	if a.open == nil {
		items := make([]adscodec.ReadRequest, len(a.at))
		for i, y := range a.at {
			items[i] = adscodec.ReadRequest{Group: y.Group, Offset: y.Offset, Length: y.Size}
		}
		results, err = a.d.SumRead(ctx, items)
	} else {
		handles := make([]*client.Handle, len(a.open))
		for i, v := range a.open {
			handles[i] = v.Raw()
		}
		results, err = a.d.SumReadHandles(ctx, handles)
	}
	if err != nil {
		return nil, err
	}
	out := make([]Variable, len(results))
	for i, r := range results {
		out[i] = answer(a.at[i], r)
	}
	return out, a.types.Check(ctx) // with another program, they can be something else
}

// write writes the values with one request.
func (a *access) write(ctx context.Context) ([]adscodec.SumResult, error) {
	if a.open == nil {
		items := make([]adscodec.WriteRequest, len(a.at))
		for i, y := range a.at {
			items[i] = adscodec.WriteRequest{Group: y.Group, Offset: y.Offset, Data: a.data[i]}
		}
		return a.d.SumWrite(ctx, items)
	}
	items := make([]client.HandleWrite, len(a.open))
	for i, v := range a.open {
		items[i] = client.HandleWrite{Handle: v.Raw(), Data: a.data[i]}
	}
	return a.d.SumWriteHandles(ctx, items)
}

// before looks at the variables that will be written in the way in which they will be: each
// has to open, and what it has then is what the caller gets to keep. What fails here stops
// the restore before its first write. With addresses, it takes these when the device has
// handles for none of the variables.
func (p *Plan) before(ctx context.Context, d *client.Device, order []int, addresses bool) error {
	sizes := make([]adscodec.ReadRequest, len(order))
	for i, v := range order {
		sizes[i].Length = p.symbols[v].Size
	}
	parts, err := d.SumReadParts(sizes)
	if err != nil {
		return err
	}
	look := func() (none bool, err error) {
		none = true
		rest := order
		for _, n := range parts {
			lacks, err := p.look(ctx, d, rest[:n])
			if err != nil {
				return false, err
			}
			none, rest = none && lacks, rest[n:]
		}
		return none, nil
	}
	none, err := look()
	if err != nil || !none || !addresses {
		return err
	}
	p.byAddress = true
	_, err = look()
	return err
}

// look returns true when the device has no handle for any variable of list, because it does
// not have that service.
func (p *Plan) look(ctx context.Context, d *client.Device, list []int) (bool, error) {
	a, err := p.open(ctx, d, list)
	if some, ok := errors.AsType[*client.ItemsError](err); ok {
		none := true
		for i, err := range some.Errors {
			none = none && lacksHandles(err)
			if x := &p.Variables[list[i]]; err != nil {
				x.Status, x.Detail = NoHandle, err.Error()
			}
		}
		return none, nil
	}
	if err != nil {
		return false, err
	}
	defer a.close(ctx)
	now, err := a.read(ctx)
	for i, y := range now {
		x := &p.Variables[list[i]]
		if x.Detail = ""; p.byAddress {
			x.Detail = "by its address: the device has no handles"
		}
		x.compare(y)
	}
	return false, err
}

// settle sets the outcome that an error stands for.
func (w *Write) settle(err error) {
	w.Err = err
	var code adscodec.ReturnCode
	switch {
	case err == nil:
		w.Outcome = Written
	case errors.Is(err, client.ErrNotSent):
		w.Outcome = NotSent
	case errors.As(err, &code) && !errors.Is(err, client.ErrOutcomeUnknown):
		w.Outcome = Refused
	default:
		w.Outcome = OutcomeUnknown
	}
}

// verify reads again what was written, and what may have been.
func (a *access) verify(ctx context.Context, writes []Write) error {
	sent := func(w Write) bool { return w.Outcome == Written || w.Outcome == OutcomeUnknown }
	if !slices.ContainsFunc(writes, sent) {
		return nil
	}
	now, err := a.read(ctx)
	if err != nil {
		err = fmt.Errorf("read again: %w", err)
	}
	for i := range writes {
		w := &writes[i]
		switch {
		case !sent(*w):
		case err != nil:
			w.Err = errors.Join(w.Err, err)
		case now[i].Missing != "":
			w.Err = errors.Join(w.Err, fmt.Errorf("read again: %s", now[i].Missing))
		case bytes.Equal(now[i].Data, a.data[i]):
			w.Verification = Verified
		default:
			w.Verification = DiffersNow
		}
	}
	return err
}
