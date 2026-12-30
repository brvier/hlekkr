package node

import (
	"errors"

	"hlekkr/core/engine"
	"hlekkr/core/protocol/pb"
)

// Exchange is where a background synchronization stands.
type Exchange struct {
	Done   bool   `json:"done"`
	Reason string `json:"reason,omitempty"`
	// Transfer: files remain to receive from connected devices or to reach
	// them (a phone shows its transfer notification then).
	Transfer bool `json:"transfer,omitempty"`
}

// Exchanged reports whether everything that can be exchanged with the
// connected devices is: no folder scanning, nothing left to receive from
// them, and each has every local file it would take. Left aside: what the
// current network holds back (folder held, files over a size limit, here
// or on the peer), what a send-only peer never takes, local changes of
// a receive-only folder, which no one takes, what a device excludes, and what
// waits for the user or for another cause to go (a folder in error, an item
// refused here since the last scan, deletions to confirm).
func (n *Node) Exchanged() Exchange {
	var left Exchange
	for _, id := range n.folderIDs() {
		reason, transfer := n.leftToExchange(id)
		if transfer {
			return Exchange{Reason: id + ": " + reason, Transfer: true}
		}
		if reason != "" && left.Reason == "" {
			left.Reason = id + ": " + reason
		}
	}
	left.Done = left.Reason == ""
	return left
}

// leftToExchange tells what remains to exchange of a folder with the
// connected devices, "" if nothing does, and whether it is a transfer.
func (n *Node) leftToExchange(id string) (reason string, transfer bool) {
	if f, ok := n.Config().Folder(id); !ok || f.Paused {
		return "", false
	}
	r, err := n.runner(id)
	if errors.Is(err, ErrNotReady) && !errors.Is(err, errSilent) {
		return "being opened", false
	}
	if err != nil || r.db == nil || n.model.Held(id) {
		return "", false
	}
	peers := n.model.SharingPeers(id)
	if len(peers) == 0 {
		return "", false
	}
	st, err := r.eng.Status()
	if err != nil {
		return err.Error(), false
	}
	switch st.State {
	case engine.StateError:
		return "", false
	case engine.StateScanning:
		// "syncing" also covers items only absent devices have: what is
		// pulled from connected ones is checked just below.
		return string(st.State), false
	}
	if st.Type != engine.SendOnly.String() {
		toReceive, err := r.toReceive(st)
		if err != nil {
			return err.Error(), false
		}
		if toReceive {
			return "items to receive", true
		}
	}
	// Peers that take our changes: not those that only send.
	var takers []taker
	for _, p := range peers {
		if t := n.model.PeerFolderType(p, id); t != pb.FolderType_SEND_ONLY {
			takers = append(takers, taker{p, t == pb.FolderType_RECEIVE_ONLY})
		}
	}
	lacking, err := n.lackedBy(r, takers)
	if err != nil {
		return err.Error(), false
	}
	if lacking != "" {
		return "not yet on every connected device (" + lacking + ")", true
	}
	return "", false
}

// toReceive reports whether the folder needs something that can come now:
// deletions, which need nobody, or what one of the devices it is exchanged
// with may give. Each scan is followed by a new attempt at every item: one
// that was refused since then has nothing more to try.
func (r *runner) toReceive(st engine.Status) (bool, error) {
	refused := r.eng.Refused()
	if st.NeedDeletions > 0 && st.PendingDeletions == 0 {
		due, err := r.db.DeletionsDue(refused)
		if err != nil || due > 0 {
			return due > 0, err
		}
	}
	r.leftMu.Lock()
	defer r.leftMu.Unlock()
	return r.obtainable(&r.left, refused)
}
