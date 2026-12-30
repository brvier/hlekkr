package node

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
)

// mobilePair links a phone and a hub, both knowing each other, without
// folders.
func mobilePair(t *testing.T) (phone, hub *tnode) {
	t.Helper()
	phone, hub = newTestNode(t, "phone"), newTestNode(t, "hub")
	for _, p := range [][2]*tnode{{phone, hub}, {hub, phone}} {
		if err := p[0].AddPeer(config.Peer{ID: p[1].ID().String(), Name: p[1].Name(), Addresses: p[1].ListenAddrs()}); err != nil {
			t.Fatal(err)
		}
	}
	return phone, hub
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestMobileSizeLimit: on mobile data, files over the folder's size limit
// wait, both ways; the hub counts the phone as absent for them, without
// reporting a stall; a background synchronization ends; lifting the limit
// lets them through (SPEC.md §10, phase 6).
func TestMobileSizeLimit(t *testing.T) {
	old := StallAfter
	StallAfter = time.Second
	t.Cleanup(func() { StallAfter = old })
	phone, hub := mobilePair(t)
	pf, hf := filepath.Join(phone.dir, "f"), filepath.Join(hub.dir, "f")
	os.MkdirAll(pf, 0o755)
	os.MkdirAll(hf, 0o755)
	// Distinct contents: a block already present on the other side is
	// copied locally, without asking the phone.
	small := bytes.Repeat([]byte("s"), 10<<10)
	bigPhone, bigHub := randomBytes(600<<10), randomBytes(600<<10)
	os.WriteFile(filepath.Join(pf, "small-phone.txt"), small, 0o644)
	os.WriteFile(filepath.Join(pf, "big-phone.bin"), bigPhone, 0o644)
	os.WriteFile(filepath.Join(hf, "small-hub.txt"), small, 0o644)
	os.WriteFile(filepath.Join(hf, "big-hub.bin"), bigHub, 0o644)
	must(t, phone.SetNetwork(NetworkMetered, nil))
	must(t, phone.AddFolder(config.Folder{ID: "f", Path: pf, Devices: []string{hub.ID().String()}, MobileMaxFileSize: 100 << 10}))
	must(t, hub.AddFolder(config.Folder{ID: "f", Path: hf, Devices: []string{phone.ID().String()}}))

	waitFor(t, "the small files across", 20*time.Second, func() bool {
		return readFile(filepath.Join(hf, "small-phone.txt")) == string(small) &&
			readFile(filepath.Join(pf, "small-hub.txt")) == string(small)
	})
	waitFor(t, "the phone settled", 20*time.Second, func() bool { return phone.Exchanged().Done })
	time.Sleep(3 * time.Second) // past StallAfter
	for _, p := range []string{filepath.Join(hf, "big-phone.bin"), filepath.Join(pf, "big-hub.bin")} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("%s crossed on mobile data", p)
		}
	}
	st, err := phone.Folder("f")
	must(t, err)
	if st.SizeLimit != 100<<10 || st.HeldFiles != 1 || st.MobileMaxFileSize != 100<<10 {
		t.Fatalf("phone folder: limit %d, held %d, setting %d", st.SizeLimit, st.HeldFiles, st.MobileMaxFileSize)
	}
	hs, err := hub.Folder("f")
	must(t, err)
	if hs.Waiting[phone.ID().String()] != 1 {
		t.Fatalf("hub waiting: %v", hs.Waiting)
	}
	// Nothing moves: both folders read as idle, not as syncing.
	if st.State != engine.StateIdle || hs.State != engine.StateIdle || phone.Status().State != StateOK || hub.Status().State != StateOK {
		t.Fatalf("states: phone %s/%s, hub %s/%s", st.State, phone.Status().State, hs.State, hub.Status().State)
	}
	for _, p := range append(hub.Status().Problems, phone.Status().Problems...) {
		if p.Kind == "stalled" || p.Kind == "waiting-peer" {
			t.Fatalf("problem reported: %+v", p)
		}
	}

	// Lifted while still on mobile data: both go through.
	must(t, phone.SetFolderNetwork("f", "", new(int64)))
	waitFor(t, "the large files across", 20*time.Second, func() bool {
		return readFile(filepath.Join(hf, "big-phone.bin")) == string(bigPhone) &&
			readFile(filepath.Join(pf, "big-hub.bin")) == string(bigHub)
	})
}

