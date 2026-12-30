package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/pairing"
)

// TestPurgedFilesAreNoBackup: after a key change, an untrusted node erases
// what it kept under the old key. A device that cannot read what replaced it
// no longer says that its files are there; it does again once it has the new
// key.
func TestPurgedFilesAreNoBackup(t *testing.T) {
	ctx := context.Background()
	pc, vlt := newTestNode(t, "pc"), newTestNode(t, "vault")
	must(t, pc.AddFolder(config.Folder{ID: "f", Label: "Photos", Path: pc.folder}))
	const photos = 3
	for i := range photos {
		must(t, os.WriteFile(filepath.Join(pc.folder, fmt.Sprintf("photo%d.jpg", i)), []byte(fmt.Sprint("photo ", i)), 0o644))
	}
	must(t, pc.Rescan("f"))
	join, err := vlt.CreatePairing(pairing.KindJoin, pairing.Grant{})
	must(t, err)
	_, err = pc.UsePairing(ctx, join.Payload, pairing.Grant{Trust: "untrusted", Folders: []string{"f"}})
	must(t, err)
	waitFor(t, "the photos on the node", 60*time.Second, func() bool {
		b, err := pc.FolderBackup("f")
		return err == nil && b.OnNodesOnly == photos
	})

	// The phone gets them from the node, and never meets the pc.
	sheet, err := pc.CreateRecoverySheet()
	must(t, err)
	phone := newTestNode(t, "phone")
	_, err = phone.Restore(sheet.Text, filepath.Join(phone.dir, "restore"))
	must(t, err)
	waitFor(t, "the end of the restoration", 60*time.Second, func() bool { return !hasProblem(phone, "restore-pending") })
	offer, err := phone.CreatePairing(pairing.KindPair, pairing.Grant{})
	must(t, err)
	_, err = vlt.UsePairing(ctx, offer.Payload, pairing.Grant{})
	must(t, err)
	onNode := func(count int) func() bool {
		return func() bool {
			p, err := phone.FolderFiles("f", "", 100)
			if err != nil || len(p.Files) != photos {
				return false
			}
			n := 0
			for _, f := range p.Files {
				n += len(f.Untrusted)
			}
			return n == count
		}
	}
	waitFor(t, "the photos on the phone, that says they are on the node", 60*time.Second, onNode(photos))

	_, err = pc.RotateKey("f")
	must(t, err)
	waitFor(t, "the phone told that its key is retired", 60*time.Second, func() bool { return hasProblem(phone, "vault-key-retired") })
	waitFor(t, "no photo said to be on the node any more", 30*time.Second, onNode(0))

	offer, err = pc.CreatePairing(pairing.KindPair, pairing.Grant{})
	must(t, err)
	_, err = phone.UsePairing(ctx, offer.Payload, pairing.Grant{})
	must(t, err)
	must(t, pc.ShareFolder("f", phone.ID()))
	must(t, phone.ShareFolder("f", pc.ID()))
	waitFor(t, "the photos said to be on the node again, with the new key", 60*time.Second, onNode(photos))
}
