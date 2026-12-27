package fsys

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestValidName(t *testing.T) {
	good := []string{".", "a", "a/b", "a b/c.txt", ".hidden"}
	bad := []string{"", "/a", "a/../b", "..", "a//b", "a/", "./a", "a\\b", "a/./b"}
	for _, n := range good {
		if !ValidName(n) {
			t.Errorf("%q rejected", n)
		}
	}
	for _, n := range bad {
		if ValidName(n) {
			t.Errorf("%q accepted", n)
		}
	}
}

// exercise runs the same scenario on any FS implementation.
func exercise(t *testing.T, f FS) {
	t.Helper()
	if err := f.MkdirAll("d/e", 0o755); err != nil {
		t.Fatal(err)
	}
	w, err := f.OpenFile("d/e/f.txt", os.O_CREATE|os.O_RDWR|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteAt([]byte("world"), 6); err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteAt([]byte("hello "), 0); err != nil {
		t.Fatal(err)
	}
	if err := w.Sync(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	r, err := f.Open("d/e/f.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	r.Close()
	if string(b) != "hello world" {
		t.Fatalf("content = %q", b)
	}
	mt := time.Unix(1700000000, 0)
	if err := f.Chtimes("d/e/f.txt", mt); err != nil {
		t.Fatal(err)
	}
	st, err := f.Lstat("d/e/f.txt")
	if err != nil || !st.ModTime().Equal(mt) || st.Size() != 11 {
		t.Fatalf("stat = %v %v", st, err)
	}
	if err := f.Symlink("e/f.txt", "d/link"); err != nil {
		t.Fatal(err)
	}
	if tgt, err := f.Readlink("d/link"); err != nil || tgt != "e/f.txt" {
		t.Fatalf("readlink = %q %v", tgt, err)
	}
	if _, err := f.Lstat("d/link/x"); err == nil {
		t.Fatal("path through a symlink resolved")
	}
	entries, err := f.ReadDir("d")
	if err != nil || len(entries) != 2 || entries[0].Name() != "e" || entries[1].Name() != "link" {
		t.Fatalf("readdir = %v %v", entries, err)
	}
	if err := f.Rename("d/e/f.txt", "d/g.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Lstat("d/e/f.txt"); !IsNotExist(err) {
		t.Fatalf("old name still exists: %v", err)
	}
	if err := f.Remove("d"); err == nil {
		t.Fatal("removed a non-empty directory")
	}
	if err := f.Remove("d/e"); err != nil {
		t.Fatal(err)
	}
}

func TestBasicFS(t *testing.T) {
	dir := t.TempDir()
	f, err := NewBasicFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	exercise(t, f)
	// A symlink to the outside must never be followed for writes.
	os.Symlink(t.TempDir(), filepath.Join(dir, "out"))
	if _, err := f.OpenFile("out/x", os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		t.Fatal("wrote through a symlinked directory")
	}
	if err := f.MkdirAll("out/child", 0o755); err == nil {
		t.Fatal("created a directory through a symlinked parent")
	}
	if err := f.MkdirAll("out", 0o755); err == nil {
		t.Fatal("accepted a symlink as the final directory")
	}
}

func TestMemFS(t *testing.T) {
	now := time.Unix(1, 0)
	exercise(t, NewMemFS("t", func() time.Time { return now }))
}

func TestMemFSCrash(t *testing.T) {
	m := NewMemFS("t", time.Now)
	m.WriteFile("user.txt", []byte("durable"), time.Unix(5, 0))
	f, _ := m.OpenFile("tmp", os.O_CREATE|os.O_RDWR, 0o644)
	f.Write([]byte("synced"))
	f.Sync()
	f.WriteAt([]byte("UNSYNC"), 0)
	g, _ := m.OpenFile("never", os.O_CREATE|os.O_RDWR, 0o644)
	g.Write([]byte("lost"))
	m.Crash()
	if b, _ := m.ReadFile("tmp"); string(b) != "synced" {
		t.Fatalf("tmp after crash = %q", b)
	}
	if b, _ := m.ReadFile("never"); !bytes.Equal(b, CrashGarbage) {
		t.Fatalf("never-synced file after crash = %q", b)
	}
	if b, _ := m.ReadFile("user.txt"); string(b) != "durable" {
		t.Fatalf("user file after crash = %q", b)
	}
}

func TestMemFSCrashPoint(t *testing.T) {
	m := NewMemFS("t", time.Now)
	m.CrashAfter(3)
	crashed := func() (c bool) {
		defer func() {
			if r := recover(); r == ErrCrash {
				c = true
			}
		}()
		for i := 0; i < 10; i++ {
			m.Mkdir(string(rune('a'+i)), 0o755)
		}
		return false
	}()
	if !crashed {
		t.Fatal("no crash")
	}
	if len(m.Snapshot("")) != 2 {
		t.Fatalf("crash point not respected: %v", m.Snapshot(""))
	}
	// The lock must have been released by the deferred unlock.
	if err := m.Mkdir("z", 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestChangeTime: a file written again with the same bytes and given its
// date back, then another put in its place, have the size and the date of
// the first; the change time tells them apart. On a filesystem that keeps
// none, there is nothing to check.
func TestChangeTime(t *testing.T) {
	dir := t.TempDir()
	b, err := NewBasicFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, content string, mtime time.Time) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := b.Chtimes(name, mtime); err != nil {
			t.Fatal(err)
		}
	}
	date := time.Unix(1700000000, 0)
	write("f", "AAAA", date)
	first, err := b.Lstat("f")
	if err != nil {
		t.Fatal(err)
	}
	if ChangeTime(first) == 0 {
		t.Skip("no change time on this filesystem")
	}
	listed, err := b.ReadDir(".")
	if err != nil || len(listed) != 1 || ChangeTime(listed[0]) != ChangeTime(first) {
		t.Fatalf("ReadDir: %v, %v", listed, err)
	}
	same := func(what string) {
		t.Helper()
		st, err := b.Lstat("f")
		if err != nil {
			t.Fatal(err)
		}
		if st.Size() != first.Size() || !st.ModTime().Equal(first.ModTime()) {
			t.Fatalf("%s: size %d, date %v", what, st.Size(), st.ModTime())
		}
		if ChangeTime(st) == ChangeTime(first) {
			t.Fatalf("%s: the change time did not move", what)
		}
		first = st
	}
	// Change times follow the kernel's clock, a few milliseconds coarse.
	time.Sleep(30 * time.Millisecond)
	write("f", "AAAA", date)
	same("written again")
	time.Sleep(30 * time.Millisecond)
	write("g", "BBBB", date)
	if err := b.Rename("g", "f"); err != nil {
		t.Fatal(err)
	}
	same("another file in its place")

	m := NewMemFS("m", time.Now)
	if err := m.WriteFile("f", []byte("AAAA"), date); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteFile("g", []byte("BBBB"), date); err != nil {
		t.Fatal(err)
	}
	before, _ := m.Lstat("f")
	if err := m.Rename("g", "f"); err != nil {
		t.Fatal(err)
	}
	after, _ := m.Lstat("f")
	if ChangeTime(before) == 0 || ChangeTime(after) == ChangeTime(before) || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("MemFS: change time %d then %d", ChangeTime(before), ChangeTime(after))
	}
}
