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
	if !n.addWork(1) {
		return
	}
	go func() {
		defer n.wg.Done()
		n.acceptOffer(from, folder)
	}()
}

// acceptOffer shares the vault of a folder with the trusted device that
// offers it, and creates it when there is none.
func (n *Node) acceptOffer(from identity.DeviceID, folder string) {
	n.offerMu.Lock()
	defer n.offerMu.Unlock()
	var err error
	if r, rerr := n.runner(folder); rerr == nil {
		if r.vf == nil {
			return // an ordinary folder of the same ID is never mixed in
		}
		// A restored device gets the vaults its sheet opens, no other.
		if keys, restored := n.restoredKeys(from); restored && !n.sheetOpens(keys, folder) {
			return
		}
		err = n.ShareFolder(folder, from)
	} else if n.isRestored(from) {
		return // and it creates none
	} else {
		err = n.AddFolder(config.Folder{ID: folder, Type: engine.Vault.String(), Devices: []string{from.String()}})
	}
	if err != nil {
		n.log.Warn("accept vault", "folder", folder, "device", from.Short(), "err", err)
	}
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
	case "vault-purged":
		// What a recovery sheet opens may have changed.
		if !n.addWork(1) {
			break
		}
		go func() {
			defer n.wg.Done()
			n.checkRestored()
		}()
	}
	n.bus.Publish(e)
}

// ---------------------------------------------------------------- recovery records

func (n *Node) recoveryRecords() []*pb.RecoveryRecord {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.records)
}

