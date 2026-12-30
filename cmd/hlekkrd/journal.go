package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"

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

// underJournal tells whether the standard error goes to the journal: systemd
// puts the device and the inode of that stream in JOURNAL_STREAM. The
// variable alone says nothing, everything started from the session inherits
// it, a terminal and what is run in it included.
func underJournal() bool {
	info, err := os.Stderr.Stat()
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && os.Getenv("JOURNAL_STREAM") == fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}

// newJournalHandler returns a handler when the daemon runs under systemd
// with its output connected to the journal, else nil. Another socket than
// journald's is always used.
func newJournalHandler(level slog.Leveler, socket string) *journalHandler {
	if socket == "" || (socket == journalSocket && !underJournal()) {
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
	c.attrs = slices.Clone(h.attrs)
	for _, a := range as {
		a.Key = h.groups + a.Key
		c.attrs = append(c.attrs, a)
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
	add := func(groups string, a slog.Attr) {
		if a.Key == "" {
			return
		}
		appendField(&buf, fieldName(groups+a.Key), a.Value.Resolve().String())
	}
	for _, a := range h.attrs {
		add("", a)
	}
	r.Attrs(func(a slog.Attr) bool { add(h.groups, a); return true })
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
