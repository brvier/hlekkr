package main

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"os/exec"
	"strings"
	"sync"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/node"
	"hlekkr/internal/fr"
	"hlekkr/internal/safe"
)

// notifier sends a desktop notification for new problems (SPEC.md §11) and
// for a few membership events, through an external command (notify-send by
// default). One cause can touch hundreds of files: what is of one kind is
// told together, with its number, and at most once a minute.
type notifier struct {
	command string
	// limit bounds the command, which only hands a message over.
	limit time.Duration
	log   *slog.Logger
	now   func() time.Time
	// again is when a command that failed may be tried again, pause how long
	// that is.
	again time.Time
	pause time.Duration
	// shown are the problems already notified and still present.
	shown map[string]bool
	// seen counts consecutive checks where a problem was present: it is
	// notified once it lasted two checks, so transient states stay quiet.
	seen map[string]int
	// kinds are the notices of the problems, by kind and device: those
	// present, and those told less than a minute ago.
	kinds map[string]*notice

	mu sync.Mutex // what listen shares with the rest
	// events are the notices of the membership events, by type.
	events map[string]*notice
	// dirty: an event arrived since the last check.
	dirty bool
}

// notice is what is told of one subject: one thing, or several and how many.
type notice struct {
	title, urgency string
	count          int       // what is still to tell
	lines          []string  // the first of it
	told           time.Time // the last notification
}

const (
	// quiet is how long a subject waits after a notification, whatever
	// comes: it is told afterwards, together.
	quiet = time.Minute
	// maxPause bounds the time between two tries of a command that fails.
	maxPause = time.Hour
	// maxLines is how many things a notification describes.
	maxLines = 3
)

// add tells one more thing, which stands for count of them.
func (n *notice) add(text string, count int) {
	n.count += count
	if len(n.lines) < maxLines {
		// A notification may hold markup: a name chosen on another device
		// is text there too, not a link nor a picture.
		n.lines = append(n.lines, strings.ReplaceAll(safe.Text(text), "<", "&lt;"))
	}
}

func (n *notice) waits(now time.Time) bool { return now.Sub(n.told) < quiet }

// take returns the text to send, and starts again from nothing.
func (n *notice) take() string {
	body := strings.Join(n.lines, "\n")
	if n.count > len(n.lines) {
		body = fmt.Sprintf("%d fois, dont :\n%s", n.count, body)
	}
	n.count, n.lines = 0, nil
	return body
}

// giveBack puts back what was taken and could not be told, before what came
// since.
func (n *notice) giveBack(was notice) {
	n.count += was.count
	n.lines = append(was.lines, n.lines...)
	n.lines = n.lines[:min(len(n.lines), maxLines)]
}

func problemKey(p node.Problem) string {
	return p.Kind + "|" + p.Folder + "|" + p.Device + "|" + p.Name + "|" + p.Source
}

func title(label string) string { return brand.DisplayName + " : " + label }

func newNotifier(command string, log *slog.Logger) *notifier {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return nil
	}
	if _, err := exec.LookPath(fields[0]); err != nil {
		log.Info("desktop notifications disabled", "command", command, "err", err)
		return nil
	}
	nt := &notifier{command: command, limit: 10 * time.Second, log: log, now: time.Now,
		shown: map[string]bool{}, seen: map[string]int{}, kinds: map[string]*notice{}, events: map[string]*notice{}}
	for _, typ := range notifiedEvents {
		nt.events[typ] = &notice{title: title(fr.Label(fr.Event, typ)), urgency: "normal"}
	}
	return nt
}

