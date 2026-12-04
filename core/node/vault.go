package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
	"hlekkr/core/vault"
)

// Untrusted nodes (SPEC.md §14, docs/CRYPTO.md §6): on such a node, folders
// are vaults of sealed entries and encrypted blocks; on a trusted device,
// recovery sheets and restoration from a node.

var errVault = errors.New("not available for a vault: its content is encrypted")

// ---------------------------------------------------------------- vaults

func (n *Node) vaultDir(id string) string { return filepath.Join(n.paths.StateDir, "vault", id) }

// openVault opens a vault: its entries in the index directory, its blocks
// under the vault directory.
func (n *Node) openVault(fc config.Folder) (*runner, error) {
	dir := n.vaultDir(fc.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(n.dbPath(fc.ID)), 0o700); err != nil {
		return nil, err
	}
	fs, err := fsys.NewBasicFS(dir)
	if err != nil {
		return nil, err
	}
	st, err := vault.OpenStore(fc.ID, n.dbPath(fc.ID), fs, index.Options{})
	if err != nil {
		return nil, fmt.Errorf("vault %s: %w", fc.ID, err)
	}
	var devs []identity.DeviceID
	for _, d := range fc.Devices {
		if id, err := identity.ParseDeviceID(d); err == nil {
			devs = append(devs, id)
		}
	}
	ctx, cancel := context.WithCancel(n.ctx)
	r := &runner{
		n: n, cfg: fc, store: st, path: dir,
		scanCh: make(chan struct{}, 1), pullCh: make(chan struct{}, 1),
		ctx: ctx, cancel: cancel, done: make(chan struct{}),
		lastProgress: n.now(),
	}
	folder := fc.ID
	r.vf = vault.NewFolder(st, n.now, func(e vault.Event) { n.vaultEvent(folder, e) })
	r.vf.SetSourceFilter(n.model.VaultSourceFilter(folder))
	n.model.AddVault(model.FolderSpec{Engine: engine.Config{ID: fc.ID, Label: fc.Label, Type: engine.Vault}, Devices: devs}, r.vf)
	return r, nil
}

func (n *Node) vaultEvent(folder string, e vault.Event) {
	if e.Type == "vault-updated" {
		n.model.LocalIndexChanged(folder)
	}
	ev := model.Event{Type: e.Type, Folder: folder, Message: e.Message, Count: e.Count}
	if !e.Device.IsZero() {
		ev.Device = e.Device.String()
	}
	n.publish(ev)
}

// runVault pulls what trusted devices announce and collects unreferenced
// blocks once the trash retention has passed.
func (r *runner) runVault() {
	gc := time.NewTicker(cleanupEvery)
	defer gc.Stop()
	retry := time.NewTimer(time.Hour)
	retry.Stop()
	backoff := retryMin
	pull := func() {
		st, err := r.vf.Pull(r.ctx, r.n.model)
		r.recordPull(engine.PullStats{Applied: st.Applied, Deferred: st.Deferred, Failed: st.Failed, Held: st.Held})
		if err != nil || st.Deferred+st.Failed > 0 {
			if err != nil && r.ctx.Err() == nil {
				r.n.log.Warn("vault pull failed", "folder", r.cfg.ID, "err", err)
			}
			retry.Reset(backoff)
			backoff = min(2*backoff, retryMax)
			return
		}
		backoff = retryMin
	}
	collect := func() {
		days := r.n.Config().Options.TrashRetentionDays
		if k, err := r.store.GC(r.n.now(), time.Duration(days)*24*time.Hour); err != nil {
			r.n.log.Warn("vault cleanup", "folder", r.cfg.ID, "err", err)
		} else if k > 0 {
			r.n.log.Info("vault cleanup", "folder", r.cfg.ID, "blocks", k)
		}
	}
	collect()
	pull()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.pullCh:
			pull()
		case <-r.scanCh:
			pull()
		case <-retry.C:
			pull()
		case <-gc.C:
			collect()
		}
	}
}

