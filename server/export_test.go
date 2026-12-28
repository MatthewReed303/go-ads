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

// FilesOfLinks returns the open files and listings that the server counts for all
// connections, and fails when a connection is remembered without any.
func (s *Server) FilesOfLinks() (n [2]int) {
	f := s.servedFiles()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.links {
		if l.files+l.searches == 0 {
			panic("a connection without files is remembered")
		}
		n[0] += l.files
		n[1] += l.searches
	}
	return n
}
