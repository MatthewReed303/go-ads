//go:build interop

// SPDX-License-Identifier: MIT

package interop

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/interop"
	"github.com/otfabric/go-ads/server"
)

// The other limit of each type of the fixture "types", which starts with one.
var limits = []struct{ symbol, value string }{
	{"bool", `true`}, {"byte", `255`}, {"word", `65535`}, {"dword", `4294967295`}, {"lword", `18446744073709551615`},
	{"sint", `127`}, {"usint", `255`}, {"int", `32767`}, {"uint", `65535`}, {"dint", `2147483647`}, {"udint", `4294967295`},
	{"lint", `9223372036854775807`}, {"ulint", `18446744073709551615`},
	{"real", `3.4028234663852886e+38`}, {"lreal", `1.7976931348623157e+308`},
	{"string", `"ABCDEFGHIé"`}, {"wstring", `"ÄÖÜ€漢字ABCD"`},
	{"time", `4294967295`}, {"date", `4294944000`}, {"tod", `86399999`}, {"dt", `4294967295`},
	{"ltime", `18446744073709551615`}, {"ldate", `9223286400000000000`}, {"ltod", `86399999999999`}, {"ldt", `9223372036854775807`},
	{"enum", `300`}, {"negative", `[-300,32767,-32768]`}, {"grid", `[[6,5,4],[3,2,-1]]`},
	{"outer", `{"flag":false,"inner":{"small":255,"large":-9007199254740993},"list":[-1,-2,-3,-4]}`},
	{"inners", `[{"small":3,"large":9223372036854775807},{"small":4,"large":-9223372036854775808}]`},
}

func symbolOf(t *testing.T, f interop.Fixture, name string) interop.Symbol {
	t.Helper()
	i := slices.IndexFunc(f.Symbols, func(s interop.Symbol) bool { return strings.EqualFold(s.Name, name) })
	if i < 0 {
		t.Fatalf("the fixture has no %s", name)
	}
	return f.Symbols[i]
}

// connect connects to a server in a container from the host.
func connect(t *testing.T, net lan, id string, local ams.NetID, opts ...client.Option) (*client.Client, error) {
	t.Helper()
	return client.Dial(t.Context(), net.address(t, id), net.options(append(opts, client.WithLocalAddr(ams.Addr{NetID: local, Port: 33000}))...)...)
}