// folderOffered: a trusted device shares a folder with this device. An
// untrusted node keeps it as a vault without asking anyone: it can only
// store what it cannot read (SPEC.md §14).
func (n *Node) folderOffered(from identity.DeviceID, folder string) {
	d, ok := n.model.Device(from)
	if !ok || d.Trust != model.Trusted || !n.selfUntrusted() || !config.ValidFolderID(folder) {
		return
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		n.offerMu.Lock()
		defer n.offerMu.Unlock()
		var err error
		if r, rerr := n.runner(folder); rerr == nil {
			if r.vf == nil {
				return // an ordinary folder of the same ID is never mixed in
			}
			err = n.ShareFolder(folder, from)
		} else {
			err = n.AddFolder(config.Folder{ID: folder, Type: engine.Vault.String(), Devices: []string{from.String()}})
		}
		if err != nil {
			n.log.Warn("accept vault", "folder", folder, "device", from.Short(), "err", err)
		}
	}()
}

func (n *Node) hasVaults() bool {
	for _, f := range n.Config().Folders {
		if f.Type == engine.Vault.String() {
			return true
		}
	}
	return false
}

// modelEvent publishes a model event; tampering by a node is also kept as a
// notice until dismissed.
func (n *Node) modelEvent(e model.Event) {
	switch e.Type {
	case "vault-tampered":
		n.addNotice(Problem{Level: StateError, Kind: "vault-tampered", Folder: e.Folder, Device: e.Device,
			Name: e.Name, Message: e.Message, Action: "dismiss", Since: n.now()})
	case "vault-block-corrupt":
		n.addNotice(Problem{Level: StateError, Kind: "vault-block-corrupt", Folder: e.Folder,
			Message: e.Message, Action: "dismiss", Since: n.now()})
	}
	n.bus.Publish(e)
}

// ---------------------------------------------------------------- recovery records

func (n *Node) recoveryRecords() []*pb.RecoveryRecord {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.records)
}

// receiveRecords merges the recovery records of a trusted device.
func (n *Node) receiveRecords(from identity.DeviceID, records []*pb.RecoveryRecord) {
	if d, ok := n.model.Device(from); !ok || d.Trust != model.Trusted {
		return
	}
	if n.mergeRecords(records...) {
		n.model.ResendClusterConfig()
	}
}

func (n *Node) mergeRecords(records ...*pb.RecoveryRecord) bool {
	n.mu.Lock()
	set, changed := vault.MergeRecords(n.records, records...)
	n.records = set
	n.mu.Unlock()
	if changed {
		n.saveState()
	}
	return changed
}

// RecoverySheet is a sheet to print (docs/CRYPTO.md §6.7): its text, and
// the same text as a QR code when it fits in one.
type RecoverySheet struct {
	Text    string      `json:"text"`
	QR      *pairing.QR `json:"qr,omitempty"`
	Folders []string    `json:"folders"`
	Nodes   []string    `json:"nodes"`
	Created time.Time   `json:"created"`
}

// CreateRecoverySheet makes a sheet for the folders shared with untrusted
// nodes: their keys, the nodes and a new recovery secret, whose public keys
// are sent to every device. The secret is not kept here.
func (n *Node) CreateRecoverySheet() (RecoverySheet, error) {
	if n.selfUntrusted() || n.hasVaults() {
		return RecoverySheet{}, errors.New("an untrusted node cannot make a recovery sheet")
	}
	cfg := n.Config()
	untrusted := map[string]config.Peer{}
	for _, p := range cfg.Peers {
		if t, _ := model.ParseTrust(p.Trust); t == model.Untrusted {
			untrusted[p.ID] = p
		}
	}
	var folders []*pb.SheetFolder
	var nodes []*pb.SheetNode
	out := RecoverySheet{Created: n.now()}
	for _, f := range cfg.Folders {
		var kept []string
		for _, d := range f.Devices {
			if _, ok := untrusted[d]; ok {
				kept = append(kept, d)
			}
		}
		keys := n.folderKeysPB(f.ID)
		if len(kept) == 0 || len(keys) == 0 {
			continue
		}
		folders = append(folders, &pb.SheetFolder{Id: f.ID, Label: f.Label, Keys: keys})
		out.Folders = append(out.Folders, f.ID)
		for _, d := range kept {
			if slices.Contains(out.Nodes, d) {
				continue
			}
			id, err := identity.ParseDeviceID(d)
			if err != nil {
				continue
			}
			addrs := slices.Clone(untrusted[d].Addresses)
			n.mu.Lock()
			for _, a := range n.learned[id] {
				if !slices.Contains(addrs, a) {
					addrs = append(addrs, a)
				}
			}
			n.mu.Unlock()
			nodes = append(nodes, &pb.SheetNode{DeviceId: id[:], Addresses: addrs})
			out.Nodes = append(out.Nodes, d)
		}
	}
	if len(folders) == 0 {
		return RecoverySheet{}, errors.New("no folder is kept by an untrusted node")
	}
	secret, err := vault.NewSecret()
	if err != nil {
		return RecoverySheet{}, err
	}
	sheet := vault.NewSheet(secret, folders, nodes, out.Created)
	rec, err := vault.Record(sheet)
	if err != nil {
		return RecoverySheet{}, err
	}
	if out.Text, err = vault.EncodeSheet(sheet); err != nil {
		return RecoverySheet{}, err
	}
	if q, err := pairing.EncodeQR(out.Text); err == nil {
		out.QR = &q
	}
	n.mergeRecords(rec)
	n.model.ResendClusterConfig()
	n.publish(model.Event{Type: "recovery-sheet-created", Count: len(folders),
		Message: "recovery sheet for " + strings.Join(out.Folders, ", ")})
	return out, nil
}

