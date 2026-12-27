package transport

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"net"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
)

// The preamble (docs/CRYPTO.md §2): 32 bytes from each side before TLS,
// which decide the TLS client. TCP no longer does when both devices dialed
// each other at once (simultaneous open, docs/PROTOCOL.md).
const (
	preambleSize = 32
	nonceSize    = 16

	roleDial   = "dial"
	roleAccept = "accept"
)

// ErrNoAnswer: the dialed side closed without a valid preamble. Another
// device at a stale address, or one without the preamble, answers so.
var ErrNoAnswer = errors.New("transport: no answer to the preamble")

// preamble is nonce ‖ SHA-256(label ‖ 0 ‖ role ‖ 0 ‖ id ‖ nonce)[:16].
func preamble(role string, id identity.DeviceID, nonce []byte) []byte {
	h := sha256.New()
	h.Write([]byte(brand.PreambleLabel))
	h.Write([]byte{0})
	h.Write([]byte(role))
	h.Write([]byte{0})
	h.Write(id[:])
	h.Write(nonce)
	out := append(make([]byte, 0, nonceSize+sha256.Size), nonce...)
	return h.Sum(out)[:preambleSize]
}

func newNonce() ([]byte, error) {
	b := make([]byte, nonceSize)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, nil
}

// validPreamble tells whether p is the preamble of role for id.
func validPreamble(p []byte, role string, id identity.DeviceID) bool {
	return len(p) == preambleSize && subtle.ConstantTimeCompare(p, preamble(role, id, p[:nonceSize])) == 1
}

// exchange bounds the preamble by the connection's timeout and by ctx, and
// returns the options for what follows with the time left.
func exchange(ctx context.Context, raw net.Conn, opts Options, f func() error) (Options, error) {
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	raw.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { raw.SetDeadline(time.Unix(1, 0)) })
	err := f()
	if !stop() || err != nil {
		raw.Close()
		if err == nil {
			err = ctx.Err()
		}
		return opts, err
	}
	opts.Timeout = time.Until(deadline)
	if opts.Timeout <= 0 {
		raw.Close()
		return opts, context.DeadlineExceeded
	}
	return opts, nil
}

// Accept authenticates a connection accepted on a listener: the preamble,
// then TLS as the server (see Server). A client that does not know this
// device's ID gets nothing at all.
func Accept(ctx context.Context, raw net.Conn, opts Options, accept AcceptFunc) (*Conn, error) {
	opts, err := exchange(ctx, raw, opts, func() error {
		p := make([]byte, preambleSize)
		if _, err := io.ReadFull(raw, p); err != nil || !validPreamble(p, roleDial, opts.Identity.ID) {
			return ErrAuth
		}
		nonce, err := newNonce()
		if err != nil {
			return err
		}
		_, err = raw.Write(preamble(roleAccept, opts.Identity.ID, nonce))
		return err
	})
	if err != nil {
		return nil, err
	}
	return Server(ctx, raw, opts, accept)
}

// Connect authenticates a connection this device dialed to the device
// expect: the preamble, then TLS as the client, or as the server when both
// devices dialed each other at once and the preamble says so. Either way
// the peer must be expect. A recovery proof goes only in a client's Auth.
func Connect(ctx context.Context, raw net.Conn, opts Options, expect identity.DeviceID) (*Conn, error) {
	var client bool
	opts, err := exchange(ctx, raw, opts, func() error {
		nonce, err := newNonce()
		if err != nil {
			return err
		}
		if _, err := raw.Write(preamble(roleDial, expect, nonce)); err != nil {
			return err
		}
		p := make([]byte, preambleSize)
		if _, err := io.ReadFull(raw, p); err != nil {
			return ErrNoAnswer
		}
		switch {
		case validPreamble(p, roleAccept, expect):
			client = true
		case validPreamble(p, roleDial, opts.Identity.ID):
			// Simultaneous open: the larger nonce is the client.
			switch bytes.Compare(nonce, p[:nonceSize]) {
			case 1:
				client = true
			case 0:
				return ErrAuth
			}
		default:
			return ErrNoAnswer
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if client {
		return Client(ctx, raw, opts, expect)
	}
	return Server(ctx, raw, opts, func(p Peer) error {
		if p.ID != expect {
			return ErrUnexpectedPeer
		}
		return nil
	})
}
