package tui

import (
	"slices"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/node"
	"hlekkr/core/pairing"
)

// showsACode runs the interface up to a pairing code on the screen, good for
// some time.
func showsACode(t *testing.T, good time.Duration) *pseudo {
	t.Helper()
	p := runInTerminal(t)
	p.api.answers("POST /pairing", node.PairingOffer{Payload: "hlekkr://pair?t=1", Expires: time.Now().Add(good),
		QR: pairing.QR{Size: 2, Rows: []string{"10", "01"}}})
	p.waitFor(0, "Documents")
	p.press("\x1b[F", "Vous choisissez sa confiance")
	p.press("\r", "Montrer un code")
	p.press("\r", "De confiance")
	p.press("\r", "Dossiers à lui partager")
	p.press("\r", "hlekkr://pair?t=1")
	return p
}

// TestLeavingCancelsTheCode: a pairing code opens the group to whoever has
// seen it. It does not outlive the screen that shows it, however one leaves,
// and is cancelled once.
func TestLeavingCancelsTheCode(t *testing.T) {
	kill := func(s syscall.Signal) func(p *pseudo) {
		return func(*pseudo) { syscall.Kill(syscall.Getpid(), s) }
	}
	for name, leave := range map[string]func(p *pseudo){
		"Ctrl-C":  func(p *pseudo) { p.master.WriteString("\x03") },
		"SIGHUP":  kill(syscall.SIGHUP),
		"SIGTERM": kill(syscall.SIGTERM),
		"SIGINT":  kill(syscall.SIGINT),
		"Escape, then Ctrl-C": func(p *pseudo) {
			p.press("\x1b", "Code annulé")
			p.master.WriteString("\x03")
		},
		"Ctrl-C before the answer to Escape": func(p *pseudo) {
			p.api.hold("DELETE /pairing")
			p.press("\x1b", "En attente du démon")
			p.api.hold("")
			p.master.WriteString("\x03")
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := showsACode(t, 5*time.Minute)
			leave(p)
			p.ends(name)
			if calls := p.api.calls(); len(calls) != 2 || calls[1] != "DELETE /pairing" {
				t.Errorf("requests %q", calls)
			}
		})
	}
}

// TestLeavingWithoutAnAnswer: a daemon that does not answer keeps nobody in
// the interface, which then says that the code is still good.
func TestLeavingWithoutAnAnswer(t *testing.T) {
	p := showsACode(t, 5*time.Minute)
	p.api.hold("DELETE /pairing")
	p.master.WriteString("\x03")
	select {
	case err := <-p.done:
		if err == nil {
			t.Error("nothing says that the code is still good")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still there")
	}
	if p.settings() != p.before {
		t.Error("the terminal's settings are not restored")
	}
	if slices.Contains(p.api.calls(), "DELETE /pairing") {
		t.Error("the daemon answered: nothing was tested")
	}
}

// TestLeavingWithNothingToCancel: another interface may have a code on show, so
// that nothing is cancelled when the one of this interface is of no use any
// more.
func TestLeavingWithNothingToCancel(t *testing.T) {
	leaves := func(t *testing.T, p *pseudo) {
		t.Helper()
		calls := p.api.calls()
		p.master.WriteString("\x03")
		p.ends("Ctrl-C")
		if now := p.api.calls(); !slices.Equal(now, calls) {
			t.Errorf("requests %q", now[len(calls):])
		}
	}
	t.Run("no code", func(t *testing.T) {
		p := runInTerminal(t)
		p.waitFor(0, "Documents")
		leaves(t, p)
	})
	t.Run("expired", func(t *testing.T) {
		p := showsACode(t, -time.Second)
		p.waitFor(0, "Expiré")
		leaves(t, p)
	})
	t.Run("used", func(t *testing.T) {
		p := showsACode(t, 5*time.Minute)
		p.api.mu.Lock()
		p.api.fake.devices = append(p.api.fake.devices, node.DeviceStatus{ID: "NEWONE", Name: "nouveau", Trust: "trusted"})
		p.api.mu.Unlock()
		p.waitFor(0, "nouveau appairé.")
		leaves(t, p)
	})
}
