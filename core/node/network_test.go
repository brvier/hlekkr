package node

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/pairing"
)

// TestNetworkPolicyAndCopies: a phone's camera folder, send-only and Wi-Fi
// only, waits on mobile data and goes out on Wi-Fi; a folder allowed on any
// network keeps syncing; each photo counts the trusted devices and the
// untrusted nodes that hold it (SPEC.md §10, phase 5).
func TestNetworkPolicyAndCopies(t *testing.T) {
	ctx := context.Background()
	phone, hub := newTestNode(t, "phone"), newTestNode(t, "hub")
	for _, p := range [][2]*tnode{{phone, hub}, {hub, phone}} {
		if err := p[0].AddPeer(config.Peer{ID: p[1].ID().String(), Name: p[1].Name(), Addresses: p[1].ListenAddrs()}); err != nil {
			t.Fatal(err)
		}
	}
	camera := filepath.Join(phone.dir, "DCIM")
	docs := filepath.Join(phone.dir, "docs")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(phone.AddFolder(config.Folder{ID: "camera", Path: camera, Type: "sendonly", Network: config.NetworkWiFiOnly,
		Devices: []string{hub.ID().String()}}))
	must(phone.AddFolder(config.Folder{ID: "docs", Path: docs, Devices: []string{hub.ID().String()}}))
	must(hub.AddFolder(config.Folder{ID: "camera", Path: filepath.Join(hub.dir, "camera"), Type: "receiveonly",
		Devices: []string{phone.ID().String()}}))
	must(hub.AddFolder(config.Folder{ID: "docs", Path: filepath.Join(hub.dir, "docs"), Devices: []string{phone.ID().String()}}))
	waitFor(t, "connection", 10*time.Second, func() bool { return phone.Model().Connected(hub.ID()) })

	// Mobile data: the camera folder waits, the other one syncs.
	must(phone.SetNetwork(NetworkMetered, nil))
	os.WriteFile(filepath.Join(camera, "IMG_0001.jpg"), []byte("photo taken on mobile data"), 0o644)
	os.WriteFile(filepath.Join(docs, "note.txt"), []byte("allowed on any network"), 0o644)
	must(phone.Rescan("camera"))
	must(phone.Rescan("docs"))
	waitFor(t, "the note on the hub", 20*time.Second, func() bool {
		return readFile(filepath.Join(hub.dir, "docs", "note.txt")) == "allowed on any network"
	})
	waitFor(t, "the phone reconnected", 10*time.Second, func() bool { return phone.Model().Connected(hub.ID()) })
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(filepath.Join(hub.dir, "camera", "IMG_0001.jpg")); err == nil {
		t.Fatal("a Wi-Fi only folder synced on mobile data")
	}
	st, _ := phone.Folder("camera")
	if !st.WaitingNetwork || st.Network != config.NetworkWiFiOnly {
		t.Fatalf("camera status: waiting %v, network %q", st.WaitingNetwork, st.Network)
	}
	if hasProblem(hub, "stalled") || hasProblem(phone, "stalled") {
		t.Fatal("waiting for Wi-Fi reported as stalled")
	}
	page, err := phone.FolderFiles("camera", "", 0)
	if err != nil || len(page.Files) != 1 || len(page.Files[0].Trusted) != 0 {
		t.Fatalf("copies before Wi-Fi: %+v %v", page, err)
	}
	if ex := phone.Exchanged(); !ex.Done {
		t.Fatal("a held folder keeps the phone from settling")
	}
	// The policy changes at once, without restarting the folder.
	must(phone.SetFolderNetwork("docs", config.NetworkWiFiOnly, nil))
	if st, _ := phone.Folder("docs"); st.Network != config.NetworkWiFiOnly || !st.WaitingNetwork {
		t.Fatalf("docs after the policy change: network %q, waiting %v", st.Network, st.WaitingNetwork)
	}
	must(phone.SetFolderNetwork("docs", config.NetworkAny, nil))
	if st, _ := phone.Folder("docs"); st.Network != config.NetworkAny || st.WaitingNetwork {
		t.Fatalf("docs back to any network: network %q, waiting %v", st.Network, st.WaitingNetwork)
	}

	// Wi-Fi: the photo goes out and counts one trusted copy.
	must(phone.SetNetwork(NetworkUnmetered, nil))
	waitFor(t, "the photo on the hub", 20*time.Second, func() bool {
		return readFile(filepath.Join(hub.dir, "camera", "IMG_0001.jpg")) == "photo taken on mobile data"
	})
	waitFor(t, "one trusted copy", 10*time.Second, func() bool {
		p, err := phone.FolderFiles("camera", "", 0)
		return err == nil && len(p.Files) == 1 && slices.Equal(p.Files[0].Trusted, []string{hub.ID().String()})
	})
	waitFor(t, "phone settled", 10*time.Second, func() bool { return phone.Exchanged().Done })

	// An untrusted node keeps the camera folder too: counted apart.
	node := newTestNode(t, "node")
	join, err := node.CreatePairing(pairing.KindJoin, pairing.Grant{})
	must(err)
	_, err = phone.UsePairing(ctx, join.Payload, pairing.Grant{Trust: "untrusted", Folders: []string{"camera"}})
	must(err)
	os.WriteFile(filepath.Join(camera, "IMG_0002.jpg"), []byte("second photo"), 0o644)
	must(phone.Rescan("camera"))
	waitFor(t, "both photos on the hub and the node", 30*time.Second, func() bool {
		p, err := phone.FolderFiles("camera", "", 0)
		// A scan may have met the second one created and not written yet.
		if err != nil || len(p.Files) != 2 || p.Files[1].Size != int64(len("second photo")) {
			return false
		}
		for _, f := range p.Files {
			if len(f.Trusted) != 1 || !slices.Equal(f.Untrusted, []string{node.ID().String()}) {
				return false
			}
		}
		return true
	})
	sum, err := phone.FolderBackup("camera")
	if err != nil || sum.Files != 2 || sum.OnTrusted != 2 || sum.Nowhere != 0 {
		t.Fatalf("backup summary %+v %v", sum, err)
	}

	// Paging.
	page, err = phone.FolderFiles("camera", "", 1)
	if err != nil || len(page.Files) != 1 || page.Next != "IMG_0001.jpg" {
		t.Fatalf("first page %+v %v", page, err)
	}
	page, err = phone.FolderFiles("camera", page.Next, 1)
	if err != nil || len(page.Files) != 1 || page.Files[0].Name != "IMG_0002.jpg" || page.Next != "" {
		t.Fatalf("second page %+v %v", page, err)
	}

	// Back on mobile data, a photo waits, and the summary says so.
	must(phone.SetNetwork(NetworkMetered, nil))
	os.WriteFile(filepath.Join(camera, "IMG_0003.jpg"), []byte("third photo"), 0o644)
	must(phone.Rescan("camera"))
	waitFor(t, "the third photo scanned", 10*time.Second, func() bool {
		s, err := phone.FolderBackup("camera")
		return err == nil && s.Files == 3 && s.Nowhere == 1
	})
	if err := phone.SetNetwork("satellite", nil); err == nil {
		t.Fatal("unknown network accepted")
	}
}

// TestSameLAN: a phone keeps knowing it is home when its temporary IPv6
// address changes or its addresses come in another order, not when it
// joins another network.
func TestSameLAN(t *testing.T) {
	ips := func(s ...string) []net.IP {
		var out []net.IP
		for _, a := range s {
			out = append(out, net.ParseIP(a))
		}
		return out
	}
	home := ips("192.168.1.188", "2001:db8:1:2::a", "fe80::1")
	for _, c := range []struct {
		name  string
		addrs []net.IP
		same  bool
	}{
		{"same", home, true},
		{"new temporary IPv6 address, another order", ips("fe80::2", "2001:db8:1:2::b", "192.168.1.188"), true},
		{"another IPv4 address", ips("192.168.1.189", "2001:db8:1:2::a"), false},
		{"another IPv6 prefix", ips("192.168.1.188", "2001:db8:9:9::a"), false},
		{"no address", nil, false},
	} {
		if got := sameLAN(home, c.addrs); got != c.same {
			t.Errorf("%s: sameLAN = %v", c.name, got)
		}
	}
}
