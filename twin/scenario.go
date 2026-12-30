// SPDX-License-Identifier: MIT

package twin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/events"
	"github.com/otfabric/go-ads/internal/exactjson"
	"github.com/otfabric/go-ads/server"
)

// Scenario is what the values of a twin do over time, and what its methods return, from a
// JSON file:
//
//	{
//	  "version": 1,
//	  "cycle": "100ms",
//	  "values": {"Main.sName": "Press 1", "Main.stLimits": {"fLow": 10, "fHigh": 80}},
//	  "persistent": ["Main.nTotal"],
//	  "signals": [
//	    {"symbol": "Main.fTemperature", "form": "sine", "min": 20, "max": 60, "period": "30s"},
//	    {"symbol": "Main.nParts", "form": "counter", "from": 0, "to": 9999, "step": 1, "every": "2s"},
//	    {"symbol": "Main.eState", "form": "steps", "points": [{"at": "0s", "value": "Idle"}, {"at": "5s", "value": "Run"}], "repeat": "60s"}
//	  ],
//	  "methods": [{"symbol": "Main.fbPress", "method": "Reset", "return": true}],
//	  "faults": [
//	    {"name": "busy", "kind": "refuse", "code": "0x708", "symbols": ["Main.fbPress"], "from": "10s", "until": "20s"},
//	    {"name": "lost", "kind": "lose answer", "operations": ["write"], "after": 5, "times": 1},
//	    {"name": "power", "kind": "restart", "from": "5m"}
//	  ]
//	}
//
// "values" are set once, over the start values of the project. "persistent" is as
// [Options].Persistent. A signal is set again in each cycle, also after a client wrote the
// symbol. Its value depends on the time since the start and on nothing else:
//
//	constant  "value"
//	steps     "points" with "at" and "value", the first at 0s; "repeat" begins again after that time
//	ramp      from "from" to "to" within "over", and stays there or, with "repeat": true, begins again
//	sine      between "min" and "max" with "period", from the middle upwards
//	toggle    FALSE and TRUE in turn, each for "every"
//	counter   "from", and "step" more after each "every", as far as "to", and again
//	noise     between "min" and "max", another one after each "every", from "seed"
//
// A number for an integer type is rounded. A structure is an object with every member, and
// an array a list with every element. A TIME is text such as "1.5s", a DATE or DT text such as
// "2026-01-31T08:00:00Z", and an enumeration its number or its name.
//
// A method returns the same for each call: "return", and "outputs" with a value for each
// output. One without an entry here and without a handler is refused, as
// [server.Server.HandleMethod] says.
//
// A fault is a [Fault]. Its kind is one of these:
//
//	refuse       "code" is the answer
//	delay        the answer comes "delay" later
//	silence      no answer, and nothing is done
//	lose answer  what the client asked for is done, and no answer
//	disconnect   the connection ends, and nothing is done
//	cut answer   it is done, and the connection ends in the middle of the answer
//	stop         [Twin.Stop] at "from", and [Twin.Start] at "until"
//	restart      [Twin.Restart] at "from"
//
// "symbols" are names and patterns, and "operations" are read, write, control, subscribe,
// file, method and route. "from" and "until" are times since the start, "after" and "times"
// numbers of requests of one client. The last two kinds have only times.
//
// The time begins at zero with a restart, and the scenario from its start: a restart at 5m
// comes every five minutes.
type Scenario struct {
	doc document
}

// ScenarioLimits bound what [ParseScenario] reads. A zero field is the default.
type ScenarioLimits struct {
	Size    int // of the file; 1 MiB
	Signals int // 10,000
	Points  int // of all signals together; 50,000
	Methods int // 1000
	Faults  int // 1000
	Names   int // in "persistent" and in "symbols" of all faults together; 1000
}

// DefaultCycle is how often a scenario sets its signals when it does not say so.
const DefaultCycle = 100 * time.Millisecond

const scenarioTask = "scenario"

type document struct {
	Version    int             `json:"version"`
	Cycle      duration        `json:"cycle"`
	Values     json.RawMessage `json:"values"`
	Persistent []string        `json:"persistent"`
	Signals    []signal        `json:"signals"`
	Methods    []results       `json:"methods"`
	Faults     []fault         `json:"faults"`
}

