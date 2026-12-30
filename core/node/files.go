package node

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// FilesQuery asks for a page of a folder's files.
type FilesQuery struct {
	// After is the Next of the previous page, empty for the first one.
	After string
	Limit int
	// Sort is "name" (the default) or "recent", the latest changed first.
	Sort string
	// Only is empty, or "nowhere": the files no other device has.
	Only string
}

// ListFiles lists a folder's files with their copies, as q asks. The index
// is read page by page: a large folder is never held whole in memory.
func (n *Node) ListFiles(folder string, q FilesQuery) (FilesPage, error) {
	if q.Limit <= 0 {
		q.Limit = filesPageDefault
	}
	q.Limit = min(q.Limit, filesPageMax)
	if q.Only != "" && q.Only != "nowhere" {
		return FilesPage{}, fmt.Errorf("unknown filter %q: nowhere", q.Only)
	}
	switch q.Sort {
	case "", "name":
		return n.filesByName(folder, q)
	case "recent":
		return n.filesByDate(folder, q)
	}
	return FilesPage{}, fmt.Errorf("unknown order %q: name or recent", q.Sort)
}

func (q FilesQuery) wants(fc FileCopies) bool {
	return q.Only == "" || len(fc.Trusted)+len(fc.Untrusted) == 0
}

func (n *Node) filesByName(folder string, q FilesQuery) (FilesPage, error) {
	out := FilesPage{Files: []FileCopies{}}
	err := n.eachCopies(folder, q.After, func(fc FileCopies) bool {
		if !q.wants(fc) {
			return true
		}
		if len(out.Files) == q.Limit {
			out.Next = out.Files[q.Limit-1].Name
			return false
		}
		out.Files = append(out.Files, fc)
		return true
	})
	return out, err
}

// latestFirst orders files by the date of their last change, then by name:
// the many files copied at once share a date.
func latestFirst(a, b FileCopies) int {
	return cmp.Or(b.Modified.Compare(a.Modified), strings.Compare(a.Name, b.Name))
}

// filesByDate goes through the whole index for each page, as it holds no
// order by date, and keeps only the files of the page.
func (n *Node) filesByDate(folder string, q FilesQuery) (FilesPage, error) {
	var last FileCopies
	if q.After != "" {
		date, name, ok := strings.Cut(q.After, "/")
		ns, err := strconv.ParseInt(date, 10, 64)
		if !ok || err != nil {
			return FilesPage{}, fmt.Errorf("invalid after %q: not the next of a page by date", q.After)
		}
		last = FileCopies{Name: name, Modified: time.Unix(0, ns)}
	}
	files := []FileCopies{}
	// One file more than the page tells that another page follows.
	keep := func() {
		slices.SortFunc(files, latestFirst)
		files = slices.Delete(files, min(q.Limit+1, len(files)), len(files))
	}
	err := n.eachCopies(folder, "", func(fc FileCopies) bool {
		if q.wants(fc) && (q.After == "" || latestFirst(last, fc) < 0) {
			if files = append(files, fc); len(files) == 2*(q.Limit+1) {
				keep()
			}
		}
		return true
	})
	if err != nil {
		return FilesPage{}, err
	}
	keep()
	if len(files) <= q.Limit {
		return FilesPage{Files: files}, nil
	}
	end := files[q.Limit-1]
	return FilesPage{Files: files[:q.Limit], Next: fmt.Sprintf("%d/%s", end.Modified.UnixNano(), end.Name)}, nil
}
