package vault

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

func TestSheet(t *testing.T) {
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	k := testKey(t, "photos", 2, 4)
	node := identity.ComputeID([]byte("node"), nil)
	s := NewSheet(secret, []*pb.SheetFolder{{Id: "photos", Label: "Photos", Keys: []*pb.FolderKey{{Generation: 2, Key: k.Raw()}}}},
		[]*pb.SheetNode{{DeviceId: node[:], Addresses: []string{"vault.example.net:22100"}}}, time.Unix(1700000000, 0))
	text, err := EncodeSheet(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "HLEKKR-RECOVERY-V1:") || strings.ContainsAny(text, "abcdefghijklmnopqrstuvwxyz=") {
		t.Fatalf("sheet text %q", text)
	}
	// Retyped in lower case with line breaks.
	retyped := strings.ToLower(text[:30]) + "\n " + text[30:60] + "\n" + text[60:]
	got, err := DecodeSheet(retyped)
	if err != nil || !bytes.Equal(got.Secret, secret) || got.Folders[0].Label != "Photos" {
		t.Fatalf("decode: %v", err)
	}
	// The whole printed page: text above, QR code below.
	if got, err := DecodeSheet("Fiche de secours\nDossiers : photos\n\n" + text + "\n\n  ▄▄▄ █▀▀█ \n █▄ ▀\n"); err != nil || !bytes.Equal(got.Secret, secret) {
		t.Fatalf("decode the printed page: %v", err)
	}
	if _, err := DecodeSheet(text[:len(text)-5]); err == nil {
		t.Fatal("truncated sheet accepted")
	}
	if _, err := DecodeSheet("nonsense"); !errors.Is(err, ErrSheet) {
		t.Fatalf("got %v", err)
	}

	rec, err := Record(s)
	if err != nil || !ValidRecord(rec) || !Covers([]*pb.RecoveryRecord{rec}, "photos", k.ID) || Covers([]*pb.RecoveryRecord{rec}, "docs", k.ID) {
		t.Fatalf("record: %v", err)
	}
	ekm := bytes.Repeat([]byte{7}, 32)
	proof, err := Proof(secret, ekm)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewSecret()
	otherRec, _ := Record(NewSheet(other, nil, nil, time.Now()))
	if r, err := VerifyProof([]*pb.RecoveryRecord{otherRec, rec}, proof, ekm); err != nil || r != rec {
		t.Fatalf("valid proof refused: %v", err)
	}
	if _, err := VerifyProof([]*pb.RecoveryRecord{rec}, proof, bytes.Repeat([]byte{8}, 32)); err == nil {
		t.Fatal("proof replayed on another channel accepted")
	}
	if _, err := VerifyProof([]*pb.RecoveryRecord{otherRec}, proof, ekm); err == nil {
		t.Fatal("proof without its record accepted")
	}
	forged, _ := Proof(other, ekm)
	if _, err := VerifyProof([]*pb.RecoveryRecord{rec}, forged, ekm); err == nil {
		t.Fatal("proof of another secret accepted")
	}

	// Records: one per key, most recent first, bounded.
	set, changed := MergeRecords(nil, rec, rec, otherRec)
	if !changed || len(set) != 2 {
		t.Fatalf("merge: %d", len(set))
	}
	for i := range MaxRecords + 3 {
		sec := bytes.Repeat([]byte{byte(i + 1)}, 32)
		r, _ := Record(NewSheet(sec, nil, nil, time.Unix(int64(2000000000+i), 0)))
		set, _ = MergeRecords(set, r)
	}
	if len(set) != MaxRecords || set[0].CreatedNs < set[1].CreatedNs {
		t.Fatalf("records not bounded or not sorted")
	}
}

type testStore struct {
	*Store
	dir string
}

