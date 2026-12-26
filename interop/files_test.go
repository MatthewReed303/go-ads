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
	"os/exec"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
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
func testFiles(t *testing.T, net string, f Fixture, target ams.Addr, raw []byte) {
	t.Run("server", func(t *testing.T) {
		t.Parallel()
		args := serverArgs(t, net, raw)
		for i, adapter := range []string{"adslib", "ads-rs", "ads-async"} {
			t.Run(adapter, func(t *testing.T) {
				t.Parallel()
				host, local := fmt.Sprintf("%s%d", subnet, 120+i), fmt.Sprintf("192.0.2.%d.1.1", 130+i)
				server := append([]string{"--ip", host, "--tmpfs", "/data:mode=1777"}, args...)
				id := container(t, append(server, "-files", "/data", "-route", fmt.Sprintf("%s=%s%d", local, subnet, 130+i))...)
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
				want("{}", "file-delete", "--path", "new.bin")
				want(missing, "file-delete", "--path", "new.bin")
				if got := shell("ls /data"); got != "big\nsub" {
					t.Error(got)
				}
			})
		}
	})
	// The reference server of ads-rs has one file, with the same bytes whatever is
	// written, and no list. So it shows that a file is opened, read to its end and
	// closed, and that an upload that cannot be checked changes nothing.
	t.Run("client", func(t *testing.T) {
		t.Parallel()
		id := container(t, "--network", net, "--ip", subnet+"18", "-p", "127.0.0.1::48898", image("ads-rs"), "server")
		healthy(t, id)
		c := dial(t, id, ams.NetID{192, 0, 2, 33, 1, 1})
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
