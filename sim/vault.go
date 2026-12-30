package sim

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/model"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// VaultMode adds an untrusted node to a scenario (SPEC.md §14).
type VaultMode int

const (
	NoVault VaultMode = iota
	// HonestVault: an untrusted node that follows the protocol, linked to
	// every trusted device.
	HonestVault
	// RelayVault: the trusted devices only meet through the node.
	RelayVault
	// MaliciousVault: the node alters, swaps, replays and forges what it
	// sends; every attempt must be detected and change nothing.
	MaliciousVault
)

func (m VaultMode) String() string {
	return [...]string{"none", "honest", "relay", "malicious"}[m]
}

// ParseVaultMode reads a -vault flag value.
func ParseVaultMode(s string) (VaultMode, error) {
	for m := NoVault; m <= MaliciousVault; m++ {
		if m.String() == s {
			return m, nil
		}
	}
	return 0, fmt.Errorf("unknown vault mode %q", s)
}

func (c *Cluster) keyring(folder string) *vault.Keyring {
	return vault.NewKeyring(folder, []*vault.Key{c.key})
}

// openVault starts what the untrusted node keeps of the folder.
func (n *Node) openVault() error {
	err := n.insist(func() (err error) {
		n.store, err = vault.OpenStore("shared", n.dbPath, n.disk, index.Options{Synchronous: "OFF", Now: n.now})
		return err
	})
	if err != nil {
		return err
	}
	n.vf = vault.NewFolder(n.store, n.now, func(e vault.Event) {
		switch e.Type {
		case "vault-entry-refused":
			n.c.logf("%s: %s", n.name, e.Message)
		case "vault-updated":
			n.model.LocalIndexChanged("shared")
		}
	})
	n.model.AddVault(model.FolderSpec{Engine: engine.Config{ID: "shared"}, Devices: n.sharing()}, n.vf)
	return nil
}

// ---------------------------------------------------------------- malice

// malice is the state of a malicious node: what it delivered intact to each
// trusted device, and how many detectable attacks each one received.
type malice struct {
	// intact: per receiver and file ID, the entries delivered unaltered.
	intact   map[int]map[string][]*pb.SealedFile
	injected map[int]int
	// leaks: plaintext found in what the untrusted node received.
	leaks []string
}

func (m *malice) init() {
	m.intact = map[int]map[string][]*pb.SealedFile{}
	m.injected = map[int]int{}
}

func envelopeOf(sf *pb.SealedFile) *pb.Envelope {
	e := &pb.Envelope{}
	proto.Unmarshal(sf.Envelope, e)
	return e
}

// tamperMessage may alter a sealed index update sent by the malicious node
// to a trusted device. One that exchanges nothing for now, or that stopped
// sharing with the node or left the folder while it was on its way, does not
// read it.
func (c *Cluster) tamperMessage(to *Node, msg *pb.Message) *pb.Message {
	u := msg.GetSealedIndexUpdate()
	if u == nil || len(u.Files) == 0 || to.held || to.away || to.unshared[len(c.nodes)-1] {
		return msg
	}
	u = proto.Clone(u).(*pb.SealedIndexUpdate)
	out := &pb.Message{Body: &pb.Message_SealedIndexUpdate{SealedIndexUpdate: u}}
	altered := map[int]bool{}
	if c.rng.IntN(100) < 40 {
		i := c.rng.IntN(len(u.Files))
		sf := u.Files[i]
		switch r := c.rng.IntN(5); {
		case r == 0: // altered sealed entry
			sf.Sealed[c.rng.IntN(len(sf.Sealed))] ^= 1 << c.rng.IntN(8)
			altered[i] = true
			c.logf("v: MALICE alter entry for %s", to.name)
		case r == 1 && len(u.Files) > 1: // two entries swapped
			j := (i + 1 + c.rng.IntN(len(u.Files)-1)) % len(u.Files)
			if bytes.Equal(u.Files[i].Envelope, u.Files[j].Envelope) {
				break
			}
			u.Files[i].Envelope, u.Files[j].Envelope = u.Files[j].Envelope, u.Files[i].Envelope
			altered[i], altered[j] = true, true
			c.logf("v: MALICE swap two entries for %s", to.name)
		case r == 2: // forged deletion
			e := envelopeOf(sf)
			if e.Deleted {
				break
			}
			e.Deleted, e.Blocks = true, nil
			sf.Envelope, _ = proto.MarshalOptions{Deterministic: true}.Marshal(e)
			altered[i] = true
			c.logf("v: MALICE forge a deletion for %s", to.name)
		case r == 3: // older entry replayed
			fid := string(envelopeOf(sf).FileId)
			hist := c.intact[to.idx][fid]
			var older []*pb.SealedFile
			if len(hist) > 0 {
				latest := envelopeOf(hist[len(hist)-1]).Version
				for _, h := range hist {
					if index.Compare(envelopeOf(h).Version, latest) == index.Lesser {
						older = append(older, h)
					}
				}
			}
			if len(older) == 0 {
				break
			}
			old := proto.Clone(older[c.rng.IntN(len(older))]).(*pb.SealedFile)
			old.Sequence = sf.Sequence
			u.Files[i] = old
			altered[i] = true
			c.logf("v: MALICE replay an older entry for %s", to.name)
		default: // withheld: undetectable, harmless
			u.Files = slices.Delete(u.Files, i, i+1)
			c.logf("v: MALICE withhold an entry from %s", to.name)
		}
	}
	for i, sf := range u.Files {
		if altered[i] {
			c.injected[to.idx]++
			continue
		}
		if c.intact[to.idx] == nil {
			c.intact[to.idx] = map[string][]*pb.SealedFile{}
		}
		fid := string(envelopeOf(sf).FileId)
		c.intact[to.idx][fid] = append(c.intact[to.idx][fid], proto.Clone(sf).(*pb.SealedFile))
	}
	return out
}