// sheetMissing lists the folders shared with an untrusted node whose current
// key no recovery sheet covers.
func (n *Node) sheetMissing(cfg *config.Config) []string {
	untrusted := map[string]bool{}
	for _, p := range cfg.Peers {
		if t, _ := model.ParseTrust(p.Trust); t == model.Untrusted {
			untrusted[p.ID] = true
		}
	}
	records := n.recoveryRecords()
	var out []string
	for _, f := range cfg.Folders {
		if f.Type == engine.Vault.String() || !slices.ContainsFunc(f.Devices, func(d string) bool { return untrusted[d] }) {
			continue
		}
		cur := n.keyring(f.ID).Current()
		if cur != nil && !vault.Covers(records, f.ID, cur.ID) {
			out = append(out, f.ID)
		}
	}
	return out
}

// ---------------------------------------------------------------- restoring

const restoreSecret = "recovery-pending"

// pendingRestore is a restoration in progress: the recovery secret proves
// to the nodes that this new device holds the sheet.
type pendingRestore struct {
	Secret []byte   `json:"secret"`
	Nodes  []string `json:"nodes"`
	// Done lists the nodes that accepted this device.
	Done    []string  `json:"done,omitempty"`
	Started time.Time `json:"started"`
}

func (n *Node) loadRestore() error {
	b, err := n.opts.Secrets.Load(restoreSecret)
	if errors.Is(err, identity.ErrNotFound) || (err == nil && len(b) == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	var r pendingRestore
	if err := json.Unmarshal(b, &r); err != nil {
		return fmt.Errorf("restoration: %w", err)
	}
	n.restore = &r
	return nil
}

// saveRestore is called with n.mu held.
func (n *Node) saveRestore() error {
	if n.restore == nil {
		return n.opts.Secrets.Save(restoreSecret, nil)
	}
	b, err := json.Marshal(n.restore)
	if err != nil {
		return err
	}
	return n.opts.Secrets.Save(restoreSecret, b)
}

// RestoreResult describes a restoration started from a sheet.
type RestoreResult struct {
	Folders map[string]string `json:"folders"` // folder ID -> path
	Nodes   []string          `json:"nodes"`
}

// Restore starts restoring the folders of a recovery sheet into dir, one
// empty directory per folder, from the untrusted nodes it lists (SPEC.md
// §14). The files arrive as the nodes send them.
func (n *Node) Restore(text, dir string) (RestoreResult, error) {
	sheet, err := vault.DecodeSheet(text)
	if err != nil {
		return RestoreResult{}, err
	}
	base, err := config.ExpandPath(dir)
	if err != nil {
		return RestoreResult{}, err
	}
	cfg := n.Config()
	res := RestoreResult{Folders: map[string]string{}}
	for _, f := range sheet.Folders {
		if _, exists := cfg.Folder(f.Id); exists {
			return RestoreResult{}, fmt.Errorf("folder %s already exists on this device", f.Id)
		}
		name := f.Label
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			name = f.Id
		}
		target := filepath.Join(base, name)
		if err := emptyOrAbsent(target); err != nil {
			return RestoreResult{}, err
		}
		res.Folders[f.Id] = target
	}
	var nodes []identity.DeviceID
	for _, sn := range sheet.Nodes {
		id, _ := identity.DeviceIDFromBytes(sn.DeviceId)
		nodes = append(nodes, id)
		res.Nodes = append(res.Nodes, id.String())
	}
	// The proof must be ready before the first dial.
	n.mu.Lock()
	n.restore = &pendingRestore{Secret: sheet.Secret, Nodes: res.Nodes, Started: n.now()}
	err = n.saveRestore()
	n.mu.Unlock()
	if err != nil {
		return RestoreResult{}, err
	}
	for i, sn := range sheet.Nodes {
		if n.model.IsKnown(nodes[i]) {
			continue
		}
		p := config.Peer{ID: nodes[i].String(), Name: "node " + nodes[i].Short(), Addresses: sn.Addresses, Trust: model.Untrusted.String()}
		if err := n.AddPeer(p); err != nil {
			return RestoreResult{}, err
		}
	}
	for _, f := range sheet.Folders {
		if err := n.importFolderKeys(f.Id, f.Keys); err != nil {
			return RestoreResult{}, err
		}
		fc := config.Folder{ID: f.Id, Label: f.Label, Path: res.Folders[f.Id], Type: engine.SendReceive.String(), Devices: res.Nodes}
		if err := n.AddFolder(fc); err != nil {
			return RestoreResult{}, err
		}
	}
	n.publish(model.Event{Type: "restore-started", Count: len(sheet.Folders),
		Message: fmt.Sprintf("restoring %d folders into %s", len(sheet.Folders), base)})
	return res, nil
}

