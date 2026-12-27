// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"net"
)

// FileOwners returns how many clients the server remembers for their files.
func (s *Server) FileOwners() int {
	f := s.servedFiles()
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.conns)
}

// RegisterAt is Register on a connection of the test.
func (s *Server) RegisterAt(ctx context.Context, c net.Conn) (*Registration, error) {
	return s.registerAt(ctx, c)
}
