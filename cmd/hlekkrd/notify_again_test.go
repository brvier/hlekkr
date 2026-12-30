package main

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/node"
)

// absentee is a desktop whose clock the test moves, and what it logs. Looking
// at the clock takes time, like what is done in between.
func absentee(t *testing.T) (d *desktop, log *strings.Builder, pass func(time.Duration, ...node.Problem)) {
	d, log = newDesktop(t), &strings.Builder{}
	d.log = slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	tick := time.Now()
	now := tick
	d.now = func() time.Time { now = now.Add(time.Millisecond); return now }
	// As run does it: at regular times, the events, then the problems.
	return d, log, func(total time.Duration, ps ...node.Problem) {
		for end := tick.Add(total); tick.Before(end); tick = tick.Add(idleCheck) {
			now = tick
			d.tellEvents()
			d.check(ps)
		}
	}
}

var (
	noDisk = node.Problem{Level: node.StateError, Kind: "root-missing", Folder: "docs", Message: "no such directory"}
	noFile = node.Problem{Level: node.StateWarning, Kind: "file-error", Folder: "f", Name: "a", Message: "permission denied"}
)

// TestNotificationThatFailed: the daemon starts before the desktop that shows
// its notifications. What was not shown is told once it is there, and once.
func TestNotificationThatFailed(t *testing.T) {
	d, log, pass := absentee(t)
	d.leave()
	revoked := make(chan node.Event, 2)
	revoked <- node.Event{Type: "device-revoked", Message: "phone revoked by alpha"}
	close(revoked)
	d.listen(revoked)
	pass(5*time.Minute, noDisk, noFile)
	again := make(chan node.Event, 1)
	again <- node.Event{Type: "device-revoked", Message: "tablet revoked by alpha"}
	close(again)
	d.listen(again)
	pass(5*time.Minute, noDisk, noFile)
	if d.refused() == 0 || len(d.sent()) != 0 {
		t.Fatalf("%d refused, notified %q: nothing was tested", d.refused(), d.sent())
	}
	d.come()
	pass(4*time.Hour, noDisk, noFile)
	want := []string{ // in whatever order
		"critical [Hlekkr : racine absente (disque non monté ?)] docs : no such directory",
		"normal [Hlekkr : appareil révoqué] phone revoked by alpha/tablet revoked by alpha",
		"normal [Hlekkr : fichier en erreur] f/a : permission denied",
	}
	if got := slices.Sorted(slices.Values(d.sent())); !slices.Equal(got, want) {
		t.Errorf("notified %q, want %q", got, want)
	}
	if n := strings.Count(log.String(), "level=WARN"); n != 1 {
		t.Errorf("%d warnings in the log:\n%s", n, log)
	}
}

// TestNotificationComesSoonAfterTheDesktop: in the order of a session that
// opens, the daemon first, the desktop a few seconds later.
func TestNotificationComesSoonAfterTheDesktop(t *testing.T) {
	for _, c := range []struct {
		name  string
		event string
		ps    []node.Problem
		fails time.Duration // how long until it has failed once
	}{
		{"problem", "", []node.Problem{noDisk}, 2 * idleCheck},
		{"revocation", "device-revoked", nil, idleCheck},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, _, pass := absentee(t)
			d.leave()
			events := make(chan node.Event, 1)
			events <- node.Event{Type: c.event, Message: "phone revoked by alpha"}
			close(events)
			d.listen(events)
			pass(c.fails, c.ps...)
			if d.refused() != 1 {
				t.Fatalf("%d refused: nothing was tested", d.refused())
			}
			d.come()
			if pass(quiet+idleCheck, c.ps...); len(d.sent()) != 1 {
				t.Errorf("notified %q a minute and a half later", d.sent())
			}
		})
	}
}

// TestNobodyToNotify: a hub where nobody opens a session has nothing to show
// notifications with. That costs a line in the log, and hardly any process.
func TestNobodyToNotify(t *testing.T) {
	d, log, pass := absentee(t)
	d.leave()
	pass(24*time.Hour, noDisk, noFile)
	if n := d.refused(); n < 24 || n > 40 {
		t.Errorf("%d processes in a day", n)
	}
	if n := strings.Count(log.String(), "level=WARN"); n != 1 {
		t.Errorf("%d warnings in the log", n)
	}
	// Whoever comes at last does not wait for more than an hour.
	d.come()
	pass(time.Hour+2*idleCheck+quiet, noDisk, noFile)
	if got := d.sent(); len(got) != 2 {
		t.Errorf("notified %q", got)
	}
	// It is not a failure for ever: the next one is said again.
	d.leave()
	pass(5*time.Minute, noDisk, noFile, node.Problem{Level: node.StateWarning, Kind: "conflict", Folder: "f", Name: "b"})
	if n := strings.Count(log.String(), "level=WARN"); n != 2 {
		t.Errorf("%d warnings in the log", n)
	}
}
