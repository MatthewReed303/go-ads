// SPDX-License-Identifier: MIT

package capture

import (
	"encoding/binary"
	"path/filepath"
)

// Seeds returns messages of the captures in dir for fuzz tests: the first one
// of each command, answer or not, index group and length.
func Seeds(dir string) ([]Message, error) {
	m, err := Load(dir)
	if err != nil {
		return nil, err
	}
	type kind struct {
		udp            bool
		command, flags uint16
		group          uint32
		length         int
	}
	var all []Message
	seen := map[kind]bool{}
	for _, c := range m.Captures {
		f, err := Open(filepath.Join(dir, c.File))
		if err != nil {
			return nil, err
		}
		for _, m := range f.Messages {
			k := kind{udp: m.UDP, length: len(m.Data)}
			if !m.UDP && len(m.Data) >= HeaderLen+4 {
				k.command, k.flags = binary.LittleEndian.Uint16(m.Data[22:]), binary.LittleEndian.Uint16(m.Data[24:])
				k.group = binary.LittleEndian.Uint32(m.Data[HeaderLen:])
			}
			if !seen[k] {
				seen[k] = true
				all = append(all, m)
			}
		}
	}
	return all, nil
}
