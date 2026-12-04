package main

import (
	"bytes"
	"os"
	"testing"
)

// NOTICES must follow the modules: a dependency added or removed without
// `make notices` fails here.
func TestNoticesUpToDate(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	want, err := generate()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("../../NOTICES")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("NOTICES is out of date: run make notices")
	}
}
