package node

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// lack remembers the search for a file that a device has not.
type lack struct {
	mu   sync.Mutex
	name string // the last one found
	// Nobody lacked anything when the index was as reading says, for the
	// devices and the sizes of links.
	reading
	links string
}

// lackedBy returns the name of a local file that one of takers does not have
// and would take now, "" if there is none. It is asked every second while a
// folder is sent: what was found last is looked at first, then what follows
// it, and nothing is read again of an index that did not change.
func (n *Node) lackedBy(r *runner, takers []taker) (string, error) {
	if len(takers) == 0 {
		return "", nil
	}
	l := &r.lack
	l.mu.Lock()
	defer l.mu.Unlock()
	changes, err := r.db.Changes()
	if err != nil {
		return "", err
	}
	_, links := n.linkedWith(r.cfg.ID)
	links += fmt.Sprint(takers)
	if l.links == links && l.holds(changes, 0) {
		return "", nil
	}
	lacked := func(e index.LocalRemotes) bool {
		if e.Local == nil || e.Local.Invalid || e.Local.Deleted || e.Local.Type == pb.FileType_DIRECTORY {
			return false
		}
		return slices.ContainsFunc(takers, func(t taker) bool {
			return n.model.Allowed(r.cfg.ID, t.id, e.Local.Size) && t.takes(e)
		})
	}
	var last index.LocalRemotes
	if last.Local, err = r.db.Local(l.name); err != nil {
		return "", err
	}
	if last.Remotes, err = r.db.Remotes(l.name); err != nil {
		return "", err
	}
	if lacked(last) {
		return l.name, nil
	}
	found := ""
	look := func(after, until string) error {
		return r.eachLocal(after, func(e index.LocalRemotes) bool {
			if until != "" && e.Local.Name >= until {
				return false
			}
			if lacked(e) {
				found = e.Local.Name
			}
			return found == ""
		})
	}
	if err = look(l.name, ""); err == nil && found == "" && l.name != "" {
		err = look("", l.name) // round the index, back to where it began
	}
	if err != nil {
		return "", err
	}
	if l.name = found; found == "" {
		l.links, l.reading = links, reading{changes: changes, at: time.Now()}
	}
	return found, nil
}
