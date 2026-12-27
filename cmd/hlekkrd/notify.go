package main

import (
	"context"
	"log/slog"
	"math"
	"os/exec"
	"strings"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/node"
	"hlekkr/internal/fr"
)

// notifier sends a desktop notification for every new problem (SPEC.md §11)
// and for a few membership events, through an external command
// (notify-send by default).
type notifier struct {
	command string
	log     *slog.Logger
	// shown are the problems already notified and still present.
	shown map[string]bool
	// seen counts consecutive checks where a problem was present: it is
	// notified once it lasted two checks, so transient states stay quiet.
	seen map[string]int
}

func problemKey(p node.Problem) string {
	return p.Kind + "|" + p.Folder + "|" + p.Device + "|" + p.Name + "|" + p.Source
}

func newNotifier(command string, log *slog.Logger) *notifier {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return nil
	}
	if _, err := exec.LookPath(fields[0]); err != nil {
		log.Info("desktop notifications disabled", "command", command, "err", err)
		return nil
	}
	return &notifier{command: command, log: log, shown: map[string]bool{}, seen: map[string]int{}}
}

func (nt *notifier) send(urgency, title, body string) {
	args := strings.Fields(nt.command)
	args = append(args, "--app-name="+brand.DisplayName, "--urgency="+urgency, title, body)
	cmd := exec.Command(args[0], args[1:]...)
	if err := cmd.Run(); err != nil {
		nt.log.Debug("notification", "err", err)
	}
}

// check compares the current problems with those already notified.
func (nt *notifier) check(problems []node.Problem) {
	present := map[string]bool{}
	for _, p := range problems {
		k := problemKey(p)
		present[k] = true
		nt.seen[k]++
		if nt.shown[k] || nt.seen[k] < 2 {
			continue
		}
		nt.shown[k] = true
		where := p.Folder
		if p.Name != "" {
			where = strings.TrimPrefix(where+"/"+p.Name, "/")
		}
		body := p.Message
		if where != "" {
			body = where + " — " + body
		}
		urgency := "normal"
		if p.Level == node.StateError {
			urgency = "critical"
		}
		title := brand.DisplayName + " : " + fr.Label(fr.Problem, p.Kind)
		if p.Source != "" {
			// Reported by another device (a hub without a screen, say).
			title += " (" + p.SourceName + ")"
		}
		nt.send(urgency, title, body)
	}
	for k := range nt.shown {
		if !present[k] {
			delete(nt.shown, k)
		}
	}
	for k := range nt.seen {
		if !present[k] {
			delete(nt.seen, k)
		}
	}
}

// notifiedEvents are membership changes the user should see even though
// they are not problems.
var notifiedEvents = map[string]bool{
	"device-paired": true, "device-introduced": true, "device-revoked": true, "pairing-refused": true,
}

// idleCheck is how often problems are checked without any event: states
// that depend on time only (absent device) appear this way.
const idleCheck = 30 * time.Second

// run checks the problems at most every interval, and only when events
// arrived, a problem waits for its second sighting, or idleCheck passed:
// computing the state reads every folder's index.
func (nt *notifier) run(ctx context.Context, n *node.Node, every time.Duration) {
	_, events, cancel := n.Events().Subscribe(math.MaxInt64) // new events only
	defer cancel()
	t := time.NewTicker(every)
	defer t.Stop()
	dirty, last := true, time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-events:
			if !ok {
				return
			}
			dirty = true
			if notifiedEvents[e.Type] {
				nt.send("normal", brand.DisplayName+" : "+fr.Label(fr.Event, e.Type), e.Message)
			}
		case now := <-t.C:
			if !dirty && !nt.pending() && now.Sub(last) < idleCheck {
				continue
			}
			nt.check(n.Status().Problems)
			dirty, last = false, now
		}
	}
}

// pending reports a problem seen once and not yet notified.
func (nt *notifier) pending() bool {
	for k, c := range nt.seen {
		if c < 2 && !nt.shown[k] {
			return true
		}
	}
	return false
}
