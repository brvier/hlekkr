//go:build linux || darwin

package tui

import (
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// escWait is how long a lone escape waits for the rest of a sequence (a
// key cut in two reads, over SSH) before it counts as the Escape key.
const escWait = 50 * time.Millisecond

// Run drives the interface on the terminal in and out until the user
// quits: raw mode, the alternate screen, a refresh every two seconds.
func Run(c API, in, out *os.File) error {
	fd := int(in.Fd())
	saved, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		return errors.New("ui : l'entrée n'est pas un terminal")
	}
	raw := *saved
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 1, 0
	if err := unix.IoctlSetTermios(fd, setTermios, &raw); err != nil {
		return err
	}
	// Alternate screen, cursor hidden; both undone whatever happens.
	io.WriteString(out, "\x1b[?1049h\x1b[?25l")
	defer func() {
		io.WriteString(out, "\x1b[0m\x1b[?25h\x1b[?1049l")
		unix.IoctlSetTermios(fd, setTermios, saved)
	}()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGWINCH, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)

	input := make(chan []byte)
	go func() {
		for {
			buf := make([]byte, 256)
			n, err := in.Read(buf)
			if err != nil {
				close(input)
				return
			}
			input <- buf[:n]
		}
	}()

	app := New(c, time.Now)
	app.Refresh()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var pending []byte
	var escTimer <-chan time.Time
	last, ticks := "", 0
	for !app.Quit() {
		w, h := 80, 24
		if ws, err := unix.IoctlGetWinsize(int(out.Fd()), unix.TIOCGWINSZ); err == nil && ws.Col > 0 && ws.Row > 0 {
			w, h = int(ws.Col), int(ws.Row)
		}
		if frame := app.Frame(w, h); frame != last {
			io.WriteString(out, frame)
			last = frame
		}
		select {
		case b, ok := <-input:
			if !ok {
				return nil
			}
			var keys []Key
			keys, pending = parseKeys(append(pending, b...))
			escTimer = nil
			if len(pending) > 0 {
				escTimer = time.After(escWait)
			}
			for _, k := range keys {
				app.Key(k)
			}
		case <-escTimer:
			if len(pending) == 1 {
				app.Key(Key{Code: KeyEsc})
			}
			pending, escTimer = nil, nil
		case s := <-signals:
			if s != syscall.SIGWINCH {
				return nil
			}
			last = ""
		case <-tick.C:
			ticks++
			if ticks%2 == 0 {
				app.Refresh()
			}
		}
	}
	return nil
}
