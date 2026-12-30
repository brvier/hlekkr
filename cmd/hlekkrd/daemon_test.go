package main

import (
	"encoding/binary"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/node"
)

func TestJournalHandler(t *testing.T) {
	sock := filepath.Join(shortDir(t), "journal.sock")
	srv, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := newJournalHandler(slog.LevelInfo, sock)
	if h == nil {
		t.Fatal("no handler")
	}
	log := slog.New(h).With("device", "ABCDEFG")
	log.Debug("hidden")
	log.Warn("cannot open folder", "folder", "docs", "err", "line one\nline two")
	buf := make([]byte, 64<<10)
	n, _, err := srv.ReadFromUnix(buf)
	if err != nil {
		t.Fatal(err)
	}
	msg := string(buf[:n])
	for _, want := range []string{"MESSAGE=cannot open folder\n", "PRIORITY=4\n", "DEVICE=ABCDEFG\n", "FOLDER=docs\n", "SYSLOG_IDENTIFIER="} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in %q", want, msg)
		}
	}
	// A multi-line value uses the binary form: name, length, value.
	i := strings.Index(msg, "ERR\n")
	if i < 0 {
		t.Fatalf("no binary ERR field in %q", msg)
	}
	l := binary.LittleEndian.Uint64([]byte(msg[i+4 : i+12]))
	if got := msg[i+12 : i+12+int(l)]; got != "line one\nline two" {
		t.Fatalf("ERR = %q", got)
	}
	if fieldName("_x-y.z") != "X_Y_Z" || fieldName("9") != "FIELD" {
		t.Fatal("fieldName")
	}
}

func TestNotifierRejectsBlankCommand(t *testing.T) {
	for _, command := range []string{"", "   ", "\t\n"} {
		if nt := newNotifier(command, slog.New(slog.DiscardHandler)); nt != nil {
			t.Fatalf("blank command %q created a notifier", command)
		}
	}
}

func TestNotifierNotifiesNewProblemsOnce(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "sent")
	script := filepath.Join(dir, "notify")
	os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s|' \"$@\" >> "+out+"\necho >> "+out+"\n"), 0o755)
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no shell")
	}
	nt := newNotifier(script, slog.New(slog.DiscardHandler))
	now := time.Now()
	nt.now = func() time.Time { return now }
	conflict := node.Problem{Level: "warning", Kind: "conflict", Folder: "docs", Name: "a.conflict-X.txt", Message: "conflict copy"}
	root := node.Problem{Level: "error", Kind: "root-missing", Folder: "photos", Message: "folder root missing"}
	nt.check([]node.Problem{conflict})       // first sight: not yet
	nt.check([]node.Problem{conflict, root}) // conflict notified
	nt.check([]node.Problem{conflict, root}) // root notified, conflict not again
	nt.check(nil)                            // both gone
	now = now.Add(quiet)
	nt.check([]node.Problem{root})
	nt.check([]node.Problem{root}) // back: notified again
	// The same problem on another device is another notification.
	remote := root
	remote.Source, remote.SourceName = "PI", "pi"
	nt.check([]node.Problem{root, remote})
	nt.check([]node.Problem{root, remote})
	b, _ := os.ReadFile(out)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 4 || !strings.Contains(lines[3], "racine absente (disque non monté ?) (pi)") {
		t.Fatalf("%d notifications: %q", len(lines), b)
	}
	if !strings.Contains(lines[0], "conflit") || !strings.Contains(lines[0], "docs/a.conflict-X.txt") ||
		!strings.Contains(lines[1], "--urgency=critical") || !strings.Contains(lines[1], "racine absente") {
		t.Fatalf("unexpected notifications: %q", b)
	}
}
