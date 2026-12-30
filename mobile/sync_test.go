package mobile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// waits shortens the waits of the background synchronizations of a test.
func waits(t *testing.T, grace, idle, still time.Duration) {
	t.Helper()
	oldGrace, oldIdle, oldStill := connectGrace, idleExit, stillExit
	connectGrace, idleExit, stillExit = grace, idle, still
	t.Cleanup(func() { connectGrace, idleExit, stillExit = oldGrace, oldIdle, oldStill })
}

// showing runs a synchronization and tells whether the app would have shown
// a transfer meanwhile.
func showing(s *Sync) (res syncResult, shown bool) {
	done := make(chan string)
	go func() { done <- s.Run(60) }()
	for {
		select {
		case j := <-done:
			json.Unmarshal([]byte(j), &res)
			return res, shown
		case <-time.After(20 * time.Millisecond):
			shown = shown || s.Transferring()
		}
	}
}

// service plays "stay connected" (Connected.kt): a synchronization at each
// "syncing" event that calls for one, one at a time.
type service struct {
	core    atomic.Pointer[Core]
	running atomic.Bool
	mu      sync.Mutex
	asked   int
	runs    []syncResult
	shown   int
}

func (s *service) OnEvent(j string) {
	c := s.core.Load()
	if c == nil || !strings.Contains(j, `"type":"folder-state"`) || !strings.Contains(j, `"message":"syncing"`) {
		return
	}
	due := c.SyncDue()
	s.mu.Lock()
	s.asked++
	s.mu.Unlock()
	if !due || !s.running.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.running.Store(false)
		res, shown := showing(c.NewSync())
		s.mu.Lock()
		defer s.mu.Unlock()
		s.runs = append(s.runs, res)
		if shown {
			s.shown++
		}
	}()
}

func (s *service) seen() (asked, runs, shown int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked, len(s.runs), s.shown
}

// TestStayConnectedRests: deletions that wait for the user keep a folder
// "syncing", and every new attempt says so again: the phone does not wake for
// it, nor shows a transfer.
func TestStayConnectedRests(t *testing.T) {
	s := &service{}
	phone, desktop := newPair(t, nil, s)
	onPhone, onDesktop := share(t, phone, desktop, "docs")
	for i := range 20 {
		os.WriteFile(filepath.Join(onDesktop, fmt.Sprintf("doc%02d.txt", i)), []byte(fmt.Sprint(i)), 0o644)
	}
	eventually(t, "the documents on the phone", func() bool {
		l, _ := filepath.Glob(filepath.Join(onPhone, "*.txt"))
		return len(l) == 20
	})
	for i := range 15 {
		os.Remove(filepath.Join(onDesktop, fmt.Sprintf("doc%02d.txt", i)))
	}
	var f struct{ PendingDeletions int }
	eventually(t, "the deletions to confirm", func() bool {
		call(t, phone.Core, "GET", "/folders/docs", nil, &f)
		return f.PendingDeletions == 15
	})

	s.core.Store(phone.Core)
	for i := range 6 {
		call(t, phone.Core, "POST", "/folders/docs/rescan", nil, nil)
		eventually(t, "another attempt", func() bool { asked, _, _ := s.seen(); return asked > i })
	}
	eventually(t, "the end of the synchronization", func() bool { return !s.running.Load() })
	asked, runs, shown := s.seen()
	if runs > 1 || shown > 0 {
		t.Errorf("%d events: %d synchronizations %+v, a transfer shown in %d", asked, runs, s.runs, shown)
	}
	if res, shown := showing(phone.NewSync()); !res.Done || shown {
		t.Errorf("a wake with nothing to do: %+v, transfer shown: %v", res, shown)
	}
}

// TestSyncGivesUpOnce: a file the other device does not take is waited for
// once. After that a wake ends soon, without a transfer shown, and nothing
// calls for another synchronization until something changes.
func TestSyncGivesUpOnce(t *testing.T) {
	waits(t, 2*time.Second, 6*time.Second, time.Second)
	phone, desktop := newPair(t, nil, nil)
	onNetwork(t, phone.Core, "unmetered")
	onPhone, onDesktop := share(t, phone, desktop, "docs")
	call(t, desktop.Core, "POST", "/folders/docs/pause", nil, nil)
	os.WriteFile(filepath.Join(onPhone, "note.txt"), []byte("not taken yet"), 0o644)
	call(t, phone.Core, "POST", "/folders/docs/rescan", nil, nil)
	eventually(t, "a file to send", phone.SyncDue)
	res, shown := showing(phone.NewSync())
	if res.Done || !strings.HasPrefix(res.Reason, "no progress") || !shown {
		t.Fatalf("first synchronization %+v, transfer shown: %v", res, shown)
	}
	first := res.Seconds

	if phone.SyncDue() {
		t.Error("another synchronization is due while nothing changed")
	}
	if res, shown := showing(phone.NewSync()); res.Done || res.Seconds >= first || shown {
		t.Errorf("second synchronization %+v after one of %d s, transfer shown: %v", res, first, shown)
	}

	// The device connects again: it may have what it lacked.
	onNetwork(t, phone.Core, "metered")
	onNetwork(t, phone.Core, "unmetered")
	eventually(t, "a synchronization due once connected again", phone.SyncDue)
	if res, shown := showing(phone.NewSync()); res.Done || res.Seconds >= first || shown {
		t.Errorf("synchronization after the reconnection %+v, transfer shown: %v", res, shown)
	}

	call(t, desktop.Core, "POST", "/folders/docs/resume", nil, nil)
	if res := syncNow(t, phone.Core); !res.Done {
		t.Errorf("once the device takes the file: %+v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(onDesktop, "note.txt")); string(b) != "not taken yet" {
		t.Errorf("the file on the desktop: %q", b)
	}
	if phone.SyncDue() {
		t.Error("a synchronization is due with nothing to exchange")
	}
}

// TestSyncStops: Android takes back the time of a work; the synchronization
// ends at once, and another one is not stopped with it.
func TestSyncStops(t *testing.T) {
	waits(t, 20*time.Second, 20*time.Second, 20*time.Second)
	phone, desktop := newPair(t, nil, nil)
	share(t, phone, desktop, "docs")
	desktop.Stop()
	stopped, other := phone.NewSync(), phone.NewSync()
	ends := make(chan syncResult, 1)
	go func() { ends <- runSync(t, stopped) }()
	goesOn := make(chan syncResult, 1)
	go func() { goesOn <- runSync(t, other) }()
	time.Sleep(time.Second)
	stopped.Stop()
	select {
	case res := <-ends:
		if res.Done || !strings.HasPrefix(res.Reason, "stopped") {
			t.Errorf("stopped synchronization %+v", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the synchronization goes on once stopped")
	}
	select {
	case res := <-goesOn:
		t.Errorf("the other synchronization ended too: %+v", res)
	default:
	}
	other.Stop()
	<-goesOn
}
