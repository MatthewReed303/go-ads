// SPDX-License-Identifier: MIT

package client

import (
	"io/fs"
	"net"
	"os"
)

// localSockets are where the router is by default on Beckhoff RT Linux and on TwinCAT/BSD,
// according to the documentation of the .NET package Beckhoff.TwinCAT.Ads.Abstractions.
var localSockets = []string{"/run/ams/tcsyssrv.ams.sock", "/var/run/ams/tcsyssrv.ams.sock"}

// LocalRouterAddress returns where the AMS router of this machine is expected, for
// [Dial] with [WithRegistration]: the Unix socket tcsyssrv.ams.sock in
// /run/ams or /var/run/ams when there is one, and otherwise port 48898 on 127.0.0.1. It
// does not connect.
func LocalRouterAddress() string { return localRouter(localSockets) }

func localRouter(sockets []string) string {
	for _, socket := range sockets {
		if info, err := os.Stat(socket); err == nil && info.Mode()&fs.ModeSocket != 0 {
			return "unix:" + socket
		}
	}
	return net.JoinHostPort("127.0.0.1", DefaultPort)
}
