package e2e

// Phase 4 acceptance (SPEC.md §12): an untrusted node keeps encrypted
// copies only, carries changes between trusted devices that never meet,
// restores a new device from the recovery sheet alone, and every attempt to
// tamper with what it serves is detected, visible, and changes nothing.

import (
	"bytes"
	"database/sql"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

var (
	maliciousOnce sync.Once
	maliciousBin  string
)

// maliciousDaemon builds a daemon whose vault serves its stored blocks
// without checking them (build tag malicious_node).
func maliciousDaemon(t *testing.T) string {
	t.Helper()
	maliciousOnce.Do(func() {
		dir := filepath.Join(binDir, "malicious")
		cmd := exec.Command("go", "build", "-tags", "malicious_node", "-o", dir+"/", "hlekkr/cmd/hlekkrd")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("malicious build: %v\n%s", err, out)
		}
		maliciousBin = filepath.Join(dir, "hlekkrd")
	})
	return maliciousBin
}

type vaultFolderJSON struct {
	Devices []string
	Vault   *struct{ Entries, Deleted, Blocks, Needed int }
	Nodes   []struct {
		Device     string
		Tampered   int
		LastTamper string
	}
}

func (d *daemon) vaultFolder() vaultFolderJSON {
	d.t.Helper()
	var f vaultFolderJSON
	d.ctlJSON(&f, "folder", "f")
	return f
}

// secrets are the names and contents that must never appear on the node.
var secrets = map[string][]byte{
	"rapport-confidentiel.txt":  []byte("contenu strictement confidentiel, version 1"),
	"notes-intimes.md":          []byte("notes intimes que le nœud ne doit jamais lire"),
	"photos-privees/vide.txt":   {},
	"photos-privees/journal.md": []byte("journal privé du mois de décembre, à garder"),
}

// readableOn lists the secrets found in clear under dir: in a path, or in
// the bytes of any file.
func readableOn(t *testing.T, dir string, extra map[string][]byte) []string {
	t.Helper()
	needles := map[string][]byte{"photos-privees": []byte("photos-privees")}
	for _, m := range []map[string][]byte{secrets, extra} {
		for name, data := range m {
			needles[name] = []byte(filepath.Base(name))
			if len(data) >= 16 {
				needles[name+" (content)"] = data[:16]
			}
		}
	}
	var found []string
	filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		for what, n := range needles {
			if bytes.Contains([]byte(p), n) {
				found = append(found, what+" in path "+p)
			}
		}
		if e.IsDir() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		for what, n := range needles {
			if bytes.Contains(b, n) {
				found = append(found, what+" in "+p)
			}
		}
		return nil
	})
	return found
}

type entryRow struct {
	fileID, envelope, sealed []byte
	seq                      int64
}

// vaultRows reads the node's kept entries, by file ID (read-only, the node
// may be running).
func vaultRows(t *testing.T, d *daemon) map[string]entryRow {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(d.dir, "state", "index", "f.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT file_id, sequence, envelope, sealed FROM entries")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]entryRow{}
	for rows.Next() {
		var r entryRow
		if err := rows.Scan(&r.fileID, &r.seq, &r.envelope, &r.sealed); err != nil {
			t.Fatal(err)
		}
		out[string(r.fileID)] = r
	}
	return out
}

// forge restarts a node with one more statement in its registry, signed with
// its keys: its operator can do so, although the node refuses to sign it.
func forge(t *testing.T, node *daemon, sign func(*identity.Identity) (*pairing.Statement, error)) {
	t.Helper()
	node.stop()
	state := filepath.Join(node.dir, "state")
	id, _, err := identity.LoadOrCreate(identity.FileStore{Dir: state})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(state, "group.json"))
	if err != nil {
		t.Fatal(err)
	}
	group := pairing.NewGroup(pairing.KeysOf(id))
	if err := group.Unmarshal(b); err != nil {
		t.Fatal(err)
	}
	st, err := sign(id)
	if err != nil {
		t.Fatal(err)
	}
	group.Record(st)
	if b, err = group.Marshal(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "group.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	node.start()
}