// TestMobileDataCap: past the monthly cap, every folder waits on mobile
// data, and the cap is reported; Wi-Fi lifts the hold without counting.
func TestMobileDataCap(t *testing.T) {
	phone, hub := mobilePair(t)
	pf, hf := filepath.Join(phone.dir, "f"), filepath.Join(hub.dir, "f")
	must(t, phone.SetNetwork(NetworkMetered, nil))
	must(t, phone.SetMobileDataCap(200<<10))
	must(t, phone.AddFolder(config.Folder{ID: "f", Path: pf, Devices: []string{hub.ID().String()}}))
	must(t, hub.AddFolder(config.Folder{ID: "f", Path: hf, Type: "receiveonly", Devices: []string{phone.ID().String()}}))
	first := randomBytes(1 << 20)
	os.WriteFile(filepath.Join(pf, "first.bin"), first, 0o644)
	must(t, phone.Rescan("f"))
	waitFor(t, "the cap reached", 30*time.Second, func() bool { return phone.MobileData().CapReached })
	waitFor(t, "the folder held", 10*time.Second, func() bool {
		st, _ := phone.Folder("f")
		return st.WaitingNetwork
	})
	said := func() string {
		for _, p := range phone.Status().Problems {
			if p.Kind == "mobile-data-cap" {
				return p.Message
			}
		}
		return ""
	}
	before := said()
	if before == "" {
		t.Fatal("no mobile-data-cap problem")
	}
	// What goes on being used says nothing new: a list sent for it would use
	// more, and so on until next month.
	phone.countMobile(1 << 20)
	if after := said(); after != before {
		t.Fatalf("the problem changes with what is used: %q, then %q", before, after)
	}
	if md := phone.Status().MobileData; md == nil || md.Cap != 200<<10 || md.Used < 200<<10 || md.Month != monthOf(time.Now()) {
		t.Fatalf("status mobile data: %+v", md)
	}
	os.WriteFile(filepath.Join(pf, "after.txt"), []byte("written past the cap"), 0o644)
	must(t, phone.Rescan("f"))
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(filepath.Join(hf, "after.txt")); err == nil {
		t.Fatal("a file went out past the cap")
	}

	used := phone.MobileData().Used
	must(t, phone.SetNetwork(NetworkUnmetered, nil))
	waitFor(t, "both files on Wi-Fi", 20*time.Second, func() bool {
		return readFile(filepath.Join(hf, "first.bin")) == string(first) &&
			readFile(filepath.Join(hf, "after.txt")) == "written past the cap"
	})
	if now := phone.MobileData().Used; now != used {
		t.Fatalf("Wi-Fi counted as mobile data: %d then %d", used, now)
	}
	for _, p := range phone.Status().Problems {
		if p.Kind == "mobile-data-cap" {
			t.Fatal("cap still reported on Wi-Fi")
		}
	}
}

// TestMobileDataMonth: the count starts again each month.
func TestMobileDataMonth(t *testing.T) {
	var d mobileData
	dec := time.Date(2026, 12, 31, 23, 0, 0, 0, time.Local)
	d.add(100, dec)
	if m, u := d.get(dec); m != "2026-12" || u != 100 {
		t.Fatalf("december: %s %d", m, u)
	}
	jan := dec.Add(2 * time.Hour)
	if m, u := d.get(jan); m != "2027-01" || u != 0 {
		t.Fatalf("january read: %s %d", m, u)
	}
	if u := d.add(5, jan); u != 5 {
		t.Fatalf("january count: %d", u)
	}
}

