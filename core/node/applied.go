package node

import (
	"strings"

	"hlekkr/core/engine"
)

// engineEvents returns where the engine of a folder sends its events: the
// model and, if the host asks for them, the names of the files that changed
// on the disk (Options.Applied). Those have no place in the event stream,
// one per file.
func (n *Node) engineEvents(root string) func(engine.Event) {
	if n.opts.Applied == nil {
		return n.model.EngineEvent
	}
	// The events below come one at a time: the engine sends them while it
	// holds the folder.
	var names []string
	return func(e engine.Event) {
		n.model.EngineEvent(e)
		switch e.Type {
		case engine.EventItemSynced, engine.EventConflict:
			names = append(names, e.Name)
			return
		case engine.EventConflictResolved:
			_, kept, _ := strings.Cut(e.Message, ": ")
			names = append(names, e.Name, kept)
		case engine.EventLocalIndexChange: // the end of a batch
		default:
			return
		}
		if len(names) > 0 {
			n.opts.Applied(root, names)
			names = nil
		}
	}
}
