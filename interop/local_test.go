//go:build interop

// SPDX-License-Identifier: MIT

package interop

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/internal/interop"
)

// machine is a container with a router. Programs that share its network and its
// /run/ads-interop are programs of the same machine.
type machine struct {
	id      string
	router  string   // address for programs
	program []string // docker run arguments of the test server, as such a program
	target  string   // NetID of the devices
}

// shared are the arguments of docker run for a program.
func (m machine) shared() []string {
	return []string{"--network", "container:" + m.id, "--volumes-from", m.id}
}

// here runs package client as a program.
func (m machine) here(t *testing.T, port uint16) {
	t.Helper()
	args := slices.Concat([]string{"run", "--rm"}, m.shared(), m.program, []string{"-probe", m.router, "-port", fmt.Sprint(port)})
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil || !strings.HasPrefix(string(out), "ok as "+m.target+":") {
		t.Errorf("package client at port %d: %v, %s", port, err, out)
	}
}

// serve starts a program that is a device, and waits until it has its port.
func (m machine) serve(t *testing.T, ready string, args ...string) {
	t.Helper()
	id := container(t, slices.Concat(m.shared(), args)...)
	eventually(t, "the program is registered", func() bool { return strings.Contains(docker(t, "logs", id), ready) })
}

// peer runs a reference client as a program.
func (m machine) peer(t *testing.T, adapter string, port uint16, notifies bool) {
	t.Helper()
	for _, step := range []struct {
		operation string
		args      []string
		want      string
	}{
		{"state", nil, `"adsState":5`},
		{"write", []string{"--symbol", "Main.watched", "--data", "0102"}, `"result":{}`},
		{"read", []string{"--symbol", "Main.watched", "--length", "2"}, `"data":"0102"`},
		{"notify", []string{"--symbol", "Main.watched", "--data", "0304"}, `"samples":["0102","0304"]`},
	} {
		if step.operation == "notify" && !notifies {
			continue
		}
		args := slices.Concat([]string{"run", "--rm"}, m.shared(), []string{image(adapter), "client", step.operation,
			"--local-router", m.router, "--target-netid", m.target, "--target-port", fmt.Sprint(port)}, step.args)
		out, _ := exec.Command("docker", args...).Output()
		if got := strings.ReplaceAll(string(out), `": `, `":`); !strings.Contains(got, step.want) {
			t.Errorf("%s %s at port %d: %s", adapter, step.operation, port, out)
		}
	}
}

// testLocal has programs of several implementations at one router: that of Beckhoff's
// .NET packages, and the one here.
func testLocal(t *testing.T, net lan) {
	f, raw := fixture(t, "baseline")
	server := serverArgs(t, net, raw)
	// Without the network, which is that of the router, and without a TCP address.
	program := slices.Clone(server[2:])
	const tcp, socket = "127.0.0.1:48900", "/run/ads-interop/ams.sock"
	for i, channel := range []string{"tcp", "unix"} {
		router, peers := tcp, chosen.Of([]string{"beckhoff-dotnet", "ads-rs", "ads-client"}, false)
		if channel == "unix" {
			router, peers = "unix:"+socket, chosen.Of([]string{"beckhoff-dotnet"}, false) // the others have TCP only
		}
		t.Run("the .NET router, "+channel, func(t *testing.T) {
			t.Parallel()
			// Other tests run at the same time in this network: 70 to 75 are of this one.
			flags := []string{"server", "--route", fmt.Sprintf("192.0.2.%d.1.1=%s%d", 74+i, net.subnet, 74+i)}
			if channel == "unix" {
				flags = append(flags, "--local-socket", socket)
			}
			host := fmt.Sprintf("%s%d", net.subnet, 70+i)
			id := container(t, slices.Concat(net.at(host), volume(t, net.name+"-dotnet-"+channel), []string{image(serverOf(t, stand))}, flags)...)
			healthy(t, id)
			m := machine{id: id, router: router, program: program, target: f.NetID}
			m.serve(t, "registered", append(slices.Clone(program), "-register", router, "-port", "26000", "-dotnet")...)
			m.here(t, f.Port)
			m.here(t, 26000)
			for _, a := range peers {
				m.peer(t, a, 26000, true)
			}
			// From another machine, through that router.
			if !chosen.Has("adslib") {
				t.Logf("not tested: through that router from another machine, %s", chosen.Client("adslib"))
				return
			}
			p := newPeer(t, net, "adslib", 74+i, fmt.Sprintf("192.0.2.%d.1.1", 74+i), host, f)
			if a := p.run(t, "state", "--target-port", "26000"); !a.OK || !strings.Contains(string(a.Result), `"adsState":5`) {
				t.Errorf("AdsLib: %+v", a)
			}
		})
		t.Run("the router here, "+channel, func(t *testing.T) {
			t.Parallel()
			host := fmt.Sprintf("%s%d", net.subnet, 72+i)
			id := container(t, slices.Concat([]string{"--ip", host}, volume(t, net.name+"-here-"+channel), server, []string{"-dotnet", "-local", router})...)
			eventually(t, "the server runs", func() bool { return docker(t, "inspect", "-f", "{{.State.Running}}", id) == "true" })
			m := machine{id: id, router: router, program: program, target: f.NetID}
			m.serve(t, `"ready"`, image(serverOf(t, stand)), "server", "--local-router", router, "--ads-port", "26000")
			m.here(t, f.Port)
			m.here(t, 26000)
			for _, a := range peers {
				m.peer(t, a, f.Port, true)
				m.peer(t, a, 26000, a != "ads-rs") // it refuses the length of the .NET server
			}
		})
	}
}

