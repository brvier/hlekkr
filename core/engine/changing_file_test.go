package engine

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
)

// midwayFS lets a program write in a file while the scan reads it, once its
// first block is read.
type midwayFS struct {
	fsys.FS
	name  string
	write func() // nil once done
}

func (m *midwayFS) Open(name string) (fsys.File, error) {
	f, err := m.FS.Open(name)
	if err != nil || name != m.name {
		return f, err
	}
	return &midwayFile{File: f, fs: m}, nil
}

type midwayFile struct {
	fsys.File
	fs    *midwayFS
	reads int
}

func (f *midwayFile) Read(p []byte) (int, error) {
	if f.reads++; f.reads > 1 && f.fs.write != nil {
		f.fs.write()
		f.fs.write = nil
	}
	return f.File.Read(p)
}

// A file read while a program writes it gives the blocks of a version that
// never existed. Such an entry must not be recorded: the others would ask for
// blocks that no one has and, the date of the file put back, no later scan
// would correct it.
func TestContentChangedWhileReadIsNotRecorded(t *testing.T) {
	const size = 2*index.BlockSize + 100
	before, after := strings.Repeat("a", size), strings.Repeat("b", size)
	start := time.Unix(1700000000, 0)
	for name, c := range map[string]struct {
		content string
		later   time.Duration // the new date of the file
	}{
		"rewritten":                    {after, time.Second},
		"rewritten, its date put back": {after, 0},
		"cut short":                    {after[:index.BlockSize+1], 0},
		"longer":                       {after + after, 0},
	} {
		t.Run(name, func(t *testing.T) {
			clock := &testClock{t: start}
			a := newNode(t, "a", clock, Config{})
			if err := a.fs.WriteFile("big.bin", []byte(before), start); err != nil {
				t.Fatal(err)
			}
			a.useFS(&midwayFS{FS: a.fs, name: "big.bin", write: func() {
				// In place, as a program that keeps the file open does.
				f, err := a.fs.OpenFile("big.bin", os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if err := f.Truncate(int64(len(c.content))); err != nil {
					t.Fatal(err)
				}
				if _, err := f.WriteAt([]byte(c.content), 0); err != nil {
					t.Fatal(err)
				}
				if err := a.fs.Chtimes("big.bin", start.Add(c.later)); err != nil {
					t.Fatal(err)
				}
			}})
			a.scan()
			if fi, err := a.db.Local("big.bin"); err != nil || fi != nil {
				t.Fatalf("recorded while it changes: %d bytes, %v", fi.GetSize(), err)
			}

			// It no longer changes: it is recorded, as it is.
			for range 3 {
				clock.t = clock.t.Add(time.Minute)
				a.scan()
			}
			fi, err := a.db.Local("big.bin")
			if err != nil || fi.GetSize() != int64(len(c.content)) {
				t.Fatalf("once written: %d bytes recorded of %d, %v", fi.GetSize(), len(c.content), err)
			}
			for i, b := range fi.Blocks {
				rest := c.content[i*index.BlockSize:]
				if !bytes.Equal(b.Hash, digestOf(rest[:min(len(rest), index.BlockSize)])) {
					t.Errorf("block %d is not that of the file", i)
				}
			}
		})
	}
}