// TestMobileDataMonthGoesBack: on the first night of a month, a change of time
// zone takes the phone back to the month before. The cap does not start again:
// what that month used still counts, after a restart too, with what was used
// since. The same goes for what is used while the clock is years ahead.
func TestMobileDataMonthGoesBack(t *testing.T) {
	february := time.Date(2027, 2, 1, 0, 30, 0, 0, time.Local)
	january, march := february.Add(-time.Hour), february.AddDate(0, 1, 0)
	var at atomic.Int64
	set := func(t time.Time) { at.Store(t.UnixNano()) }
	set(january)
	phone := newTestNodeWith(t, "phone", func(o *Options) { o.Now = func() time.Time { return time.Unix(0, at.Load()) } })
	must(t, phone.SetNetwork(NetworkMetered, nil))
	used := func(want int64) {
		t.Helper()
		if md := phone.MobileData(); md.Used != want || md.Month != monthOf(phone.now()) {
			t.Errorf("%+v on %v, want %d", md, phone.now(), want)
		}
	}
	phone.countMobile(900)
	set(february)
	used(0)
	phone.countMobile(10)
	used(10)
	phone = startAgain(t, phone)
	must(t, phone.SetNetwork(NetworkMetered, nil))
	set(january)
	used(910)
	phone.countMobile(5)
	used(915)
	set(february)
	used(0)
	phone.countMobile(1)
	set(february.AddDate(8, 0, 0))
	phone.countMobile(20)
	used(20)
	set(february.Add(time.Hour))
	phone.countMobile(1)
	used(22)
	set(march)
	used(0)
}

// TestExchangedIgnoresWhatNoOneTakes: a background synchronization ends
// although a send-only peer never takes the phone's files and a
// receive-only folder's local change is taken by no one.
func TestExchangedIgnoresWhatNoOneTakes(t *testing.T) {
	phone, hub := mobilePair(t)
	pf, hf := filepath.Join(phone.dir, "f"), filepath.Join(hub.dir, "f")
	pr, hr := filepath.Join(phone.dir, "r"), filepath.Join(hub.dir, "r")
	for _, d := range []string{pf, hf, pr, hr} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(hf, "from-hub.txt"), []byte("hub"), 0o644)
	os.WriteFile(filepath.Join(hr, "shared.txt"), []byte("hub version"), 0o644)
	must(t, phone.AddFolder(config.Folder{ID: "f", Path: pf, Devices: []string{hub.ID().String()}}))
	must(t, hub.AddFolder(config.Folder{ID: "f", Path: hf, Type: "sendonly", Devices: []string{phone.ID().String()}}))
	must(t, phone.AddFolder(config.Folder{ID: "r", Path: pr, Type: "receiveonly", Devices: []string{hub.ID().String()}}))
	must(t, hub.AddFolder(config.Folder{ID: "r", Path: hr, Devices: []string{phone.ID().String()}}))
	waitFor(t, "the hub's files on the phone", 20*time.Second, func() bool {
		return readFile(filepath.Join(pf, "from-hub.txt")) == "hub" && readFile(filepath.Join(pr, "shared.txt")) == "hub version"
	})
	os.WriteFile(filepath.Join(pf, "from-phone.txt"), []byte("never taken"), 0o644)
	os.WriteFile(filepath.Join(pr, "shared.txt"), []byte("local change"), 0o644)
	must(t, phone.Rescan("f"))
	must(t, phone.Rescan("r"))
	waitFor(t, "both changes indexed", 20*time.Second, func() bool {
		st, _ := phone.Folder("r")
		page, _ := phone.FolderFiles("f", "", 10)
		return st.ReceiveOnlyChanges == 1 && len(page.Files) == 2
	})
	waitFor(t, "the phone settled", 20*time.Second, func() bool {
		ex := phone.Exchanged()
		return ex.Done && !ex.Transfer
	})
}