// send runs the command and tells whether the notification was shown. A command
// that fails is tried again after a minute, then less and less often: where
// nobody opens a session, there is nothing to show it, for ever.
func (nt *notifier) send(urgency, title, body string) bool {
	if nt.now().Before(nt.again) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), nt.limit)
	defer cancel()
	args := strings.Fields(nt.command)
	// The texts come from other devices too, and may start with a dash:
	// after "--", notify-send does not take them for options.
	args = append(args, "--app-name="+brand.DisplayName, "--urgency="+urgency, "--", title, body)
	err := exec.CommandContext(ctx, args[0], args[1:]...).Run()
	if err == nil {
		nt.pause = 0
		return true
	}
	level := slog.LevelDebug
	if nt.pause == 0 {
		level = slog.LevelWarn
	}
	nt.pause = min(max(quiet, 2*nt.pause), maxPause)
	nt.again = nt.now().Add(nt.pause)
	nt.log.Log(context.Background(), level, "desktop notification not shown, tried again later", "command", nt.command, "err", err)
	return false
}

// check compares the current problems with those already notified.
func (nt *notifier) check(problems []node.Problem) {
	now := nt.now()
	present, kinds := map[string]bool{}, map[string]bool{}
	var due []*notice
	told := map[*notice][]string{}
	for _, p := range problems {
		k, kind := problemKey(p), p.Kind+"|"+p.Source
		present[k] = true
		nt.seen[k]++
		n := nt.kinds[kind]
		if n == nil {
			n = &notice{title: title(fr.Label(fr.Problem, p.Kind))}
			if p.Source != "" {
				// Reported by another device (a hub without a screen, say).
				n.title += " (" + p.SourceName + ")"
			}
			nt.kinds[kind] = n
		}
		kinds[kind] = true
		if nt.shown[k] || nt.seen[k] < 2 || n.waits(now) {
			continue
		}
		told[n] = append(told[n], k)
		if n.count == 0 {
			n.urgency = "normal"
			due = append(due, n)
		}
		if p.Level == node.StateError {
			n.urgency = "critical"
		}
		where := p.Folder
		if p.Name != "" {
			where = strings.TrimPrefix(where+"/"+p.Name, "/")
		}
		if where != "" {
			where += " : "
		}
		n.add(where+p.Message, max(p.More, 1))
	}
	for _, n := range due {
		if nt.send(n.urgency, safe.Text(n.title), n.take()) {
			n.told = now
			for _, k := range told[n] {
				nt.shown[k] = true
			}
		}
	}
	maps.DeleteFunc(nt.kinds, func(k string, n *notice) bool { return !kinds[k] && !n.waits(now) })
	maps.DeleteFunc(nt.shown, func(k string, _ bool) bool { return !present[k] })
	maps.DeleteFunc(nt.seen, func(k string, _ int) bool { return !present[k] })
}

// notifiedEvents are membership changes the user should see even though
// they are not problems.
var notifiedEvents = []string{"device-paired", "device-introduced", "device-revoked", "pairing-refused"}

// listen takes the events as they come, and does nothing else: a subscriber
// busy with something, a command that does not end for instance, loses some.
func (nt *notifier) listen(events <-chan node.Event) {
	for e := range events {
		nt.mu.Lock()
		nt.dirty = true
		if n := nt.events[e.Type]; n != nil {
			n.add(e.Message, 1)
		}
		nt.mu.Unlock()
	}
}

// tellEvents notifies the membership events that wait, and reports whether
// anything happened since the last time.
func (nt *notifier) tellEvents() bool {
	now := nt.now()
	for _, typ := range notifiedEvents {
		nt.mu.Lock()
		n, body := nt.events[typ], ""
		was := *n
		due := n.count > 0 && !n.waits(now)
		if due {
			body = n.take()
		}
		nt.mu.Unlock()
		if !due {
			continue
		}
		if nt.send(n.urgency, n.title, body) {
			n.told = now
		} else {
			nt.mu.Lock()
			n.giveBack(was)
			nt.mu.Unlock()
		}
	}
	nt.mu.Lock()
	defer nt.mu.Unlock()
	happened := nt.dirty
	nt.dirty = false
	return happened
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
	go nt.listen(events)
	t := time.NewTicker(every)
	defer t.Stop()
	last := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if !nt.tellEvents() && !nt.pending() && now.Sub(last) < idleCheck {
				continue
			}
			nt.check(n.Status().Problems)
			last = now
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