// Attacks returns the tamperings the malicious node injected towards
// trusted devices, and those the trusted devices reported.
func (c *Cluster) Attacks() (injected, detected int) {
	for _, n := range c.trusted() {
		injected += c.injected[n.idx]
		detected += n.tampered
	}
	return injected, detected
}

// tamperBlock may alter an encrypted block served by the malicious node.
func (c *Cluster) tamperBlock(to *Node, resp *pb.BlockResponse) *pb.BlockResponse {
	if resp.Error != pb.BlockError_BLOCK_OK || len(resp.Data) == 0 || c.rng.IntN(100) >= 30 {
		return resp
	}
	r := proto.Clone(resp).(*pb.BlockResponse)
	r.Data[c.rng.IntN(len(r.Data))] ^= 1 << c.rng.IntN(8)
	c.injected[to.idx]++
	c.logf("v: MALICE alter a block for %s", to.name)
	return r
}

// ---------------------------------------------------------------- checks

// checkVault verifies the untrusted node: an honest one ends with every
// file of the trusted devices, sealed, and nothing in clear in its storage.
func (c *Cluster) checkVault(add func(string, ...any)) {
	v := c.nodes[len(c.nodes)-1]
	ref := c.nodes[0]
	if c.mode != MaliciousVault {
		needs, err := v.store.Needs(nil, 1)
		if err != nil || len(needs) > 0 {
			add("v still needs entries (%v)", err)
		}
		ring := c.keyring("shared")
		kept := map[string]*pb.FileInfo{}
		entries, _ := v.store.LocalSince(0, 1<<30)
		for _, sf := range entries {
			o, err := ring.Unseal(sf)
			if err != nil {
				add("v keeps an unreadable entry: %v", err)
				continue
			}
			kept[o.File.Name] = o.File
		}
		ref.db.LocalAll(func(fi *pb.FileInfo) error {
			if fi.Invalid {
				return nil
			}
			k := kept[fi.Name]
			if k == nil || index.Compare(k.Version, fi.Version) != index.Equal {
				add("v lacks the current entry of %s", fi.Name)
			}
			return nil
		})
	}
	// Nothing readable: neither a file name nor a content written by a
	// user appears in the node's database or blocks.
	var stored [][]byte
	for _, suffix := range []string{"", "-wal"} {
		if b, err := os.ReadFile(v.dbPath + suffix); err == nil {
			stored = append(stored, b)
		}
	}
	for name, e := range v.mfs.Snapshot("") {
		if !e.Dir && !e.Symlink {
			stored = append(stored, e.Data)
		}
		if !strings.HasPrefix(name, "blocks") && !strings.HasPrefix(name, "tmp") {
			add("v stores an unexpected file %s", name)
		}
	}
	for _, b := range stored {
		for _, sec := range c.secrets() {
			if bytes.Contains(b, sec) {
				add("v stores %q in clear", sec)
			}
		}
	}
	for i, l := range c.leaks {
		if i == 5 {
			add("... %d more plaintext leaks", len(c.leaks)-5)
			break
		}
		add("v received %s", l)
	}
}

// secrets are byte strings that only appear in plaintext: written
// contents (their unique first line), file names, symlink targets.
func (c *Cluster) secrets() [][]byte {
	var out [][]byte
	for content := range c.written {
		line, _, _ := strings.Cut(content, "\n")
		if len(line) >= 16 {
			out = append(out, []byte(line))
		}
	}
	for _, f := range c.files {
		if len(f) >= 5 {
			out = append(out, []byte(path.Base(f)))
		}
	}
	return append(out, []byte("target-"))
}

// leakCheck records any plaintext in a message or block sent to the
// untrusted node.
func (c *Cluster) leakCheck(m proto.Message) {
	b, err := proto.Marshal(m)
	if err != nil {
		return
	}
	for _, sec := range c.secrets() {
		if bytes.Contains(b, sec) {
			c.leaks = append(c.leaks, fmt.Sprintf("%q in a %T", sec, m))
		}
	}
}

// vaultDump describes what the untrusted node holds for name (debugging).
func (c *Cluster) vaultDump(name string) string {
	v := c.nodes[len(c.nodes)-1]
	fid := c.key.FileID(name)
	var b strings.Builder
	fmt.Fprintf(&b, "v (%s):", v.id.Short())
	ring := c.keyring("shared")
	entries, _ := v.store.LocalSince(0, 1<<30)
	for _, sf := range entries {
		if e := envelopeOf(sf); bytes.Equal(e.FileId, fid) {
			o, err := ring.Unseal(sf)
			if err != nil {
				fmt.Fprintf(&b, "\n   entry: unreadable %v", err)
				continue
			}
			fmt.Fprintf(&b, "\n   entry: del=%v by=%s ver=%v seq=%d", o.File.Deleted, identity.ShortString(o.File.ModifiedBy), o.File.Version, sf.Sequence)
		}
	}
	needs, _ := v.store.Needs(nil, 1<<20)
	for _, n := range needs {
		if !bytes.Equal(n.FileID, fid) {
			continue
		}
		for _, cand := range n.Candidates {
			fmt.Fprintf(&b, "\n   needed from %s: ver=%v", cand.Device.Short(), cand.Envelope.Version)
		}
	}
	return b.String()
}
