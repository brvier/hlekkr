package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"

	"hlekkr/core/brand"
)

// journalSocket is where systemd-journald receives native messages.
const journalSocket = "/run/systemd/journal/socket"

// journalHandler writes structured records to journald with its native
// protocol: one datagram per record, one field per attribute (SPEC.md §11).
type journalHandler struct {
	conn   *net.UnixConn
	addr   *net.UnixAddr
	level  slog.Leveler
	attrs  []slog.Attr
	groups string
	mu     *sync.Mutex
}

// newJournalHandler returns a handler when the daemon runs under systemd
// with its output connected to the journal, else nil.
func newJournalHandler(level slog.Leveler, socket string) *journalHandler {
	if socket == "" || (os.Getenv("JOURNAL_STREAM") == "" && socket == journalSocket) {
		return nil
	}
	addr := &net.UnixAddr{Name: socket, Net: "unixgram"}
	conn, err := net.DialUnix("unixgram", nil, addr)
	if err != nil {
		return nil
	}
	return &journalHandler{conn: conn, addr: addr, level: level, mu: &sync.Mutex{}}
}

func (h *journalHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.level.Level() }

func (h *journalHandler) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	for _, a := range as {
		a.Key = h.groups + a.Key
		c.attrs = append(append([]slog.Attr{}, h.attrs...), a)
	}
	return &c
}

func (h *journalHandler) WithGroup(name string) slog.Handler {
	c := *h
	c.groups = h.groups + name + "_"
	return &c
}

func priority(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "3"
	case l >= slog.LevelWarn:
		return "4"
	case l >= slog.LevelInfo:
		return "6"
	}
	return "7"
}

// fieldName turns an attribute key into a journal field name: uppercase
// letters, digits and underscores, not starting with an underscore.
func fieldName(k string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(k) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	s := strings.TrimLeft(b.String(), "_0123456789")
	if s == "" {
		return "FIELD"
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

func appendField(buf *bytes.Buffer, k, v string) {
	if !strings.Contains(v, "\n") {
		buf.WriteString(k + "=" + v + "\n")
		return
	}
	buf.WriteString(k + "\n")
	binary.Write(buf, binary.LittleEndian, uint64(len(v)))
	buf.WriteString(v + "\n")
}

func (h *journalHandler) Handle(_ context.Context, r slog.Record) error {
	var buf bytes.Buffer
	appendField(&buf, "MESSAGE", r.Message)
	appendField(&buf, "PRIORITY", priority(r.Level))
	appendField(&buf, "SYSLOG_IDENTIFIER", brand.DaemonName)
	add := func(a slog.Attr) {
		if a.Key == "" {
			return
		}
		appendField(&buf, fieldName(h.groups+a.Key), a.Value.Resolve().String())
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(func(a slog.Attr) bool { add(a); return true })
	b := buf.Bytes()
	if len(b) > 128<<10 {
		b = b[:128<<10]
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, err := h.conn.Write(b); err != nil {
		// journald restarted: reconnect once.
		c, derr := net.DialUnix("unixgram", nil, h.addr)
		if derr != nil {
			return err
		}
		h.conn.Close()
		*h.conn = *c
		_, err = h.conn.Write(b)
		return err
	}
	return nil
}