// emptyOrAbsent refuses a directory that holds anything: a restoration never
// writes over existing files.
func emptyOrAbsent(path string) error {
	entries, err := os.ReadDir(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case len(entries) > 0:
		return fmt.Errorf("%s is not empty: a restoration only writes into an empty directory", path)
	}
	return nil
}

// dialOptions adds the recovery proof when dialing a node of a restoration
// in progress.
func (n *Node) dialOptions(to identity.DeviceID) transport.Options {
	opts := n.transportOptions()
	n.mu.Lock()
	r := n.restore
	n.mu.Unlock()
	if r != nil && slices.Contains(r.Nodes, to.String()) && !slices.Contains(r.Done, to.String()) {
		secret := r.Secret
		opts.RecoveryProof = func(ekm []byte) []byte {
			proof, err := vault.Proof(secret, ekm)
			if err != nil {
				n.log.Error("recovery proof", "err", err)
				return nil
			}
			return proof
		}
	}
	return opts
}

// restoreAccepted records that a node of the restoration accepted this
// device; once all have, the secret is forgotten.
func (n *Node) restoreAccepted(id identity.DeviceID) {
	n.mu.Lock()
	r := n.restore
	if r == nil || !slices.Contains(r.Nodes, id.String()) || slices.Contains(r.Done, id.String()) {
		n.mu.Unlock()
		return
	}
	r.Done = append(r.Done, id.String())
	finished := len(r.Done) == len(r.Nodes)
	if finished {
		n.restore = nil
	}
	err := n.saveRestore()
	n.mu.Unlock()
	if err != nil {
		n.log.Error("save restoration", "err", err)
	}
	n.publish(model.Event{Type: "restore-node-accepted", Device: id.String()})
}

// acceptRecovery is called by an untrusted node for an unknown client that
// presents a recovery proof: if a sheet's record matches, the client is
// registered as trusted, here only, and given the vaults the sheet covers.
func (n *Node) acceptRecovery(p transport.Peer) error {
	if len(p.RecoveryProof) == 0 || !n.hasVaults() {
		return errors.New("unknown device")
	}
	rec, err := vault.VerifyProof(n.recoveryRecords(), p.RecoveryProof, p.EKM)
	if err != nil {
		return err
	}
	if err := n.AddPeer(config.Peer{ID: p.ID.String(), Name: p.Name, Trust: model.Trusted.String()}); err != nil {
		return err
	}
	var shared []string
	for _, f := range n.Config().Folders {
		covered := slices.ContainsFunc(rec.Keys, func(k *pb.CoveredKey) bool { return k.Folder == f.ID })
		if f.Type != engine.Vault.String() || !covered {
			continue
		}
		if err := n.ShareFolder(f.ID, p.ID); err != nil {
			n.log.Warn("share vault with restored device", "folder", f.ID, "err", err)
			continue
		}
		shared = append(shared, f.ID)
	}
	n.publish(model.Event{Type: "device-restored", Device: p.ID.String(), Count: len(shared),
		Message: p.Name + " proved a recovery sheet: " + strings.Join(shared, ", ")})
	return nil
}
