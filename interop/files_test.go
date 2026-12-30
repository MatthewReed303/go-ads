//go:build interop

// SPDX-License-Identifier: MIT

package interop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/interop"
)

// everyByte has all values, line ends and zeros among them, and takes more than
// one request with every client.
var everyByte = func() []byte {
	b := make([]byte, 5000)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return b
}()

// testFiles has the reference clients use the files of package server, and
// package client those of the reference server. It looks at the directory
// itself, and not only at the answers.
func testFiles(t *testing.T, net lan, f interop.Fixture, target ams.Addr, raw []byte) {
	t.Run("server", func(t *testing.T) {
		t.Parallel()
		args := serverArgs(t, net, raw)
		for i, adapter := range net.only(t, []string{"adslib", "ads-rs", "ads-async"}, secureClients) {
			t.Run(adapter, func(t *testing.T) {
				t.Parallel()
				host, local := fmt.Sprintf("%s%d", net.subnet, 120+i), fmt.Sprintf("192.0.2.%d.1.1", 130+i)
				id, _ := net.play(t, host, fmt.Sprint(net.subnet, 110+i), append([]string{"--tmpfs", "/data:mode=1777"}, args...),
					"-files", "/data", "-route", fmt.Sprintf("%s=%s%d", local, net.subnet, 130+i))
				service := f
				service.Port = adscodec.PortSystemService
				p := newPeer(t, net, adapter, 130+i, local, host, service)
				shell := func(command string) string { t.Helper(); return docker(t, "exec", id, "sh", "-c", command) }
				onDisk := func(name string) []byte {
					t.Helper()
					out, err := exec.Command("docker", "exec", id, "cat", "/data/"+name).Output()
					if err != nil {
						t.Errorf("%s: %v", name, err)
					}
					return out
				}
				want := func(expected string, op string, flags ...string) {
					t.Helper()
					if got := p.run(t, op, flags...).String(); got != expected {
						t.Errorf("%s %.60v: %.200s, want %.200s", op, flags, got, expected)
					}
				}
				missing := fmt.Sprint("ads-error ", int(adscodec.CodeNotFound))
				data := func(b []byte) string { return fmt.Sprintf(`{"data":"%x"}`, b) }

				shell("mkdir /data/sub && head -c 3000000 /dev/urandom > /data/big && printf abc > /data/sub/c")
				if adapter == "ads-async" {
					// ads-async-file-names of ads-interop: it cannot send the name of a file.
					want("protocol-error", "file-read", "--path", `sub\c`)
					return
				}
				want(data([]byte("abc")), "file-read", "--path", `sub\c`)
				want(data(onDisk("big")), "file-read", "--path", "big")
				want(missing, "file-read", "--path", "nothing")
				want("{}", "file-write", "--path", "new.bin", "--data", hex.EncodeToString(everyByte))
				if got := onDisk("new.bin"); !bytes.Equal(got, everyByte) {
					t.Errorf("%d other bytes on the disk", len(got))
				}
				want("{}", "file-write", "--path", "new.bin", "--data", "616263")
				if got := onDisk("new.bin"); string(got) != "abc" {
					t.Errorf("%q", got)
				}
				// The path is that of a directory. The library of Beckhoff tells no sizes.
				for path, wanted := range map[string]string{".": "map[big:3000000 new.bin:3 sub:0]", "sub": "map[c:3]"} {
					var list struct {
						Files []struct {
							Name string
							Size *int64
						}
					}
					a := p.run(t, "file-list", "--path", path)
					if !a.OK || json.Unmarshal(a.Result, &list) != nil {
						t.Error(a)
					}
					sizes := map[string]int64{}
					for _, e := range list.Files {
						if (e.Size == nil) != (adapter == "adslib") {
							t.Error(a)
						}
						if sizes[e.Name] = 0; e.Size != nil {
							sizes[e.Name] = *e.Size
						}
					}
					if adapter == "adslib" {
						wanted = strings.NewReplacer(":3000000", ":0", ":3", ":0").Replace(wanted)
					}
					if fmt.Sprint(sizes) != wanted {
						t.Error(sizes, a)
					}
				}
				want("{}", "file-append", "--path", "new.bin", "--data", "64")
				if got := onDisk("new.bin"); string(got) != "abcd" {
					t.Errorf("%q", got)
				}
				if adapter == "adslib" { // the other library has no function to rename a file
					exists := fmt.Sprint("ads-error ", int(adscodec.CodeExists))
					want(exists, "file-rename", "--path", "new.bin", "--to", `sub\c`)
					if got := shell("cat /data/new.bin /data/sub/c"); got != "abcdabc" {
						t.Errorf("%q", got)
					}
					want("{}", "file-rename", "--path", "new.bin", "--to", `sub\c`, "--overwrite", "1")
					want("{}", "file-rename", "--path", `sub\c`, "--to", "new.bin")
					if got := shell("cat /data/new.bin && ls /data/sub"); got != "abcd" {
						t.Errorf("%q", got)
					}
				}
				want("{}", "file-delete", "--path", "new.bin")
				want(missing, "file-delete", "--path", "new.bin")
				if got := shell("ls /data"); got != "big\nsub" {
					t.Error(got)
				}
			})
		}
	})
	t.Run("system-state", func(t *testing.T) {
		t.Parallel()
		if net.forwarded {
			t.Skip("this one has no router in between")
		}
		host, local := net.subnet+"123", "192.0.2.133.1.1"
		container(t, append(append([]string{"--ip", host, "--tmpfs", "/data:mode=1777"}, serverArgs(t, net, raw)...), "-files", "/data", "-route", local+"="+net.subnet+"133")...)
		service := f
		service.Port = adscodec.PortSystemService
		got := newPeer(t, net, "beckhoff-dotnet", 133, local, host, service).run(t, "system-state").String()
		if want := `{"adsState":5,"deviceState":0,"restartIndex":7,"version":{"major":3,"minor":1,"build":4026}}`; got != want {
			t.Error(got)
		}
	})
	t.Run("store", func(t *testing.T) { t.Parallel(); testStore(t, net, f, target) })
	if net.tls != nil {
		return // the server of ads-rs has none, see testWithout
	}
	// The reference server of ads-rs has one file, with the same bytes whatever is
	// written, and no list. So it shows that a file is opened, read to its end and
	// closed, and that an upload that cannot be checked changes nothing.
	t.Run("client", func(t *testing.T) {
		t.Parallel()
		id := net.serve(t, net.subnet+"18", "ads-rs", "--route", "192.0.2.33.1.1="+net.subnet+"1")
		c := dial(t, net, id, ams.NetID{192, 0, 2, 33, 1, 1})
		files, ctx := c.SystemService(target.NetID).Files(), context.Background()
		var got bytes.Buffer
		if n, err := files.ReadFile(ctx, "/etc/passwd", &got, client.ReadOptions{AllowGrowing: true}); err != nil || n != 888 || !bytes.Equal(got.Bytes(), make([]byte, 888)) {
			t.Error(n, err)
		}
		if _, err := files.ReadFile(ctx, "/nope", &got, client.ReadOptions{AllowGrowing: true}); !errors.Is(err, adscodec.CodeNotFound) {
			t.Error(err)
		}
		if rep, err := files.WriteFile(ctx, "/etc/passwd", strings.NewReader("x"), client.WriteOptions{Overwrite: true}); err == nil || rep != (client.FileReport{}) {
			t.Errorf("%+v %v", rep, err)
		}
	})
}