type signal struct {
	Symbol string          `json:"symbol"`
	Form   string          `json:"form"`
	Value  json.RawMessage `json:"value"`
	Points []point         `json:"points"`
	Repeat any             `json:"repeat"` // a time for steps, true or false for a ramp
	From   *float64        `json:"from"`
	To     *float64        `json:"to"`
	Step   *float64        `json:"step"`
	Min    *float64        `json:"min"`
	Max    *float64        `json:"max"`
	Over   duration        `json:"over"`
	Period duration        `json:"period"`
	Every  duration        `json:"every"`
	Seed   *uint64         `json:"seed"`
}

type point struct {
	At    *duration       `json:"at"`
	Value json.RawMessage `json:"value"`
}

type results struct {
	Symbol  string          `json:"symbol"`
	Method  string          `json:"method"`
	Return  json.RawMessage `json:"return"`
	Outputs json.RawMessage `json:"outputs"`
}

// duration is a time such as "1.5s" in a scenario.
type duration time.Duration

func (d *duration) UnmarshalJSON(b []byte) error {
	// A time has no character that JSON would escape.
	text, err := strconv.Unquote(string(b))
	if err != nil {
		return fmt.Errorf("a time is text such as \"1.5s\", and not %s", events.Text(string(b)))
	}
	v, err := time.ParseDuration(text)
	if err != nil || v < 0 || v > maxTime {
		return fmt.Errorf("%s is no time such as \"1.5s\"", events.Text(text))
	}
	*d = duration(v)
	return nil
}

// maxTime keeps every sum of two times in a time.Duration.
const maxTime = 100 * 365 * 24 * time.Hour

var scenarioSchema = exactjson.Of(reflect.TypeFor[document]())

// ParseScenario reads a scenario. A member that is not known, or that comes twice, is an
// error. Whether it fits a project is checked by [New].
func ParseScenario(b []byte, l ScenarioLimits) (*Scenario, error) {
	size, signals, points, methods, faults, names := cmp.Or(l.Size, 1<<20), cmp.Or(l.Signals, 10_000), cmp.Or(l.Points, 50_000), cmp.Or(l.Methods, 1000), cmp.Or(l.Faults, 1000), cmp.Or(l.Names, 1000)
	if len(b) > size {
		return nil, fmt.Errorf("%w: a scenario of more than %d bytes", ErrLimit, size)
	}
	// The elements are counted before anything is made of them.
	count := func(n *int, what string) error {
		if *n--; *n < 0 {
			return fmt.Errorf("%w: too many %s in a scenario", ErrLimit, what)
		}
		return nil
	}
	err := exactjson.Elements(b, scenarioSchema, func(keys [][]byte) error {
		switch {
		case len(keys) == 1 && string(keys[0]) == "signals":
			return count(&signals, "signals")
		case len(keys) == 1 && string(keys[0]) == "methods":
			return count(&methods, "methods")
		case len(keys) == 1 && string(keys[0]) == "faults":
			return count(&faults, "faults")
		case len(keys) == 1 && string(keys[0]) == "persistent":
			return count(&names, "names")
		case len(keys) == 2 && string(keys[0]) == "faults" && string(keys[1]) == "symbols":
			return count(&names, "names")
		case len(keys) == 2 && string(keys[0]) == "signals" && string(keys[1]) == "points":
			return count(&points, "points")
		}
		return nil
	})
	if errors.Is(err, ErrLimit) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrScenario, err)
	}
	s := &Scenario{}
	if err := json.Unmarshal(b, &s.doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrScenario, err)
	}
	if s.doc.Version != 1 {
		return nil, fmt.Errorf("%w: version %d; this one reads version 1", ErrScenario, s.doc.Version)
	}
	if s.doc.Cycle == 0 {
		s.doc.Cycle = duration(DefaultCycle)
	}
	if time.Duration(s.doc.Cycle) < MinPeriod {
		return nil, fmt.Errorf("%w: a cycle of less than %v", ErrScenario, MinPeriod)
	}
	return s, nil
}

func misfit(what, name string, err error) error {
	return fmt.Errorf("%w: %s %s: %w", ErrScenario, what, events.Text(name), err)
}

