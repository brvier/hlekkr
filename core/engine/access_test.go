package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"hlekkr/core/fsys"
)

// sharedStorage is a phone's shared storage: once the permission to see
// every file is withdrawn, its listings leave out, with no error, what other
// apps created.
type sharedStorage struct {
	*fsys.MemFS
	granted bool
	others  func(name string) bool // created by another app
	reading func()                 // called before each listing
}

func (s *sharedStorage) ReadDir(name string) ([]fs.FileInfo, error) {
	if s.reading != nil {
		s.reading()
	}
	entries, err := s.MemFS.ReadDir(name)
	if s.granted {
		return entries, err
	}
	var seen []fs.FileInfo
	for _, e := range entries {
		full := e.Name()
		if name != "." {
			full = name + "/" + full
		}
		if e.IsDir() || !s.others(full) {
			seen = append(seen, e)
		}
	}
	return seen, err
}

// TestAccessWithdrawn: the photos of a phone that no longer shows them to
// the app are not taken for deleted, here nor on the other devices: the
// folder says what happens and does nothing until the access is back.
func TestAccessWithdrawn(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	phone, pc := newNode(t, "phone", clock, Config{}), newNode(t, "pc", clock, Config{})
	storage := &sharedStorage{MemFS: phone.fs, granted: true,
		others: func(name string) bool { return strings.HasPrefix(name, "photo") }}
	phone.f = New(phone.f.Config(), storage, phone.db, phone.id, clock.now, func(e Event) { phone.events = append(phone.events, e) })
	phone.f.SetAccess(func() bool { return storage.granted })
	if err := phone.f.Init(); err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		pc.write(fmt.Sprintf("doc%02d.txt", i), "a document")
	}
	for i := range 8 {
		phone.write(fmt.Sprintf("photo%d.jpg", i), "a photo")
	}
	syncAll(t, phone, pc)
	before := phone.db.Sequence()

	storage.granted = false
	pc.write("new.txt", "written meanwhile")
	pc.scan()
	send(t, pc, phone)
	if _, err := phone.f.Scan(context.Background()); !errors.Is(err, ErrNoAccess) {
		t.Errorf("scan without the access: %v", err)
	}
	if _, err := phone.f.Pull(context.Background(), newSource(pc)); !errors.Is(err, ErrNoAccess) {
		t.Errorf("pull without the access: %v", err)
	}
	if err := phone.f.Init(); !errors.Is(err, ErrNoAccess) {
		t.Errorf("init without the access: %v", err)
	}
	if st, err := phone.f.Status(); err != nil || st.State != StateError || st.Error != ErrNoAccess.Error() || st.RootMissing {
		t.Errorf("status %+v %v", st, err)
	}
	if seq := phone.db.Sequence(); seq != before || phone.exists("new.txt") {
		t.Errorf("sequence %d, was %d; new.txt received: %v", seq, before, phone.exists("new.txt"))
	}
	send(t, phone, pc)
	pc.pull(newSource(phone))
	for i := range 8 {
		if name := fmt.Sprintf("photo%d.jpg", i); !pc.exists(name) {
			t.Errorf("%s was deleted on the other device", name)
		}
	}

	storage.granted = true
	syncAll(t, phone, pc)
	assertSame(t, phone, pc)
	if !phone.exists("new.txt") || !phone.exists("photo0.jpg") {
		t.Error("the phone lacks a file once the access is back")
	}
	if st, err := phone.f.Status(); err != nil || st.State != StateIdle || st.Error != "" {
		t.Errorf("status once the access is back: %+v %v", st, err)
	}
}

// TestAccessWithdrawnDuringScan: Android stops an app a moment after it
// takes the permission back; what a scan read in between is not recorded.
func TestAccessWithdrawnDuringScan(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	phone := newNode(t, "phone", clock, Config{})
	storage := &sharedStorage{MemFS: phone.fs, granted: true,
		others: func(name string) bool { return strings.HasPrefix(name, "photo") }}
	phone.f = New(phone.f.Config(), storage, phone.db, phone.id, clock.now, func(Event) {})
	phone.f.SetAccess(func() bool { return storage.granted })
	if err := phone.f.Init(); err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		phone.write(fmt.Sprintf("photo%d.jpg", i), "a photo")
	}
	phone.scan()
	before := phone.db.Sequence()

	storage.reading = func() { storage.granted = false }
	if stats, err := phone.f.Scan(context.Background()); !errors.Is(err, ErrNoAccess) {
		t.Errorf("scan that lost the access: %+v %v", stats, err)
	}
	if seq := phone.db.Sequence(); seq != before {
		t.Errorf("sequence %d, was %d: files taken for deleted", seq, before)
	}
}