// receiveRecords merges the recovery records of a trusted device. A device
// known through a sheet alone registers none: a record of its own would
// open the vaults its sheet does not (docs/CRYPTO.md §6.7).
func (n *Node) receiveRecords(from identity.DeviceID, records []*pb.RecoveryRecord) {
	if d, ok := n.model.Device(from); !ok || d.Trust != model.Trusted || n.isRestored(from) {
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
	b, err := identity.LoadWithRepair(n.opts.Secrets, restoreSecret)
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
	n.secretsMu.Lock()
	defer n.secretsMu.Unlock()
	if n.stopping.Load() {
		return errNodeStopped
	}
	if n.restore == nil {
		return n.opts.Secrets.Save(restoreSecret, nil)
	}
	b, err := json.Marshal(n.restore)
	if err != nil {
		return err
	}
	if n.stopping.Load() {
		return errNodeStopped
	}
	return n.opts.Secrets.Save(restoreSecret, b)
}

// RestoreResult describes a restoration started from a sheet.
type RestoreResult struct {
	Folders map[string]string `json:"folders"` // folder ID -> path
	Nodes   []string          `json:"nodes"`
}

// restoreFolderName chooses a safe directory name for a restored folder.
// An absent or unsafe label gets a neutral name: using the folder ID here
// would make the existence of a same-named directory an oracle.
func restoreFolderName(label string, index int) string {
	if label == "" || label == "." || label == ".." || strings.ContainsAny(label, `/\`) {
		return fmt.Sprintf("folder-%d", index+1)
	}
	return label
}

// Restore starts restoring the folders of a recovery sheet into dir, one
// empty directory per folder, from the untrusted nodes it lists (SPEC.md
// §14). The files arrive as the nodes send them.
func (n *Node) Restore(text, dir string) (RestoreResult, error) {
	if n.stopping.Load() {
		return RestoreResult{}, errNodeStopped
	}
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
	usedNames := map[string]bool{}
	for i, f := range sheet.Folders {
		if _, exists := cfg.Folder(f.Id); exists {
			return RestoreResult{}, fmt.Errorf("folder %s already exists on this device", f.Id)
		}
		name := restoreFolderName(f.Label, i)
		if usedNames[name] {
			return RestoreResult{}, fmt.Errorf("duplicate restore directory %q", name)
		}
		usedNames[name] = true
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

// errSheetOutdated: a valid recovery proof, for a sheet that opens no vault
// of this node any more.
var errSheetOutdated = errors.New("recovery sheet out of date")

// acceptRecovery is called by an untrusted node for an unknown client that
// presents a recovery proof: if a sheet's record matches, the client is
// registered as trusted, here only, and given the vaults the sheet opens.
func (n *Node) acceptRecovery(p transport.Peer) error {
	if len(p.RecoveryProof) == 0 || !n.hasVaults() {
		return errors.New("unknown device")
	}
	rec, err := vault.VerifyProof(n.recoveryRecords(), p.RecoveryProof, p.EKM)
	if err != nil {
		return err
	}
	// A sheet opens the vaults that hold something sealed with one of its
	// keys. After a key rotation and its purge an older sheet opens none:
	// its holder must not become a device this node trusts.
	keys := make([]restoredKey, len(rec.Keys))
	for i, k := range rec.Keys {
		keys[i] = restoredKey{Folder: k.Folder, KeyID: k.KeyId}
	}
	var open []string
	for _, f := range n.Config().Folders {
		if f.Type == engine.Vault.String() && n.sheetOpens(keys, f.ID) {
			open = append(open, f.ID)
		}
	}
	if len(open) == 0 {
		return errSheetOutdated
	}
	// Marked before it is added: it is never, even for a moment, an
	// ordinary trusted device of this node.
	n.mu.Lock()
	n.restored[p.ID] = keys
	n.mu.Unlock()
	if err := n.AddPeer(config.Peer{ID: p.ID.String(), Name: p.Name, Trust: model.Trusted.String()}); err != nil {
		n.mu.Lock()
		delete(n.restored, p.ID)
		n.mu.Unlock()
		return err
	}
	n.saveState()
	var shared []string
	for _, id := range open {
		if err := n.ShareFolder(id, p.ID); err != nil {
			n.log.Warn("share vault with restored device", "folder", id, "err", err)
			continue
		}
		shared = append(shared, id)
	}
	n.publish(model.Event{Type: "device-restored", Device: p.ID.String(), Count: len(shared),
		Message: p.Name + " proved a recovery sheet: " + strings.Join(shared, ", ")})
	return nil
}

// restoredKey is a folder key a recovery sheet covers.
type restoredKey struct {
	Folder string `json:"folder"`
	KeyID  []byte `json:"keyId"`
}

// sheetOpens reports whether the vault of a folder holds an entry sealed
// with one of the keys a sheet covers.
func (n *Node) sheetOpens(keys []restoredKey, folder string) bool {
	opens, _ := n.sheetOpensErr(keys, folder)
	return opens
}

// sheetOpensErr is sheetOpens with the error that kept it from telling: a
// vault that did not open, or that could not be read.
func (n *Node) sheetOpensErr(keys []restoredKey, folder string) (bool, error) {
	r, err := n.runner(folder)
	if err != nil {
		return false, err
	}
	if r.store == nil {
		return false, fmt.Errorf("folder %s is not a vault", folder)
	}
	for _, k := range keys {
		if k.Folder != folder {
			continue
		}
		ok, err := r.store.HoldsKey(k.KeyID)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// isRestored: this node knows the device through a recovery sheet alone
// (docs/CRYPTO.md §6.7).
func (n *Node) isRestored(id identity.DeviceID) bool {
	_, ok := n.restoredKeys(id)
	return ok
}

func (n *Node) restoredKeys(id identity.DeviceID) ([]restoredKey, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	keys, ok := n.restored[id]
	return keys, ok
}

// promoteRestored makes a restored device an ordinary trusted device of
// this node: the group announced it, or it was paired here.
func (n *Node) promoteRestored(id identity.DeviceID, why string) {
	n.mu.Lock()
	_, ok := n.restored[id]
	delete(n.restored, id)
	n.mu.Unlock()
	if !ok {
		return
	}
	n.saveState()
	n.publish(model.Event{Type: "device-restored", Device: id.String(), Name: n.deviceName(id),
		Message: n.deviceName(id) + " is no longer limited to its recovery sheet: " + why})
}

// checkRestored takes from each restored device the vaults its sheet no
// longer opens (after a purge), and removes one left with none.
func (n *Node) checkRestored() {
	n.mu.Lock()
	ids := make([]identity.DeviceID, 0, len(n.restored))
	for id := range n.restored {
		ids = append(ids, id)
	}
	n.mu.Unlock()
	for _, id := range ids {
		d, known := n.model.Device(id)
		keys, _ := n.restoredKeys(id)
		left := 0
		for _, f := range n.Config().Folders {
			if f.Type != engine.Vault.String() || !slices.Contains(f.Devices, id.String()) {
				continue
			}
			// A vault that cannot be read now is left as it is: nothing is
			// taken away on an error.
			if opens, err := n.sheetOpensErr(keys, f.ID); opens || err != nil {
				left++
				continue
			}
			if err := n.UnshareFolder(f.ID, id); err != nil {
				n.log.Warn("take vault from restored device", "folder", f.ID, "err", err)
				left++
				continue
			}
			n.publish(model.Event{Type: "recovery-refused", Device: id.String(), Folder: f.ID, Name: d.Name,
				Message: fmt.Sprintf("the recovery sheet of %s no longer opens %s", n.deviceName(id), f.ID)})
		}
		if left > 0 && known {
			continue
		}
		n.mu.Lock()
		delete(n.restored, id)
		n.mu.Unlock()
		n.saveState()
		if known {
			n.forgetPeer(id, d)
			n.publish(model.Event{Type: "recovery-refused", Device: id.String(), Name: d.Name,
				Message: d.Name + " removed: its recovery sheet opens no vault of this node any more"})
		}
	}
}