// testStore has package client change the files of the reference server that
// keeps them, and a second library look at what is there. The state, the target
// description and the routes come from the same server.
func testStore(t *testing.T, net lan, f interop.Fixture, target ams.Addr) {
	host, local, second := net.subnet+"19", ams.NetID{192, 0, 2, 34, 1, 1}, "192.0.2.134.1.1"
	id := net.serve(t, host, "beckhoff-dotnet", "--fixture", "files", "--route", local.String()+"="+net.subnet+"1", "--route", second+"="+net.subnet+"134")
	f.Port = adscodec.PortSystemService
	peer := newPeer(t, net, "adslib", 134, second, host, f)
	content := func(path string) []byte {
		t.Helper()
		var read struct{ Data string }
		a := peer.run(t, "file-read", "--path", path)
		if !a.OK || json.Unmarshal(a.Result, &read) != nil {
			t.Errorf("%s: %v", path, a)
		}
		b, err := hex.DecodeString(read.Data)
		if err != nil {
			t.Error(err)
		}
		return b
	}
	ctx := t.Context()
	system := dial(t, net, id, local).SystemService(target.NetID)

	want := adscodec.SystemState{DeviceState: adscodec.DeviceState{ADS: adscodec.StateRun}, RestartIndex: 7, Version: 3, Revision: 1, Build: 4024}
	if s, err := system.State(ctx); err != nil || s != want {
		t.Errorf("%+v %v", s, err)
	}
	if d, err := system.TargetDescription(ctx); err != nil || !strings.HasPrefix(d, "<TcTargetDesc>") || !strings.HasSuffix(d, "</TcTargetDesc>") {
		t.Errorf("%q %v", d, err)
	}
	routes := 2
	if net.tls != nil { // it lets clients in by their certificate, and has no routes
		routes = 0
	} else if net.forwarded {
		routes = 1 // that of the router in between
	}
	if r, err := system.Device().Routes(ctx); err != nil || len(r) != routes {
		t.Errorf("%+v %v", r, err)
	}

	files := system.Files()
	written := func(rep client.FileReport, err error, sent []byte, path string, all []byte) {
		t.Helper()
		n := int64(len(sent))
		if err != nil || rep.Sent != n || rep.Acknowledged != n || rep.Verified != n || rep.Verification != client.VerificationSHA256 ||
			rep.SHA256 != sha256.Sum256(sent) || rep.Target != client.FileChanged {
			t.Errorf("%s: %+v %v", path, rep, err)
		}
		if got := content(path); !bytes.Equal(got, all) {
			t.Errorf("%s has %d other bytes", path, len(got))
		}
	}
	big := bytes.Repeat(everyByte, 200) // more than one request
	rep, err := files.WriteFile(ctx, `\data\a.bin`, bytes.NewReader(big), client.WriteOptions{})
	written(rep, err, big, `\data\a.bin`, big)
	if rep, err := files.WriteFile(ctx, `\data\a.bin`, strings.NewReader("x"), client.WriteOptions{}); !errors.Is(err, client.ErrFileExists) || rep.Target != client.FileUnchanged {
		t.Errorf("%+v %v", rep, err)
	}
	rep, err = files.WriteFile(ctx, `\data\a.bin`, bytes.NewReader(everyByte), client.WriteOptions{Overwrite: true})
	written(rep, err, everyByte, `\data\a.bin`, everyByte)
	rep, err = files.AppendFile(ctx, `\data\a.bin`, strings.NewReader("more"), client.AppendOptions{})
	written(rep, err, []byte("more"), `\data\a.bin`, append(bytes.Clone(everyByte), "more"...))
	rep, err = system.BootFiles().WriteFile(ctx, "b.bin", strings.NewReader("boot"), client.WriteOptions{})
	written(rep, err, []byte("boot"), `\boot\b.bin`, []byte("boot"))

	if a := peer.run(t, "file-write", "--path", `\data\c.bin`, "--data", "0102"); !a.OK {
		t.Error(a)
	}
	var fail *client.FileError
	if err := files.RenameFile(ctx, `\data\c.bin`, `\data\a.bin`, client.RenameOptions{}); !errors.Is(err, adscodec.CodeExists) || !errors.As(err, &fail) || fail.Report.Target != client.FileUnknown {
		t.Error(err) // an ADS error alone does not say that nothing changed
	}
	if got := content(`\data\c.bin`); !bytes.Equal(got, []byte{1, 2}) {
		t.Errorf("%x", got)
	}
	if got := content(`\data\a.bin`); !bytes.HasSuffix(got, []byte("more")) {
		t.Errorf("%x", got)
	}
	if err := files.RenameFile(ctx, `\data\c.bin`, `\data\a.bin`, client.RenameOptions{Overwrite: true}); err != nil {
		t.Error(err)
	}
	if got := content(`\data\a.bin`); !bytes.Equal(got, []byte{1, 2}) {
		t.Errorf("%x", got)
	}
	// Nothing is left of the temporary files.
	list, err := files.List(ctx, `\data\*`)
	names := map[string]int64{}
	for _, e := range list {
		names[string(e.Name)] = int64(e.Size)
	}
	if err != nil || fmt.Sprint(names) != "map[a.bin:2 sub:0]" {
		t.Error(names, err)
	}
	if err := files.DeleteFile(ctx, `\data\sub`); !errors.Is(err, client.ErrDirectory) {
		t.Error(err)
	}
	if err := files.DeleteFile(ctx, `\data\a.bin`); err != nil {
		t.Error(err)
	}
	if a := peer.run(t, "file-read", "--path", `\data\a.bin`); a.String() != fmt.Sprint("ads-error ", int(adscodec.CodeNotFound)) {
		t.Error(a)
	}
}
