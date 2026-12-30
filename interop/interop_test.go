//go:build interop

// SPDX-License-Identifier: MIT

package interop

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/discovery"
	"github.com/otfabric/go-ads/internal/interop"
	"github.com/otfabric/go-ads/server"
)

// stand is the reference whose server most tests use.
const stand = "beckhoff-dotnet"

// The references of ads-interop: those whose clients have every test, and all of them.
var (
	pinnedClients    = []string{stand, "adslib", "ads-rs", "ads-client"}
	pinnedReferences = []string{stand, "adslib", "ads-rs", "ads-client", "ads-async", "plc4x", "pyads", "aioads"}
)

// chosen is what ADS_INTEROP_ADAPTERS selects in place of these lists. With the adapter
// otfabric, which is this module in a container, a run compares the stack with itself:
// that is internal evidence, and no interoperability with another implementation.
var chosen, chosenErr = interop.ParseSelection(os.Getenv(interop.AdaptersVariable), pinnedReferences)

var clients = chosen.Of(pinnedClients, true)

// references are the clients of all implementations.
var references = chosen.List(pinnedReferences)

// The images of ads-interop v0.14.0, from the manifest.json of its release.
var images = map[string]string{
	"beckhoff-dotnet": "ghcr.io/otfabric/ads-interop-beckhoff-dotnet@sha256:0fe9c04d2c111d17ce95526b95f826305242196fd5c4d5b760d8ef209de5a7b5",
	"adslib":          "ghcr.io/otfabric/ads-interop-adslib@sha256:7118e9ee0447a02a3271c3f0ab3cbae21ecb0481661f7245d0811e0e9346db9a",
	"ads-rs":          "ghcr.io/otfabric/ads-interop-ads-rs@sha256:7180a52633e22d9caa31c6b83d8ded61597c15ddd24dd2c1477dd3a8bc9018ba",
	"ads-client":      "ghcr.io/otfabric/ads-interop-ads-client@sha256:37425f6057b8cd74c4fb9acf055145e8108ad4d04fc8955430134e174ecf461e",
	"ads-async":       "ghcr.io/otfabric/ads-interop-ads-async@sha256:41cce50dd986235d98dc69768dd97813ca6a96b1ce63f9a7458bb5d19e9adc60",
	"plc4x":           "ghcr.io/otfabric/ads-interop-plc4x@sha256:80f32c8c524d250f19e33c2e58e1f14d5300ecd82477bf730c1388d512f648df",
	"pyads":           "ghcr.io/otfabric/ads-interop-pyads@sha256:f20fc4509f5448aa87b86f0861da11598c842856457ad355f356cd85446f35b4",
	"aioads":          "ghcr.io/otfabric/ads-interop-aioads@sha256:83045b852b182437e38c6d884cb6ee0a7e1d8b17fb9426a79606a0c140958809",
}

// image returns the image of an adapter: the pinned one, unless
// ADS_INTEROP_<ADAPTER>_IMAGE names another. The adapter otfabric has that one only, and
// require fails without it.
func image(adapter string) string {
	v, _ := interop.Image(adapter, images, os.Getenv)
	return v
}

// serverOf returns the adapter that serves where a test names one: the adapter otfabric in
// place of the .NET one when that is what was selected. The test is skipped when the
// selection has neither.
func serverOf(t testing.TB, adapter string) string {
	t.Helper()
	use, reason := chosen.Server(adapter, stand)
	if reason != "" {
		t.Skip(reason)
	}
	return use
}

// ownStand reports whether the adapter otfabric serves in place of the .NET one. It has none
// of the known deviations of that server, so the tests of them expect what is right instead.
func ownStand() bool { return !chosen.Has(stand) && chosen.Has(interop.Own) }

// clientOf skips a test whose client was not selected.
func clientOf(t testing.TB, adapter string) string {
	t.Helper()
	if reason := chosen.Client(adapter); reason != "" {
		t.Skip(reason)
	}
	return adapter
}

func docker(t testing.TB, args ...string) string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s%s", strings.Join(args, " "), err, out, &stderr)
	}
	return strings.TrimSpace(string(out))
}

// require fails without Docker or the images when INTEROP_REQUIRED is set, and
// skips otherwise.
func require(t *testing.T) {
	t.Helper()
	if chosenErr != nil {
		t.Fatal(chosenErr)
	}
	for _, a := range references {
		if _, err := interop.Image(a, images, os.Getenv); err != nil { // a selection without its image is a mistake, and no missing prerequisite
			t.Fatal(err)
		}
		if exec.Command("docker", "image", "inspect", image(a)).Run() == nil {
			continue
		}
		var out []byte
		err := errors.New("not pulled")
		for try := 0; try < 4 && err != nil; try++ { // GHCR is slow or limits the rate at times
			time.Sleep(time.Duration(try) * 5 * time.Second)
			out, err = exec.Command("docker", "pull", "-q", image(a)).CombinedOutput()
		}
		if err != nil {
			msg := fmt.Sprintf("image %s: %v: %s", image(a), err, out)
			if os.Getenv("INTEROP_REQUIRED") != "" {
				t.Fatal(msg)
			}
			t.Skip(msg)
		}
	}
}

func network(t *testing.T, subnet string) string {
	t.Helper()
	name := fmt.Sprintf("go-ads-interop-%d-%s", os.Getpid(), strings.Split(subnet, ".")[1])
	docker(t, "network", "create", "--subnet", subnet+"0/24", name)
	t.Cleanup(func() { docker(t, "network", "rm", name) })
	return name
}

func container(t *testing.T, args ...string) string {
	t.Helper()
	id := docker(t, append([]string{"run", "-d"}, args...)...)
	t.Cleanup(func() {
		if t.Failed() {
			log, _ := exec.Command("docker", "logs", id).CombinedOutput()
			t.Logf("container log:\n%s", log)
		}
		docker(t, "rm", "-f", id)
	})
	return id
}

func fixture(t *testing.T, name string) (interop.Fixture, []byte) {
	t.Helper()
	b := []byte(docker(t, "run", "--rm", image(chosen.Any(stand)), "print-fixture", name)) // every image has the fixtures
	f, err := interop.ParseFixture(b)
	if err != nil {
		t.Fatal(err)
	}
	return f, b
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timeout: ", what)
		}
	}
}

// logged returns the log of a container a moment after it is ok, or after 10 seconds. A client
// can have its answer before Docker has the line that the server wrote about it. The moment is
// for a line too many, so that a test can compare all lines.
func logged(t *testing.T, id string, ok func(log string) bool) string {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if ok(docker(t, "logs", id)) || time.Now().After(deadline) {
			time.Sleep(250 * time.Millisecond)
			return docker(t, "logs", id)
		}
	}
}

// has is for logged: the log has this text.
func has(text string) func(string) bool {
	return func(log string) bool { return strings.Contains(log, text) }
}

// TestInterop has one subtest for each direction. The tests with the reference
// server run one after the other, because it keeps one connection for an
// address. Every reference client has its own server and runs in parallel.
func TestInterop(t *testing.T) {
	require(t)
	testAll(t, lan{name: network(t, "10.214.0."), subnet: "10.214.0."})
}

// TestInteropSecure is TestInterop with Secure ADS, as far as the references have it.
func TestInteropSecure(t *testing.T) {
	require(t)
	net := lan{name: network(t, "10.215.0."), subnet: "10.215.0."}
	t.Run("shared CA", func(t *testing.T) {
		net.tls = newIdentities(t, net.subnet, false)
		testAll(t, net)
	})
	// The .NET server has no fingerprints, so here package server is on the other side.
	t.Run("fingerprint", func(t *testing.T) {
		net.tls = newIdentities(t, net.subnet, true)
		t.Run("target", func(t *testing.T) { t.Parallel(); testTarget(t, net) })
		f, raw := fixture(t, "baseline")
		t.Run("server", func(t *testing.T) { t.Parallel(); testServer(t, net, f, raw) })
		t.Run("login", func(t *testing.T) { t.Parallel(); testLogin(t, net, f, raw) })
	})
	t.Run("refusals", func(t *testing.T) { testRefusals(t, net) })
	t.Run("without", testWithout)
}

