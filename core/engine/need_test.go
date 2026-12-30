package engine

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"hlekkr/core/index"
)

// TestNeedNotedForNothing: a name noted as needed by a folder of another
// type, or by an earlier version of the rules, is found to need nothing by a
// pull. What another device says of it at that very moment is not forgotten
// with it: nothing would ever ask for it again.
func TestNeedNotedForNothing(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("doc.txt", "0")
	syncAll(t, a, b)
	src := newSource(a)
	for i := range 400 { // enough for both to meet at every point
		content := fmt.Sprint(i + 1)
		a.write("doc.txt", content)
		a.scan()
		err := b.db.Update(func(tx *index.Tx) error {
			return tx.SetNeed("doc.txt", &index.Need{Name: "doc.txt", Bytes: 1})
		})
		if err != nil {
			t.Fatal(err)
		}
		_, seq, err := b.db.RemoteState(a.id)
		if err != nil {
			t.Fatal(err)
		}
		changes, err := a.db.LocalSince(seq, 10)
		if err != nil {
			t.Fatal(err)
		}
		received := make(chan error)
		go func() {
			time.Sleep(rand.N(time.Millisecond))
			_, err := b.f.ApplyRemote(a.id, index.NewBatch(a.db.IndexID(), nil, changes))
			received <- err
		}()
		b.pull(src)
		if err := <-received; err != nil {
			t.Fatal(err)
		}
		b.pull(src)
		if got := b.read("doc.txt"); got != content {
			t.Fatalf("round %d: %q, version %q was not received", i, got, content)
		}
	}
}