// dial is connect to a server that is ready.
func dial(t *testing.T, net lan, id string, local ams.NetID, opts ...client.Option) *client.Client {
	t.Helper()
	c, err := connect(t, net, id, local, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func healthy(t *testing.T, id string) {
	t.Helper()
	eventually(t, "the server is healthy", func() bool { return docker(t, "inspect", "-f", "{{.State.Health.Status}}", id) == "healthy" })
}

// testTypes reads and writes every elementary type at its limits, in both
// directions.
func testTypes(t *testing.T, net lan) {
	f, raw := fixture(t, "types")
	target, err := f.Addr()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("client", func(t *testing.T) { t.Parallel(); testTypesClient(t, net, f, target) })
	t.Run("server", func(t *testing.T) { t.Parallel(); testTypesServer(t, net, f, raw, target) })
}

type inner struct {
	Small uint8
	Large int64
}

type outer struct {
	Flag  bool
	Inner inner
	List  [4]int16
}

// testGoTypes reads and writes the structures and arrays of the fixture as Go types. What
// the server has after a write is compared through the map that the fixture is tested with.
func testGoTypes(t *testing.T, ctx context.Context, d *client.Device, types *client.Types) {
	a, b := outer{true, inner{7, 1<<53 + 1}, [4]int16{1, 2, 3, 4}}, outer{false, inner{255, math.MinInt64}, [4]int16{-1, math.MinInt16, math.MaxInt16, 0}}
	asGoType(t, ctx, types, "Types.outer", b, a, map[string]any{"flag": false, "inner": map[string]any{"small": uint64(255), "large": int64(math.MinInt64)}, "list": []any{int64(-1), int64(math.MinInt16), int64(math.MaxInt16), int64(0)}})
	asGoType(t, ctx, types, "Types.inners", []inner{{3, 4}, {5, -6}}, []inner{{1, -1}, {2, -2}}, []any{map[string]any{"small": uint64(3), "large": int64(4)}, map[string]any{"small": uint64(5), "large": int64(-6)}})
	asGoType(t, ctx, types, "Types.grid", [2][3]int16{{6, 5, 4}, {3, 2, 1}}, [2][3]int16{{1, 2, 3}, {4, 5, 6}}, []any{[]any{int64(6), int64(5), int64(4)}, []any{int64(3), int64(2), int64(1)}})
	asGoType(t, ctx, types, "Types.negative", []int32{9, 8, 7}, []int32{-1, 0, 1}, []any{int64(9), int64(8), int64(7)})
	// The table is found by itself.
	if v, err := client.Read[outer](ctx, d, "Types.outer"); err != nil || v != a {
		t.Errorf("%+v, %v", v, err)
	}
	// What does not fit is refused by name, before anything is written.
	type wrong struct {
		Flag  bool
		Inner struct {
			Small int8
			Large int64
		}
		List [4]int16
	}
	err := client.Write(ctx, types, "Types.outer", wrong{})
	if !errors.Is(err, adscodec.ErrMapping) || !errors.Is(err, client.ErrNotSent) || !strings.Contains(err.Error(), "ST_Outer.inner: ST_Inner.small") {
		t.Error(err)
	}
	if found, err := types.Find(ctx, "types.*.*.small"); err != nil || len(found) != 1 || found[0].Name != "Types.outer.inner.small" {
		t.Error(found, err)
	}
	// The .NET server has no sum commands, and nothing is sent in another way instead.
	if _, err := client.ReadMany[any](ctx, types, []string{"Types.int", "Types.uint"}); ownStand() && err != nil || !ownStand() && !errors.Is(err, adscodec.CodeServiceNotSupported) {
		t.Error(err)
	}
}

// The server has no sum commands, so each item is a request of its own.
func testSingleRequests(t *testing.T, ctx context.Context, d *client.Device) {
	names := []string{"Types.int", "Types.nope", "Types.uint"}
	before, err := client.ReadMany[any](ctx, d, names)
	items, isItems := errors.AsType[*client.ItemsError](err)
	if !isItems || items.Errors[0] != nil || items.Errors[2] != nil || !errors.Is(items.Errors[1], adscodec.CodeSymbolNotFound) {
		t.Fatal(before, err)
	}
	both := []string{names[0], names[2]}
	was := []any{before[0], before[2]}
	if err := client.WriteMany(ctx, d, both, []any{int64(-5), uint64(6)}); err != nil {
		t.Error(err)
	}
	if got, err := client.ReadMany[any](ctx, d, both); err != nil || !reflect.DeepEqual(got, []any{int64(-5), uint64(6)}) {
		t.Error(got, err)
	}
	if err := client.WriteMany(ctx, d, both, was); err != nil {
		t.Error(err)
	}
	// It knows no notifications by address: the second one is asked for all the same.
	watch := client.SubscribeItem{SubscribeRequest: client.SubscribeRequest{Group: adscodec.GroupValueByName, Length: 2}, Handler: func(client.Sample) {}}
	made, err := d.SumSubscribe(ctx, []client.SubscribeItem{watch, watch})
	if err != nil || made[0].Err == nil || made[1].Err == nil || errors.Is(made[1].Err, client.ErrSkipped) {
		t.Error("a subscription to no handle:", made, err)
	}
}

func asGoType[T any](t *testing.T, ctx context.Context, types *client.Types, name string, value, before T, same any) {
	t.Helper()
	v, err := client.Open[T](ctx, types, name)
	if err != nil {
		t.Fatal(err)
	}
	// Another test has left other values.
	if err := v.Write(ctx, before); err != nil {
		t.Error(err)
	}
	if got, err := v.Read(ctx); err != nil || !reflect.DeepEqual(got, before) {
		t.Errorf("%s: %+v, %v; want %+v", name, got, err, before)
	}
	if err := v.Write(ctx, value); err != nil {
		t.Error(err)
	}
	if got, err := client.Read[any](ctx, types, name); err != nil || !reflect.DeepEqual(got, same) {
		t.Errorf("%s: %v, %v; want %v", name, got, err, same)
	}
	if got, err := v.Read(ctx); err != nil || !reflect.DeepEqual(got, value) {
		t.Errorf("%s: %+v, %v; want %+v", name, got, err, value)
	}
	if err := errors.Join(v.Write(ctx, before), v.Close(ctx)); err != nil {
		t.Error(err)
	}
}

func testTypesClient(t *testing.T, net lan, f interop.Fixture, target ams.Addr) {
	local := ams.NetID{192, 0, 2, 34, 1, 1}
	id := net.serve(t, net.subnet+"15", "beckhoff-dotnet", "--fixture", "types", "--route", local.String()+"="+net.subnet+"1")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c := dial(t, net, id, local, client.WithCompatibility(client.DotNetNotificationLength))
	d := c.Device(target)
	types, err := d.Types(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range limits {
		t.Run(l.symbol, func(t *testing.T) {
			s := symbolOf(t, f, "Types."+l.symbol)
			before, err := f.Data(s)
			if err != nil {
				t.Fatal(err)
			}
			value, after, err := f.Convert(s.Type, l.value)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := d.Open(ctx, s.Name)
			if err != nil {
				t.Fatal(err)
			}
			h, err := client.Open[any](ctx, types, s.Name)
			if err != nil {
				t.Fatal(err)
			}
			same := func(value any, data []byte) {
				t.Helper()
				if got, err := raw.Read(ctx); err != nil || !bytes.Equal(got, data) {
					t.Errorf("the server has %x, %v; want %x", got, err, data)
				}
				if got, err := h.Read(ctx); err != nil || !reflect.DeepEqual(got, value) {
					t.Errorf("value %#v, %v; want %#v", got, err, value)
				}
			}
			same(s.Value, before)
			if err := h.Write(ctx, value); err != nil {
				t.Fatal(err)
			}
			same(value, after)
			if err := errors.Join(h.Close(ctx), raw.Close(ctx)); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("Go types", func(t *testing.T) { testGoTypes(t, ctx, d, types) })
	t.Run("control", func(t *testing.T) {
		before, err := d.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.WriteControl(ctx, adscodec.State(6), 3, nil); err != nil {
			t.Error(err)
		}
		if s, err := d.State(ctx); err != nil || s != (adscodec.DeviceState{ADS: 6, Device: 3}) {
			t.Errorf("%+v, %v", s, err)
		}
		if err := d.WriteControl(ctx, before.ADS, before.Device, []byte{1, 2}); err != nil {
			t.Error(err)
		}
		if s, err := d.State(ctx); err != nil || s != before {
			t.Errorf("%+v, %v", s, err)
		}
	})
	// The server takes the times of a request for units of 100 ns. That is what
	// this package sends; what TwinCAT does is not known, see docs/STANDARDS.md.
	t.Run("cyclic", func(t *testing.T) {
		var got [2][]time.Time
		for i, cycle := range []time.Duration{100 * time.Millisecond, 200 * time.Millisecond} {
			samples := make(chan client.Sample, 100)
			h, err := d.Open(ctx, "Types.int")
			if err != nil {
				t.Fatal(err)
			}
			sub, err := h.Subscribe(ctx, client.SubscribeRequest{Mode: adscodec.TransCyclic, Cycle: cycle}, func(s client.Sample) { samples <- s })
			if err != nil {
				t.Fatal(err)
			}
			for len(got[i]) < 8 {
				select {
				case s := <-samples:
					got[i] = append(got[i], s.Time)
				case <-ctx.Done():
					t.Fatalf("%d samples", len(got[i]))
				}
			}
			if err := errors.Join(sub.Unsubscribe(ctx), h.Close(ctx)); err != nil {
				t.Error(err)
			}
			if apart := median(got[i]); apart < cycle*9/10 || apart > cycle*3/2 {
				t.Errorf("a cycle of %v: the samples are %v apart", cycle, apart)
			}
		}
	})
	t.Run("single requests", func(t *testing.T) {
		_ = c.Close() // the server answers one connection of a NetID
		<-c.Done()
		one := dial(t, net, id, local, client.WithCompatibility(client.DotNetNotificationLength), client.WithSingleRequests())
		testSingleRequests(t, ctx, one.Device(target))
	})
}

// median returns the median of the times between samples.
func median(times []time.Time) time.Duration {
	var apart []time.Duration
	for i := 1; i < len(times); i++ {
		apart = append(apart, times[i].Sub(times[i-1]))
	}
	slices.Sort(apart)
	return apart[len(apart)/2]
}

// peer is a reference client in a container that stays, so that an operation
// does not have to start one.
type peer struct {
	id      string
	command []string
	target  []string
	tls     []string
}

func newPeer(t *testing.T, net lan, adapter string, ip int, local, host string, f interop.Fixture) peer {
	t.Helper()
	clientOf(t, adapter)
	p := peer{tls: net.clientFlags(), target: []string{"--host", host, "--target-netid", f.NetID, "--target-port", fmt.Sprint(f.Port), "--local-netid", local}}
	if err := json.Unmarshal([]byte(docker(t, "inspect", "-f", "{{json .Config.Entrypoint}}", image(adapter))), &p.command); err != nil {
		t.Fatal(err)
	}
	p.id = container(t, slices.Concat([]string{"--init"}, net.at(fmt.Sprint(net.subnet, ip)), []string{"--entrypoint", "sleep", image(adapter), "infinity"})...)
	return p
}

func (p peer) run(t *testing.T, op string, flags ...string) answer {
	t.Helper()
	a := p.try(t, op, flags...)
	if a.failed != "" {
		t.Fatal(a.failed)
	}
	return a
}

// try can run on any goroutine.
func (p peer) try(t *testing.T, op string, flags ...string) answer {
	var stderr bytes.Buffer
	tls := p.tls
	if op == "identify" || op == "add-route" { // on UDP, which has no TLS
		tls = nil
	}
	cmd := exec.CommandContext(t.Context(), "docker", slices.Concat([]string{"exec", p.id}, p.command, []string{"client", op}, p.target, tls, flags)...)
	cmd.Stderr = &stderr
	out, _ := cmd.Output()
	var a answer
	if err := json.Unmarshal(out, &a); err != nil {
		a.failed = fmt.Sprintf("%s %v: %q, %s", op, flags, out, &stderr)
	}
	return a
}

func (a answer) String() string {
	switch {
	case a.failed != "":
		return a.failed
	case a.OK:
		return string(a.Result)
	case a.Error.ADSError != nil:
		return fmt.Sprint(a.Error.Code, " ", *a.Error.ADSError)
	}
	return a.Error.Code
}

// differences are the cases for which a reference client does not give the
// expected answer with package server, with the whole outcome (a regular
// expression) and why. Each case has to run and to differ in just this way.
var differences = []struct {
	adapter      string
	cases        []string
	outcome, why string
}{
	{"beckhoff-dotnet", []string{"sum notify"}, `unsupported`, "the package subscribes to handles only"},
	{"adslib", []string{"sint write"}, `\{\}, stored 31`, "SymbolAccess::Write has no case for a SINT: it writes the text 127, cut to one byte, and reports success"},
	{"adslib", []string{"lint write"}, `\{\}, stored 3932323333373230`, "the same for a LINT: the text 92233720"},
	{"adslib", each("sint lint wstring outer inners", "first last"), `unsupported`, "the library does not convert the type"},
	{"adslib", []string{"negative first"}, `\{"value":-1\}`, "SymbolAccess::Read decides by the data type of the symbol alone, which is that of the elements as on a TwinCAT 3 device, and gives the first element"},
	{"adslib", []string{"negative last"}, `\{"value":-300\}`, "the same"},
	{"adslib", []string{"grid first"}, `\{"value":1\}`, "the same"},
	{"adslib", []string{"grid last"}, `\{"value":6\}`, "the same"},
	{"adslib", each("wstring negative grid outer inners", "write"), `unsupported, nothing changed`, "the library does not convert the type"},
	{"ads-client", each("ldate ltod ldt", "first last"), `protocol-error`, "the library does not know the type"},
	{"ads-client", each("ldate ltod ldt", "write"), `protocol-error, nothing changed`, "the library does not know the type"},
	{"ads-client", []string{"grid write"}, `\{\}, stored 06000500040003000200ffff, changed \+12 to 00, changed \+20 to 00`, "counts the size of an element once for each dimension, and sends 24 bytes for 12: zeros go over the next variable, which had two other bytes there, and the caller gets a success"},
	{"ads-async", each("lword lint ulint ltime ldate ltod ldt", "first last"), `protocol-error`, "takes these types for 4 bytes on Linux"},
	{"ads-async", each("lword lint ulint ltime ldate ltod ldt", "write"), `protocol-error, nothing changed`, "takes these types for 4 bytes on Linux"},
	{"ads-async", each("wstring outer inners", "first last"), `protocol-error`, "the library does not convert the type"},
	{"ads-async", []string{"grid first"}, `\{"value":\[1,2,3,4,5,6\]\}`, "gives an array with two dimensions as one list"},
	{"ads-async", []string{"grid last"}, `\{"value":\[6,5,4,3,2,-1\]\}`, "the same"},
	{"ads-async", each("wstring negative grid outer inners", "write"), `protocol-error, nothing changed`, "the library does not convert the type"},
	{"ads-async", []string{"string write"}, `protocol-error, nothing changed`, "the library writes ASCII only"},
	{"ads-async", []string{"no device on the port"}, `\{"name":"","version":\{"major":0,"minor":0,"build":0\}\}`, "ignores the error code in the AMS header, and takes the empty answer for a success"},
	{"ads-async", []string{"add-route-refused"}, `timeout`, "knows another layout of a refusal"},
	{"ads-async", []string{"batches"}, `every 1\d ms, (3\d|40) frames`, "the same: a delay of 200 ms is one of 20 µs"},
	{"ads-async", []string{"cyclic"}, `every 1\d ms`, "sends milliseconds where the field has units of 100 ns"},
	{"ads-rs", []string{"batches"}, `every 1\d ms, (3\d|40) frames`, "the same: a delay of 200 ms is one of 20 µs"},
	{"ads-rs", []string{"cyclic"}, `every 1\d ms`, "sends milliseconds where the field has units of 100 ns"},
	{"plc4x", []string{"unknown"}, `protocol-error`, "gives no ADS error for an unknown symbol"},
	{"plc4x", each("enum", "first last"), `\{"value":\{\}\}`, "gives an enumeration as a structure without members"},
	{"plc4x", each("enum ltime", "write"), `protocol-error, nothing changed`, "does not write an enumeration, nor the largest LTIME"},
	{"plc4x", []string{"ltime last"}, `\{"value":-1\}`, "keeps an LTIME as a signed number"},
	{"plc4x", []string{"ldate last"}, `\{"value":9223286400000000000000\}`, "gives a thousand times the number"},
	{"plc4x", []string{"ldt last"}, `\{"value":9223372036854000775807\}`, "gives another number, with too many digits for the milliseconds"},
	{"plc4x", []string{"symbols"}, `(?s)\{"symbols":\[.*"type":null.*`, "the adapter gives no names of types"},
	{"plc4x", []string{"batches"}, `protocol-error`, "has no maximum delay but 0"},
	{"plc4x", []string{"cyclic"}, `every 1\d ms`, "sends milliseconds where the field has units of 100 ns"},
	{"plc4x", []string{"sum read", "sum write"}, `protocol-error`, "gives no ADS error when an item fails"},
	{"pyads", []string{"string write"}, `ads-error 1797, nothing changed`, "sends a STRING as UTF-8, which is too long"},
	{"pyads", []string{"string last"}, `protocol-error`, "reads a STRING as UTF-8, and this one is not"},
	{"pyads", each("outer inners", "first last"), `protocol-error`, "the library does not convert the type"},
	{"pyads", []string{"grid first"}, `\{"value":\[1,2,3,4,5,6\]\}`, "pyads gives an array with two dimensions as one list"},
	{"pyads", []string{"grid last"}, `\{"value":\[6,5,4,3,2,-1\]\}`, "the same"},
	{"pyads", each("grid outer inners", "write"), `protocol-error, nothing changed`, "the library does not convert the type"},
	{"pyads", []string{"add-route-refused"}, `protocol-error`, "knows another layout of a refusal"},
	{"aioads", []string{"info", "second device"}, `protocol-error`, "reads 20 bytes for the name of a device, which has 16"},
	{"aioads", []string{"state"}, `protocol-error`, "knows the device state 0 only"},
}

// report collects what a reference client answered.
type report struct {
	adapter string
	mu      sync.Mutex
	seen    map[string]bool // the cases that ran and have a difference
}

// check takes the outcome of one case: the expected one, or the whole of the
// difference listed for this very case.
func (r *report) check(t *testing.T, what, outcome string, ok bool) {
	t.Helper()
	listed, matches := difference(r.adapter, what, outcome)
	if listed {
		r.mu.Lock()
		r.seen[what] = true
		r.mu.Unlock()
	}
	switch {
	case ok && listed:
		t.Errorf("%s: no difference any more, remove it", what)
	case !ok && !matches:
		t.Errorf("%s: %s", what, outcome)
	}
}

// difference reports whether a case is listed, and with this outcome.
func difference(adapter, what, outcome string) (listed, matches bool) {
	for _, d := range differences {
		if d.adapter == adapter && slices.Contains(d.cases, what) {
			return true, regexp.MustCompile(`^(?:` + d.outcome + `)$`).MatchString(outcome)
		}
	}
	return false, false
}

// finish fails for every listed case that did not run.
func (r *report) finish(t *testing.T) {
	for _, d := range differences {
		for _, what := range d.cases {
			if d.adapter == r.adapter && !r.seen[what] {
				t.Errorf("%s: listed as a difference, and did not run", what)
			}
		}
	}
}

// each is every one of the names with every one of the steps.
func each(names, steps string) (cases []string) {
	for _, name := range strings.Fields(names) {
		for _, step := range strings.Fields(steps) {
			cases = append(cases, name+" "+step)
		}
	}
	return cases
}

func TestDifferences(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range differences {
		for _, what := range d.cases {
			if key := d.adapter + " " + what; seen[key] {
				t.Errorf("%s is there twice", key)
			} else {
				seen[key] = true
			}
		}
	}
	if _, matches := difference("adslib", "sint write", "{}, stored 31"); !matches {
		t.Error("a listed outcome does not match")
	}
	for _, outcome := range []string{"{}, stored 31, changed +1 to ff", "{}, stored 3132", "x{}, stored 31"} {
		if listed, matches := difference("adslib", "sint write", outcome); !listed || matches {
			t.Errorf("%s passes for {}, stored 31", outcome)
		}
	}
	before := []byte{1, 2, 3, 4, 5, 6}
	for want, after := range map[string][]byte{
		"nothing changed": before,
		"stored 0909":     {1, 2, 9, 9, 5, 6},
		"stored 0304, changed -2 to 08, changed +2 to 0907": {8, 2, 3, 4, 9, 7},
	} {
		if got := changes(before, after, 2, 4); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

// testTypesServer has every reference client read and write the types on package
// server, and use the other operations. Package client reads the bytes that
// arrived.
func testTypesServer(t *testing.T, net lan, f interop.Fixture, raw []byte, target ams.Addr) {
	args := serverArgs(t, net, raw)
	host := ams.NetID{192, 0, 2, 35, 1, 1}
	for i, adapter := range net.only(t, references, secureClients) {
		t.Run(adapter, func(t *testing.T) {
			t.Parallel()
			r := &report{adapter: adapter, seen: map[string]bool{}}
			can := capabilitiesOf(t, adapter)
			t.Run("part", func(t *testing.T) {
				for part := range parts {
					t.Run(fmt.Sprint(part), func(t *testing.T) {
						t.Parallel()
						n := i*parts + part
						address, local := fmt.Sprintf("%s%d", net.subnet, 190+n), fmt.Sprintf("192.0.2.%d.1.1", 220+n)
						flags := []string{"-udp", ":48899", "-route", fmt.Sprintf("%s=%s%d", local, net.subnet, 220+n), "-route", host.String() + "=" + net.subnet + "1"}
						if adapter == "beckhoff-dotnet" {
							flags = append(flags, "-dotnet")
						}
						id, front := net.play(t, address, fmt.Sprint(net.subnet, 161+n), args, flags...)
						eventually(t, "the server runs", func() bool { return docker(t, "inspect", "-f", "{{.State.Running}}", id) == "true" })
						// Docker accepts connections before the server listens, and ends them:
						// with TLS connect fails then, and without it the first request.
						eventually(t, "the server answers", func() bool {
							c, err := connect(t, net, front, host)
							if err != nil {
								return false
							}
							defer func() { _ = c.Close() }()
							_, err = c.Device(target).State(t.Context())
							return err == nil
						})
						d, p := dial(t, net, front, host).Device(target), newPeer(t, net, adapter, 220+n, local, address, f)
						if part == 0 {
							testOperations(t, r, p, can, d, f, !net.forwarded) // UDP is never forwarded
						}
						testValues(t, r, p, can, d, f, part)
					})
				}
			})
			r.finish(t)
		})
	}
}

// changes tells what a write did to the memory: what the variable at from has
// now, and every other byte that is not as it was.
func changes(before, after []byte, from, to int) string {
	if bytes.Equal(before, after) {
		return "nothing changed"
	}
	out := fmt.Sprintf("stored %x", after[from:to])
	for i := 0; i < len(after); i++ {
		at := i
		for i < len(after) && (i < from || i >= to) && after[i] != before[i] {
			i++
		}
		if i > at {
			out += fmt.Sprintf(", changed %+d to %x", at-from, after[at:i])
		}
	}
	return out
}

// parts is how many servers share the types: a start of a client takes most of
// the time.
const parts = 3

func testValues(t *testing.T, r *report, p peer, can capabilities, d *client.Device, f interop.Fixture, part int) {
	// The memory of all variables, to see what else a write changes.
	last := symbolOf(t, f, limitName(len(limits)-1))
	e, err := d.Symbol(t.Context(), last.Name)
	if err != nil {
		t.Fatal(err)
	}
	size := int(e.Offset + e.Size)
	memory := func() []byte {
		b, err := d.Read(t.Context(), e.Group, 0, size)
		if err != nil || len(b) != size {
			t.Fatal(len(b), err)
		}
		return b
	}
	for i, l := range limits {
		if i%parts != part {
			continue
		}
		s := symbolOf(t, f, limitName(i))
		entry, err := d.Symbol(t.Context(), s.Name)
		if err != nil {
			t.Fatal(err)
		}
		from, to := int(entry.Offset), int(entry.Offset+entry.Size)
		_, after, err := f.Convert(s.Type, l.value)
		if err != nil {
			t.Fatal(err)
		}
		read := func(when, want string) {
			if slices.Contains(can.Client, "read-value") {
				got := p.run(t, "read-value", "--symbol", s.Name)
				r.check(t, l.symbol+" "+when, got.String(), got.OK && sameJSON(t, got.Result, fmt.Sprintf(`{"value":%s}`, want), s.Type))
			}
		}
		read("first", s.JSON)
		first := memory()
		want, before := bytes.Clone(first), bytes.Clone(first[from:to])
		copy(want[from:], after)
		if slices.Contains(can.Client, "write-value") {
			a := p.run(t, "write-value", "--symbol", s.Name, "--value", l.value)
			got := memory()
			outcome := a.String() + ", " + changes(first, got, from, to)
			r.check(t, l.symbol+" write", outcome, a.OK && bytes.Equal(got, want))
			if err := d.Write(t.Context(), e.Group, 0, want); err != nil {
				t.Fatal(err)
			}
			read("last", l.value)
		}
		// As bytes every client has every type.
		if a := p.run(t, "write", "--symbol", s.Name, "--data", hex.EncodeToString(before)); !a.OK {
			t.Errorf("write %s: %s", s.Name, a)
		}
		copy(want[from:], before)
		if got := memory(); !bytes.Equal(got, want) {
			t.Errorf("after the write of %s: %x, want %x", s.Name, got, want)
		}
		if a := p.run(t, "read", "--symbol", s.Name, "--length", fmt.Sprint(len(before))); a.String() != fmt.Sprintf(`{"data":%q}`, hex.EncodeToString(before)) {
			t.Errorf("read %s: %s, want %x", s.Name, a, before)
		}
	}
}

func limitName(i int) string { return "Types." + limits[i].symbol }

// testOperations uses the operations of a client that have no values.
func testOperations(t *testing.T, r *report, p peer, can capabilities, d *client.Device, f interop.Fixture, udp bool) {
	e, err := d.Symbol(t.Context(), "Types.int")
	if err != nil {
		t.Fatal(err)
	}
	at := fmt.Sprintf("%d:%d", e.Group, e.Offset)
	const unknown = "ads-error 1808"
	v := f.DeviceVersion
	info := fmt.Sprintf(`{"name":"Types.int","type":"INT","size":2,"indexGroup":%d,"indexOffset":%d}`, e.Group, e.Offset)
	for _, c := range []struct {
		what, op, want string // a JSON document, or an error
		flags          []string
	}{
		{"info", "device-info", fmt.Sprintf(`{"name":%q,"version":{"major":%d,"minor":%d,"build":%d}}`, f.DeviceName, v.Major, v.Minor, v.Build), nil},
		{"control", "write-control", `{}`, []string{"--ads-state", "6", "--device-state", "3"}},
		{"state", "state", `{"adsState":6,"deviceState":3}`, nil},
		{"second device", "device-info", `{"name":"Second","version":{"major":1,"minor":2,"build":3}}`, []string{"--target-port", fmt.Sprint(f.Port + 1)}},
		{"no device on the port", "device-info", "ads-error 6", []string{"--target-port", fmt.Sprint(f.Port + 2)}},
		{"read-write", "read-write", `{"data":"0080"}`, []string{"--index-group", "61444", "--index-offset", "0", "--length", "2", "--data", hex.EncodeToString([]byte("Types.int\x00"))}},
		{"by name", "read-by-name", `{"data":"0080"}`, []string{"--symbol", "Types.int", "--length", "2"}},
		{"by unknown name", "read-by-name", unknown, []string{"--symbol", "Types.nope", "--length", "2"}},
		// Parts of parts: the server finds them, whatever the client knows of types.
		{"member of a member", "read", `{"data":"0100000000002000"}`, []string{"--symbol", "Types.outer.inner.large", "--length", "8"}},
		{"member of an element", "read", `{"data":"02"}`, []string{"--symbol", "Types.inners[1].small", "--length", "1"}},
		{"element of a member", "read", `{"data":"0300"}`, []string{"--symbol", "Types.outer.list[2]", "--length", "2"}},
		{"element of two dimensions", "read", `{"data":"0600"}`, []string{"--symbol", "Types.grid[1,2]", "--length", "2"}},
		{"symbol", "symbol-info", info, []string{"--symbol", "Types.int"}},
		{"unknown symbol", "symbol-info", unknown, []string{"--symbol", "Types.nope"}},
		{"version", "symbol-version", ``, nil},
		{"handles", "sum-handles", `{"items":[{"adsError":0},{"adsError":1808}],"released":[{"adsError":0}]}`, []string{"--symbols", "Types.int,Types.nope"}},
		{"sum write", "sum-write", `{"items":[{"adsError":0},{"adsError":1794}]}`, []string{"--items", at + ":0080,1:0:0000"}},
		{"sum read", "sum-read", `{"items":[{"adsError":0,"data":"0080"},{"adsError":1794,"data":""}]}`, []string{"--items", at + ":2,1:0:2"}},
		{"sum read ex", "sum-read-ex", `{"items":[{"adsError":0,"data":"0080"},{"adsError":1794,"data":""}]}`, []string{"--items", at + ":2,1:0:2"}},
		{"sum read ex 2", "sum-read-ex2", `{"items":[{"adsError":0,"data":"0080"},{"adsError":1794,"data":""}]}`, []string{"--items", at + ":2,1:0:2"}},
		{"sum notify", "sum-notify", `{"items":[{"adsError":0},{"adsError":1794}],"removed":[{"adsError":0}]}`, []string{"--items", at + ":2,1:0:2"}},
		// The .NET client subscribes to handles only, and the adapter gets none before.
		{"sum notify, unknown handles", "sum-notify", `{"items":[{"adsError":1808},{"adsError":1808}],"removed":[]}`, []string{"--items", "61445:98:2,61445:99:2"}},
		{"unknown", "subscribe", unknown, []string{"--symbol", "Types.nope", "--mode", "cyclic", "--cycle-ms", "50", "--max-delay-ms", "0", "--count", "1"}},
	} {
		if c.op == "device-info" && !slices.Contains(can.Client, c.op) {
			t.Error("the adapter does not offer device-info: the devices of the router were not tested")
		}
		if !slices.Contains(can.Client, c.op) {
			continue
		}
		a := p.run(t, c.op, c.flags...)
		ok := a.String() == c.want || c.want == "" && a.OK
		if a.OK && strings.HasPrefix(c.want, "{") {
			ok = sameJSON(t, a.Result, c.want, "")
		}
		r.check(t, c.what, a.String(), ok)
	}
	for _, op := range []string{"symbols", "types"} {
		if slices.Contains(can.Client, op) {
			a := p.run(t, op)
			r.check(t, op, a.String(), a.OK && strings.Contains(string(a.Result), `"Types.outer"`) == (op == "symbols") && strings.Contains(string(a.Result), "ST_Outer"))
		}
	}
	// The .NET client follows the symbol version by itself, and the adapter does not
	// tell that sample, of one byte, from those that were asked for.
	version := func(data []string) int {
		if r.adapter == "beckhoff-dotnet" && len(data) > 0 && len(data[0]) == 2 {
			return 1
		}
		return 0
	}
	// Notifications on change, and every 100 ms.
	a := p.run(t, "subscribe", "--symbol", "Types.uint", "--mode", "on-change", "--cycle-ms", "20", "--max-delay-ms", "0", "--count", "3", "--writes", "0100,0000")
	data, _ := samplesOf(a)
	extra := version(data)
	r.check(t, "on-change", a.String(), slices.Equal(data[extra:], []string{"0000", "0100", "0000"}[:3-extra]))
	a = p.run(t, "subscribe", "--symbol", "Types.uint", "--mode", "cyclic", "--cycle-ms", "100", "--max-delay-ms", "0", "--count", "12")
	data, times := samplesOf(a)
	extra = version(data)
	data, times = data[extra:], times[extra:]
	if len(times) == 12-extra && !slices.ContainsFunc(data, func(s string) bool { return s != "0000" }) {
		apart := median(times)
		r.check(t, "cyclic", fmt.Sprintf("every %d ms", apart.Milliseconds()), apart > 85*time.Millisecond && apart < 150*time.Millisecond)
	} else {
		r.check(t, "cyclic", a.String(), false)
	}
	testBatches(t, r, p, d)
	testMany(t, r, p, d)
	if !udp {
		r.mu.Lock()
		r.seen["add-route-refused"] = true // it cannot run
		r.mu.Unlock()
	} else if slices.Contains(can.Client, "identify") {
		if a := p.run(t, "identify"); !a.OK || !strings.Contains(string(a.Result), fmt.Sprintf("%q", f.NetID)) {
			t.Errorf("identify: %s", a)
		}
		route := []string{"--route-name", "me", "--route-address", "192.0.2.36", "--username", "Administrator", "--password"}
		if a := p.run(t, "add-route", append(route, "1")...); a.String() != "{}" {
			t.Errorf("add-route: %s", a)
		}
		a := p.run(t, "add-route", append(route, "wrong")...)
		r.check(t, "add-route-refused", a.String(), a.String() == fmt.Sprint("ads-error ", int(adscodec.CodeInvalidAccess)))
	}
}

// statsGroup is where the test server has its counters.
const statsGroup = 0x7E01

func statsOf(t *testing.T, d *client.Device) (s server.Stats) {
	t.Helper()
	b, err := d.Read(t.Context(), statsGroup, 0, 2000)
	if err := errors.Join(err, json.Unmarshal(b, &s)); err != nil {
		t.Fatal(err)
	}
	return s
}

// subscribed returns how many subscriptions the connections of the test server have
// together.
func subscribed(t *testing.T, d *client.Device) (n int) {
	t.Helper()
	b, err := d.Read(t.Context(), statsGroup, 1, 100)
	if err := errors.Join(err, json.Unmarshal(b, &n)); err != nil {
		t.Fatal(err)
	}
	return n
}

// testBatches has a client take several samples from each frame.
//
// The frames are those of the connection of this client: each part has a test server of
// its own, the connection of the test has no subscription, and the count starts when no
// connection has one, so that nothing of an earlier client that ended without giving its
// subscription back is in it.
//
// The server goes on sending until the request to end the subscription arrives, which
// is after the client counted its samples: 42 frames were counted when that took
// more than two cycles for a client whose cycle is the shortest of the server, 10 ms.
// These frames have later samples. A frame has one sample at least, so the samples
// of the client came in no more frames than there are samples, and no more than were
// counted.
func testBatches(t *testing.T, r *report, p peer, d *client.Device) {
	eventually(t, "no connection has a subscription", func() bool { return subscribed(t, d) == 0 })
	before := statsOf(t, d).Notifications
	a := p.run(t, "subscribe", "--symbol", "Types.uint", "--mode", "cyclic", "--cycle-ms", "20", "--max-delay-ms", "200", "--count", "40")
	_, times := samplesOf(a)
	if len(times) != 40 {
		r.check(t, "batches", a.String(), false)
		return
	}
	apart, frames := median(times[1:]), min(statsOf(t, d).Notifications-before, uint64(len(times)))
	r.check(t, "batches", fmt.Sprintf("every %d ms, %d frames", apart.Milliseconds(), frames), apart > 15*time.Millisecond && apart < 30*time.Millisecond && frames >= 4 && frames <= 10)
}

// testMany has several clients at the same time, and looks at what the server keeps
// of them.
func testMany(t *testing.T, r *report, p peer, d *client.Device) {
	before := statsOf(t, d)
	clients := 6
	if r.adapter == "beckhoff-dotnet" {
		clients = 1 // each has a router of its own, and a container has room for one
	}
	answers := make(chan answer, clients)
	for range clients {
		go func() {
			answers <- p.try(t, "subscribe", "--symbol", "Types.uint", "--mode", "cyclic", "--cycle-ms", "50", "--max-delay-ms", "0", "--count", "20")
		}()
	}
	worst := "all"
	for range clients {
		a := <-answers
		if data, _ := samplesOf(a); len(data) != 20 {
			worst = a.String()
			if a.Error != nil {
				t.Log(a.Error.Message)
			}
		}
	}
	r.check(t, "many", worst, worst == "all")
	eventually(t, "nothing is left of the clients", func() bool {
		now := statsOf(t, d)
		return now.Connections == before.Connections && now.Memory <= before.Memory && now.Handlers <= 1
	})
}

func samplesOf(a answer) (data []string, times []time.Time) {
	var doc struct {
		Samples []struct {
			Data      string
			Timestamp time.Time
		}
	}
	if !a.OK || json.Unmarshal(a.Result, &doc) != nil {
		return nil, nil
	}
	for _, s := range doc.Samples {
		data, times = append(data, s.Data), append(times, s.Timestamp)
	}
	return data, times
}

// sameJSON compares JSON documents with all digits of their integers. A REAL is
// any decimal that rounds to it.
func sameJSON(t *testing.T, got []byte, want, typ string) bool {
	t.Helper()
	var docs [2]any
	for i, text := range []string{string(got), want} {
		d := json.NewDecoder(strings.NewReader(text))
		d.UseNumber()
		if err := d.Decode(&docs[i]); err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		if m, ok := docs[i].(map[string]any); ok {
			if n, ok := m["value"].(json.Number); ok && strings.HasSuffix(typ, "REAL") {
				v, _ := n.Float64()
				if typ == "REAL" {
					v = float64(float32(v))
				}
				m["value"] = v
			}
		}
	}
	return reflect.DeepEqual(docs[0], docs[1])
}
