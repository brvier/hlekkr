package transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	"hlekkr/core/brand"
)

// recorder is a connection that keeps what is written to it and has
// nothing to read.
type recorder struct {
	net.Conn
	buf bytes.Buffer
}

func (r *recorder) Write(p []byte) (int, error)      { return r.buf.Write(p) }
func (r *recorder) Read([]byte) (int, error)         { return 0, io.EOF }
func (r *recorder) Close() error                     { return nil }
func (r *recorder) SetDeadline(time.Time) error      { return nil }
func (r *recorder) SetReadDeadline(time.Time) error  { return nil }
func (r *recorder) SetWriteDeadline(time.Time) error { return nil }

// clientHello returns the first flight of a genuine client.
func clientHello(t testing.TB) []byte {
	cfg, err := TLSConfig(newID(t))
	if err != nil {
		t.Fatal(err)
	}
	r := &recorder{}
	tls.Client(r, cfg).Handshake()
	return r.buf.Bytes()
}

// FuzzServerRawBytes feeds arbitrary bytes to a listener's side before any
// TLS: the public port's first contact (SPEC.md phase 3). The server must
// fail without panicking. Without a valid preamble it sends nothing at all;
// with one, whatever it sends must name neither the device nor the
// software, nor carry the device's ML-DSA key.
func FuzzServerRawBytes(f *testing.F) {
	srv := newID(f)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.Fatal(err)
	}
	defer ln.Close()
	hello := clientHello(f)
	f.Add(hello)
	f.Add(hello[:len(hello)/2])
	f.Add([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"))
	f.Add([]byte("SSH-2.0-OpenSSH_9.9\r\n"))
	f.Add([]byte{0x16, 0x03, 0x01, 0xff, 0xff})
	f.Add([]byte{})
	valid := preamble(roleDial, srv.ID, make([]byte, nonceSize))
	f.Add(append(valid, hello...))
	f.Add(valid)
	secrets := [][]byte{[]byte("pivot-secret-name"), []byte(brand.Name), srv.MLPublic()}
	f.Fuzz(func(t *testing.T, data []byte) {
		errc := make(chan error, 1)
		go func() {
			raw, err := ln.Accept()
			if err != nil {
				errc <- err
				return
			}
			_, err = Accept(context.Background(), raw,
				Options{Identity: srv, Name: "pivot-secret-name", Timeout: 2 * time.Second},
				func(Peer) error { return nil })
			errc <- err
		}()
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.Write(data)
		c.(*net.TCPConn).CloseWrite()
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		got, _ := io.ReadAll(c)
		if err := <-errc; err == nil {
			t.Fatal("server completed with raw bytes")
		}
		if len(got) > 0 && (len(data) < preambleSize || !validPreamble(data[:preambleSize], roleDial, srv.ID)) {
			t.Fatalf("server answered %d bytes without a valid preamble", len(got))
		}
		for _, s := range secrets {
			if len(s) > 0 && bytes.Contains(got, s) {
				t.Fatalf("server sent %q", s)
			}
		}
	})
}