// TestInteropForwarded has a router of package server in between: the reference clients reach
// package server through it, and package client the reference servers. It proves that both
// ends accept what the router makes, and not that TwinCAT forwards in the same way.
func TestInteropForwarded(t *testing.T) {
	require(t)
	f, raw := fixture(t, "baseline")
	target, err := f.Addr()
	if err != nil {
		t.Fatal(err)
	}
	plain := lan{name: network(t, "10.216.0."), subnet: "10.216.0.", forwarded: true, raw: raw}
	secured := lan{name: network(t, "10.217.0."), subnet: "10.217.0.", forwarded: true, raw: raw}
	secured.tls = newIdentities(t, secured.subnet, false)
	t.Run("all", func(t *testing.T) { // before the networks go
		for name, net := range map[string]lan{"plain": plain, "secure": secured} {
			t.Run(name+" client", func(t *testing.T) { t.Parallel(); testClient(t, net, f, target) })
			t.Run(name+" server", func(t *testing.T) { t.Parallel(); testServer(t, net, f, raw) })
			t.Run(name+" types", func(t *testing.T) { t.Parallel(); testTypes(t, net) })
			t.Run(name+" files", func(t *testing.T) { t.Parallel(); testFiles(t, net, f, target, raw) })
		}
		t.Run("plain sum", func(t *testing.T) { t.Parallel(); testSum(t, plain, f, target) })
	})
}

func testAll(t *testing.T, net lan) {
	f, raw := fixture(t, "baseline")
	if len(f.Symbols) < 16 || len(f.Types) < 3 {
		t.Fatalf("the fixture has %d symbols and %d types", len(f.Symbols), len(f.Types))
	}
	target, err := f.Addr()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("client", func(t *testing.T) { t.Parallel(); testClient(t, net, f, target) })
	t.Run("server", func(t *testing.T) { t.Parallel(); testServer(t, net, f, raw) })
	if net.tls == nil { // UDP has no TLS, and no server with sum commands has Secure ADS: see testWithout
		t.Run("sum", func(t *testing.T) { t.Parallel(); testSum(t, net, f, target) })
		t.Run("udp", func(t *testing.T) { t.Parallel(); testUDP(t, net, f, target, raw) })
		t.Run("local", func(t *testing.T) { t.Parallel(); testLocal(t, net) })
	}
	t.Run("methods", func(t *testing.T) { t.Parallel(); testMethods(t, net) })
	t.Run("declarations", func(t *testing.T) { t.Parallel(); testDeclarations(t, net) })
	t.Run("UTF-8", func(t *testing.T) { t.Parallel(); testUTF8(t, net) })
	t.Run("types", func(t *testing.T) { t.Parallel(); testTypes(t, net) })
	t.Run("shapes", func(t *testing.T) { t.Parallel(); testShapes(t, net) })
	t.Run("project", func(t *testing.T) { t.Parallel(); testProject(t, net) })
	t.Run("files", func(t *testing.T) { t.Parallel(); testFiles(t, net, f, target, raw) })
	t.Run("transactions", func(t *testing.T) { t.Parallel(); testTransactions(t, net) })
	t.Run("services", func(t *testing.T) { t.Parallel(); testServices(t, net, raw, target) })
	t.Run("no services", func(t *testing.T) { t.Parallel(); testNoServices(t, net, raw, target) })
}

type capabilities struct {
	Client []string                                       `json:"clientOperations"`
	Secure *struct{ Client, Server, TestTarget []string } `json:"secureAds"`
}

func capabilitiesOf(t *testing.T, adapter string) (c capabilities) {
	t.Helper()
	doc := docker(t, "run", "--rm", image(adapter), "print-capabilities")
	if err := json.Unmarshal([]byte(doc), &c); err != nil {
		t.Fatalf("capabilities %s, %v", doc, err)
	}
	return c
}

// testUDP runs package discovery in both directions: its functions against the
// server of ads-rs, and three reference clients against its Responder. The
// servers have the user Administrator with the password 1.
func testUDP(t *testing.T, net lan, f interop.Fixture, target ams.Addr, raw []byte) {
	v := f.DeviceVersion
	t.Run("client", func(t *testing.T) {
		t.Parallel()
		id := container(t, "--network", net.name, "--ip", net.subnet+"13", "-p", "127.0.0.1::48899/udp", image(clientOf(t, "ads-rs")), "server")
		eventually(t, "the server is healthy", func() bool { return docker(t, "inspect", "-f", "{{.State.Health.Status}}", id) == "healthy" })
		address := docker(t, "port", id, "48899/udp")
		ctx := t.Context()
		d, err := discovery.Identify(ctx, address)
		if err != nil || d.Addr.NetID != target.NetID || d.Name != f.DeviceName || d.Version != (discovery.Version{Major: v.Major, Minor: v.Minor, Build: v.Build}) {
			t.Errorf("%+v, %v", d, err)
		}
		route := discovery.Route{Name: "me", NetID: ams.NetID{192, 0, 2, 32, 1, 1}, Address: "192.0.2.32", UserName: "Administrator", Password: "1"}
		if err := discovery.AddRoute(ctx, address, route, discovery.InsecureSendPasswordInClear()); err != nil {
			t.Error(err)
		}
		route.Password = "wrong"
		if err := discovery.AddRoute(ctx, address, route, discovery.InsecureSendPasswordInClear()); !errors.Is(err, adscodec.CodeInvalidAccess) {
			t.Error(err)
		}
	})
	t.Run("server", func(t *testing.T) {
		t.Parallel()
		args := serverArgs(t, net, raw)
		for i, adapter := range []string{"adslib", "ads-rs", "ads-async"} {
			t.Run(adapter, func(t *testing.T) {
				t.Parallel()
				host, local := fmt.Sprintf("%s%d", net.subnet, 50+i), fmt.Sprintf("192.0.2.%d.1.1", 60+i)
				id := container(t, append(append([]string{"--ip", host}, args...), "-udp", ":48899")...)
				eventually(t, "the server runs", func() bool { return docker(t, "inspect", "-f", "{{.State.Running}}", id) == "true" })
				run := func(op string, flags ...string) string {
					cmd := exec.Command("docker", append([]string{"run", "--rm", "--network", net.name, "--ip", fmt.Sprintf("%s%d", net.subnet, 60+i), image(adapter), "client", op,
						"--host", host, "--target-netid", f.NetID, "--target-port", fmt.Sprint(f.Port), "--local-netid", local}, flags...)...)
					out, _ := cmd.Output()
					var a answer
					if err := json.Unmarshal(out, &a); err != nil {
						t.Fatalf("%s: %q, %v", op, out, err)
					}
					if a.OK {
						return string(a.Result)
					}
					if a.Error.ADSError != nil {
						return fmt.Sprint(a.Error.Code, " ", *a.Error.ADSError)
					}
					return a.Error.Code
				}
				// What the library does not tell is null.
				name, version := fmt.Sprintf("%q", f.DeviceName), "null"
				switch adapter {
				case "adslib":
					name = "null"
				case "ads-rs":
					version = fmt.Sprintf(`{"build":%d,"major":%d,"minor":%d}`, v.Build, v.Major, v.Minor)
				}
				var got, want map[string]any
				identity := run("identify")
				if err := errors.Join(json.Unmarshal([]byte(identity), &got), json.Unmarshal(fmt.Appendf(nil, `{"netId":%q,"name":%s,"version":%s}`, f.NetID, name, version), &want)); err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("identify: %s, want %v (%v)", identity, want, err)
				}
				add := []string{"--route-name", "me", "--route-address", fmt.Sprintf("%s%d", net.subnet, 60+i), "--username", "Administrator", "--password"}
				if got := run("add-route", append(add, "1")...); got != "{}" {
					t.Errorf("add-route: %s", got)
				}
				refusal := fmt.Sprint("ads-error ", int(adscodec.CodeInvalidAccess))
				if adapter == "ads-async" { // it knows only the malformed answer of devices, see LIMITATIONS.md
					refusal = "timeout"
				}
				if got := run("add-route", append(add, "wrong")...); got != refusal {
					t.Errorf("add-route with a wrong password: %s, want %s", got, refusal)
				}
				// The server got the route as the client was told to send it.
				if want := fmt.Sprintf(`route "me" to %s at "%s%d", user "Administrator", temporary false`, local, net.subnet, 60+i); !has(want)(logged(t, id, has(want))) {
					t.Errorf("the server did not log %s", want)
				}
			})
		}
	})
}

