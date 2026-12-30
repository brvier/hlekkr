package sim

import (
	"fmt"
	"strings"
	"time"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// tracing is what a scenario tells of itself, to understand a failure.
type tracing struct {
	trace []string
	// Watch, when set, logs every change to what the indexes say of that
	// name.
	Watch     string
	watchLast map[string]string
}

func (c *Cluster) logf(format string, args ...any) {
	c.trace = append(c.trace, fmt.Sprintf("[%s] ", c.now().Format("15:04:05.0"))+fmt.Sprintf(format, args...))
}

// Trace returns the operation log, for debugging a failing seed.
func (c *Cluster) Trace() []string { return c.trace }

func (c *Cluster) watch() {
	if c.Watch == "" {
		return
	}
	if c.watchLast == nil {
		c.watchLast = map[string]string{}
	}
	note := func(who string, fi *pb.FileInfo) {
		cur := entryText(fi)
		if last, known := c.watchLast[who]; known && last != cur || !known && fi != nil {
			c.logf("    WATCH %s %s: %s", who, c.Watch, cur)
		}
		c.watchLast[who] = cur
	}
	for _, n := range c.trusted() {
		if n.away {
			continue
		}
		fi, _ := n.db.Local(c.Watch)
		note(n.name, fi)
		for _, o := range c.nodes {
			fi, _ := n.db.Remote(o.id, c.Watch)
			note(n.name+" from "+o.name, fi)
		}
	}
}

// entryText describes an index entry.
func entryText(fi *pb.FileInfo) string {
	if fi == nil {
		return "none"
	}
	what := fmt.Sprintf("%v %o, %d bytes", fi.Type, fi.Permissions, fi.Size)
	if fi.Deleted {
		what = "deleted"
	}
	if fi.Invalid {
		what += ", invalid"
	}
	version := ""
	for _, k := range fi.Version.GetCounters() {
		version += fmt.Sprintf(" %05d:%d", k.Id%100000, k.Value)
	}
	return fmt.Sprintf("%s, %s, by %s, version%s, content %.4x from %.4x, number %d", what,
		time.Unix(0, fi.ModifiedNs).UTC().Format("15:04:05.000"), identity.ShortString(fi.ModifiedBy), version,
		engine.ContentDigest(fi), fi.Ancestors, fi.Sequence)
}

// Summary describes what a scenario did.
func (c *Cluster) Summary() string {
	ops := map[string]int{}
	for _, line := range c.trace {
		f := strings.Fields(line)
		if len(f) >= 3 {
			ops[strings.TrimSuffix(f[2], ":")]++
		}
		if strings.Contains(line, "CRASH") {
			ops["CRASH"]++
		}
		if strings.Contains(line, "conflict copy") {
			ops["conflict"]++
		}
	}
	out := fmt.Sprintf("traits %q, trace lines %d, live files %d, contents %d, ops %v",
		c.traits, len(c.trace), len(userFiles(c.nodes[0].mfs)), len(c.written), ops)
	if c.mode != NoVault {
		attacks, detected := c.Attacks()
		out += fmt.Sprintf(", vault %s: %d attacks, %d detected", c.mode, attacks, detected)
	}
	return out
}
