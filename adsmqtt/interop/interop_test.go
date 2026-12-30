//go:build interop

// SPDX-License-Identifier: MIT

package interop

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/adsmqtt"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/interop"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

const (
	dotnet    = "beckhoff-dotnet-mqtt"
	aioads    = "aioads"
	mosquitto = "mosquitto"
	line      = "Line1"
)

// The images of ads-interop v0.14.0, from the manifest.json of its release, and the broker that
// its versions.yaml pins.
var images = map[string]string{
	dotnet:    "ghcr.io/otfabric/ads-interop-beckhoff-dotnet-mqtt@sha256:c743705786868c39bb0537d76e438ad861b53056552817742c5273bbee6870b6",
	aioads:    "ghcr.io/otfabric/ads-interop-aioads@sha256:83045b852b182437e38c6d884cb6ee0a7e1d8b17fb9426a79606a0c140958809",
	mosquitto: "eclipse-mosquitto:2.1.4-alpine@sha256:fa12172a051310efe5bcb7a6a11b77bd5faacb82cbacd7742aa758bf024fd8e4",
}

// chosen is what ADS_INTEROP_ADAPTERS selects in place of the two references. With the
// adapter otfabric, which is this module in a container, a run compares the stack with
// itself: that is internal evidence, and no interoperability with another implementation.
// The rules are those of package interop of the root module, which this module has from
// a release: its copy here goes when that release has them.
var chosen, chosenErr = selection(os.Getenv(adaptersVariable))

const (
	adaptersVariable = "ADS_INTEROP_ADAPTERS"
	own              = "otfabric" // no pinned image: ADS_INTEROP_OTFABRIC_IMAGE only
)

// selection reads the list. Without one it is both references.
func selection(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return []string{dotnet, aioads}, nil
	}
	var names []string
	for name := range strings.SplitSeq(value, ",") {
		name = strings.TrimSpace(name)
		if !slices.Contains([]string{dotnet, aioads, own}, name) || slices.Contains(names, name) {
			return nil, fmt.Errorf("%s: %q is twice in %q, or none of %s, %s and %s", adaptersVariable, name, value, dotnet, aioads, own)
		}
		names = append(names, name)
	}
	return names, nil
}

// image returns the pinned image, unless ADS_INTEROP_<NAME>_IMAGE names another. The
// adapter otfabric has that one only, and require fails without it.
func image(name string) string {
	if v := os.Getenv("ADS_INTEROP_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_IMAGE"); v != "" {
		return v
	}
	return images[name]
}

// serverOf returns the adapter that serves: the adapter otfabric in place of the .NET one
// when that is what was selected. The test is skipped when the selection has neither.
func serverOf(t testing.TB) string {
	t.Helper()
	for _, name := range []string{dotnet, own} {
		if slices.Contains(chosen, name) {
			return name
		}
	}
	t.Skipf("needs the adapter %s, and %s is %s", dotnet, adaptersVariable, strings.Join(chosen, ","))
	return ""
}