// testClient runs package client against the ADS server of Beckhoff's .NET
// packages. The host reaches it from the gateway address of the network.
// dialAnd is a dialer that tells about each connection.
func dialAnd(made func(io.Closer)) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := new(net.Dialer).DialContext(ctx, network, address)
		if err == nil {
			made(c)
		}
		return c, err
	}
}

func testClient(t *testing.T, net lan, f interop.Fixture, target ams.Addr) {
	local := ams.Addr{NetID: ams.NetID{192, 0, 2, 30, 1, 1}, Port: 33000}
	id := net.serve(t, net.subnet+"10", "beckhoff-dotnet", "--route", local.NetID.String()+"="+net.subnet+"1")
	address := net.address(t, id)

	connect := func(t *testing.T, opts ...client.Option) (*client.Client, *client.Device, context.Context) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		var c *client.Client
		// The router of the server has one connection for an AMS address. Until
		// it has noticed the end of the last one, answers go there.
		eventually(t, "the server answers", func() bool {
			var err error
			if c, err = client.Dial(ctx, address, net.options(append([]client.Option{client.WithLocalAddr(local)}, opts...)...)...); err != nil {
				return false
			}
			once, stop := context.WithTimeout(ctx, time.Second)
			defer stop()
			if _, err = c.Device(target).State(once); err != nil {
				_ = c.Close()
			}
			return err == nil
		})
		t.Cleanup(func() { _ = c.Close(); cancel() })
		return c, c.Device(target), ctx
	}

	t.Run("requests", func(t *testing.T) {
		c, d, ctx := connect(t)
		v := f.DeviceVersion
		if i, err := d.Info(ctx); err != nil || i != (adscodec.DeviceInfo{Name: f.DeviceName, Major: v.Major, Minor: v.Minor, Build: v.Build}) {
			t.Errorf("info %+v, %v", i, err)
		}
		if s, err := d.State(ctx); err != nil || uint16(s.ADS) != f.ADSState || s.Device != f.DeviceState {
			t.Errorf("state %+v, %v", s, err)
		}
		symbols, err := d.Symbols(ctx)
		if err != nil {
			t.Fatal(err)
		}
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// The reference is no TwinCAT 3 runtime, and says so with a code the
		// client takes for that.
		if r := types.Revision(); r.HasOnlineChanges || r.HasTimestamp {
			t.Errorf("revision: %v", r)
		}
		if name, ok := types.EnumName("E_Color", 3); !ok || name != "Green" {
			t.Errorf("E_Color 3 is %q", name)
		}
		listed := map[string]adscodec.Symbol{}
		for _, s := range symbols {
			listed[strings.ToLower(s.Name)] = s
		}
		for _, s := range f.Symbols {
			t.Run(s.Name, func(t *testing.T) {
				want, err := f.Data(s)
				if err != nil {
					t.Fatal(err)
				}
				entry := listed[strings.ToLower(s.Name)]
				if int(entry.Size) != len(want) || !strings.EqualFold(entry.Type, s.Type) {
					t.Errorf("listed as %+v", entry)
				}
				h, err := d.Open(ctx, s.Name)
				if err != nil {
					t.Fatal(err)
				}
				if got, err := h.Read(ctx); err != nil || !bytes.Equal(got, want) {
					t.Errorf("by handle %x, %v; want %x", got, err, want)
				}
				typed, err := client.Open[any](ctx, types, s.Name)
				if err != nil {
					t.Fatal(err)
				}
				if value, err := typed.Read(ctx); err != nil || !reflect.DeepEqual(value, s.Value) {
					t.Errorf("value %#v, %v; want %#v", value, err, s.Value)
				}
				if typed.Revision().HasOnlineChanges {
					t.Error("the reference has a counter of online changes")
				}
				if err := typed.Close(ctx); err != nil {
					t.Error(err)
				}
				if value, err := client.Read[any](ctx, d, s.Name); err != nil || !reflect.DeepEqual(value, s.Value) {
					t.Errorf("value %v, %v", value, err)
				}
				if got, err := d.Read(ctx, entry.Group, entry.Offset, len(want)); err != nil || !bytes.Equal(got, want) {
					t.Errorf("by address %x, %v; want %x", got, err, want)
				}
				if err := h.Close(ctx); err != nil {
					t.Error(err)
				}
			})
		}
		if err := client.Write[any](ctx, d, "Main.scratchDint", -123456); err != nil {
			t.Error(err)
		}
		if got, err := client.Read[any](ctx, d, "Main.scratchDint"); err != nil || got != int64(-123456) {
			t.Error(got, err)
		}
		if err := client.Write[any](ctx, d, "Main.scratchString", "caf\u00e9"); err != nil {
			t.Error(err)
		}
		if got, err := client.Read[any](ctx, d, "Main.scratchString"); err != nil || got != "caf\u00e9" {
			t.Error(got, err)
		}
		// Structures, arrays and enumerations are written and read back.
		for name, v := range map[string]any{
			"Main.struct1": map[string]any{"flag": false, "count": int64(-5), "ratio": 0.5}, "Main.array1": []any{int64(5), int64(4), int64(3), int64(2), int64(-1)}, "Main.enum1": int64(2),
		} {
			before, err := client.Read[any](ctx, types, name)
			if err != nil {
				t.Error(err)
			}
			for _, v := range []any{v, before} {
				if err := client.Write[any](ctx, types, name, v); err != nil {
					t.Error(err)
				}
				if got, err := client.Read[any](ctx, types, name); err != nil || !reflect.DeepEqual(got, v) {
					t.Errorf("%s: %v, %v; want %v", name, got, err, v)
				}
			}
			h, err := client.Open[any](ctx, types, name)
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range []any{v, before} {
				if err := h.Write(ctx, v); err != nil {
					t.Error(err)
				}
				if got, err := h.Read(ctx); err != nil || !reflect.DeepEqual(got, v) {
					t.Errorf("%s with one handle: %v, %v; want %v", name, got, err, v)
				}
			}
			if err := h.Close(ctx); err != nil {
				t.Error(err)
			}
		}
		if err := types.Check(ctx); err != nil {
			t.Error(err)
		}
		// Parts of a structure and an array have names of their own.
		for name, want := range map[string]int64{"Main.struct1.count": 77, "Main.array1[1]": -2} {
			if v, err := client.Read[any](ctx, d, name); err != nil || v != want {
				t.Errorf("%s: %v, %v", name, v, err)
			}
		}
		e := listed["main.scratchdint"]
		if err := d.Write(ctx, e.Group, e.Offset, []byte{1, 2, 3, 4}); err != nil {
			t.Error(err)
		}
		if got, err := d.Read(ctx, e.Group, e.Offset, 4); err != nil || !bytes.Equal(got, []byte{1, 2, 3, 4}) {
			t.Error(got, err)
		}
		if _, err := d.Open(ctx, "Main.nope"); !errors.Is(err, adscodec.CodeSymbolNotFound) {
			t.Error(err)
		}
		if _, err := c.Device(ams.Addr{NetID: target.NetID, Port: target.Port + 1}).State(ctx); err == nil || !errors.Is(err, adscodec.CodeTargetPortNotFound) {
			t.Logf("a port that does not exist: %v", err) // what a router does is not specified here
		}
		// The .NET server has no sum commands.
		sum, err := d.SumRead(ctx, []adscodec.ReadRequest{{Group: e.Group, Offset: e.Offset, Length: 4}})
		if ownStand() {
			if err != nil || len(sum) != 1 || sum[0].Code != 0 || !bytes.Equal(sum[0].Data, []byte{1, 2, 3, 4}) {
				t.Errorf("%+v, %v", sum, err)
			}
		} else if !errors.Is(err, adscodec.CodeServiceNotSupported) {
			t.Error(err)
		}
		if s := c.Stats(); s.Malformed != 0 || s.Handles != 0 {
			t.Errorf("%+v", s)
		}
	})

	// The .NET server says a wrong length in a notification, and a client without the
	// option for it takes none of its samples. That of this module has no such error.
	watch := func(t *testing.T, opts ...client.Option) (*client.Client, chan client.Sample) {
		c, d, ctx := connect(t, opts...)
		h, err := d.Open(ctx, "Main.watched")
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan client.Sample, 10)
		sub, err := h.Subscribe(ctx, client.SubscribeRequest{Cycle: 20 * time.Millisecond}, func(s client.Sample) { got <- s })
		if err != nil {
			t.Fatal(err)
		}
		data := make([]byte, h.Symbol().Size)
		data[0] = 0x5A + byte(len(opts)) // another value for each of the two tests
		// The first sample has to be there before the value changes.
		if len(opts) > 0 || ownStand() {
			select {
			case <-got:
			case <-ctx.Done():
				t.Fatal("no first sample")
			}
		} else {
			eventually(t, "a malformed notification", func() bool { return c.Stats().Malformed >= 1 })
		}
		if err := h.Write(ctx, data); err != nil {
			t.Fatal(err)
		}
		if len(opts) > 0 || ownStand() {
			select {
			case s := <-got:
				if !bytes.Equal(s.Data, data) || time.Since(s.Time).Abs() > time.Hour {
					t.Errorf("%+v, want %x", s, data)
				}
			case <-ctx.Done():
				t.Error("no sample")
			}
		} else {
			eventually(t, "malformed notifications", func() bool { return c.Stats().Malformed >= 2 })
		}
		if err := sub.Unsubscribe(ctx); err != nil {
			t.Error(err)
		}
		return c, got
	}
	// The known deviation of this server, with and without the option.
	t.Run("snapshot", func(t *testing.T) {
		_, d, ctx := connect(t, client.WithSingleRequests()) // it has no sum commands
		testSnapshot(ctx, t, d, map[string]any{"Main.dint1": 5, "Main.string1": "changed", "Main.array1": []any{1, 2, 3, 4, 5}, "Main.lreal1": 0.25})
	})
	t.Run("notifications/strict", func(t *testing.T) {
		if net.forwarded {
			t.Skip("the router makes the length of a notification what is published")
		}
		if c, got := watch(t); len(got) != 0 || c.Stats().Compatibility != 0 || c.Err() != nil {
			t.Errorf("%d samples, %+v, %v", len(got), c.Stats(), c.Err())
		}
	})
	t.Run("shutdown", func(t *testing.T) {
		c, d, ctx := connect(t, client.WithCompatibility(client.DotNetNotificationLength))
		h, err := d.Open(ctx, "Main.watched")
		if err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if _, err := h.Subscribe(ctx, client.SubscribeRequest{}, func(client.Sample) {}); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Shutdown(ctx); err != nil { // the server confirmed each removal
			t.Error(err)
		}
	})
	t.Run("requests at a time", func(t *testing.T) {
		c, d, ctx := connect(t)
		var g sync.WaitGroup
		for _, s := range f.Symbols {
			want, err := f.Data(s)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(s.Name, "Main.scratch") || s.Name == "Main.watched" {
				continue // other tests write them
			}
			g.Go(func() {
				for range 20 {
					if got, err := d.ReadByName(ctx, s.Name, len(want)); err != nil || !bytes.Equal(got, want) {
						t.Errorf("%s: %x, %v; want %x", s.Name, got, err, want)
						return
					}
				}
			})
		}
		g.Wait()
		if s := c.Stats(); s.Malformed != 0 || s.Unmatched != 0 {
			t.Errorf("%+v", s)
		}
		all, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		want, _ := all.Lookup("E_Color")
		if got, err := d.Type(ctx, "E_Color"); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("one type: %+v, %v; want %+v", got, err, want)
		}
	})
	t.Run("several subscriptions", func(t *testing.T) {
		c, d, ctx := connect(t, client.WithCompatibility(client.DotNetNotificationLength))
		cyclic := client.SubscribeRequest{Mode: adscodec.TransCyclic, Cycle: 20 * time.Millisecond}
		names := []string{"Main.struct1", "Main.array1", "Main.enum1"}
		var subs []*client.Subscription
		var counts [3]atomic.Int64
		for i, name := range names {
			h, err := d.Open(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			want, err := h.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			sub, err := h.Subscribe(ctx, cyclic, func(s client.Sample) {
				if !bytes.Equal(s.Data, want) {
					t.Errorf("%s: %x, want %x", name, s.Data, want)
				}
				counts[i].Add(1)
			})
			if err != nil {
				t.Fatal(err)
			}
			subs = append(subs, sub)
		}
		eventually(t, "every subscription has samples", func() bool { return counts[0].Load() > 2 && counts[1].Load() > 2 && counts[2].Load() > 2 })
		// The end of one does not end the others.
		if err := errors.Join(subs[1].Unsubscribe(ctx), subs[1].Wait(ctx)); err != nil {
			t.Error(err)
		}
		ended, first, last := counts[1].Load(), counts[0].Load(), counts[2].Load()
		eventually(t, "the others go on", func() bool { return counts[0].Load() > first+5 && counts[2].Load() > last+5 })
		if n := counts[1].Load(); n != ended || c.Err() != nil {
			t.Errorf("%d samples after the end, %v", n-ended, c.Err())
		}
	})
	t.Run("session", func(t *testing.T) {
		probe, _, ctx := connect(t)
		_ = probe.Close() // the server has one connection for a NetID
		var mu sync.Mutex
		var conn io.Closer
		s, err := client.DialSession(ctx, address, client.Reconnect{MinWait: 200 * time.Millisecond}, net.options(client.WithLocalAddr(ams.Addr{NetID: local.NetID, Port: 33001}),
			client.WithCompatibility(client.DotNetNotificationLength), client.WithDialer(dialAnd(func(c io.Closer) {
				mu.Lock()
				defer mu.Unlock()
				conn = c
			})))...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		updates := make(chan client.Update, 1000)
		// Not the variable of the other tests: while the server has a subscription of
		// a connection before, it sends the samples of all that have its variable.
		want, err := f.Data(symbolOf(t, f, "Main.int1"))
		if err != nil {
			t.Fatal(err)
		}
		var u *client.SessionSubscription
		eventually(t, "the server answers", func() bool {
			once, stop := context.WithTimeout(ctx, time.Second)
			defer stop()
			c, err := s.WaitClient(once)
			if err != nil {
				return false
			}
			_, err = c.Device(target).State(once)
			return err == nil
		})
		if u, err = s.Subscribe(ctx, target, "Main.int1", client.SubscribeRequest{Mode: adscodec.TransCyclic, Cycle: 50 * time.Millisecond}, func(got client.Update) { updates <- got }); err != nil {
			t.Fatal(err)
		}
		// A structure comes back when its definition, read from the server each time, is
		// the same.
		var gaps, after atomic.Int64
		structure, err := s.Subscribe(ctx, target, "Main.struct1", client.SubscribeRequest{Mode: adscodec.TransCyclic, Cycle: 50 * time.Millisecond}, func(got client.Update) {
			if got.Gap != nil {
				gaps.Add(1)
				after.Store(0)
			} else {
				after.Add(1)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		next := func(what string) client.Update {
			t.Helper()
			select {
			case got := <-updates:
				return got
			case <-time.After(20 * time.Second):
				t.Fatalf("no %s: %v", what, u.Err())
				return client.Update{}
			}
		}
		// Both are interrupted each time. The structure takes more requests to come back.
		back := func(interruptions int64) {
			t.Helper()
			eventually(t, "the structure is back", func() bool {
				return structure.Err() != nil || gaps.Load() == interruptions && after.Load() > 0
			})
			if structure.Err() != nil {
				t.Fatal(structure.Err())
			}
		}
		for i := range int64(3) {
			back(i)
			for range 3 {
				if got := next("sample"); got.Gap != nil || !bytes.Equal(got.Sample.Data, want) {
					t.Fatalf("%+v", got)
				}
			}
			mu.Lock()
			_ = conn.Close()
			mu.Unlock()
			got := next("gap")
			for ; got.Gap == nil; got = next("gap") {
			}
			if !errors.Is(got.Gap.Reason, client.ErrConnectionLost) {
				t.Errorf("%+v", got.Gap)
			}
		}
		if got := next("sample"); got.Gap != nil {
			t.Errorf("a second gap: %+v", got.Gap)
		}
		c, err := s.WaitClient(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// The .NET server keeps the subscriptions of the connections before. Their samples
		// arrive on the new one, and are dropped.
		// A router in between has ended them, and so has the server of this module.
		if !net.forwarded && !ownStand() {
			eventually(t, "a sample of an old subscription", func() bool { return c.Stats().Unmatched > 0 })
		}
		back(3)
		if st := s.Stats(); st.Connections < 4 || st.Subscriptions != 2 || st.Total.Requests <= c.Stats().Requests {
			t.Errorf("%+v", st)
		}
		if st := structure.Stats(); st.Gaps != 3 || st.Subscribed != 4 || st.Samples < 4 || st.Lost != 0 {
			t.Errorf("%+v", st)
		}
		if err := s.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	t.Run("notifications/compatible", func(t *testing.T) {
		if c, _ := watch(t, client.WithCompatibility(client.DotNetNotificationLength)); (c.Stats().Compatibility < 2) != (net.forwarded || ownStand()) || c.Stats().Malformed != 0 {
			t.Errorf("%+v", c.Stats())
		}
	})
}

// testSum runs the sum commands of package client against the servers that have
// them: ads-async has 0xF080, ads-rs the others and 0xF083.
func testSum(t *testing.T, net lan, f interop.Fixture, target ams.Addr) {
	serve := func(t *testing.T, adapter string, n int) (*client.Client, *client.Device, context.Context) {
		t.Helper()
		local := ams.Addr{NetID: ams.NetID{192, 0, 2, 31, 1, 1}, Port: 33000}
		id := net.serve(t, fmt.Sprint(net.subnet, n), adapter, "--route", local.NetID.String()+"="+net.subnet+"1")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		c, err := client.Dial(ctx, net.address(t, id), net.options(client.WithLocalAddr(local))...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close(); <-c.Done(); cancel() })
		return c, c.Device(target), ctx
	}
	valid := func(t *testing.T, c *client.Client) {
		t.Helper()
		if s := c.Stats(); s.Malformed != 0 || c.Err() != nil {
			t.Errorf("%+v, %v", s, c.Err())
		}
	}
	t.Run("ads-async", func(t *testing.T) {
		t.Parallel()
		c, d, ctx := serve(t, "ads-async", 11)
		var items []adscodec.ReadRequest
		var want [][]byte
		for _, s := range f.Symbols {
			if strings.HasPrefix(strings.ToUpper(s.Type), "WSTRING") {
				continue // the server does not have it
			}
			data, err := f.Data(s)
			if err != nil {
				t.Fatal(err)
			}
			e, err := d.Symbol(ctx, s.Name)
			if err != nil || int(e.Size) != len(data) {
				t.Fatalf("%s: %+v, %v", s.Name, e, err)
			}
			items, want = append(items, adscodec.ReadRequest{Group: e.Group, Offset: e.Offset, Length: e.Size}), append(want, data)
		}
		got, err := d.SumRead(ctx, items)
		if err != nil || len(got) != len(items) || len(got) < 10 {
			t.Fatalf("%d of %d results, %v", len(got), len(items), err)
		}
		for i, r := range got {
			if r.Err() != nil || !bytes.Equal(r.Data, want[i]) {
				t.Errorf("item %d: %x, %v; want %x", i, r.Data, r.Err(), want[i])
			}
		}
		// It answers the whole command with the error of an item.
		var code adscodec.ReturnCode
		if got, err := d.SumRead(ctx, append(items, adscodec.ReadRequest{Group: 1, Length: 2})); !errors.As(err, &code) || got != nil {
			t.Error(got, err)
		}
		valid(t, c)
	})
	// Written by others than ads-async. It gives no answer at all for an item
	// that it does not have.
	t.Run("pyads", func(t *testing.T) {
		t.Parallel()
		c, d, ctx := serve(t, "pyads", 16)
		entry := func(name string) adscodec.Symbol {
			i := slices.IndexFunc(f.Symbols, func(s interop.Symbol) bool { return s.Name == name })
			data, err := f.Data(f.Symbols[i])
			if err != nil {
				t.Fatal(err)
			}
			// Its entry has a blank where the null of a string belongs.
			if e, err := d.Symbol(ctx, name); !errors.Is(err, adscodec.ErrMalformed) {
				t.Errorf("symbol %s: %+v, %v", name, e, err)
			}
			b, err := d.ReadWrite(ctx, adscodec.GroupInfoByNameEx, 0, 256, append([]byte(name), 0))
			if err != nil || len(b) < 30 {
				t.Fatalf("%s: %x, %v", name, b, err)
			}
			return adscodec.Symbol{Group: binary.LittleEndian.Uint32(b[4:]), Offset: binary.LittleEndian.Uint32(b[8:]), Size: uint32(len(data))}
		}
		a, b := entry("Main.scratchDint"), entry("Main.scratchString")
		text := append([]byte("caf\xe9"), make([]byte, b.Size-4)...)
		wrote, err := d.SumWrite(ctx, []adscodec.WriteRequest{{Group: a.Group, Offset: a.Offset, Data: []byte{1, 2, 3, 4}}, {Group: b.Group, Offset: b.Offset, Data: text}})
		if err != nil || len(wrote) != 2 || wrote[0].Err() != nil || wrote[1].Err() != nil {
			t.Errorf("sum write: %v, %v", wrote, err)
		}
		got, err := d.SumRead(ctx, []adscodec.ReadRequest{{Group: b.Group, Offset: b.Offset, Length: b.Size}, {Group: a.Group, Offset: a.Offset, Length: a.Size}})
		if err != nil || len(got) != 2 || !bytes.Equal(got[0].Data, text) || !bytes.Equal(got[1].Data, []byte{1, 2, 3, 4}) {
			t.Errorf("sum read: %v, %v", got, err)
		}
		if err := d.WriteControl(ctx, adscodec.State(6), 0, nil); err != nil {
			t.Error(err)
		}
		if got := c.Stats(); got.Malformed != 2 || got.Unmatched != 0 { // the two entries
			t.Errorf("%+v", got)
		}
	})
	t.Run("ads-rs", func(t *testing.T) {
		t.Parallel()
		c, d, ctx := serve(t, "ads-rs", 12)
		const group = 0x4020
		got, err := d.SumWrite(ctx, []adscodec.WriteRequest{{Group: group, Offset: 40, Data: []byte{1, 2, 3}}, {Group: 1, Data: []byte{9}}, {Group: group, Offset: 50, Data: []byte{4}}})
		if err != nil || len(got) != 3 || got[0].Err() != nil || got[1].Code != adscodec.CodeInvalidIndexGroup || got[2].Err() != nil {
			t.Errorf("sum write: %v, %v", got, err)
		}
		for offset, want := range map[uint32][]byte{40: {1, 2, 3}, 50: {4}} {
			if got, err := d.Read(ctx, group, offset, len(want)); err != nil || !bytes.Equal(got, want) {
				t.Errorf("after the sum write: %x, %v; want %x", got, err, want)
			}
		}
		// Its only symbol; an answer has no bytes of the items that failed.
		handle := adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("SYMBOL")}
		unknown := handle
		unknown.Data = []byte("NOPE")
		got, err = d.SumReadWrite(ctx, []adscodec.ReadWriteRequest{handle, unknown, {Group: 1, ReadLength: 2, Data: []byte{0}}, handle})
		first, second := []byte{77, 0, 0, 0}, []byte{77, 0, 0, 0}
		if net.forwarded { // a router in between gives its own numbers, and each once
			first, second = []byte{1, 0, 0, 0}, []byte{2, 0, 0, 0}
		}
		if err != nil || len(got) != 4 || !bytes.Equal(got[0].Data, first) || got[1].Code != adscodec.CodeSymbolNotFound || got[2].Code != adscodec.CodeInvalidIndexGroup || !bytes.Equal(got[3].Data, second) {
			t.Errorf("sum read-write: %v, %v", got, err)
		}
		// What SumWriteHandles sends, but for the name: this server wants it without
		// a terminator, and has no entry for the symbol. It takes the handle to
		// release from the index offset, which is not where Beckhoff has it.
		number := binary.LittleEndian.Uint32(got[0].Data)
		wrote, err := d.SumWrite(ctx, []adscodec.WriteRequest{{Group: adscodec.GroupValueByHandle, Offset: number, Data: []byte{6, 7, 8, 9}}, {Group: adscodec.GroupValueByHandle, Offset: number + 2, Data: []byte{0}}, {Group: adscodec.GroupValueByHandle, Offset: number, Data: []byte{5}}})
		if err != nil || len(wrote) != 3 || wrote[0].Err() != nil || wrote[1].Code != adscodec.CodeSymbolNotFound || wrote[2].Err() != nil {
			t.Errorf("sum write by handle: %v, %v", wrote, err)
		}
		if got, err := d.Read(ctx, adscodec.GroupValueByHandle, number, 4); err != nil || !bytes.Equal(got, []byte{5, 7, 8, 9}) {
			t.Errorf("after the sum write by handle: %x, %v", got, err)
		}
		if err := d.WriteControl(ctx, adscodec.State(6), 3, nil); err != nil {
			t.Error(err)
		}
		if s, err := d.State(ctx); err != nil || s != (adscodec.DeviceState{ADS: 6, Device: 3}) {
			t.Errorf("after a WriteControl: %+v, %v", s, err)
		}
		if _, err := d.SumRead(ctx, []adscodec.ReadRequest{{Group: group, Length: 1}}); !errors.Is(err, adscodec.CodeInvalidIndexGroup) {
			t.Error("the server has a sum read now, test it:", err)
		}
		// But it has 0xF083, with the length of each item.
		items := []adscodec.ReadRequest{{Group: group, Offset: 40, Length: 3}, {Group: 1, Length: 2}, {Group: group, Offset: 40, Length: 1}}
		if got, err := d.SumReadEx(ctx, items); err != nil || len(got) != 3 || !bytes.Equal(got[0].Data, []byte{1, 2, 3}) || got[1].Code != adscodec.CodeInvalidIndexGroup || !bytes.Equal(got[2].Data, []byte{1}) {
			t.Errorf("sum read with lengths: %v, %v", got, err)
		}
		valid(t, c)
	})
}

// peerOf runs the client of an adapter against a server of this module with a fixture,
// or with symbols that it does not have, and returns what one command answers.
func peerOf(t *testing.T, net lan, adapter, name string, host, from int, flags ...string) func(name string, args ...string) answer {
	t.Helper()
	f, raw := fixture(t, name)
	at, client := fmt.Sprintf("%s%d", net.subnet, host), fmt.Sprintf("%s%d", net.subnet, from)
	local := fmt.Sprintf("192.0.2.%d.1.1", from)
	id := container(t, slices.Concat([]string{"--ip", at}, serverArgs(t, net, raw), []string{"-dotnet", "-route", local + "=" + client}, flags)...)
	eventually(t, "the server runs", func() bool { return docker(t, "inspect", "-f", "{{.State.Running}}", id) == "true" })
	return func(name string, args ...string) (a answer) {
		t.Helper()
		cmd := exec.Command("docker", slices.Concat([]string{"run", "--rm"}, net.at(client), []string{image(adapter), "client", name,
			"--host", at, "--target-netid", f.NetID, "--target-port", fmt.Sprint(f.Port), "--local-netid", local}, args, net.clientFlags())...)
		out, _ := cmd.Output()
		if err := json.Unmarshal(out, &a); err != nil {
			t.Fatalf("%s %q: %q, %v", name, args, out, err)
		}
		return a
	}
}

// reads checks what a client makes of symbols.
func reads(t *testing.T, client func(name string, args ...string) answer, prefix string, want map[string]string) {
	t.Helper()
	for name, text := range want {
		a := client("read-value", "--symbol", prefix+name)
		var got struct{ Value any }
		_ = json.Unmarshal(a.Result, &got)
		var value any
		if err := json.Unmarshal([]byte(text), &value); err != nil {
			t.Fatal(err)
		}
		if !a.OK || !reflect.DeepEqual(got.Value, value) {
			t.Errorf("%s: %s, %+v; want %s", name, a.Result, a.Error, text)
		}
	}
}

// testDeclarations has two clients decode values of package server whose meaning
// is not in the type alone. Where they differ from this module, the text says so.
func testDeclarations(t *testing.T, net lan) {
	for i, adapter := range net.only(t, []string{"beckhoff-dotnet", "ads-client"}, secureClients) {
		t.Run(adapter, func(t *testing.T) {
			t.Parallel()
			want := map[string]string{
				"text": `"€"`, "plain": `"é"`, "texts": `{"text":"€","plain":"é"}`, "holder": `{"list":["€","€"]}`, "list": `["€","€"]`,
				// Only the type has the attribute. Both read Latin-1, and this module
				// refuses to guess.
				"alias": `"\u00e2\u201a\u00ac"`,
				"all":   `{"a":1,"b":2}`, "own": `{"a":1,"b":2}`,
				"samples": `[1,2,3,4]`,
				"range":   `3`, "block": `{"a":1,"b":2}`,
				"p^": `{"a":3,"b":4}`, "links.p^": `{"a":3,"b":4}`, "p^.b": `4`, "r": `{"a":3,"b":4}`, "links.r": `{"a":3,"b":4}`,
			}
			if adapter == "ads-client" {
				want["list"] = `["\u00e2\u201a\u00ac","\u00e2\u201a\u00ac"]` // it does not give the encoding to the elements
			} else {
				want["samples[T4]"] = `9`
				want["holds"], want["holds.v"] = `{"n":7,"v":"abc"}`, `"abc"`
				want["own"] = `{"b":2}` // its members without those of the base, which the library has in another list
			}
			client := peerOf(t, net, adapter, "baseline", 100+i, 102+i, "-declarations")
			reads(t, client, "Declared.", want)
			// What a client writes behind a pointer is in the target. A device does not check
			// the bounds of a subrange, as the tests of ads-client expect.
			for name, value := range map[string]string{"p^.b": "40", "r.a": "30", "range": "9"} {
				a := client("write-value", "--symbol", "Declared."+name, "--value", value)
				if name == "range" && adapter == "beckhoff-dotnet" { // the adapter converts no value to a subrange, and sends nothing
					if a.OK || !strings.Contains(a.Error.Message, "has no class for a value") {
						t.Errorf("write range: %s", a)
					}
					value = "3"
				} else if !a.OK {
					t.Errorf("write %s: %+v", name, a.Error)
				}
				if name == "range" {
					reads(t, client, "Declared.", map[string]string{name: value})
				}
			}
			reads(t, client, "Declared.", map[string]string{"moved": `{"a":30,"b":40}`})
			if adapter == "beckhoff-dotnet" { // the other one has no VARIANT
				if a := client("write-value", "--symbol", "Declared.holds.v", "--value", `{"type":"STRING(9)","value":"xy"}`); !a.OK {
					t.Errorf("write a VARIANT in a structure: %s", a)
				}
				reads(t, client, "Declared.", map[string]string{"holds.v": `"xy"`})
			}
		})
	}
}

// testUTF8 has two clients read and write the text of a program whose project makes
// every STRING UTF-8, as the server says in its upload information. Neither gets it
// right here. The one of Beckhoff looks at the flag, but too late for the symbols of the
// first loader on a connection, and the adapter has no other: with a second loader, or
// after a look at AdsClient.DefaultValueEncoding, it reads the text (tried by hand).
func testUTF8(t *testing.T, net lan) {
	for i, adapter := range net.only(t, []string{"beckhoff-dotnet", "ads-client"}, secureClients) {
		t.Run(adapter, func(t *testing.T) {
			t.Parallel()
			client := peerOf(t, net, adapter, "baseline", 104+i, 106+i, "-utf8")
			if a := client("write-value", "--symbol", "Text.scratch", "--value", `"\u00e9"`); !a.OK {
				t.Errorf("write: %+v", a.Error)
			}
			text, wrote := `"\u20ac\u00e9"`, `"c3a9000000000000"`
			if adapter == "ads-client" { // it does not ask the device, and takes UTF-8 for Windows-1252
				text, wrote = `"\u00e2\u201a\u00ac\u00c3\u00a9"`, `"e900000000000000"`
			}
			reads(t, client, "Text.", map[string]string{"plain": text, "holder": `{"text":` + text + `}`, "list": `[` + text + `,` + text + `]`, "scratch": `"\u00e9"`})
			if a := client("read-by-name", "--symbol", "Text.scratch", "--length", "8"); !a.OK || !strings.Contains(string(a.Result), wrote) {
				t.Errorf("wrote %s, %+v", a.Result, a.Error)
			}
			if a := client("symbols"); !a.OK || !strings.Contains(string(a.Result), `"Text.€"`) {
				t.Errorf("a name in the list: %.300s, %+v", a.Result, a.Error)
			}
			a := client("symbol-info", "--symbol", "Text.€")
			if adapter == "ads-client" { // it reads names in UTF-8, and sends them in Windows-1252
				if a.String() != "ads-error 1808" {
					t.Errorf("a name in a request: %s", a)
				}
			} else if !strings.Contains(a.String(), `"Text.€"`) {
				t.Errorf("a name in a request: %s", a)
			}

		})
	}
}

// testMethods calls the methods of the fixture "methods": package client those
// of Beckhoff's .NET server, and two reference clients those of package server.
func testMethods(t *testing.T, net lan) {
	f, raw := fixture(t, "methods")
	target, err := f.Addr()
	if err != nil {
		t.Fatal(err)
	}
	// calls runs fn for each call as a subtest, and returns how many there are.
	calls := func(t *testing.T, fn func(t *testing.T, m interop.Method, c interop.Call)) int {
		t.Helper()
		n := 0
		for _, typ := range f.Types {
			for _, m := range typ.Methods {
				for _, c := range m.Calls {
					t.Run(m.Name, func(t *testing.T) { fn(t, m, c) })
					n++
				}
			}
		}
		if n < 5 {
			t.Errorf("the fixture has %d calls", n)
		}
		return n
	}
	// The bytes of the inputs are those of an encoder in Python. The server of the tests
	// answers a call only when a client sends exactly them.
	golden, err := os.ReadFile("../adscodec/testdata/methods/ads-interop_v0.10.0_calls.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range f.Types {
		for _, m := range typ.Methods {
			for _, c := range m.Calls {
				input := cmp.Or(hex.EncodeToString(c.Input), "-")
				if line := fmt.Sprintf("%s %s %s ", typ.Name, m.Name, input); !strings.Contains(string(golden), line) {
					t.Errorf("%q is not in the golden calls", line)
				}
			}
		}
	}
	block := f.Symbols[0].Name
	t.Run("client", func(t *testing.T) {
		t.Parallel()
		local := ams.Addr{NetID: ams.NetID{192, 0, 2, 33, 1, 1}, Port: 33000}
		id := net.serve(t, net.subnet+"14", "beckhoff-dotnet", "--fixture", "methods", "--route", local.NetID.String()+"="+net.subnet+"1")
		eventually(t, "the server is healthy", func() bool { return docker(t, "inspect", "-f", "{{.State.Health.Status}}", id) == "healthy" })
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		c, err := client.Dial(ctx, net.address(t, id), net.options(client.WithLocalAddr(local))...)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		d := c.Device(target)
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// The reference has no counter of online changes.
		if _, err := d.OpenMethod(ctx, types, block, "Mixed"); !errors.Is(err, client.ErrNoOnlineChangeDetection) || !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		allow := client.AllowUndetectedOnlineChange()
		calls(t, func(t *testing.T, m interop.Method, call interop.Call) {
			h, err := d.OpenMethod(ctx, types, block, strings.ToUpper(m.Name), allow)
			if err != nil {
				t.Fatal(err)
			}
			got, err := h.Call(ctx, call.Arguments)
			if want := (client.MethodResult{Return: call.ReturnValue, Outputs: call.Outputs}); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s: %v, %v; want %v", m.Name, got, err, want)
			}
			if err := h.Close(ctx); err != nil {
				t.Error(err)
			}
		})
		// The server answers 1 for any failure, also after a method ran.
		_, err = d.CallMethod(ctx, types, block, "Mixed", map[string]any{"a": false, "b": 1.5, "c": -2}, allow)
		if !errors.Is(err, client.ErrOutcomeUnknown) || !errors.Is(err, adscodec.ReturnCode(1)) || errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		if s := c.Stats(); s.Malformed+s.Unmatched != 0 || s.Handles != 0 {
			t.Errorf("%+v", s)
		}
	})
	t.Run("server", func(t *testing.T) {
		t.Parallel()
		args := serverArgs(t, net, raw)
		for i, adapter := range net.only(t, []string{"beckhoff-dotnet", "ads-client"}, secureClients) {
			t.Run(adapter, func(t *testing.T) {
				t.Parallel()
				host, local := fmt.Sprintf("%s%d", net.subnet, 80+i), fmt.Sprintf("192.0.2.%d.1.1", 90+i)
				id := container(t, append(append([]string{"--ip", host}, args...), "-dotnet", "-route", fmt.Sprintf("%s=%s%d", local, net.subnet, 90+i))...)
				eventually(t, "the server runs", func() bool { return docker(t, "inspect", "-f", "{{.State.Running}}", id) == "true" })
				run := func(method, arguments string) answer {
					cmd := exec.Command("docker", slices.Concat([]string{"run", "--rm"}, net.at(fmt.Sprint(net.subnet, 90+i)), []string{image(adapter), "client", "call",
						"--host", host, "--target-netid", f.NetID, "--target-port", fmt.Sprint(f.Port), "--local-netid", local,
						"--symbol", strings.ToUpper(block), "--method", method, "--arguments", arguments}, net.clientFlags())...)
					out, _ := cmd.Output()
					var a answer
					if err := json.Unmarshal(out, &a); err != nil {
						t.Fatalf("%s: %q, %v", method, out, err)
					}
					return a
				}
				n := calls(t, func(t *testing.T, m interop.Method, call interop.Call) {
					a := run(m.Name, call.ArgumentsJSON)
					var got, want any
					_ = json.Unmarshal(a.Result, &got)
					if err := json.Unmarshal([]byte(call.ResultJSON), &want); err != nil {
						t.Fatal(err)
					}
					if !a.OK || !reflect.DeepEqual(got, want) {
						t.Errorf("%s: %s, %+v; want %s", m.Name, a.Result, a.Error, call.ResultJSON)
					}
				})
				if a := run("Mixed", `{"a":false,"b":1.5,"c":-2}`); a.OK || a.Error.ADSError == nil || *a.Error.ADSError != int(adscodec.CodeInvalidData) {
					t.Errorf("other arguments: %s, %+v", a.Result, a.Error)
				}
				// One event for each call: every client sent it once.
				all := func(log string) bool {
					return strings.Count(log, "Kind:ChangeDone") == n && strings.Count(log, "Kind:ChangeRefused") == 1
				}
				if log := logged(t, id, all); !all(log) {
					t.Errorf("the server did not run %d calls and refuse one:\n%s", n, log)
				}
			})
		}
	})
}

type listed struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Size   int    `json:"size"`
	Group  int    `json:"indexGroup"`
	Offset int    `json:"indexOffset"`
}

type answer struct {
	failed string          // no answer at all: why
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code     string `json:"code"`
		ADSError *int   `json:"adsError"`
		Message  string `json:"message"`
	} `json:"error"`
}

// serverArgs builds the test server and returns the arguments of docker run
// that start it in a container.
func serverArgs(t *testing.T, net lan, raw []byte) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fixture.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "testserver"), "./testserver")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+docker(t, "image", "inspect", "-f", "{{.Architecture}}", image(chosen.Any("adslib"))))
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	projects, err := filepath.Abs("../tmc/testdata")
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--network", net.name, "-v", dir + ":/srv:ro", "-v", projects + ":/tmc:ro", "--entrypoint", "/srv/testserver", "--no-healthcheck", image(chosen.Any("adslib")), // any image runs the program
		"-fixture", "/srv/fixture.json", "-listen", ":" + net.port()}
	if net.tls != nil {
		args = append([]string{"-v", net.tls.dir + ":/tls:ro"}, append(args, net.serverFlags()...)...)
	}
	return args
}

