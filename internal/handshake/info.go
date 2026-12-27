// SPDX-License-Identifier: MIT

package handshake

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/secure"
)

// The flags of an identification.
const (
	flagResponse   = 0x001
	flagAllowed    = 0x002 // AMS frames may follow
	flagSelfSigned = 0x010
	flagAddRemote  = 0x080 // add a route, for the user in the request
	flagForceLogin = 0x100 // check the password also when the certificate is known
	flagsKnown     = 0x1FF
)

const (
	infoSize  = 64
	nameRoom  = 32   // of the first 64 bytes
	nameMax   = 1024 // with the zero at its end
	infoLimit = infoSize + nameMax - nameRoom + 2*255
	version   = 1
)

// info is what each side says about itself after the TLS handshake: the
// TlsConnectInfo of AdsLib.
type info struct {
	flags uint16
	error uint8
	netID ams.NetID
	name  string
	login bool // it had a user name or a password, which are not kept
}

// append adds the bytes of i, whose name was checked.
func (i info) append(b []byte) []byte {
	le := binary.LittleEndian
	name := append([]byte(i.name), 0)
	size, long := infoSize, 0
	if len(name) > nameRoom {
		long = len(name)
		size += long - nameRoom
	}
	b = le.AppendUint16(b, uint16(size))
	b = le.AppendUint16(b, i.flags)
	b = append(b, version, i.error)
	b = append(b, i.netID[:]...)
	b = append(b, 0, 0) // no user name and no password
	b = le.AppendUint16(b, uint16(long))
	b = append(b, make([]byte, 16)...)
	b = append(b, name...)
	return append(b, make([]byte, max(0, nameRoom-len(name)))...)
}

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", secure.ErrMalformed, fmt.Sprintf(format, args...))
}

// checkName tells whether a name can be sent.
func checkName(s string) error {
	if len(s) >= nameMax || bytes.IndexByte([]byte(s), 0) >= 0 {
		return fmt.Errorf("%w: the host name has %d bytes or a zero, the most is %d", secure.ErrConfig, len(s), nameMax-1)
	}
	return nil
}

// readInfo reads an answer, or a request. It reads no byte more than it has.
func readInfo(r io.Reader, response bool) (info, error) {
	var b [infoLimit]byte
	if _, err := io.ReadFull(r, b[:infoSize]); err != nil {
		return info{}, fmt.Errorf("identification: %w", err)
	}
	le := binary.LittleEndian
	size, flags := int(le.Uint16(b[:])), le.Uint16(b[2:])
	i := info{flags: flags, error: b[5], netID: ams.NetID(b[6:12])}
	if b[4] != version { // before anything whose meaning depends on it
		return i, fmt.Errorf("%w: version %d: %w", secure.ErrMalformed, b[4], secure.RefusedVersion)
	}
	if got := flags&flagResponse != 0; got != response {
		return i, malformed("a request and an answer are confused, flags %#x", flags)
	}
	if flags&^flagsKnown != 0 {
		return i, malformed("unknown flags %#x", flags)
	}
	user, password, long := int(b[12]), int(b[13]), int(le.Uint16(b[14:]))
	rest := 0
	if long > nameRoom {
		rest = long - nameRoom
	}
	if long > nameMax || size != infoSize+rest+user+password {
		return i, malformed("%d bytes, with a name of %d, a user of %d and a password of %d", size, long, user, password)
	}
	if _, err := io.ReadFull(r, b[infoSize:size]); err != nil {
		return i, fmt.Errorf("identification: %w", err)
	}
	name := b[infoSize-nameRoom : infoSize+rest]
	end := bytes.IndexByte(name, 0)
	if end < 0 || long != 0 && end != long-1 {
		return i, malformed("the host name does not end where it has to")
	}
	i.name = string(name[:end])
	i.login = user+password > 0
	clear(b[infoSize+rest:])
	return i, nil
}