// anyOf returns an adapter for what each of them has: the .NET one when it was selected.
func anyOf() string {
	if slices.Contains(chosen, dotnet) {
		return dotnet
	}
	return chosen[0]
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

// require fails without Docker or the images when INTEROP_REQUIRED is set, and skips
// otherwise.
func require(t *testing.T) {
	t.Helper()
	if chosenErr != nil {
		t.Fatal(chosenErr)
	}
	for _, name := range append(slices.Clone(chosen), mosquitto) {
		if image(name) == "" { // a selection without its image is a mistake, and no missing prerequisite
			t.Fatalf("no image for the adapter %s: set ADS_INTEROP_OTFABRIC_IMAGE", name)
		}
		if exec.Command("docker", "image", "inspect", image(name)).Run() == nil {
			continue
		}
		var out []byte
		err := errors.New("not pulled")
		for try := 0; try < 4 && err != nil; try++ {
			time.Sleep(time.Duration(try) * 5 * time.Second)
			out, err = exec.Command("docker", "pull", "-q", image(name)).CombinedOutput()
		}
		if err != nil {
			msg := fmt.Sprintf("image %s: %v: %s", image(name), err, out)
			if os.Getenv("INTEROP_REQUIRED") != "" {
				t.Fatal(msg)
			}
			t.Skip(msg)
		}
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(40 * time.Second); !ok(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timeout: ", what)
		}
	}
}

func container(t *testing.T, args ...string) string {
	t.Helper()
	id := docker(t, append([]string{"run", "-d"}, args...)...)
	t.Cleanup(func() {
		if t.Failed() {
			log, _ := exec.Command("docker", "logs", "--tail", "60", id).CombinedOutput()
			t.Logf("container log of %s:\n%s", args[len(args)-1], log)
		}
		docker(t, "rm", "-f", "-v", id)
	})
	return id
}

// site is a network of Docker with a broker, which has the name broker there.
type site struct{ network, broker, port string }

const plain = "listener 1883\nallow_anonymous true\npersistence false\n"

// Docker finds a free range for each network, and not reliably for two at the same time.
var networks struct {
	sync.Mutex
	n int
}

func network(t *testing.T) string {
	t.Helper()
	networks.Lock()
	defer networks.Unlock()
	networks.n++
	name := fmt.Sprintf("go-ads-mqtt-%d-%d", os.Getpid(), networks.n)
	docker(t, "network", "create", "--subnet", fmt.Sprintf("10.218.%d.0/24", networks.n), name)
	t.Cleanup(func() { docker(t, "network", "rm", name) })
	return name
}

// newSite starts a broker with the files of dir. The command runs before it.
func newSite(t *testing.T, conf, port, command string, files map[string][]byte) site {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("mosquitto.conf", []byte(conf))
	for name, data := range files {
		write(name, data)
	}
	n := network(t)
	id := container(t, "--network", n, "--network-alias", "broker", "--user", "1883:1883", "-p", "127.0.0.1::"+port, "-v", dir+":/srv:ro",
		"--entrypoint", "sh", image(mosquitto), "-c", command+"exec mosquitto -c /srv/mosquitto.conf")
	s := site{network: n, broker: id, port: port}
	eventually(t, "the broker takes connections", func() bool {
		c, err := s.dial(t.Context(), "", "")
		if err == nil {
			_ = c.Close()
		}
		return err == nil && strings.Contains(s.log(t), " running")
	})
	return s
}

func (s site) log(t *testing.T) string {
	out, err := exec.Command("docker", "logs", s.broker).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// dial connects to the port that Docker gave the broker, which is another one after a restart.
func (s site) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	out, err := exec.CommandContext(ctx, "docker", "port", s.broker, s.port).Output()
	if err != nil {
		return nil, fmt.Errorf("the broker has no port: %w", err)
	}
	return new(net.Dialer).DialContext(ctx, "tcp", strings.TrimSpace(string(out)))
}

func (s site) config(id ams.NetID) adsmqtt.Config {
	return adsmqtt.Config{Address: "127.0.0.1:" + s.port, Network: line, NetID: id, InsecurePlain: true, Dial: s.dial}
}

// reference starts the server of Beckhoff's .NET packages.
func (s site) reference(t *testing.T, fixture string) string {
	t.Helper()
	// With --init the daemon can kill it while it is paused: see testLost. Without, the first
	// process of the container was left as a zombie once, and nothing could remove it.
	id := container(t, "--init", "--network", s.network, image(serverOf(t)), "server", "--fixture", fixture, "--mqtt", "broker:"+s.port, "--mqtt-network", line)
	eventually(t, "the server is healthy", func() bool { return docker(t, "inspect", "-f", "{{.State.Health.Status}}", id) == "healthy" })
	return id
}

func fixture(t *testing.T, name string) (interop.Fixture, ams.Addr) {
	t.Helper()
	f, err := interop.ParseFixture([]byte(docker(t, "run", "--rm", image(anyOf()), "print-fixture", name)))
	if err != nil {
		t.Fatal(err)
	}
	addr, err := f.Addr()
	if err != nil {
		t.Fatal(err)
	}
	return f, addr
}

// serve serves the fixture with package server until the test ends. It returns when the
// device has subscribed: the broker drops a request that comes before.
func (s site) serve(t *testing.T, f interop.Fixture, addr ams.Addr, cfg adsmqtt.Config, opts ...server.Option) *server.Server {
	t.Helper()
	v := f.DeviceVersion
	srv, err := server.New(addr, append(opts, server.WithInfo(adscodec.DeviceInfo{Name: f.DeviceName, Major: v.Major, Minor: v.Minor, Build: v.Build}))...)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetState(adscodec.DeviceState{ADS: adscodec.State(f.ADSState), Device: f.DeviceState})
	if err := srv.AddTypes(f.DataTypes...); err != nil {
		t.Fatal(err)
	}
	for _, sym := range f.Symbols {
		data, err := f.Data(sym)
		if err != nil {
			t.Fatal(err)
		}
		if err := srv.AddSymbol(server.Symbol{Name: sym.Name, Type: sym.Type, Data: data, Writable: true}); err != nil {
			t.Fatal(err)
		}
	}
	srv.HandleControl(func(_ context.Context, r server.Request) ([]byte, error) {
		srv.SetState(adscodec.DeviceState{ADS: r.ADSState, Device: r.DeviceState})
		return nil, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	ended, ready := make(chan error, 1), make(chan struct{})
	connected := sync.OnceFunc(func() { close(ready) })
	cfg.Events = func(e adsmqtt.Event) {
		if e.Kind == adsmqtt.Connected {
			connected()
		}
	}
	go func() { ended <- adsmqtt.Serve(ctx, cfg, srv) }()
	t.Cleanup(func() {
		cancel()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("Serve: %v", err)
		}
		_ = srv.Close()
	})
	select {
	case <-ready:
	case <-time.After(20 * time.Second):
		t.Fatal("the device does not connect to the broker")
	}
	return srv
}

func within(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func (s site) device(t *testing.T, own ams.NetID, target ams.Addr, opts ...client.Option) (*client.Client, *client.Device) {
	t.Helper()
	c, err := adsmqtt.Dial(t.Context(), s.config(own), append([]client.Option{client.WithCompatibility(client.DotNetNotificationLength)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, c.Device(target)
}

func TestInterop(t *testing.T) {
	require(t)
	t.Run("client", func(t *testing.T) { t.Parallel(); testClient(t) })
	t.Run("server", func(t *testing.T) { t.Parallel(); testServer(t) })
	t.Run("device that hangs", func(t *testing.T) { t.Parallel(); testHanging(t) })
	t.Run("device that is lost", func(t *testing.T) { t.Parallel(); testLost(t) })
	t.Run("broker that restarts", func(t *testing.T) { t.Parallel(); testRestart(t) })
	t.Run("TLS and rights", func(t *testing.T) { t.Parallel(); testRights(t) })
}

// testClient runs the client against the server of Beckhoff's .NET packages.
func testClient(t *testing.T) {
	s := newSite(t, plain, "1883", "", nil)
	f, target := fixture(t, "baseline")
	s.reference(t, "baseline")
	ctx := within(t, time.Minute)
	c, d := s.device(t, ams.NetID{192, 0, 2, 30, 1, 1}, target)
	v := f.DeviceVersion
	if i, err := d.Info(ctx); err != nil || i != (adscodec.DeviceInfo{Name: f.DeviceName, Major: v.Major, Minor: v.Minor, Build: v.Build}) {
		t.Errorf("info %+v, %v", i, err)
	}
	if st, err := d.State(ctx); err != nil || uint16(st.ADS) != f.ADSState || st.Device != f.DeviceState {
		t.Errorf("state %+v, %v", st, err)
	}
	types, err := d.Types(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, sym := range f.Symbols {
		if got, err := client.Read[any](ctx, types, sym.Name); err != nil || !reflect.DeepEqual(got, sym.Value) {
			t.Errorf("%s: %v, %v; want %v", sym.Name, got, err, sym.Value)
		}
	}
	if err := client.Write[any](ctx, d, "Main.scratchDint", -123456); err != nil {
		t.Error(err)
	}
	if got, err := client.Read[int32](ctx, d, "Main.scratchDint"); err != nil || got != -123456 {
		t.Error(got, err)
	}
	if _, err := d.Open(ctx, "Main.nope"); !errors.Is(err, adscodec.CodeSymbolNotFound) {
		t.Error(err)
	}
	samples := make(chan []byte, 100)
	h, err := d.Open(ctx, "Main.watched")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := h.Subscribe(ctx, client.SubscribeRequest{Cycle: 20 * time.Millisecond}, func(s client.Sample) { samples <- s.Data })
	if err != nil {
		t.Fatal(err)
	}
	next(t, ctx, samples, nil)
	changed := make([]byte, h.Symbol().Size)
	changed[0] = 0x5A
	if err := h.Write(ctx, changed); err != nil {
		t.Error(err)
	}
	next(t, ctx, samples, changed)
	if err := errors.Join(sub.Unsubscribe(ctx), h.Close(ctx)); err != nil {
		t.Error(err)
	}
	// Nobody is there, and the broker says nothing about it.
	short := within(t, 500*time.Millisecond)
	if _, err := c.Device(ams.Addr{NetID: ams.NetID{192, 0, 2, 99, 1, 1}, Port: target.Port}).State(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Error("a device that is not there:", err)
	}
	if st := c.Stats(); st.Malformed != 0 || st.Handles != 0 {
		t.Errorf("%+v", st)
	}
}

// next waits for a sample with the data, or for any one without data.
func next(t *testing.T, ctx context.Context, samples <-chan []byte, data []byte) {
	t.Helper()
	for {
		select {
		case got := <-samples:
			if data == nil || bytes.Equal(got, data) {
				return
			}
		case <-ctx.Done():
			t.Fatalf("no sample %x", data)
		}
	}
}

type answer struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  struct {
		Code     string `json:"code"`
		ADSError *int   `json:"adsError"`
	} `json:"error"`
}

// testServer runs the client of Beckhoff's .NET packages and aioads against one device of
// package server, at the same time and with no relay in between.
func testServer(t *testing.T) {
	s := newSite(t, plain, "1883", "", nil)
	f, addr := fixture(t, "baseline")
	ids := map[string]ams.NetID{dotnet: {192, 0, 2, 41, 1, 1}, aioads: {192, 0, 2, 42, 1, 1}, own: {192, 0, 2, 44, 1, 1}}
	opts := []server.Option{server.WithCompatibility(server.DotNetAddNotification)}
	for name, id := range ids {
		if !slices.Contains(chosen, name) {
			delete(ids, name)
			continue
		}
		opts = append(opts, server.WithPeer(id)) // a NetID without WithPeer gets no answer
	}
	cfg := s.config(addr.NetID)
	s.serve(t, f, addr, cfg, opts...)
	// Not in parallel with what follows, which ends with the server.
	t.Run("clients", func(t *testing.T) {
		for name, id := range ids {
			t.Run(name, func(t *testing.T) { t.Parallel(); testReference(t, s, f, addr, name, id) })
		}
		t.Run("stranger", func(t *testing.T) {
			t.Parallel()
			if a := s.run(t, anyOf(), ams.NetID{192, 0, 2, 43, 1, 1}, addr, "state", "--timeout-ms", "1500"); a.OK {
				t.Errorf("a client without a route: %s", a.Result)
			}
		})
	})
}

func (s site) run(t *testing.T, adapter string, own ams.NetID, target ams.Addr, op string, flags ...string) (a answer) {
	t.Helper()
	args := append([]string{"run", "--rm", "--network", s.network, image(adapter), "client", op, "--mqtt", "broker:" + s.port, "--mqtt-network", line,
		"--target-netid", target.NetID.String(), "--target-port", fmt.Sprint(target.Port), "--local-netid", own.String()}, flags...)
	var stderr bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stderr = &stderr
	out, _ := cmd.Output()
	if err := json.Unmarshal(out, &a); err != nil {
		t.Fatalf("%s %s %v: %q, %v\n%s", adapter, op, flags, out, err, &stderr)
	}
	return a
}

func testReference(t *testing.T, s site, f interop.Fixture, addr ams.Addr, adapter string, own ams.NetID) {
	var caps struct {
		Client []string `json:"clientOperations"`
	}
	if err := json.Unmarshal([]byte(docker(t, "run", "--rm", image(adapter), "print-capabilities")), &caps); err != nil {
		t.Fatal(err)
	}
	check := func(want any, op string, flags ...string) {
		t.Helper()
		if !slices.Contains(caps.Client, op) {
			t.Logf("%s: not offered by the adapter", op)
			return
		}
		a := s.run(t, adapter, own, addr, op, flags...)
		b, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		var x, y any
		if err := errors.Join(json.Unmarshal(b, &x), json.Unmarshal(a.Result, &y)); !a.OK || err != nil || !reflect.DeepEqual(x, y) {
			t.Errorf("%s %v: %s %+v, want %s (%v)", op, flags, a.Result, a.Error, b, err)
		}
	}
	type object = map[string]any
	v := f.DeviceVersion
	info := object{"name": f.DeviceName, "version": object{"major": v.Major, "minor": v.Minor, "build": v.Build}}
	if adapter == aioads { // it reads 20 bytes for a name of 16, see COMPATIBILITY.md of ads-interop
		if a := s.run(t, adapter, own, addr, "device-info"); a.OK || a.Error.Code != "protocol-error" {
			t.Errorf("device-info: %s %+v", a.Result, a.Error)
		}
	} else {
		check(info, "device-info")
	}
	check(object{"adsState": f.ADSState, "deviceState": f.DeviceState}, "state")
	for _, name := range []string{"Main.bool1", "Main.lint1", "Main.lreal1", "Main.string1", "Main.wstring1", "Main.array1", "Main.struct1", "Main.enum1"} {
		i := slices.IndexFunc(f.Symbols, func(s interop.Symbol) bool { return s.Name == name })
		data, err := f.Data(f.Symbols[i])
		if err != nil {
			t.Fatal(err)
		}
		check(object{"data": fmt.Sprintf("%x", data)}, "read", "--symbol", name, "--length", fmt.Sprint(len(data)))
		check(object{"value": json.RawMessage(f.Symbols[i].JSON)}, "read-value", "--symbol", name)
	}
	scratch, other := "Main.scratchDint", "15cd5b07"
	if adapter == aioads {
		scratch, other = "Main.scratchString", strings.Repeat("41", 80)+"00"
	}
	check(object{}, "write", "--symbol", scratch, "--data", other)
	check(object{"data": other}, "read", "--symbol", scratch, "--length", fmt.Sprint(len(other)/2))
	if a := s.run(t, adapter, own, addr, "read", "--symbol", "Main.nope", "--length", "2"); a.OK || a.Error.ADSError == nil || *a.Error.ADSError != int(adscodec.CodeSymbolNotFound) {
		t.Errorf("an unknown symbol: %s %+v", a.Result, a.Error)
	}
	// Each sample of a symbol that does not change is its value.
	i := slices.IndexFunc(f.Symbols, func(s interop.Symbol) bool { return s.Name == "Main.lint1" })
	want, err := f.Data(f.Symbols[i])
	if err != nil {
		t.Fatal(err)
	}
	var list struct{ Symbols []struct{ Name string } }
	if a := s.run(t, adapter, own, addr, "symbols"); json.Unmarshal(a.Result, &list) != nil || len(list.Symbols) != len(f.Symbols) {
		t.Errorf("symbols: %s %+v", a.Result, a.Error)
	}
	if slices.Contains(caps.Client, "sum-read") {
		var at struct{ IndexGroup, IndexOffset uint32 }
		if a := s.run(t, adapter, own, addr, "symbol-info", "--symbol", "Main.lint1"); json.Unmarshal(a.Result, &at) != nil || at.IndexGroup == 0 {
			t.Errorf("symbol-info: %s %+v", a.Result, a.Error)
		}
		check(object{"items": []object{{"adsError": 0, "data": fmt.Sprintf("%x", want)}, {"adsError": adscodec.CodeInvalidIndexGroup, "data": ""}}},
			"sum-read", "--items", fmt.Sprintf("%d:%d:8,%d:0:4", at.IndexGroup, at.IndexOffset, 0x7777))
	}
	var got struct{ Samples []struct{ Data string } }
	watched, changed := "Main.watched", "5a00"
	if adapter == aioads {
		watched, changed = scratch, strings.Repeat("42", 80)+"00" // the other client writes and reads the DINT meanwhile
	}
	var samples struct{ Samples []string }
	n := s.run(t, adapter, own, addr, "notify", "--symbol", watched, "--data", changed)
	if err := json.Unmarshal(n.Result, &samples); err != nil || len(samples.Samples) != 2 || samples.Samples[0] == changed || samples.Samples[1] != changed {
		t.Errorf("notify: %s %s, %v", n.Result, n.Error.Code, err)
	}
	a := s.run(t, adapter, own, addr, "subscribe", "--symbol", "Main.lint1", "--mode", "cyclic", "--cycle-ms", "50", "--max-delay-ms", "0", "--count", "3")
	if err := json.Unmarshal(a.Result, &got); err != nil || len(got.Samples) != 3 || got.Samples[2].Data != fmt.Sprintf("%x", want) {
		t.Errorf("subscribe: %s %s, %v", a.Result, a.Error.Code, err)
	}
}

// open opens Main.scratchDint. The handle sends one request for a write and no other.
func open(t *testing.T, c *client.Client, target ams.Addr) *client.Handle {
	t.Helper()
	h, err := c.Device(target).Open(within(t, 10*time.Second), "Main.scratchDint")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// testHanging has a device that takes a write and does not answer in time. The write is done
// once, later, and the client says that it does not know.
func testHanging(t *testing.T) {
	s := newSite(t, plain, "1883", "", nil)
	_, target := fixture(t, "baseline")
	id := s.reference(t, "baseline")
	c, _ := s.device(t, ams.NetID{192, 0, 2, 31, 1, 1}, target)
	h := open(t, c, target)
	docker(t, "pause", id)
	sent := c.Stats().Requests
	err := h.Write(within(t, time.Second), []byte{2, 0, 0, 0})
	requests := c.Stats().Requests - sent
	docker(t, "unpause", id)
	if !errors.Is(err, client.ErrOutcomeUnknown) || errors.Is(err, client.ErrNotSent) || requests != 1 {
		t.Errorf("a write without an answer: %v, %d requests", err, requests)
	}
	eventually(t, "the late write is done", func() bool {
		v, err := h.Read(within(t, 5*time.Second))
		return err == nil && bytes.Equal(v, []byte{2, 0, 0, 0})
	})
	if c.Err() != nil {
		t.Error(c.Err())
	}
}

// testLost kills the device during a subscription and a write. Beckhoff's package has no last
// will: that it starts again is what ends the connection. The session then subscribes again.
func testLost(t *testing.T) {
	s := newSite(t, plain, "1883", "", nil)
	_, target := fixture(t, "baseline")
	id := s.reference(t, "baseline")
	session, samples, gaps := s.session(t, ams.NetID{192, 0, 2, 32, 1, 1}, target)
	next(t, within(t, 20*time.Second), samples, nil)
	first, err := session.Client()
	if err != nil {
		t.Fatal(err)
	}
	h := open(t, first, target)
	// In the 5 seconds after a station came, and that is this client too, a document that comes
	// again is not taken for a new start: see the README.
	time.Sleep(6 * time.Second)
	docker(t, "pause", id)
	result := make(chan error, 1)
	ctx := within(t, 60*time.Second)
	go func() { result <- h.Write(ctx, []byte{3, 0, 0, 0}) }()
	eventually(t, "the write is on its way", func() bool { return first.Stats().Pending > 0 })
	docker(t, "kill", id)
	docker(t, "start", id)
	if err := <-result; !errors.Is(err, client.ErrOutcomeUnknown) || errors.Is(err, client.ErrNotSent) {
		t.Errorf("a write that the device died with: %v", err)
	}
	select {
	case <-gaps:
	case <-time.After(60 * time.Second):
		t.Fatal("no gap")
	}
	next(t, within(t, afterGap), samples, nil)
	// The handle is one of the device before.
	if err := h.Write(t.Context(), []byte{4, 0, 0, 0}); !errors.Is(err, client.ErrNotSent) {
		t.Errorf("a write with the handle before: %v", err)
	}
	c, err := session.WaitClient(within(t, 20*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	// The device has its first values, and nobody has written again.
	if v, err := client.Read[int32](within(t, 10*time.Second), c.Device(target), "Main.scratchDint"); err != nil {
		t.Error("the device does not answer:", err)
	} else if v == 3 || v == 4 {
		t.Error("a write was repeated:", v)
	}
}

// requestTimeout is that of a session, and afterGap how long samples can take to come back.
// A client can be at the broker again before the device is. Its request then reaches nobody,
// which MQTT does not say, so it asks again only after the timeout.
const (
	requestTimeout = 20 * time.Second
	afterGap       = 2*requestTimeout + 20*time.Second
)

// session subscribes to Main.watched. The samples from before a gap are dropped at the gap: one
// that is taken after it says that the device is there again.
func (s site) session(t *testing.T, own ams.NetID, target ams.Addr) (*client.Session, chan []byte, chan client.Gap) {
	t.Helper()
	session, err := adsmqtt.DialSession(t.Context(), s.config(own), client.Reconnect{MinWait: 200 * time.Millisecond, MaxWait: time.Second},
		client.WithRequestTimeout(requestTimeout), client.WithCompatibility(client.DotNetNotificationLength))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	samples, gaps := make(chan []byte, 10000), make(chan client.Gap, 100)
	if _, err := session.Subscribe(within(t, 20*time.Second), target, "Main.watched", client.SubscribeRequest{Mode: adscodec.TransCyclic, Cycle: 100 * time.Millisecond}, func(u client.Update) {
		if u.Gap != nil {
			for len(samples) > 0 { // only this function sends, so that it ends
				<-samples
			}
			gaps <- *u.Gap
			return
		}
		samples <- u.Sample.Data
	}); err != nil {
		t.Fatal(err)
	}
	return session, samples, gaps
}

// testRestart restarts the broker under a device of package server, one of the .NET
// packages, and a session for each.
func testRestart(t *testing.T) {
	s := newSite(t, plain, "1883", "", nil)
	f, addr := fixture(t, "baseline")
	reference := s.reference(t, "baseline")
	ours := ams.Addr{NetID: ams.NetID{192, 0, 2, 50, 1, 1}, Port: addr.Port}
	one, two := ams.NetID{192, 0, 2, 33, 1, 1}, ams.NetID{192, 0, 2, 34, 1, 1}
	srv := s.serve(t, f, ours, s.config(ours.NetID), server.WithPeer(one))
	a, samples, gaps := s.session(t, one, ours)
	b, others, otherGaps := s.session(t, two, addr)
	next(t, within(t, 20*time.Second), samples, nil)
	next(t, within(t, 20*time.Second), others, nil)
	before, err := a.Client()
	if err != nil {
		t.Fatal(err)
	}
	docker(t, "restart", "-t", "2", s.broker)
	<-before.Done()
	if err := client.Write(t.Context(), before.Device(ours), "Main.scratchDint", int32(5)); !errors.Is(err, client.ErrNotSent) {
		t.Errorf("a write with the client before: %v", err)
	}
	select {
	case <-gaps:
	case <-time.After(60 * time.Second):
		t.Fatal("no gap")
	}
	next(t, within(t, afterGap), samples, nil)
	eventually(t, "the device forgets the connection before", func() bool { return srv.Stats().Connections == 1 })
	if st := a.Stats(); st.Connections < 2 {
		t.Errorf("%+v", st)
	}
	// The .NET server does not always connect again by itself: that is no-reconnect in
	// ads-interop. Its new start goes unnoticed in the 5 seconds after a station came, and so
	// does the session come, again and again while nobody answers: see the README.
	quiet, connections := time.Now(), b.Stats().Connections
	eventually(t, "no station comes for 6 seconds", func() bool {
		if n := b.Stats().Connections; n != connections {
			quiet, connections = time.Now(), n
		}
		return time.Since(quiet) > 6*time.Second
	})
	for len(otherGaps) > 0 { // it had connected again: that gap is of the broker
		<-otherGaps
	}
	docker(t, "restart", "-t", "2", reference)
	select {
	case <-otherGaps:
	case <-time.After(afterGap):
		t.Fatalf("no gap with the .NET server: %+v", b.Stats())
	}
	next(t, within(t, afterGap), others, nil)
}

const secured = `listener 8883
cafile /srv/ca.pem
certfile /srv/broker.pem
keyfile /srv/broker.key
allow_anonymous false
password_file /tmp/passwords
acl_file /tmp/rights
persistence false
`

// testRights has the rights that the README recommends, a login for each program, and TLS.
func testRights(t *testing.T) {
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rights, _ := strings.Cut(string(readme), "```text\n")
	rights, _, _ = strings.Cut(rights, "```")
	if !strings.HasPrefix(rights, "user plc\n") {
		t.Fatalf("the README has other rights: %q", rights)
	}
	ca := testcert.New(t, nil, testcert.Authority())
	broker := testcert.New(t, ca, testcert.IP("127.0.0.1"))
	key, err := x509.MarshalPKCS8PrivateKey(broker.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(kind string, der []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}) }
	const users = "umask 077; cp /srv/rights /tmp/rights; touch /tmp/passwords; for u in plc station20 station21; do mosquitto_passwd -b /tmp/passwords $u secret-$u; done; "
	s := newSite(t, secured, "8883", users, map[string][]byte{"rights": []byte(rights), "ca.pem": encode("CERTIFICATE", ca.Leaf.Raw),
		"broker.pem": encode("CERTIFICATE", broker.Leaf.Raw), "broker.key": encode("PRIVATE KEY", key)})
	config := func(id ams.NetID, user string) adsmqtt.Config {
		cfg := s.config(id)
		cfg.InsecurePlain, cfg.TLS, cfg.Login = false, &adsmqtt.TLS{Roots: ca.Pool()}, secure.NewLogin(user, "secret-"+user)
		return cfg
	}
	f, _ := fixture(t, "baseline")
	device := ams.Addr{NetID: ams.NetID{192, 0, 2, 1, 1, 1}, Port: f.Port}
	mine, other := ams.NetID{192, 0, 2, 20, 1, 1}, ams.NetID{192, 0, 2, 21, 1, 1}
	srv := s.serve(t, f, device, config(device.NetID, "plc"), server.WithPeer(mine), server.WithPeer(other))
	state := func(cfg adsmqtt.Config, limit time.Duration) error {
		c, err := adsmqtt.Dial(t.Context(), cfg)
		if err != nil {
			return err
		}
		defer func() { _ = c.Close() }()
		_, err = c.Device(device).State(within(t, limit))
		return err
	}
	eventually(t, "the device answers", func() bool { return state(config(mine, "station20"), time.Second) == nil })
	c, err := adsmqtt.Dial(t.Context(), config(mine, "station20"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	ctx := within(t, 20*time.Second)
	if err := client.Write(ctx, c.Device(device), "Main.scratchDint", int32(9)); err != nil {
		t.Error(err)
	}
	if v, err := client.Read[int32](ctx, c.Device(device), "Main.scratchDint"); err != nil || v != 9 {
		t.Error(v, err)
	}
	found, err := adsmqtt.Discover(ctx, config(mine, "station20"), time.Second)
	if err != nil || !slices.ContainsFunc(found, func(s adsmqtt.Station) bool { return s.NetID == device.NetID && s.Online }) {
		t.Errorf("found %+v, %v", found, err)
	}
	// None of these has an answer.
	before := srv.Stats().Requests
	wrong := config(mine, "station20")
	wrong.Login = secure.NewLogin("station20", "secret-plc")
	elsewhere := config(mine, "station20")
	elsewhere.TLS = &adsmqtt.TLS{Roots: testcert.New(t, nil, testcert.Authority()).Pool()}
	refused := func(name string, cfg adsmqtt.Config) {
		t.Helper()
		if err := state(cfg, time.Second); err == nil {
			t.Errorf("%s: it has an answer", name)
		}
	}
	refused("another password", wrong)
	refused("another authority", elsewhere)
	refused("a login without rights", config(other, "station21"))
	refused("the NetID of another program, without rights", config(mine, "station21"))
	if n := srv.Stats().Requests - before; n != 0 {
		t.Errorf("%d requests came through", n)
	}
	// As the README says: who may write to a device can speak for each of its clients. It does
	// not see the answer, and the device does what it asks.
	refused("a login that takes the NetID of another client", config(other, "station20"))
	eventually(t, "the request of a wrong sender", func() bool { return srv.Stats().Requests-before == 1 })
}