func TestUntrustedNodeAcceptance(t *testing.T) {
	base := baseDir(t)
	alpha, node := newDaemon(t, base, "alpha"), newDaemon(t, base, "node")
	beta := newDaemonWith(t, base, "beta", phoneConfig("beta"), "")

	for name, data := range secrets {
		p := filepath.Join(alpha.folder, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, data, 0o640)
	}
	writeRandom(t, filepath.Join(alpha.folder, "photos-privees", "image.raw"), 5<<20+777, 42)
	os.Symlink("rapport-confidentiel.txt", filepath.Join(alpha.folder, "lien"))
	os.Chmod(filepath.Join(alpha.folder, "notes-intimes.md"), 0o600)
	alpha.mustCtl("folder", "add", "f", alpha.folder, "--label", "Documents")

	// The node joins as untrusted and is given f: it keeps it as a vault.
	var join offerJSON
	node.ctlJSON(&join, "join")
	alpha.mustCtl("adopt", join.Payload, "--trust", "untrusted", "--folder", "f")
	// 5 files, 1 directory, 1 symlink.
	waitFor(t, "vault complete on the node", 60*time.Second, func() bool {
		f := node.vaultFolder()
		return f.Vault != nil && f.Vault.Entries == 7 && f.Vault.Needed == 0
	})
	if out := node.mustCtl("folder", "f"); !strings.Contains(out, "Coffre chiffré") || !strings.Contains(out, "aucune clé ici") {
		t.Fatalf("node's folder:\n%s", out)
	}
	early := vaultRows(t, node)

	// beta pairs with alpha, takes f and shares it with the node too.
	var offer offerJSON
	alpha.ctlJSON(&offer, "pair", "--folder", "f")
	beta.mustCtl("pair", offer.Payload)
	waitFor(t, "beta offered f", 30*time.Second, func() bool {
		for _, o := range beta.status().Offered {
			if o.ID == "f" {
				return true
			}
		}
		return false
	})
	beta.mustCtl("folder", "add", "f", beta.folder)
	waitSame(t, alpha, beta, 60*time.Second)
	waitFor(t, "beta learning the node", 30*time.Second, func() bool { _, ok := beta.device(node.id); return ok })
	beta.mustCtl("folder", "share", "f", node.id)
	waitFor(t, "the node sharing its vault with beta", 30*time.Second, func() bool {
		f := node.vaultFolder()
		return strings.Contains(strings.Join(f.Devices, ","), beta.id)
	})

	// From now on alpha does not listen: alpha and beta (which never
	// listens) cannot meet; both reach the node.
	alpha.stop()
	editConfig(t, alpha, func(c map[string]any) { c["device"].(map[string]any)["listen"] = []string{} })
	alpha.start()
	waitConnected(t, alpha, node)
	waitConnected(t, beta, node)
	apart := func() {
		t.Helper()
		if d, _ := alpha.device(beta.id); d.Connected {
			t.Fatal("alpha and beta are connected")
		}
	}
	apart()

	os.WriteFile(filepath.Join(alpha.folder, "depuis-alpha.txt"), []byte("écrit sur alpha, relayé par le nœud"), 0o644)
	alpha.mustCtl("rescan", "f")
	waitFor(t, "alpha's file on beta", 60*time.Second, func() bool {
		return readFile(filepath.Join(beta.folder, "depuis-alpha.txt")) == "écrit sur alpha, relayé par le nœud"
	})
	os.WriteFile(filepath.Join(beta.folder, "depuis-beta.txt"), []byte("écrit sur beta, relayé par le nœud"), 0o644)
	os.WriteFile(filepath.Join(beta.folder, "rapport-confidentiel.txt"), []byte("contenu strictement confidentiel, version 2"), 0o640)
	beta.mustCtl("rescan", "f")
	os.Remove(filepath.Join(alpha.folder, "photos-privees", "vide.txt"))
	alpha.mustCtl("rescan", "f")
	waitSame(t, alpha, beta, 90*time.Second)
	apart()
	extra := map[string][]byte{
		"depuis-alpha.txt": []byte("écrit sur alpha, relayé par le nœud"),
		"depuis-beta.txt":  []byte("écrit sur beta, relayé par le nœud"),
		"version 2":        []byte("contenu strictement confidentiel, version 2"),
	}
	if found := readableOn(t, node.dir, extra); len(found) > 0 {
		t.Fatalf("readable on the node:\n%s", strings.Join(found, "\n"))
	}

	// A recovery sheet; the node alone restores a new device.
	waitProblem(t, alpha, "no-recovery-sheet", "f", "fiche de secours à imprimer")
	sheetFile := filepath.Join(base, "fiche.txt")
	os.WriteFile(sheetFile, []byte(alpha.mustCtl("recovery-sheet")), 0o600)
	waitNoProblem(t, alpha, "no-recovery-sheet", "f")
	alpha.stop()
	beta.stop()
	delta := newDaemon(t, base, "delta")
	target := filepath.Join(delta.dir, "restaurés")
	if out := delta.mustCtl("restore", sheetFile, target); !strings.Contains(out, "Restauration commencée") {
		t.Fatalf("restore: %s", out)
	}
	restored := &daemon{folder: filepath.Join(target, "Documents")}
	var last []string
	deadline := time.Now().Add(120 * time.Second)
	for {
		if last = diff(tree(alpha.folder), tree(restored.folder)); len(last) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("restoration incomplete:\n%s\n%s", strings.Join(last, "\n"), delta.mustCtl("status"))
		}
		time.Sleep(500 * time.Millisecond)
	}
	filepath.WalkDir(alpha.folder, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || strings.Contains(p, "/.hlekkr") {
			return nil
		}
		rel, _ := filepath.Rel(alpha.folder, p)
		ia, _ := os.Lstat(p)
		id, err := os.Lstat(filepath.Join(restored.folder, rel))
		if err != nil || (ia.Mode().IsRegular() && !ia.ModTime().Equal(id.ModTime())) {
			t.Errorf("%s: modification time not restored (%v)", rel, err)
		}
		return nil
	})
	waitNoProblem(t, delta, "restore-pending", "")
	delta.stop()

	// A malicious node: blocks served unchecked, one of them altered.
	alpha.start()
	waitConnected(t, alpha, node)
	before := tree(alpha.folder)
	sheet, err := vault.DecodeSheet(readFile(sheetFile))
	if err != nil {
		t.Fatal(err)
	}
	var key *vault.Key
	for _, k := range sheet.Folders[0].Keys {
		if key, err = vault.NewKey("f", k.Generation, k.Key); err != nil {
			t.Fatal(err)
		}
	}
	fileID := func(name string) string { return string(key.FileID(name)) }
	node.stop()
	node.bin = maliciousDaemon(t)
	rows := vaultRows(t, node)
	env := &pb.Envelope{}
	proto.Unmarshal(rows[fileID("photos-privees/image.raw")].envelope, env)
	h := hex.EncodeToString(env.Blocks[2].Id)
	blockFile := filepath.Join(node.dir, "state", "vault", "f", "blocks", h[:2], h)
	b, err := os.ReadFile(blockFile)
	if err != nil {
		t.Fatal(err)
	}
	b[100] ^= 0x40
	os.WriteFile(blockFile, b, 0o600)
	node.start()
	epsilon := newDaemon(t, base, "epsilon")
	epsilon.mustCtl("restore", sheetFile, filepath.Join(epsilon.dir, "restaurés"))
	waitProblem(t, epsilon, "vault-tampered", "f", "données altérées par un nœud non fiable")
	eps := filepath.Join(epsilon.dir, "restaurés", "Documents")
	waitFor(t, "the other files restored", 60*time.Second, func() bool {
		return readFile(filepath.Join(eps, "notes-intimes.md")) == string(secrets["notes-intimes.md"])
	})
	if _, err := os.Stat(filepath.Join(eps, "photos-privees", "image.raw")); err == nil {
		t.Fatal("a file was written with an altered block")
	}
	epsilon.stop()

	// Entries altered, swapped, replayed and a deletion forged: the node
	// sends them to alpha under new sequence numbers.
	node.stop()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(node.dir, "state", "index", "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	var max int64
	db.QueryRow("SELECT MAX(sequence) FROM entries").Scan(&max)
	set := func(name string, envelope, sealed []byte) {
		t.Helper()
		max++
		if _, err := db.Exec("UPDATE entries SET envelope = ?, sealed = ?, sequence = ? WHERE file_id = ?",
			envelope, sealed, max, []byte(fileID(name))); err != nil {
			t.Fatal(err)
		}
	}
	altered := bytes.Clone(rows[fileID("notes-intimes.md")].sealed)
	altered[len(altered)/2] ^= 1
	set("notes-intimes.md", rows[fileID("notes-intimes.md")].envelope, altered)
	x, y := rows[fileID("depuis-alpha.txt")], rows[fileID("photos-privees/journal.md")]
	set("depuis-alpha.txt", y.envelope, x.sealed)
	set("photos-privees/journal.md", x.envelope, y.sealed)
	del := &pb.Envelope{}
	proto.Unmarshal(rows[fileID("depuis-beta.txt")].envelope, del)
	del.Deleted, del.Blocks = true, nil
	forged, _ := proto.MarshalOptions{Deterministic: true}.Marshal(del)
	set("depuis-beta.txt", forged, rows[fileID("depuis-beta.txt")].sealed)
	old := early[fileID("rapport-confidentiel.txt")]
	set("rapport-confidentiel.txt", old.envelope, old.sealed)
	db.Close()
	node.start()
	waitFor(t, "alpha detecting five tamperings", 60*time.Second, func() bool {
		f := alpha.vaultFolder()
		return len(f.Nodes) == 1 && f.Nodes[0].Tampered >= 5
	})
	waitProblem(t, alpha, "vault-tampered", "f", "données altérées par un nœud non fiable")

	// The node refuses to remove a device of the group, and vouches for no one.
	if out, err := node.ctl("device", "remove", beta.id); err == nil || !strings.Contains(out, "untrusted node") {
		t.Fatalf("device remove on the node: %v\n%s", err, out)
	}
	if out, err := node.ctl("pair"); err == nil || !strings.Contains(out, "untrusted node") {
		t.Fatalf("pair code of the node: %v\n%s", err, out)
	}
	// False statements by the node, ignored and reported: it revokes beta,
	// then announces a device of its own to the group.
	betaID, err := identity.ParseDeviceID(beta.id)
	if err != nil {
		t.Fatal(err)
	}
	forge(t, node, func(id *identity.Identity) (*pairing.Statement, error) {
		return pairing.Revoke(id, betaID, time.Now(), nil)
	})
	waitProblem(t, alpha, "untrusted-statement", "", "nœud non fiable")
	if _, ok := alpha.device(beta.id); !ok {
		t.Fatal("alpha applied a revocation issued by the node")
	}
	zeta, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	forge(t, node, func(id *identity.Identity) (*pairing.Statement, error) {
		return pairing.Announce(id, pairing.AnnounceInfo{Keys: pairing.KeysOf(zeta), Name: "zeta",
			Trust: pb.TrustLevel_TRUSTED}, time.Now())
	})
	waitFor(t, "alpha ignoring the node's announcement", 30*time.Second, func() bool {
		p, _ := alpha.problem("untrusted-statement", "")
		return strings.Contains(p.Message, "announcement of "+zeta.ID.Short())
	})
	if _, ok := alpha.device(zeta.ID.String()); ok {
		t.Fatal("alpha accepted a device announced by the node")
	}

	// Nothing changed on alpha.
	time.Sleep(3 * time.Second)
	if d := diff(before, tree(alpha.folder)); len(d) > 0 {
		t.Fatalf("alpha's files changed:\n%s", strings.Join(d, "\n"))
	}
}

func readFile(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}