func newStore(t *testing.T) testStore {
	t.Helper()
	dir := t.TempDir()
	fs, err := fsys.NewBasicFS(filepath.Join(dir))
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore("f", filepath.Join(dir, "vault.db"), fs, index.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return testStore{s, dir}
}

// src serves encrypted blocks from a map, as a trusted device would.
type src map[string][]byte

func (s src) FetchSealed(_ []identity.DeviceID, _ string, id []byte, _ uint32) ([]byte, error) {
	if b, ok := s[string(id)]; ok {
		return b, nil
	}
	return nil, ErrNoSource
}

func blocksOf(t *testing.T, k *Key, data []byte) src {
	out := src{}
	for off := 0; off < len(data); off += index.BlockSize {
		p := data[off:min(off+index.BlockSize, len(data))]
		c, id, _ := k.EncryptBlock(sum(p), p)
		out[string(id)] = c
	}
	return out
}

func TestStoreFollowsDominatingVersions(t *testing.T) {
	st := newStore(t)
	now := func() time.Time { return time.Unix(1800000000, 0) }
	var events []Event
	f := NewFolder(st.Store, now, func(e Event) { events = append(events, e) })
	k := testKey(t, "f", 1, 1)
	devA, devB := identity.ComputeID([]byte("a"), nil), identity.ComputeID([]byte("b"), nil)

	_, v1 := sealedFile(t, k, "x", []byte("first"), 1)
	v1.Sequence = 1
	if err := f.ApplyRemote(devA, []byte("A"), []*pb.SealedFile{v1}); err != nil {
		t.Fatal(err)
	}
	// Without the blocks, nothing is adopted.
	if s, _ := f.Pull(context.Background(), src{}); s.Deferred != 1 || s.Applied != 0 {
		t.Fatalf("pull without source: %+v", s)
	}
	if s, _ := f.Pull(context.Background(), blocksOf(t, k, []byte("first"))); s.Applied != 1 {
		t.Fatalf("pull: %+v", s)
	}
	got, _ := st.LocalSince(0, 10)
	if len(got) != 1 || !bytes.Equal(got[0].Sealed, v1.Sealed) {
		t.Fatal("entry not kept")
	}

	// A concurrent version from another device does not replace it.
	_, c := sealedFile(t, k, "x", []byte("concurrent"), 1)
	c.Sequence = 1
	cEnv, _ := ParseEnvelope("f", c)
	cEnv.Version.Counters[0].Id = 8
	cb, _ := marshal(cEnv)
	c.Envelope = cb // sealed part no longer matches, the node cannot tell
	f.ApplyRemote(devB, []byte("B"), []*pb.SealedFile{c})
	if n, _ := st.Needs(nil, 10); len(n) != 0 {
		t.Fatal("concurrent version needed")
	}
	// A dominating version replaces it; the old blocks become unreferenced.
	_, v2 := sealedFile(t, k, "x", []byte("second"), 2)
	v2.Sequence = 2
	f.ApplyRemote(devA, []byte("A"), []*pb.SealedFile{v2})
	if s, _ := f.Pull(context.Background(), blocksOf(t, k, []byte("second"))); s.Applied != 1 {
		t.Fatalf("pull v2: %+v", s)
	}
	if _, seq, _ := st.RemoteState(devA); seq != 2 {
		t.Fatalf("remote sequence %d", seq)
	}
	// An older one is ignored.
	f.ApplyRemote(devB, []byte("B"), []*pb.SealedFile{v1})
	if n, _ := st.Needs(nil, 10); len(n) != 0 {
		t.Fatal("older version needed")
	}
	got, _ = st.LocalSince(1, 10)
	if len(got) != 1 || !bytes.Equal(got[0].Sealed, v2.Sealed) || got[0].Sequence != 2 {
		t.Fatal("v2 not kept")
	}
	c0, _ := st.Counts()
	if c0.Entries != 1 || c0.Blocks != 2 {
		t.Fatalf("counts %+v", c0)
	}
	// Unreferenced blocks stay for the retention, then go.
	if n, _ := st.GC(now().Add(time.Hour), 24*time.Hour); n != 0 {
		t.Fatal("block deleted before the retention")
	}
	if n, _ := st.GC(now().Add(48*time.Hour), 24*time.Hour); n != 1 {
		t.Fatalf("GC deleted %d blocks", n)
	}
	// Invalid envelopes are refused and reported.
	f.ApplyRemote(devA, []byte("A"), []*pb.SealedFile{{Envelope: []byte("junk"), Sealed: v2.Sealed, Sequence: 3}})
	if len(events) == 0 || events[len(events)-1].Type != "vault-entry-refused" {
		t.Fatalf("events %+v", events)
	}
}

func TestStorePurge(t *testing.T) {
	st := newStore(t)
	now := func() time.Time { return time.Unix(1800000000, 0) }
	f := NewFolder(st.Store, now, nil)
	k1, k2 := testKey(t, "f", 1, 1), testKey(t, "f", 2, 2)
	dev := identity.ComputeID([]byte("a"), nil)
	_, old := sealedFile(t, k1, "x", []byte("old key"), 1)
	_, cur := sealedFile(t, k2, "x", []byte("new key"), 1)
	old.Sequence, cur.Sequence = 1, 2
	f.ApplyRemote(dev, []byte("A"), []*pb.SealedFile{old, cur})
	all := src{}
	for k, v := range blocksOf(t, k1, []byte("old key")) {
		all[k] = v
	}
	for k, v := range blocksOf(t, k2, []byte("new key")) {
		all[k] = v
	}
	if s, _ := f.Pull(context.Background(), all); s.Applied != 2 {
		t.Fatalf("pull %+v", s)
	}
	n, err := st.Purge(k2.ID, 2)
	if err != nil || n != 1 {
		t.Fatalf("purge removed %d: %v", n, err)
	}
	if c, _ := st.Counts(); c.Entries != 1 || c.Blocks != 1 {
		t.Fatalf("after purge %+v", c)
	}
	retired, _ := st.Retired()
	if len(retired) != 1 || !bytes.Equal(retired[0], k1.ID) {
		t.Fatal("retired keys")
	}
	// The retired key, or any older generation, is refused from now on.
	_, again := sealedFile(t, k1, "y", []byte("late"), 1)
	_, older := sealedFile(t, testKey(t, "f", 1, 3), "z", []byte("late"), 1)
	rej, _ := st.PutRemote(dev, []byte("A"), []*pb.SealedFile{again, older})
	if len(rej) != 2 {
		t.Fatalf("refused %d", len(rej))
	}
}

func FuzzDecodeSheet(f *testing.F) {
	s := NewSheet(bytes.Repeat([]byte{3}, 32), []*pb.SheetFolder{{Id: "docs", Keys: []*pb.FolderKey{{Generation: 1, Key: bytes.Repeat([]byte{1}, 32)}}}},
		nil, time.Unix(1800000000, 0))
	text, _ := EncodeSheet(s)
	f.Add(text)
	f.Add(strings.ToLower(text))
	f.Add("HLEKKR-RECOVERY-V1:")
	f.Fuzz(func(t *testing.T, in string) {
		got, err := DecodeSheet(in)
		if err != nil {
			return
		}
		again, err := EncodeSheet(got)
		if err != nil {
			t.Fatalf("decoded sheet does not encode: %v", err)
		}
		if _, err := DecodeSheet(again); err != nil {
			t.Fatalf("re-encoded sheet does not decode: %v", err)
		}
		if _, err := Record(got); err != nil {
			t.Fatalf("decoded sheet gives no record: %v", err)
		}
	})
}

// gated serves its first block at once and the others once released.
type gated struct {
	src
	served  int
	release chan struct{}
}

func (g *gated) FetchSealed(devs []identity.DeviceID, folder string, id []byte, size uint32) ([]byte, error) {
	if g.served > 0 {
		<-g.release
	}
	g.served++
	return g.src.FetchSealed(devs, folder, id, size)
}

// TestPullProgressWhileRunning: an entry adopted counts as progress before
// the pull ends, so that a long first synchronization is not reported
// stalled.
func TestPullProgressWhileRunning(t *testing.T) {
	st := newStore(t)
	now := func() time.Time { return time.Unix(1800000000, 0) }
	f := NewFolder(st.Store, now, nil)
	k := testKey(t, "f", 1, 1)
	dev := identity.ComputeID([]byte("a"), nil)
	_, a := sealedFile(t, k, "a", []byte("first"), 1)
	_, b := sealedFile(t, k, "b", []byte("second"), 1)
	a.Sequence, b.Sequence = 1, 2
	if err := f.ApplyRemote(dev, []byte("A"), []*pb.SealedFile{a, b}); err != nil {
		t.Fatal(err)
	}
	g := &gated{src: blocksOf(t, k, []byte("first")), release: make(chan struct{})}
	maps.Copy(g.src, blocksOf(t, k, []byte("second")))
	if !f.LastApplied().IsZero() {
		t.Fatal("progress before any pull")
	}
	done := make(chan PullStats, 1)
	go func() {
		s, _ := f.Pull(context.Background(), g)
		done <- s
	}()
	deadline := time.Now().Add(5 * time.Second)
	for f.LastApplied().IsZero() {
		if time.Now().After(deadline) {
			close(g.release)
			t.Fatal("no progress while the pull runs")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case s := <-done:
		t.Fatalf("pull ended before the second block: %+v", s)
	default:
	}
	close(g.release)
	if s := <-done; s.Applied != 2 || !f.LastApplied().Equal(now()) {
		t.Fatalf("pull %+v, last applied %v", s, f.LastApplied())
	}
}
