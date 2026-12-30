package node

import (
	"bytes"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// sheetOf is the text of a recovery sheet for the folder "docs", which names
// nodes that nobody can reach.
func sheetOf(t *testing.T, secret []byte, nodes ...identity.DeviceID) string {
	t.Helper()
	var list []*pb.SheetNode
	for _, id := range nodes {
		list = append(list, &pb.SheetNode{DeviceId: id[:]})
	}
	folder := &pb.SheetFolder{Id: "docs", Label: "Documents", Keys: []*pb.FolderKey{{Generation: 1, Key: bytes.Repeat([]byte{7}, vault.KeySize)}}}
	text, err := vault.EncodeSheet(vault.NewSheet(secret, []*pb.SheetFolder{folder}, list, time.Now().Add(-time.Hour)))
	must(t, err)
	return text
}

// TestOneNodeGivenUpAtATime: once a node is given up, the files that it alone
// keeps do not come back unless the sheet is presented again. That is done for
// one node, named unless it is the only one, and on the device that restores:
// no other device offers it, nor is obeyed.
func TestOneNodeGivenUpAtATime(t *testing.T) {
	d, member := newTestNode(t, "new"), newTestNode(t, "member")
	one, two := identity.ComputeID([]byte("one"), nil), identity.ComputeID([]byte("two"), nil)
	_, err := d.Restore(sheetOf(t, bytes.Repeat([]byte{1}, 32), one, two), filepath.Join(d.dir, "restore"))
	must(t, err)
	knows(t, d, member, "trusted", false)
	knows(t, member, d, "trusted", false)
	waits := func(want ...identity.DeviceID) {
		t.Helper()
		var got, named []string
		for _, p := range d.Status().Problems {
			if p.Kind == "restore-pending" {
				got = append(got, p.Device)
				if p.Action != "give-up-node" {
					t.Errorf("action %q", p.Action)
				}
			}
		}
		for _, id := range want {
			named = append(named, id.String())
		}
		if !slices.Equal(got, named) {
			t.Fatalf("waits for %q, want %q", got, named)
		}
	}
	waits(one, two)

	if removed, err := d.DismissAt("", "restore-pending", "", ""); err == nil || removed != 0 {
		t.Errorf("no node named: %d given up, %v", removed, err)
	}
	if removed, err := d.DismissAt("", "restore-pending", "docs", one.String()); err != nil || removed != 0 {
		t.Errorf("a folder named, which the problem has not: %d given up, %v", removed, err)
	}
	if removed, err := member.DismissAt(d.ID().String(), "restore-pending", "", one.String()); err == nil || removed != 0 {
		t.Errorf("from another device: %d given up, %v", removed, err)
	}
	d.receiveDismiss(member.ID(), &pb.DismissProblems{Kind: "restore-pending", Device: one.String()})
	waits(one, two)

	sent := problemsToPB(d.Status().Problems)
	i := slices.IndexFunc(sent, func(p *pb.Problem) bool { return p.Kind == "restore-pending" })
	if i < 0 || sent[i].Dismissable {
		t.Fatalf("the group is told %v", sent)
	}
	sent[i].Dismissable = true // as version 0.14.4 has it
	if got := problemsFromPB(sent, memberLimits); got[i].Kind != "restore-pending" || got[i].Action != "" {
		t.Errorf("offered on another device: %+v", got[i])
	}

	for _, step := range []struct {
		device string
		left   []identity.DeviceID
	}{{one.String(), []identity.DeviceID{two}}, {"", nil}} {
		if removed, err := d.DismissAt("", "restore-pending", "", step.device); err != nil || removed != 1 {
			t.Errorf("node %q: %d given up, %v", step.device, removed, err)
		}
		waits(step.left...)
	}
	if removed, err := d.DismissAt("", "restore-pending", "", ""); err != nil || removed != 0 {
		t.Errorf("nothing left: %d given up, %v", removed, err)
	}
}
