package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenLog(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	name := filepath.Join(home, "Library", "Logs", "d.log")
	write := func(text string) {
		t.Helper()
		f, err := openLog("~/Library/Logs/d.log")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	write("one\n")
	write("two\n")
	if b, _ := os.ReadFile(name); string(b) != "one\ntwo\n" {
		t.Fatalf("log: %q", b)
	}
	// Grown large: set aside.
	if err := os.Truncate(name, maxLog+1); err != nil {
		t.Fatal(err)
	}
	write("three\n")
	if b, _ := os.ReadFile(name); string(b) != "three\n" {
		t.Fatalf("log: %q", b)
	}
	if st, err := os.Stat(name + ".old"); err != nil || st.Size() != maxLog+1 {
		t.Fatalf("old log: %v, %v", st, err)
	}
}
