// SPDX-License-Identifier: MIT

package twin_test

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/measure"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/twin"
)

func scenario(t testing.TB, text string) *twin.Scenario {
	t.Helper()
	s, err := twin.ParseScenario([]byte(text), twin.ScenarioLimits{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func signals(list ...string) string {
	return `{"version":1,"cycle":"500ms","signals":[` + strings.Join(list, ",") + `]}`
}

func TestScenarioValues(t *testing.T) {
	w := start(t, twin.Options{Simulated: true, Scenario: scenario(t, `{"version":1,"values":{
		"Main.sName":"Press 1","main.NPARTS":12,"Main.nBig":18446744073709551615,"Main.fTemp":1.5,"Main.eState":"Run",
		"Main.stLimits":{"fLow":2,"tMax":"1.5s","dBuilt":"2026-01-31T08:00:00Z"},"Main.list":["1s",2,"3ms"]}}`)})
	want(t, w, "Main.sName", "Press 1")
	want(t, w, "Main.nParts", int16(12))
	want(t, w, "Main.nBig", uint64(math.MaxUint64))
	want(t, w, "Main.fTemp", 1.5)
	want(t, w, "Main.eState", int16(1))
	want(t, w, "Main.stLimits", struct {
		FLow   float64
		TMax   time.Duration
		DBuilt time.Time
	}{2, 1500 * time.Millisecond, time.Date(2026, 1, 31, 8, 0, 0, 0, time.UTC)})
	want(t, w, "Main.list", []time.Duration{time.Second, 2 * time.Millisecond, 3 * time.Millisecond})
	// Without signals nothing sets them again.
	if err := w.Do(t.Context(), func(s *twin.Step) error { twin.Set(s, "Main.nParts", int16(1)); return nil }); err != nil {
		t.Error(err)
	}
	advance(t, w, time.Hour)
	want(t, w, "Main.nParts", int16(1))
}

func TestForms(t *testing.T) {
	for _, c := range []struct {
		form string // of fTemp, nParts or bOn
		want []any  // at 0, 0.5, 1, 1.5, 2, 2.5 seconds
	}{
		{`"Main.nParts","form":"constant","value":3`, []any{3, 3, 3, 3, 3, 3}},
		{`"Main.nParts","form":"steps","points":[{"at":"0s","value":1},{"at":"1s","value":2},{"at":"1500ms","value":3}]`, []any{1, 1, 2, 3, 3, 3}},
		{`"Main.nParts","form":"steps","points":[{"at":"0s","value":1},{"at":"1s","value":2}],"repeat":"2s"`, []any{1, 1, 2, 2, 1, 1}},
		{`"Main.fTemp","form":"ramp","from":10,"to":20,"over":"2s"`, []any{10.0, 12.5, 15.0, 17.5, 20.0, 20.0}},
		{`"Main.fTemp","form":"ramp","from":20,"to":10,"over":"2s","repeat":true`, []any{20.0, 17.5, 15.0, 12.5, 20.0, 17.5}},
		{`"Main.fTemp","form":"ramp","from":0,"to":1,"over":"2s","repeat":false`, []any{0.0, 0.25, 0.5, 0.75, 1.0, 1.0}},
		{`"Main.nParts","form":"ramp","from":0,"to":-3,"over":"2s"`, []any{0, -1, -2, -2, -3, -3}},
		{`"Main.fTemp","form":"sine","min":-1,"max":3,"period":"2s"`, []any{1.0, 3.0, 1.0, -1.0, 1.0, 3.0}},
		{`"Main.bOn","form":"toggle","every":"1s"`, []any{false, false, true, true, false, false}},
		{`"Main.nParts","form":"counter","from":1,"to":6,"step":2,"every":"500ms"`, []any{1, 3, 5, 1, 3, 5}},
		{`"Main.nParts","form":"counter","from":2,"to":0,"step":-1,"every":"1s"`, []any{2, 2, 1, 1, 0, 0}},
		{`"Main.eState","form":"steps","points":[{"at":"0s","value":"Idle"},{"at":"1s","value":1}]`, []any{0, 0, 1, 1, 1, 1}},
	} {
		w := start(t, twin.Options{Simulated: true, Scenario: scenario(t, signals(`{"symbol":`+c.form+`}`))})
		name := strings.Split(c.form, `"`)[1]
		for i, v := range c.want {
			if i > 0 {
				advance(t, w, 500*time.Millisecond)
			} else {
				advance(t, w, 0)
			}
			switch v := v.(type) {
			case int:
				want(t, w, name, int16(v))
			case bool:
				want(t, w, name, v)
			case float64:
				if got := value[float64](t, w, name); math.Abs(got-v) > 1e-12 {
					t.Errorf("%s at %v: %v, want %v", c.form, w.Now(), got, v)
				}
			}
		}
	}
	// It holds its values against a client.
	w := start(t, twin.Options{Simulated: true, Scenario: scenario(t, signals(`{"symbol":"Main.nParts","form":"constant","value":3}`))})
	advance(t, w, 0)
	if err := w.Do(t.Context(), func(s *twin.Step) error { twin.Set(s, "Main.nParts", int16(1)); return nil }); err != nil {
		t.Error(err)
	}
	want(t, w, "Main.nParts", int16(1))
	advance(t, w, 500*time.Millisecond)
	want(t, w, "Main.nParts", int16(3))
}

// The same in each of 100 runs: noise too, whose first numbers are those of SplitMix64.
func TestScenarioIsDeterministic(t *testing.T) {
	s := scenario(t, signals(`{"symbol":"Main.fTemp","form":"noise","min":0,"max":1,"every":"1s","seed":0}`,
		`{"symbol":"Main.rTemp","form":"noise","min":-5,"max":5,"every":"500ms","seed":7}`, `{"symbol":"Main.nParts","form":"sine","min":-100,"max":100,"period":"3s"}`))
	play := func() (out []string) {
		w := start(t, twin.Options{Simulated: true, Scenario: s})
		for range 20 {
			advance(t, w, 700*time.Millisecond)
			v := value[float64](t, w, "Main.fTemp")
			out = append(out, fmt.Sprint(v, value[float32](t, w, "Main.rTemp"), value[int16](t, w, "Main.nParts")))
			if v < 0 || v >= 1 {
				t.Error(v)
			}
		}
		return out
	}
	first := play()
	if want := float64(uint64(0xe220a8397b1dcdaf)>>11) / (1 << 53); !strings.HasPrefix(first[0], fmt.Sprint(want)) {
		t.Errorf("%s, want %v", first[0], want)
	}
	for range 99 {
		if again := play(); strings.Join(again, "\n") != strings.Join(first, "\n") {
			t.Fatalf("%q, and before it was %q", again, first)
		}
	}
}

func TestScenarioMethods(t *testing.T) {
	w := start(t, twin.Options{Server: []server.Option{route}, Scenario: scenario(t, `{"version":1,"methods":[{"symbol":"Main.fbPress","method":"reset","return":true}]}`)})
	d := connect(t, w)
	types, err := d.Types(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if r, err := d.CallMethod(t.Context(), types, "Main.fbPress", "Reset", nil); err != nil || r.Return != true {
			t.Error(r, err)
		}
	}
	// Nothing makes up a result.
	if r, err := d.CallMethod(t.Context(), types, "Main.fbPress", "Other", nil); !errors.Is(err, adscodec.CodeServiceNotSupported) {
		t.Error(r, err)
	}
	// Methods whose result depends on the call, or that nobody can call.
	f := project(t)
	for i, v := range f.Types {
		if v.Name == "FB_Press" {
			f.Types[i].Methods = append(slices.Clone(v.Methods),
				adscodec.Method{Name: "Send", Parameters: []adscodec.Parameter{{Name: "n", Type: "UDINT", Size: 4, DataType: 19, Flags: adscodec.ParameterFlagIn}, {Name: "p", Type: "POINTER TO BYTE", Size: 8, DataType: 65, LengthIs: 1, Flags: adscodec.ParameterFlagIn}}},
				adscodec.Method{Name: "Take", Parameters: []adscodec.Parameter{{Name: "p", Type: "POINTER TO INT", Size: 8, DataType: 65, Flags: adscodec.ParameterFlagIn}}})
		}
	}
	for method, want := range map[string]string{"Send": "a handler in Go", "Take": "unsupported type"} {
		if _, err := twin.New(f, twin.Options{Scenario: scenario(t, `{"version":1,"methods":[{"symbol":"Main.fbPress","method":"`+method+`"}]}`)}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", method, err)
		}
	}
	for text, want := range map[string]error{
		`"symbol":"Main.fbPress","method":"Reset","return":true,"outputs":1`:           nil,
		`"symbol":"Main.gone","method":"Reset"`:                                        adscodec.CodeSymbolNotFound,
		`"symbol":"Main.fbPress","method":"Gone"`:                                      adscodec.ErrNoMethod,
		`"symbol":"Main.fbPress","method":"Reset"`:                                     adscodec.ErrValue,
		`"symbol":"Main.fbPress","method":"Reset","return":1`:                          adscodec.ErrValue,
		`"symbol":"Main.fbPress","method":"Reset","return":1e999`:                      nil,
		`"symbol":"Main.fbPress","method":"Reset","return":true,"outputs":{"x":1}`:     adscodec.ErrValue,
		`"symbol":"Main.fbPress","method":"Reset","return":true,"outputs":{"x":1e999}`: nil,
	} {
		_, err := twin.New(project(t), twin.Options{Scenario: scenario(t, `{"version":1,"methods":[{`+text+`}]}`)})
		if !errors.Is(err, twin.ErrScenario) || want != nil && !errors.Is(err, want) {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func TestScenarioErrors(t *testing.T) {
	for _, text := range []string{
		``, `{}`, `[]`, `{"version":2}`, `{"version":1} x`, `{"version":1,"Cycle":"1s"}`, `{"version":1,"version":1}`, `{"version":1,"cycle":"1us"}`, `{"version":1,"cycle":1}`, `{"version":1,"cycle":"-1s"}`, `{"version":1,"cycle":"fast"}`,
		`{"version":1,"cycle":"999999h"}`, `{"version":1,"signals":[{"symbol":1}]}`,
	} {
		if s, err := twin.ParseScenario([]byte(text), twin.ScenarioLimits{}); !errors.Is(err, twin.ErrScenario) || s != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
	for text, want := range map[string]string{
		`"Main.nParts","form":"square"`:                                                                     `"square" is not known`,
		`"Main.nParts","form":"ramp","from":1,"to":2`:                                                       `needs "over"`,
		`"Main.nParts","form":"constant","value":1,"every":"1s"`:                                            `no "every"`,
		`"Main.nParts","form":"constant","value":70000`:                                                     "70000",
		`"Main.nParts","form":"constant","value":1e999`:                                                     "too large",
		`"Main.stLimits","form":"constant","value":{"fLow":1e999}`:                                          "too large",
		`"Main.list","form":"constant","value":[1e999]`:                                                     "too large",
		`"Main.list","form":"constant","value":["x",1,2]`:                                                   "no time",
		`"Main.list","form":"constant","value":[1]`:                                                         "Main.list",
		`"Main.stLimits","form":"constant","value":{"fLow":1,"tMax":1,"dBuilt":"today"}`:                    "no time",
		`"Main.stLimits.dBuilt","form":"constant","value":"today"`:                                          "no time",
		`"Main.gone","form":"constant","value":1`:                                                           "Main.gone",
		`"Main.gone","form":"sine","min":1,"max":2,"period":"1s"`:                                           "Main.gone",
		`"Main.p","form":"constant","value":1`:                                                              "Main.p",
		`"Main.p","form":"sine","min":1,"max":2,"period":"1s"`:                                              "Main.p",
		`"Main.sName","form":"sine","min":1,"max":2,"period":"1s"`:                                          "for numbers",
		`"Main.sName","form":"toggle","every":"1s"`:                                                         "Main.sName",
		`"Main.nParts","form":"sine","min":3,"max":2,"period":"1s"`:                                         "more than",
		`"Main.nParts","form":"sine","min":3,"max":40000,"period":"1s"`:                                     "40000",
		`"Main.nBig","form":"sine","min":0,"max":1e17,"period":"1s"`:                                        "2^53",
		`"Main.fTemp","form":"sine","min":-1.7e308,"max":1.7e308,"period":"1s"`:                             "too far apart",
		`"Main.fTemp","form":"ramp","from":-1.7e308,"to":1.7e308,"over":"1s"`:                               "too far apart",
		`"Main.rTemp","form":"ramp","from":0,"to":1e300,"over":"1s"`:                                        "1e+300",
		`"Main.fTemp","form":"ramp","from":0,"to":1,"over":"1s","repeat":"1s"`:                              "true or false",
		`"Main.nParts","form":"counter","from":0,"to":5,"step":0,"every":"1s"`:                              "does not lead",
		`"Main.nParts","form":"counter","from":0,"to":5,"step":-1,"every":"1s"`:                             "does not lead",
		`"Main.nParts","form":"steps","points":[]`:                                                          "no points",
		`"Main.nParts","form":"steps","points":[{"value":1}]`:                                               `no "at"`,
		`"Main.nParts","form":"steps","points":[{"at":"0s"}]`:                                               "no value",
		`"Main.nParts","form":"steps","points":[{"at":"1s","value":1}]`:                                     "begin with 0s",
		`"Main.nParts","form":"steps","points":[{"at":"0s","value":1},{"at":"0s","value":1}]`:               "begin with 0s",
		`"Main.nParts","form":"steps","points":[{"at":"0s","value":1},{"at":"1s","value":1}],"repeat":"1s"`: "begin with 0s",
		`"Main.nParts","form":"steps","points":[{"at":"0s","value":1}],"repeat":true`:                       "is a time",
		`"Main.nParts","form":"constant","value":1},{"symbol":"MAIN.nparts","form":"constant","value":1`:    "two for it",
	} {
		if w, err := twin.New(project(t), twin.Options{Scenario: scenario(t, signals(`{"symbol":`+text+`}`))}); !errors.Is(err, twin.ErrScenario) || !strings.Contains(err.Error(), want) || w != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
	for _, text := range []string{`{"Main.gone":1}`, `{"Main.nParts":null}`, `{"Main.stLimits":{"fLow":1,"fLow":2}}`, `{"Main.nParts":1,"Main.nParts":1}`, `{"Main.nParts":[[1,1e999]]}`, `[1]`, `{"Main.list":` + strings.Repeat("[", 101) + strings.Repeat("]", 101) + `}`} {
		if _, err := twin.New(project(t), twin.Options{Scenario: scenario(t, `{"version":1,"values":`+text+`}`)}); !errors.Is(err, twin.ErrScenario) {
			t.Error(err)
		}
	}
	// What the values of a scenario may take is what a step may.
	two := scenario(t, `{"version":1,"values":{"Main.nParts":1,"Main.nCopy":2}}`)
	if _, err := twin.New(project(t), twin.Options{Scenario: two, Limits: twin.Limits{Values: 1}}); !errors.Is(err, twin.ErrLimit) {
		t.Error(err)
	}
	both := scenario(t, signals(`{"symbol":"Main.nParts","form":"constant","value":1}`, `{"symbol":"Main.nCopy","form":"constant","value":1}`))
	w := start(t, twin.Options{Simulated: true, Scenario: both, Limits: twin.Limits{Values: 1}})
	if err := w.Advance(t.Context(), 0); !errors.Is(err, twin.ErrLimit) {
		t.Error(err)
	}
}

// Each limit takes what it says and no more, and refuses more before it costs much.
func TestScenarioLimits(t *testing.T) {
	list := func(n int, element string) string { return strings.TrimSuffix(strings.Repeat(element+",", n), ",") }
	const signal, point, method = `{"symbol":"a","form":"steps"}`, `{"at":"0s"}`, `{"symbol":"a"}`
	sized := func(n int) string {
		const empty = `{"version":1,"values":{"a":""}}`
		return strings.Replace(empty, `""`, `"`+strings.Repeat("x", n-len(empty))+`"`, 1)
	}
	points := func(n int) string {
		return signals(`{"points":[`+list(n/2, point)+`]}`, `{"points":[`+list(n-n/2, point)+`]}`)
	}
	for name, c := range map[string]struct {
		usual int
		file  func(int) string
		l     twin.ScenarioLimits
	}{
		"size":    {1 << 20, sized, twin.ScenarioLimits{Size: 100}},
		"signals": {10_000, func(n int) string { return signals(list(n, signal)) }, twin.ScenarioLimits{Signals: 100}},
		"points":  {50_000, points, twin.ScenarioLimits{Points: 100}},
		"methods": {1000, func(n int) string { return `{"version":1,"methods":[` + list(n, method) + `]}` }, twin.ScenarioLimits{Methods: 100}},
		"faults":  {1000, func(n int) string { return `{"version":1,"faults":[` + list(n, `{"name":"a"}`) + `]}` }, twin.ScenarioLimits{Faults: 100}},
		"names": {1000, func(n int) string {
			return `{"version":1,"persistent":["a"],"faults":[{"symbols":[` + list(n/2-1, `"a"`) + `]},{"symbols":[` + list(n-n/2, `"a"`) + `]}]}`
		}, twin.ScenarioLimits{Names: 100}},
	} {
		for _, l := range []struct {
			most int
			with twin.ScenarioLimits
		}{{c.usual, twin.ScenarioLimits{}}, {100, c.l}} {
			at, over := []byte(c.file(l.most)), []byte(c.file(l.most+1))
			if _, err := twin.ParseScenario(at, l.with); err != nil {
				t.Errorf("%s at %d: %v", name, l.most, err)
			}
			if _, err := twin.ParseScenario(over, l.with); !errors.Is(err, twin.ErrLimit) {
				t.Errorf("%s over %d: %v", name, l.most, err)
			}
			if took := measure.Sum(func() any { _, err := twin.ParseScenario(over, l.with); return err }); took.Allocated > 64<<10 {
				t.Errorf("%s: %d bytes for a refusal", name, took.Allocated)
			}
			if took := measure.Sum(func() any { s, _ := twin.ParseScenario(at, l.with); return s }); took.Allocated > 32<<20 {
				t.Errorf("%s: %d bytes for %d", name, took.Allocated, l.most)
			}
		}
	}
	// The JSON that takes most for its size.
	deep := []byte(`{"version":1,"values":{"a":[` + list(300_000, "[]") + `]}}`)
	if took := measure.Sum(func() any { s, _ := twin.ParseScenario(deep, twin.ScenarioLimits{}); return s }); took.Allocated > 64<<20 {
		t.Errorf("%d bytes allocated", took.Allocated)
	}
}

// Whatever a scenario says, it is refused, or it runs without a failed step.
func FuzzScenario(f *testing.F) {
	f.Add(`{"version":1,"values":{"Main.stLimits":{"fLow":2,"tMax":"1.5s","dBuilt":"2026-01-31T08:00:00Z"}}}`)
	f.Add(`{"version":1,"methods":[{"symbol":"Main.fbPress","method":"Reset","return":true}]}`)
	for _, s := range []string{`"form":"constant","value":1`, `"form":"steps","points":[{"at":"0s","value":1}],"repeat":"1s"`, `"form":"ramp","from":1,"to":2,"over":"1s"`, `"form":"sine","min":1,"max":2,"period":"3s"`,
		`"form":"counter","from":1,"to":6,"step":2,"every":"500ms"`, `"form":"noise","min":0,"max":1,"every":"1s","seed":3`} {
		f.Add(signals(`{"symbol":"Main.nParts",` + s + `}`))
		f.Add(signals(`{"symbol":"Main.rTemp",` + s + `}`))
	}
	f.Add(signals(`{"symbol":"Main.bOn","form":"toggle","every":"1s"}`))
	for _, s := range []string{`"kind":"refuse","code":"0x745","symbols":["Main.*"],"operations":["read","method"],"from":"1s","until":"2s","after":1,"times":2`, `"kind":"delay","delay":"1s"`, `"kind":"lose answer"`,
		`"kind":"stop","from":"1ms","until":"5ms"`, `"kind":"restart","from":"300ms"`} {
		f.Add(`{"version":1,"signals":[{"symbol":"Main.bOn","form":"toggle","every":"1s"}],"faults":[{"name":"a",` + s + `}]}`)
	}
	f.Fuzz(func(t *testing.T, text string) {
		s, err := twin.ParseScenario([]byte(text), twin.ScenarioLimits{Size: 1 << 12})
		if err != nil {
			return
		}
		w, err := twin.New(project(t), twin.Options{Simulated: true, Scenario: s})
		if err != nil {
			return
		}
		defer func() { _ = w.Close(t.Context()) }()
		for _, d := range []time.Duration{0, time.Millisecond, time.Second} {
			if err := w.Advance(t.Context(), d); err != nil {
				t.Error(err)
			}
		}
	})
}
