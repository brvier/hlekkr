package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"hlekkr/core/node"
	"hlekkr/core/pairing"
)

// openTerminal returns both ends of a pseudo-terminal.
func openTerminal(t *testing.T) (keyboard, terminal *os.File) {
	t.Helper()
	keyboard, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { keyboard.Close() })
	if err := unix.IoctlSetPointerInt(int(keyboard.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(keyboard.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	if terminal, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { terminal.Close() })
	return keyboard, terminal
}

// question tells when something is asked.
type question struct {
	mu    sync.Mutex
	text  bytes.Buffer
	asked chan struct{}
}

func (q *question) Write(b []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.text.Len() == 0 {
		close(q.asked)
	}
	return q.text.Write(b)
}

// TestStringAskedFor: "adopt" alone, in a terminal, asks for the string; an
// interruption ends the wait.
func TestStringAskedFor(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{"POST /pairing/adopt": node.PairResult{Device: idPi, Name: "pi", Trust: "trusted"}})
	text := payload(t, pairing.KindJoin)
	for _, c := range []struct {
		name   string
		answer func(keyboard *os.File) error
		check  func(out string, err error) bool
	}{
		{"answered", func(k *os.File) error { _, err := io.WriteString(k, text+"\n"); return err },
			func(out string, err error) bool { return err == nil && strings.Contains(out, "pi (") }},
		{"interrupted", func(*os.File) error { return syscall.Kill(os.Getpid(), syscall.SIGINT) },
			func(_ string, err error) bool { return errors.Is(err, context.Canceled) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			keyboard, terminal := openTerminal(t)
			var out bytes.Buffer
			q := &question{asked: make(chan struct{})}
			ended := make(chan error, 1)
			go func() { ended <- run([]string{"--socket", d.sock, "adopt"}, terminal, &out, q) }()
			select {
			case <-q.asked:
			case err := <-ended:
				t.Fatalf("nothing asked: %v", err)
			case <-time.After(time.Minute):
				t.Fatal("nothing asked")
			}
			if err := c.answer(keyboard); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-ended:
				if !c.check(out.String(), err) {
					t.Errorf("error %v, output %q", err, &out)
				}
			case <-time.After(time.Minute):
				t.Fatal("still waits")
			}
		})
	}
}