// testServer runs every reference client against package server.
func testServer(t *testing.T, net lan, f interop.Fixture, raw []byte) {
	args := serverArgs(t, net, raw)
	netID := func(i int) string { return fmt.Sprintf("192.0.2.%d.1.1", 40+i) }
	clients := net.only(t, clients, secureClients)
	var routes []string
	for i := range clients {
		routes = append(routes, "-route", fmt.Sprintf("%s=%s%d", netID(i), net.subnet, 40+i))
	}
	for i, adapter := range clients {
		t.Run(adapter, func(t *testing.T) {
			t.Parallel()
			host := fmt.Sprintf("%s%d", net.subnet, 20+i)
			flags := slices.Clone(routes)
			if adapter == "beckhoff-dotnet" {
				flags = append(flags, "-dotnet")
			}
			id, _ := net.play(t, host, fmt.Sprint(net.subnet, 100+i), args, flags...)
			can := map[string]bool{}
			for _, o := range capabilitiesOf(t, adapter).Client {
				can[o] = true
			}
			p := newPeer(t, net, adapter, 40+i, netID(i), host, f)
			run := func(op string, flags ...string) answer { t.Helper(); return p.run(t, op, flags...) }
			// check compares the result with want, a JSON document.
			check := func(op, want string, flags ...string) {
				t.Helper()
				if !can[op] {
					t.Logf("%s: not offered by the adapter", op)
					return
				}
				a := run(op, flags...)
				if !a.OK {
					t.Errorf("%s %v: %+v", op, flags, a.Error)
					return
				}
				var got, wanted any
				_ = json.Unmarshal(a.Result, &got)
				if err := json.Unmarshal([]byte(want), &wanted); err != nil {
					t.Fatal(err)
				}
				if fmt.Sprint(got) != fmt.Sprint(wanted) {
					t.Errorf("%s %v: %s, want %s", op, flags, a.Result, want)
				}
			}
			refused := func(op string, code adscodec.ReturnCode, flags ...string) {
				t.Helper()
				if a := run(op, flags...); a.OK || a.Error.ADSError == nil || *a.Error.ADSError != int(code) {
					t.Errorf("%s %v: %+v, want %v", op, flags, a.Error, code)
				}
			}
			v := f.DeviceVersion
			check("device-info", fmt.Sprintf(`{"name":%q,"version":{"major":%d,"minor":%d,"build":%d}}`, f.DeviceName, v.Major, v.Minor, v.Build))
			check("state", fmt.Sprintf(`{"adsState":%d,"deviceState":%d}`, f.ADSState, f.DeviceState))
			offset, scratch := 0, 0
			var list []listed
			for _, s := range f.Symbols {
				data, err := f.Data(s)
				if err != nil {
					t.Fatal(err)
				}
				list = append(list, listed{s.Name, s.Type, len(data), int(server.SymbolGroup), offset})
				if s.Name == "Main.scratchDint" {
					scratch = offset
				} else if !strings.Contains(s.Name, "scratch") && !strings.Contains(s.Name, "watched") {
					hexData := fmt.Sprintf(`{"data":%q}`, hex.EncodeToString(data))
					check("read", hexData, "--symbol", s.Name, "--length", fmt.Sprint(len(data)))
					if s.Name == "Main.lreal1" {
						check("read-raw", hexData, "--index-group", fmt.Sprint(server.SymbolGroup), "--index-offset", fmt.Sprint(offset), "--length", fmt.Sprint(len(data)))
					}
					switch s.Type {
					case "ARRAY [0..4] OF INT":
						// SymbolAccess::Read of AdsLib decides by the data type of the symbol alone. For an
						// array that is the type of the elements, as on a TwinCAT 3 device, so the tool
						// prints the first element of ten bytes that it read.
						if adapter == "adslib" {
							check("read-value", `{"value":1}`, "--symbol", s.Name)
							break
						}
						fallthrough
					case "SINT", "LINT", "WSTRING(20)", "ST_Sample":
						if adapter == "adslib" { // the library does not convert these
							if a := run("read-value", "--symbol", s.Name); a.String() != "unsupported" {
								t.Errorf("read-value %s: %s", s.Name, a)
							}
							break
						}
						fallthrough
					default:
						check("read-value", fmt.Sprintf(`{"value":%s}`, s.JSON), "--symbol", s.Name)
					}
				}
				offset += len(data)
			}
			if can["symbols"] { // the order is the adapter's
				a := run("symbols")
				var got struct{ Symbols []listed }
				if err := json.Unmarshal(a.Result, &got); err != nil || !a.OK {
					t.Errorf("symbols: %+v %v", a.Error, err)
				}
				slices.SortFunc(got.Symbols, func(a, b listed) int { return a.Offset - b.Offset })
				if !slices.Equal(got.Symbols, list) {
					t.Errorf("symbols: %+v, want %+v", got.Symbols, list)
				}
			}
			check("write", `{}`, "--symbol", "Main.scratchDint", "--data", "15cd5b07")
			check("read", `{"data":"15cd5b07"}`, "--symbol", "Main.scratchDint", "--length", "4")
			at := []string{"--index-group", fmt.Sprint(server.SymbolGroup), "--index-offset", fmt.Sprint(scratch)}
			check("write-raw", `{}`, append(at, "--data", fmt.Sprintf("%02x020304", i))...)
			check("read-raw", fmt.Sprintf(`{"data":"%02x020304"}`, i), append(at, "--length", "4")...)
			// Sum commands: an item that is refused does not stop the others.
			if can["sum-write"] {
				group, now := server.SymbolGroup, fmt.Sprintf("0a0b0c%02x", i)
				check("sum-write", `{"items":[{"adsError":0},{"adsError":1794},{"adsError":1796}]}`, "--items", fmt.Sprintf("%d:%d:%s,1:0:0000,%d:0:01", group, scratch, now, group))
				check("read", fmt.Sprintf(`{"data":%q}`, now), "--symbol", "Main.scratchDint", "--length", "4")
				first, err := f.Data(f.Symbols[0])
				if err != nil {
					t.Fatal(err)
				}
				good, last := fmt.Sprintf(`{"adsError":0,"data":%q}`, now), fmt.Sprintf(`{"adsError":0,"data":"%02x"}`, first[0])
				items := []string{fmt.Sprintf("%d:%d:4", group, scratch), "1:0:2", fmt.Sprintf("%d:0:1", group)}
				check("sum-read", fmt.Sprintf(`{"items":[%s,{"adsError":1794,"data":""},%s]}`, good, last), "--items", strings.Join(items, ","))
				name := func(length int, symbol string) string {
					return fmt.Sprintf("%d:0:%d:%x", adscodec.GroupValueByName, length, symbol+"\x00")
				}
				check("sum-read-write", fmt.Sprintf(`{"items":[%s,{"adsError":1808,"data":""},{"adsError":1794,"data":""},{"adsError":0,"data":"0a0b"}]}`, good),
					"--items", strings.Join([]string{name(9, "Main.scratchDint"), name(4, "Main.nope"), "1:0:2:00", name(2, "Main.scratchDint")}, ","))
			}
			refused("read", adscodec.CodeSymbolNotFound, "--symbol", "Main.nope", "--length", "2")
			refused("write", adscodec.CodeInvalidAccess, "--symbol", "Main.int1", "--data", "0100")
			refused("write-raw", adscodec.CodeInvalidAccess, "--index-group", fmt.Sprint(server.SymbolGroup), "--index-offset", "0", "--data", "01")

			before, after := run("read", "--symbol", "Main.watched", "--length", "2"), fmt.Sprintf("%02x5a", i)
			var now struct{ Data string }
			_ = json.Unmarshal(before.Result, &now)
			check("notify", fmt.Sprintf(`{"samples":[%q,%q]}`, now.Data, after), "--symbol", "Main.watched", "--data", after)
			// The second device behind the same address, and one that is not there.
			first := p.target
			at2 := func(port uint16) { p.target = append(slices.Clone(first), "--target-port", fmt.Sprint(port)) }
			at2(f.Port + 1)
			check("state", `{"adsState":6,"deviceState":9}`)
			check("read", `{"data":"d204"}`, "--symbol", "Second.value", "--length", "2")
			check("write", `{}`, "--symbol", "Second.value", "--data", "0100")
			check("read", `{"data":"0100"}`, "--symbol", "Second.value", "--length", "2")
			refused("read", adscodec.CodeSymbolNotFound, "--symbol", "Main.int1", "--length", "2")
			at2(f.Port + 2)
			t.Logf("no device on the port: %s", run("state"))
			p.target = first
			refused("read", adscodec.CodeSymbolNotFound, "--symbol", "Second.value", "--length", "2")
			if out := docker(t, "inspect", "-f", "{{.State.Running}}", id); out != "true" {
				t.Error("the server ended")
			}
		})
	}
}