// volume returns the arguments of docker run for a new /run/ads-interop that programs
// can share.
func volume(t *testing.T, name string) []string {
	t.Helper()
	args := []string{"--volume", name + ":/run/ads-interop"}
	docker(t, "volume", "create", name)
	t.Cleanup(func() { docker(t, "volume", "rm", name) })
	docker(t, slices.Concat([]string{"run", "--rm"}, args, []string{image(serverOf(t, stand)), "version"})...) // its user owns the directory then
	return args
}

// testLogin has clients of others that present a user and a password to package server.
// No server of others takes one, so package client is not tested this way.
func testLogin(t *testing.T, net lan, f interop.Fixture, raw []byte) {
	plain := lan{name: net.name, subnet: net.subnet}
	args := serverArgs(t, plain, raw)
	i := slices.Index(args, "-listen")
	args[i+1] = ":8016"
	args = append([]string{"-v", net.tls.dir + ":/tls:ro"}, append(args, "-tls", "/tls/server.pem", "-login", "Administrator:1", "-route", "192.0.2.254.1.1=192.0.2.254", "-dotnet")...)
	for i, adapter := range secureClients {
		t.Run(adapter, func(t *testing.T) {
			t.Parallel()
			host := fmt.Sprintf("%s%d", net.subnet, 100+i)
			id := container(t, append([]string{"--ip", host}, args...)...)
			eventually(t, "the server runs", func() bool { return docker(t, "inspect", "-f", "{{.State.Running}}", id) == "true" })
			run := func(login ...string) (a answer) {
				t.Helper()
				flags := slices.Concat([]string{"run", "--rm"}, net.at(fmt.Sprintf("%s%d", net.subnet, 110+i)), []string{image(adapter), "client", "state",
					"--host", host, "--target-netid", f.NetID, "--target-port", fmt.Sprint(f.Port), "--local-netid", fmt.Sprintf("192.0.2.%d.1.1", 110+i),
					"--tls-cert", "/tls/client.pem", "--tls-fingerprint", net.tls.server.Fingerprint().String()}, login)
				out, _ := exec.Command("docker", flags...).Output()
				if err := json.Unmarshal(out, &a); err != nil {
					t.Fatalf("%q, %v", out, err)
				}
				return a
			}
			if a := run(); a.OK {
				t.Error("without a login")
			}
			if a := run("--tls-user", "Administrator", "--tls-password", "wrong"); a.OK {
				t.Error("with a wrong password")
			}
			if a := run(); a.OK {
				t.Error("after a wrong password")
			}
			if a := run("--tls-user", "Administrator", "--tls-password", "1"); !a.OK {
				t.Errorf("with the login: %+v", a.Error)
			}
			if a := run(); !a.OK {
				t.Errorf("after the login: %+v", a.Error)
			}
			log := logged(t, id, has("RouteAdded"))
			if strings.Count(log, "RouteAdded") != 1 {
				t.Errorf("the events of the server:\n%s", log)
			}
		})
	}
}
