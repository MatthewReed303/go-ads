// SPDX-License-Identifier: MIT

package handshake

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
)

// joined returns both ends of a connection in memory, on which a write waits until the
// other side reads, and what is below the end of the client. keys gets the secrets.
func joined(t *testing.T, keys io.Writer) (client, server *Conn, raw net.Conn) {
	t.Helper()
	w := fingerprints(testcert.New(t, nil), testcert.New(t, nil))
	c, err := NewClient(w.c, "")
	if err != nil {
		t.Fatal(err)
	}
	c.tls.KeyLogWriter = keys
	s, err := NewServer(w.s)
	if err != nil {
		t.Fatal(err)
	}
	raw, b := net.Pipe()
	t.Cleanup(func() { _, _ = raw.Close(), b.Close() })
	done := make(chan end)
	go func() {
		conn, about, err := s.Accept(t.Context(), b, 5*time.Second, may(func(ams.NetID, bool) bool { return true }))
		done <- end{conn, about, err}
	}()
	client, _, err = c.Connect(t.Context(), raw, 5*time.Second, plc)
	other := <-done
	if err != nil || other.err != nil {
		t.Fatal(err, other.err)
	}
	return client, other.conn, raw
}

// blocked returns a connection whose Read waits in a write: it got a record that is
// wrong, and the other side does not read the alert about it.
func blocked(t *testing.T) (c *Conn, read <-chan error) {
	t.Helper()
	_, c, raw := joined(t, nil)
	// What the user says about the last frame is not about this write.
	if err := c.SetWriteDeadline(time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	below := &waiting{Conn: c.Conn, writes: make(chan struct{}, 8)}
	c.Conn = below
	done := make(chan error, 1)
	go func() {
		_, err := c.Read(make([]byte, 1))
		done <- err
	}()
	if _, err := raw.Write(append([]byte{23, 3, 3, 0, 32}, make([]byte, 32)...)); err != nil {
		t.Fatal(err)
	}
	<-below.writes
	return c, done
}

// waiting tells when a write begins.
type waiting struct {
	net.Conn
	writes chan struct{}
}

func (w *waiting) Write(b []byte) (int, error) {
	w.writes <- struct{}{}
	return w.Conn.Write(b)
}

// soon is far below the ten seconds after which the write ends without Close. These
// tests take real time: crypto/tls waits for a lock, with which the clock of a synctest
// bubble stands still.
const soon = 5 * time.Second

// Close does not wait for a write of crypto/tls that the other side does not read, nor
// for the message about the end. No deadline that comes after it makes it wait longer.
func TestCloseDoesNotWait(t *testing.T) {
	for name, late := range map[string][]time.Time{"alone": nil, "with later deadlines": {{}, time.Now().Add(time.Hour)}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, read := blocked(t)
			start, done := time.Now(), make(chan struct{})
			go func() { _ = c.Close(); close(done) }()
			for ended := false; !ended && len(late) > 0; {
				c.mu.Lock()
				ended = !c.end.IsZero()
				c.mu.Unlock()
			}
			for _, d := range late {
				_ = c.SetWriteDeadline(d)
			}
			<-done
			if d := time.Since(start); d > soon {
				t.Errorf("Close took %s", d)
			}
			if err := <-read; err == nil {
				t.Error("Read has no error")
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		_, c, _ := joined(t, nil)
		start := time.Now()
		if err := c.Close(); err == nil {
			t.Error("the message was sent")
		}
		if d := time.Since(start); d != closeWait {
			t.Errorf("without a write before it, Close took %s", d)
		}
		if err := c.Close(); !errors.Is(err, net.ErrClosed) {
			t.Errorf("Close again: %v", err)
		}
	})
}

// A peer that does not read cannot hold a write of crypto/tls for ever, and a frame
// that waits behind it keeps to its own deadline.
func TestOwnWriteEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, read := blocked(t)
		start := time.Now()
		if err := <-read; err == nil || time.Since(start) != ownWait {
			t.Errorf("%v after %s", err, time.Since(start))
		}
		_ = c.Close()
	})
	c, read := blocked(t)
	start := time.Now()
	if err := c.SetDeadline(start.Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Write([]byte("frame")); n != 0 || err == nil || time.Since(start) > soon {
		t.Errorf("%d, %v after %s", n, err, time.Since(start))
	}
	<-read
	_ = c.Close()
}

// newKey is the record with which a client of TLS 1.3 asks for new keys, as the record
// of the given number. keys is the key log.
func newKey(t *testing.T, keys []byte, suite uint16, number byte) []byte {
	t.Helper()
	if suite != tls.TLS_AES_128_GCM_SHA256 {
		t.Fatalf("this test cannot encrypt for %s", tls.CipherSuiteName(suite))
	}
	var secret []byte
	for line := range bytes.Lines(keys) {
		if f := bytes.Fields(line); string(f[0]) == "CLIENT_TRAFFIC_SECRET_0" {
			secret, _ = hex.DecodeString(string(f[2]))
		}
	}
	expand := func(label string, n int) []byte { // RFC 8446, section 7.1
		label = "tls13 " + label
		b, err := hkdf.Expand(sha256.New, secret, string([]byte{0, byte(n), byte(len(label))})+label+"\x00", n)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	block, err := aes.NewCipher(expand("key", 16))
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := expand("iv", 12)
	nonce[11] ^= number
	message := []byte{24, 0, 0, 1, 1, 22} // KeyUpdate, update_requested, in a handshake record
	head := []byte{23, 3, 3, 0, byte(len(message) + aead.Overhead())}
	return aead.Seal(head, nonce, message, head)
}

// The answer to a new key goes out long after the deadline of the last frame. With that
// deadline it would fail, and every frame after it.
func TestNewKeyWhenIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var keys bytes.Buffer
		client, server, raw := joined(t, &keys)
		got := make(chan string, 2)
		go func() {
			for range 2 {
				b := make([]byte, 5)
				_, err := io.ReadFull(client, b)
				got <- fmt.Sprint(string(b), err)
			}
		}()
		send := func(frame string) {
			t.Helper()
			if err := server.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if n, err := server.Write([]byte(frame)); n != len(frame) || err != nil {
				t.Errorf("%d, %v", n, err)
			}
			if s := <-got; s != frame+"<nil>" {
				t.Error(s)
			}
		}
		send("first")
		time.Sleep(time.Hour)
		if err := server.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		read := make(chan error, 1)
		go func() {
			_, err := server.Read(make([]byte, 1))
			read <- err
		}()
		before := server.sent.Load()
		if _, err := raw.Write(newKey(t, keys.Bytes(), server.tls.ConnectionState().CipherSuite, 1)); err != nil { // 0 was the identification
			t.Fatal(err)
		}
		if err := <-read; !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("the record was refused: %v", err)
		}
		if server.sent.Load() == before {
			t.Error("there was no answer to the new key")
		}
		send("later")
	})
}

// may makes what Accept asks out of a yes or no.
func may(ok func(ams.NetID, bool) bool) Asked {
	return Asked{Allowed: func(about secure.Connection, login bool) error {
		if !ok(about.Router, login) {
			return errors.New("no route")
		}
		return nil
	}}
}