// values returns what "values" sets on a device, and why some of it does not fit.
func (s *Scenario) values(d device, l Limits) (list []server.Value, errs []error) {
	all, err := members(s.doc.Values)
	if err != nil {
		return nil, []error{misfit("the", "values", err)}
	}
	set := &Step{t: &Twin{limits: l}} // for its limits
	for _, name := range slices.Sorted(maps.Keys(all)) {
		data, err := constant(d, name, all[name])
		if err != nil {
			errs = append(errs, misfit("value of", name, err))
		} else if err := set.set(name, data); err != nil {
			return nil, append(errs, err)
		}
	}
	return set.values, errs
}

// play compares the rest of the scenario with the twin, and adds what it does. A mistake is
// found here, and not when its time comes.
func (s *Scenario) play(t *Twin) error {
	for _, m := range s.doc.Methods {
		if err := m.add(t); err != nil {
			return misfit("method", m.Symbol+"#"+m.Method, err)
		}
	}
	names := map[string]bool{}
	for _, f := range s.doc.Faults {
		err := errors.New("there are two with that name")
		if !names[f.Name] {
			names[f.Name] = true
			err = f.add(t)
		}
		if errors.Is(err, ErrLimit) {
			return err
		}
		if err != nil {
			return misfit("fault", f.Name, err)
		}
	}
	if len(s.doc.Signals) == 0 {
		return nil
	}
	forms, err := s.forms(device{t.srv})
	if err != nil {
		return err
	}
	made := t.epochNow()
	_, err = t.Every(scenarioTask, time.Duration(s.doc.Cycle), func(step *Step) error {
		if step.epoch != made { // the symbols can have another type now
			if forms, err = s.forms(device{t.srv}); err != nil {
				return err
			}
			made = step.epoch
		}
		for i, f := range forms {
			if err := step.set(s.doc.Signals[i].Symbol, f(step.time)); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

func (s *Scenario) forms(d device) ([]form, error) {
	seen := map[string]bool{}
	forms := make([]form, len(s.doc.Signals))
	for i, v := range s.doc.Signals {
		key := strings.ToLower(v.Symbol)
		if seen[key] {
			return nil, misfit("signal", v.Symbol, errors.New("there are two for it"))
		}
		seen[key] = true
		var err error
		if forms[i], err = v.form(d); err != nil {
			return nil, misfit("signal", v.Symbol, err)
		}
	}
	return forms, nil
}

// fault is a [Fault], or something that happens to the device.
type fault struct {
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	Code       string    `json:"code"`
	Delay      duration  `json:"delay"`
	Symbols    []string  `json:"symbols"`
	Operations []string  `json:"operations"`
	From       duration  `json:"from"`
	Until      *duration `json:"until"`
	After      int       `json:"after"`
	Times      int       `json:"times"`
}

var (
	faultKinds = map[string]server.FaultKind{"refuse": server.FaultRefuse, "delay": server.FaultDelay, "silence": server.FaultSilence,
		"lose answer": server.FaultLoseAnswer, "disconnect": server.FaultDisconnect, "cut answer": server.FaultCutAnswer}
	operations = map[string]server.Operation{"read": server.OperationRead, "write": server.OperationWrite, "control": server.OperationControl,
		"subscribe": server.OperationSubscribe, "file": server.OperationFile, "method": server.OperationMethod, "route": server.OperationRoute}
)

func (f fault) add(t *Twin) error {
	from, until := time.Duration(f.From), time.Duration(0)
	if f.Until != nil {
		if until = time.Duration(*f.Until); until <= from {
			return errors.New("it ends before it begins")
		}
	}
	if f.Kind == "stop" || f.Kind == "restart" {
		if f.Code != "" || f.Delay != 0 || len(f.Symbols)+len(f.Operations) > 0 || f.After != 0 || f.Times != 0 {
			return fmt.Errorf("a %s is for the whole device, and has only times", f.Kind)
		}
		if f.Name == "" {
			return errors.New("it needs a name")
		}
		if f.Kind == "restart" {
			if from < MinPeriod || until != 0 {
				return errors.New("a restart comes at \"from\", some time after the start, and has no \"until\"")
			}
			t.plan(f.Name, from, func() error { _, err := t.Restart(); return err })
			return nil
		}
		t.plan(f.Name, from, t.Stop)
		if until != 0 {
			t.plan(f.Name, until, t.Start)
		}
		return nil
	}
	kind, ok := faultKinds[f.Kind]
	if !ok {
		return fmt.Errorf("the kind %q is not known", events.Text(f.Kind))
	}
	v := Fault{Name: f.Name, Kind: kind, Delay: time.Duration(f.Delay), Symbols: f.Symbols, From: from, Until: until, After: f.After, Times: f.Times}
	if f.Code != "" {
		n, err := strconv.ParseUint(f.Code, 0, 32)
		if err != nil {
			return fmt.Errorf("the code %q is no number such as \"0x745\"", events.Text(f.Code))
		}
		v.Code = adscodec.ReturnCode(n)
	}
	for _, name := range f.Operations {
		o, ok := operations[name]
		if !ok {
			return fmt.Errorf("the operation %q is not known", events.Text(name))
		}
		v.Operations = append(v.Operations, o)
	}
	return t.SetFault(v)
}

// add answers a method with the same result each time.
func (m results) add(t *Twin) error {
	symbol, ok := t.srv.Lookup(m.Symbol)
	if !ok {
		return adscodec.CodeSymbolNotFound
	}
	types := t.srv.Types()
	method, err := types.Method(symbol.Type, m.Method)
	if err != nil {
		return err
	}
	codec, err := types.MethodCodec(method)
	if err != nil {
		return err
	}
	if codec.Counted() {
		return errors.New("the length of its values depends on the call: it needs a handler in Go")
	}
	var result server.Result
	if result.Outputs, err = members(m.Outputs); err != nil {
		return err
	}
	if m.Return != nil {
		if result.Return, err = parsed(m.Return); err != nil {
			return err
		}
	}
	if _, err := codec.EncodeResult(nil, result.Return, result.Outputs); err != nil {
		return err
	}
	return t.srv.HandleMethod(m.Symbol, m.Method, func(context.Context, server.Call) (server.Result, error) { return result, nil })
}

// maxDepth is more than the levels of any type that package adscodec converts.
const maxDepth = 100

// parsed returns a value of the scenario as package adscodec takes it: whole numbers as
// integers. A name that comes twice is an error, because one of its values would be lost.
func parsed(b json.RawMessage) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber() // a LWORD is not rounded
	return next(d, 0)
}

func next(d *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("a value of more than %d levels", maxDepth)
	}
	token, _ := d.Token() // the document was read before: it is valid
	switch v := token.(type) {
	case json.Number:
		return number(v)
	case json.Delim:
		if v == '[' {
			list := []any{}
			for d.More() {
				v, err := next(d, depth+1)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			_, _ = d.Token()
			return list, nil
		}
		members := map[string]any{}
		for d.More() {
			key, _ := d.Token()
			name, _ := key.(string)
			if _, twice := members[name]; twice {
				return nil, fmt.Errorf("%q comes twice", events.Text(name))
			}
			v, err := next(d, depth+1)
			if err != nil {
				return nil, err
			}
			members[name] = v
		}
		_, _ = d.Token()
		return members, nil
	}
	return token, nil // a text, true, false or nil
}

func number(n json.Number) (any, error) {
	if i, err := n.Int64(); err == nil {
		return i, nil
	}
	if u, err := strconv.ParseUint(n.String(), 10, 64); err == nil {
		return u, nil
	}
	f, err := n.Float64()
	if err != nil {
		return nil, fmt.Errorf("%s is too large", events.Text(n.String()))
	}
	return f, nil
}

// members returns the members of an object; none for nothing.
func members(b json.RawMessage) (map[string]any, error) {
	if b == nil {
		return map[string]any{}, nil
	}
	v, err := parsed(b)
	if m, ok := v.(map[string]any); ok || err != nil {
		return m, err
	}
	return nil, errors.New("it is not an object with names and values")
}

// timed makes times of the texts in v where like, a value of the type, has times.
func timed(v, like any) (any, error) {
	switch like := like.(type) {
	case time.Duration:
		if text, ok := v.(string); ok {
			d, err := time.ParseDuration(text)
			if err != nil {
				err = fmt.Errorf("%s is no time such as \"1.5s\"", events.Text(text))
			}
			return d, err
		}
	case time.Time:
		if text, ok := v.(string); ok {
			d, err := time.Parse(time.RFC3339Nano, text)
			if err != nil {
				err = fmt.Errorf("%s is no time such as \"2026-01-31T08:00:00Z\"", events.Text(text))
			}
			return d, err
		}
	case []any:
		if list, ok := v.([]any); ok && len(list) == len(like) {
			for i := range list {
				var err error
				if list[i], err = timed(list[i], like[i]); err != nil {
					return nil, err
				}
			}
		}
	case map[string]any:
		if fields, ok := v.(map[string]any); ok {
			for name, member := range like {
				if value, there := fields[name]; there {
					var err error
					if fields[name], err = timed(value, member); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	return v, nil // whatever does not fit is for Encode
}

// written returns the bytes of a value that is written in the scenario for a symbol.
func written(d device, name string, b json.RawMessage) ([]byte, error) {
	if b == nil {
		return nil, errors.New("it has no value")
	}
	v, err := parsed(b)
	if err != nil {
		return nil, err
	}
	return constant(d, name, v)
}

// constant returns the bytes of a value of the scenario for a symbol.
func constant(d device, name string, value any) ([]byte, error) {
	if value == nil {
		return nil, errors.New("it has no value")
	}
	types, symbol, err := d.find(name)
	if err != nil {
		return nil, err
	}
	// A value that cannot be read says why when it is encoded.
	if like, err := types.DecodeSymbol(symbol, make([]byte, symbol.Size)); err == nil {
		if value, err = timed(value, like); err != nil {
			return nil, err
		}
	}
	return types.EncodeSymbol(symbol, value)
}

// form gives the bytes of a signal at a time.
type form func(time.Duration) []byte

// fields are the members that each form has, and needs unless they end with "?".
var fields = map[string]string{
	"constant": "value", "steps": "points repeat?", "ramp": "from to over repeat?", "sine": "min max period",
	"toggle": "every", "counter": "from to step every", "noise": "min max every seed",
}

// form checks the signal, and every value that it can have.
func (g signal) form(d device) (form, error) {
	want, ok := fields[g.Form]
	if !ok {
		return nil, fmt.Errorf("the form %q is not known", events.Text(g.Form))
	}
	there := map[string]bool{"value": g.Value != nil, "points": g.Points != nil, "repeat": g.Repeat != nil, "from": g.From != nil, "to": g.To != nil, "step": g.Step != nil,
		"min": g.Min != nil, "max": g.Max != nil, "over": g.Over != 0, "period": g.Period != 0, "every": g.Every != 0, "seed": g.Seed != nil}
	for _, name := range strings.Fields(want) {
		short, optional := strings.CutSuffix(name, "?")
		if !there[short] && !optional {
			return nil, fmt.Errorf("a %s needs %q", g.Form, short)
		}
		delete(there, short)
	}
	for _, name := range slices.Sorted(maps.Keys(there)) {
		if there[name] {
			return nil, fmt.Errorf("a %s has no %q", g.Form, name)
		}
	}
	switch g.Form {
	case "constant":
		data, err := written(d, g.Symbol, g.Value)
		return func(time.Duration) []byte { return data }, err
	case "steps":
		return g.steps(d)
	case "toggle":
		off, err := constant(d, g.Symbol, false)
		if err != nil {
			return nil, err
		}
		on, err := constant(d, g.Symbol, true)
		return func(at time.Duration) []byte {
			if at/time.Duration(g.Every)%2 == 0 {
				return off
			}
			return on
		}, err
	}
	return g.wave(d)
}

func (g signal) steps(d device) (form, error) {
	repeat := time.Duration(0)
	if g.Repeat != nil {
		text, _ := g.Repeat.(string)
		v, err := time.ParseDuration(text)
		if err != nil || v <= 0 || v > maxTime {
			return nil, errors.New("\"repeat\" of steps is a time such as \"20s\"")
		}
		repeat = v
	}
	at, data := make([]time.Duration, len(g.Points)), make([][]byte, len(g.Points))
	for i, p := range g.Points {
		if p.At == nil {
			return nil, fmt.Errorf("point %d has no \"at\"", i+1)
		}
		at[i] = time.Duration(*p.At)
		if i == 0 && at[0] != 0 || i > 0 && at[i] <= at[i-1] || repeat > 0 && at[i] >= repeat {
			return nil, fmt.Errorf("point %d: the times begin with 0s, grow, and end before \"repeat\"", i+1)
		}
		var err error
		if data[i], err = written(d, g.Symbol, p.Value); err != nil {
			return nil, fmt.Errorf("point %d: %w", i+1, err)
		}
	}
	if len(at) == 0 {
		return nil, errors.New("it has no points")
	}
	return func(now time.Duration) []byte {
		if repeat > 0 {
			now %= repeat
		}
		i, found := slices.BinarySearch(at, now)
		if !found {
			i-- // the first is at 0
		}
		return data[i]
	}, nil
}

// wave is a signal of numbers.
func (g signal) wave(d device) (form, error) {
	types, symbol, err := d.find(g.Symbol)
	if err != nil {
		return nil, err
	}
	v, _ := types.DecodeSymbol(symbol, make([]byte, symbol.Size)) // nil with an error, which is no number either
	whole := false
	switch v.(type) {
	case int64, uint64:
		whole = true
	case float64:
	default:
		return nil, fmt.Errorf("a %s is for numbers, and it is %s", g.Form, events.Text(symbol.Type))
	}
	encode := func(v float64) ([]byte, error) {
		if !whole {
			return types.EncodeSymbol(symbol, v)
		}
		if v = math.Round(v); math.Abs(v) > 1<<53 {
			return nil, errors.New("a form has no whole numbers of more than 2^53")
		}
		return types.EncodeSymbol(symbol, int64(v))
	}
	value, low, high, err := g.number()
	if err != nil {
		return nil, err
	}
	for _, v := range []float64{low, high} {
		if _, err := encode(v); err != nil {
			return nil, err
		}
	}
	return func(at time.Duration) []byte {
		// Both ends can be encoded, and so can what is between them.
		data, _ := encode(min(max(value(at), low), high))
		return data
	}, nil
}

var errWide = errors.New("its numbers are too far apart")

// number returns the signal as a function of time, with the least and the greatest value
// that it has. A product is converted before it is added, so that every processor rounds it
// the same way.
func (g signal) number() (value func(time.Duration) float64, low, high float64, err error) {
	part := func(at, of time.Duration) float64 { return float64(at%of) / float64(of) }
	switch g.Form {
	case "ramp":
		again, ok := g.Repeat.(bool)
		if g.Repeat != nil && !ok {
			return nil, 0, 0, errors.New("\"repeat\" of a ramp is true or false")
		}
		from, to, over := *g.From, *g.To, time.Duration(g.Over)
		if math.IsInf(to-from, 0) {
			return nil, 0, 0, errWide
		}
		return func(at time.Duration) float64 {
			if !again && at >= over {
				return to
			}
			return from + float64((to-from)*part(at, over))
		}, min(from, to), max(from, to), nil
	case "counter":
		from, to, step := *g.From, *g.To, *g.Step
		if step == 0 || (to-from)/step < 0 || (to-from)/step >= 1<<53 {
			return nil, 0, 0, errors.New("\"step\" does not lead from \"from\" to \"to\"")
		}
		count := int64((to-from)/step) + 1
		return func(at time.Duration) float64 {
			return from + float64(float64(int64(at/time.Duration(g.Every))%count)*step)
		}, min(from, to), max(from, to), nil
	}
	low, high = *g.Min, *g.Max
	switch {
	case low > high:
		return nil, 0, 0, errors.New("\"min\" is more than \"max\"")
	case math.IsInf(high-low, 0):
		return nil, 0, 0, errWide
	}
	if g.Form == "sine" {
		middle, half := low+(high-low)/2, (high-low)/2
		return func(at time.Duration) float64 {
			return middle + float64(half*math.Sin(2*math.Pi*part(at, time.Duration(g.Period))))
		}, low, high, nil
	}
	return func(at time.Duration) float64 {
		return low + float64((high-low)*random(*g.Seed, uint64(at/time.Duration(g.Every))))
	}, low, high, nil
}

// random returns number n of a sequence, at least 0 and less than 1. It is SplitMix64
// (https://prng.di.unimi.it/splitmix64.c), which can begin anywhere: math/rand/v2 has the
// same numbers in each version of Go too, but only from the first on.
func random(seed, n uint64) float64 {
	z := seed + (n+1)*0x9e3779b97f4a7c15
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return float64((z^z>>31)>>11) / (1 << 53)
}
