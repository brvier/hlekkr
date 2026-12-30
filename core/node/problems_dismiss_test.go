package node

import (
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// TestDismissAtAnUntrustedNode: a notice of an untrusted node, which nobody
// looks at, is forgotten from a trusted device, for good.
func TestDismissAtAnUntrustedNode(t *testing.T) {
	a, node := newTestNodeWith(t, "alpha", fastReports), newTestNodeWith(t, "node", fastReports)
	adoptNode(t, a, node)
	node.addNotice(Problem{Level: StateError, Kind: "vault-block-corrupt", Folder: "docs", Message: "block abc", Action: "dismiss"})
	waitFor(t, "the notice on alpha", 20*time.Second, func() bool { return remoteProblem(a, node, "vault-block-corrupt") != nil })
	if n, err := a.DismissAt(node.ID().String(), "vault-block-corrupt", "", ""); err != nil || n != 1 {
		t.Fatalf("dismissed %d, %v", n, err)
	}
	waitFor(t, "the notice forgotten by the node", 20*time.Second, func() bool { return !hasProblem(node, "vault-block-corrupt") })

	// Its next list does not bring it back.
	node.addNotice(Problem{Level: StateWarning, Kind: "vault-refused", Folder: "docs", Message: "another one", Action: "dismiss"})
	waitFor(t, "the next list of the node", 20*time.Second, func() bool { return remoteProblem(a, node, "vault-refused") != nil })
	if remoteProblem(a, node, "vault-block-corrupt") != nil {
		t.Fatal("the notice is back")
	}
}

// TestDismissRefusedByANode: an untrusted node obeys neither a device that it
// knows through a recovery sheet alone, nor one that asks for another device.
func TestDismissRefusedByANode(t *testing.T) {
	a, node := newTestNode(t, "alpha"), newTestNode(t, "node")
	adoptNode(t, a, node)
	node.addNotice(Problem{Level: StateWarning, Kind: "vault-refused", Message: "keep me", Action: "dismiss"})
	node.receiveDismiss(a.ID(), &pb.DismissProblems{Kind: "vault-refused", Target: make([]byte, len(identity.DeviceID{}))})
	node.mu.Lock()
	node.restored[a.ID()] = []restoredKey{}
	node.mu.Unlock()
	node.receiveDismiss(a.ID(), &pb.DismissProblems{Kind: "vault-refused", Target: idBytes(node)})
	if !hasProblem(node, "vault-refused") {
		t.Fatal("dismissed")
	}
	node.mu.Lock()
	delete(node.restored, a.ID())
	node.mu.Unlock()
	node.receiveDismiss(a.ID(), &pb.DismissProblems{Kind: "vault-refused"})
	if hasProblem(node, "vault-refused") {
		t.Fatal("a trusted device was not obeyed")
	}
}
