package node

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
	"google.golang.org/protobuf/proto"

	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol"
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
func (n *Node) openVault(k *keeper, fc config.Folder) (*runner, error) {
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
	r := k.newRunner(fc, dir)
	r.store = st
	folder := fc.ID
	r.vf = vault.NewFolder(st, n.now, func(e vault.Event) { n.vaultEvent(folder, e) })
	r.vf.SetSourceFilter(n.model.VaultSourceFilter(folder))
	r.spec = model.FolderSpec{Engine: engine.Config{ID: fc.ID, Label: fc.Label, Type: engine.Vault}, Devices: deviceIDs(fc.Devices)}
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
	next := time.NewTimer(time.Hour)
	defer next.Stop()
	pull := func() {
		st, err := r.vf.Pull(r.ctx, r.n.model)
		r.recordPull(engine.PullStats{Applied: st.Applied, Deferred: st.Deferred, Failed: st.Failed, Held: st.Held}, err)
		r.attempted(err == nil && st.Deferred+st.Failed == 0, cmp.Or(err, st.Refused))
		next.Stop()
		if at := r.nextAttempt(); !at.IsZero() {
			next.Reset(time.Until(at))
		}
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
		case <-next.C:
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
	if !ok || d.Trust != model.Trusted || n.leaving(from) || !n.selfUntrusted() || !config.ValidFolderID(folder) {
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
	if fc, here := n.Config().Folder(folder); here {
		if fc.Type != engine.Vault.String() {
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
		err = n.addVault(from, folder)
	}
	if err != nil {
		n.log.Warn("accept vault", "folder", folder, "device", from.Short(), "err", err)
	}
}

// addVault creates the vault of a folder for a trusted device that offers it,
// unless the user removed it here: the refusal and the configuration that the
// vault goes in are looked at together, since a removal may be under way.
func (n *Node) addVault(from identity.DeviceID, folder string) error {
	f := config.Folder{ID: folder, Type: engine.Vault.String(), Devices: []string{from.String()}}
	n.cfgMu.Lock()
	if slices.Contains(n.Config().IgnoredIDs(), folder) {
		n.cfgMu.Unlock()
		return nil
	}
	k, undo, err := n.addFolder(f, config.Place{}, nil)
	n.cfgMu.Unlock()
	if err != nil {
		return err
	}
	return n.folderAdded(f, k, undo)
}

// refuseVault notes in a configuration that the user removed a vault. The
// trusted devices go on sharing it, and the node would otherwise take it again
// as soon as one of them says so. Adding the folder lifts this (AddFolder).
func refuseVault(c *config.Config, f config.Folder) {
	i := config.IgnoredFolder{ID: f.ID, Label: f.Label}
	if len(f.Devices) > 0 {
		i.Device = f.Devices[0]
	}
	c.IgnoredFolders = append(c.IgnoredFolders, i)
}

// keepOffers has an untrusted node keep the folders that the connected trusted
// devices share with it already: they said so before it could, because it did
// not know yet what it is, or still had the folder in clear.
func (n *Node) keepOffers() {
	for _, o := range n.model.Offered() {
		n.keepOffer(o.ID)
	}
}

// keepOffer is keepOffers for one folder.
func (n *Node) keepOffer(folder string) {
	for _, d := range n.model.Offerers(folder) {
		n.folderOffered(d, folder)
	}
}

// keeps reports whether an untrusted node keeps a folder encrypted, by what it
// last said of it. One that said nothing yet counts.
func (n *Node) keeps(folder string, node identity.DeviceID) bool {
	s, err := n.model.Share(folder, node)
	return err != nil || s.Keeps()
}

// nodesKeeping lists the untrusted nodes that keep a folder of this device.
func (n *Node) nodesKeeping(folder string) (nodes []identity.DeviceID) {
	f, _ := n.Config().Folder(folder)
	if f == nil {
		return nil
	}
	for _, s := range f.Devices {
		id, err := identity.ParseDeviceID(s)
		if err != nil || !n.keeps(folder, id) {
			continue
		}
		if d, known := n.model.Device(id); known && d.Trust == model.Untrusted {
			nodes = append(nodes, id)
		}
	}
	return nodes
}

// shareProblems lists the folders of which nothing is exchanged with a device
// they are shared with, with what to do: it does not have the folder, or does
// not share it back, or still has it as it had it under another trust. Removed,
// then adopted again, a device keeps what it had: both sides say so.
func (n *Node) shareProblems(cfg *config.Config) (out []Problem) {
	add := func(kind, folder string, d identity.DeviceID, message string) {
		out = append(out, Problem{Level: StateWarning, Kind: kind, Folder: folder, Device: d.String(), Message: message})
	}
	for _, f := range cfg.Folders {
		r, err := n.runner(f.ID)
		if err != nil {
			continue
		}
		oneSided := n.model.OneSided(f.ID)
		for _, d := range n.devicesOf(r) {
			switch s := n.share(r, d.ID); {
			case s.InClear:
				add("folder-in-clear", f.ID, d.ID, fmt.Sprintf("%s is an untrusted node, but still has this folder in clear, as when it was trusted: "+
					"nothing is exchanged with it, and it keeps no encrypted copy. Remove the folder there, it is then kept encrypted; "+
					"its files stay on that disk until they are deleted there", d.Name))
			case s.VaultOnly:
				add("share-one-sided", f.ID, d.ID, fmt.Sprintf("%s is trusted, but only has the encrypted copy it kept as an untrusted node: "+
					"nothing is exchanged with it. Remove the folder there, then accept it again", d.Name))
			case s.Stopped && d.Trust == model.Untrusted:
				// Said of one that is away as well: it may refuse this device.
				add("share-one-sided", f.ID, d.ID, fmt.Sprintf("%s said that it does not keep this folder for this device: nothing is exchanged with it. "+
					"If the folder was removed there, add it again there; otherwise adopt that node again from this device", d.Name))
			case slices.Contains(oneSided, d.ID):
				add("share-one-sided", f.ID, d.ID, d.Name+" does not share this folder back: nothing is exchanged with it")
			}
		}
		by := n.model.OtherForm(f.ID)
		if len(by) == 0 {
			continue
		}
		if r.vf == nil {
			add("folder-in-clear", f.ID, n.id.ID, fmt.Sprintf("this device is an untrusted node for %s, but still has this folder in clear, as when it was trusted: "+
				"nothing is exchanged. Remove the folder here, it is then kept encrypted; its files stay on this disk until you delete them", n.deviceName(by[0])))
			continue
		}
		add("share-one-sided", f.ID, by[0], fmt.Sprintf("this device only has the encrypted copy it kept as an untrusted node, and is trusted by %s now: "+
			"nothing is exchanged. Remove the folder here, then accept it again", n.deviceName(by[0])))
	}
	return out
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

// recordsFor returns the recovery records to send to a device. An untrusted
// node is not told which nodes have them.
func (n *Node) recordsFor(to identity.DeviceID) []*pb.RecoveryRecord {
	records := n.recoveryRecords()
	if d, ok := n.model.Device(to); ok && d.Trust == model.Trusted {
		return records
	}
	for i, r := range records {
		if r.HeldBy != nil {
			r = proto.Clone(r).(*pb.RecoveryRecord)
			r.HeldBy = nil
			records[i] = r
		}
	}
	return records
}

// receiveRecords merges the recovery records of a trusted device. A device
// known through a sheet alone registers none: a record of its own would
// open the vaults its sheet does not (docs/CRYPTO.md §6.7). Those that a node
// lists only tell that this node has them.
func (n *Node) receiveRecords(from identity.DeviceID, records []*pb.RecoveryRecord) {
	d, ok := n.model.Device(from)
	if !ok || n.leaving(from) || n.isRestored(from) {
		return
	}
	if d.Trust != model.Trusted {
		n.noteHolder(from, records)
		return
	}
	latest := n.now().UnixNano()
	for _, r := range n.recoveryRecords() {
		latest = max(latest, r.CreatedNs)
	}
	var dated []*pb.RecoveryRecord
	for _, r := range records {
		// One dated ahead counts as the latest known here: with its date, it
		// would keep out those of every sheet made after it.
		r = proto.Clone(r).(*pb.RecoveryRecord)
		r.CreatedNs = min(r.CreatedNs, latest)
		dated = append(dated, r)
	}
	if n.mergeRecords(dated...) {
		n.model.ResendClusterConfig()
	}
}

// noteHolder adds a node to the holders of the records that it lists, of those
// that are known here: it would accept their sheets.
func (n *Node) noteHolder(node identity.DeviceID, listed []*pb.RecoveryRecord) {
	var held []*pb.RecoveryRecord
	for _, r := range n.recoveryRecords() {
		if slices.ContainsFunc(listed, func(l *pb.RecoveryRecord) bool { return bytes.Equal(l.Ed25519Public, r.Ed25519Public) }) {
			r = proto.Clone(r).(*pb.RecoveryRecord)
			r.HeldBy = &pb.DeviceList{Ids: [][]byte{node[:]}}
			held = append(held, r)
		}
	}
	if n.mergeRecords(held...) {
		n.model.ResendClusterConfig()
	}
}

func (n *Node) mergeRecords(records ...*pb.RecoveryRecord) bool {
	n.mu.Lock()
	changed := n.mergeRecordsLocked(records...)
	n.mu.Unlock()
	if changed {
		n.saveState()
	}
	return changed
}

func (n *Node) mergeRecordsLocked(records ...*pb.RecoveryRecord) (changed bool) {
	if n.records, changed = vault.MergeRecords(n.records, records...); changed {
		n.recordsAt = n.now()
	}
	return changed
}

// addSheet records a sheet made here, on the disk first: once its record is
// lost, a sheet opens nothing, and the other devices must not believe that
// there is one.
func (n *Node) addSheet(record *pb.RecoveryRecord) error {
	n.stateSaveMu.Lock()
	defer n.stateSaveMu.Unlock()
	if err := n.writeState(record); err != nil {
		return fmt.Errorf("%w: the recovery sheet cannot be recorded, it would open nothing: %w", ErrInternal, err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.mergeRecordsLocked(record) {
		return errors.New("no device would accept this sheet: those made before it are dated in the far future")
	}
	return nil
}

// miscopied lists the keys that this device knows to be on the sheet of a record,
// and that the record does not cover: this copy of the sheet and the one used
// here before do not say the same, and one of them has a mistake.
func (n *Node) miscopied(rec *pb.RecoveryRecord) (keys [][]byte) {
	for _, r := range n.recoveryRecords() {
		if !bytes.Equal(r.Ed25519Public, rec.Ed25519Public) {
			continue
		}
		for _, k := range r.Keys {
			if !vault.Covers([]*pb.RecoveryRecord{rec}, k.Folder, k.KeyId) {
				keys = append(keys, k.KeyId)
			}
		}
	}
	return keys
}

// recordCopy records the copy of a sheet that is used here, in the place of what
// another one said of it. The nodes known to have the record of the sheet have
// it whatever a copy says.
func (n *Node) recordCopy(rec *pb.RecoveryRecord) {
	n.mu.Lock()
	i := slices.IndexFunc(n.records, func(r *pb.RecoveryRecord) bool { return bytes.Equal(r.Ed25519Public, rec.Ed25519Public) })
	if i >= 0 && !sameSheet(n.records[i], rec) {
		rec.HeldBy = n.records[i].HeldBy
		n.records = slices.Delete(slices.Clone(n.records), i, i+1)
	}
	changed := n.mergeRecordsLocked(rec)
	n.mu.Unlock()
	if changed {
		n.saveState()
	}
}

func sameSheet(a, b *pb.RecoveryRecord) bool {
	return slices.EqualFunc(a.Keys, b.Keys, func(x, y *pb.CoveredKey) bool { return proto.Equal(x, y) }) &&
		slices.EqualFunc(a.Nodes, b.Nodes, bytes.Equal)
}

// RecoverySheet is a sheet to print (docs/CRYPTO.md §6.7): its text, and
// the same text as a QR code when it fits in one.
type RecoverySheet struct {
	Text    string      `json:"text"`
	QR      *pairing.QR `json:"qr,omitempty"`
	Folders []string    `json:"folders"`
	Nodes   []string    `json:"nodes"`
	// Connected are those of the nodes that receive the record of the sheet at
	// once. Without any, the sheet opens nothing for now. nil from a daemon of
	// version 0.14.4 or before, which does not say.
	Connected []string  `json:"connected"`
	Created   time.Time `json:"created"`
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
	out := RecoverySheet{Connected: []string{}, Created: n.now()}
	for _, r := range n.recoveryRecords() {
		// The devices keep the latest records only: with a late clock, this
		// one would be dropped, and the sheet refused the day it is needed.
		if last := time.Unix(0, r.CreatedNs); !out.Created.After(last) {
			out.Created = last.Add(1)
		}
	}
	for _, f := range cfg.Folders {
		var kept []string
		for _, d := range f.Devices {
			if _, ok := untrusted[d]; !ok {
				continue
			}
			if id, err := identity.ParseDeviceID(d); err == nil && n.keeps(f.ID, id) {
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
			if n.model.Connected(id) {
				out.Connected = append(out.Connected, d)
			}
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
	rec.HeldBy = &pb.DeviceList{}
	if out.Text, err = vault.EncodeSheet(sheet); err != nil {
		return RecoverySheet{}, err
	}
	if q, err := pairing.EncodeQR(out.Text); err == nil {
		out.QR = &q
	}
	if err := n.addSheet(rec); err != nil {
		return RecoverySheet{}, err
	}
	n.model.ResendClusterConfig()
	n.publish(model.Event{Type: "recovery-sheet-created", Count: len(folders),
		Message: "recovery sheet for " + strings.Join(out.Folders, ", ")})
	return out, nil
}

// sheetProblems lists the folders kept by an untrusted node that no recovery
// sheet restores: one that has their current key, lists such a node, and whose
// record this node has.
func (n *Node) sheetProblems(cfg *config.Config, devices []DeviceStatus, now time.Time) (out []Problem) {
	untrusted := map[string]DeviceStatus{}
	for _, d := range devices {
		if d.Trust == model.Untrusted.String() {
			untrusted[d.ID] = d
		}
	}
	restoring := n.restoreWaits()
	n.mu.Lock()
	records, answering := slices.Clone(n.records), now.Sub(n.recordsAt) < answerWait
	n.mu.Unlock()
	for _, f := range cfg.Folders {
		var nodes []identity.DeviceID
		var keepers []DeviceStatus
		for _, d := range f.Devices {
			id, err := identity.ParseDeviceID(d)
			if node, ok := untrusted[d]; ok && err == nil && n.keeps(f.ID, id) {
				nodes, keepers = append(nodes, id), append(keepers, node)
			}
		}
		cur := n.keyring(f.ID).Current()
		if f.Type == engine.Vault.String() || len(nodes) == 0 || cur == nil {
			continue
		}
		// The latest one: an earlier sheet may have been thrown away.
		sheet := vault.Covering(vault.Listing(records, nodes), f.ID, cur.ID)
		switch {
		case sheet != nil:
			names, near := unreceived(sheet, nodes, keepers, restoring, now)
			if len(names) > 0 && !(near && answering) {
				out = append(out, Problem{Level: StateWarning, Kind: "sheet-not-received", Folder: f.ID,
					Message: fmt.Sprintf("the recovery sheet made %s opens nothing until a node that keeps this folder has received its record, from this device or another one: %s",
						formatSince(time.Unix(0, sheet.CreatedNs)), strings.Join(names, ", "))})
			}
		case vault.Covers(records, f.ID, cur.ID):
			out = append(out, Problem{Level: StateWarning, Kind: "no-recovery-sheet", Folder: f.ID, Action: "recovery-sheet",
				Message: "the recovery sheet that covers this folder lists none of the untrusted nodes that keep it now: print a new one"})
		default:
			out = append(out, Problem{Level: StateWarning, Kind: "no-recovery-sheet", Folder: f.ID, Action: "recovery-sheet",
				Message: "an untrusted node keeps this folder, but no recovery sheet covers its current key: print one"})
		}
	}
	return out
}

// answerWait is how long the nodes that are there have to say that they have
// the record of a sheet.
const answerWait = time.Minute

// unreceived names the nodes that keep a folder and that a sheet lists, if none
// of them is known to have its record. A node that a restoration waits for has
// its own problem. near: one of them is connected, to this device or perhaps to
// the one that saw it last, and may be about to say that it has it.
func unreceived(sheet *pb.RecoveryRecord, nodes []identity.DeviceID, status []DeviceStatus, restoring []string, now time.Time) (names []string, near bool) {
	for i, d := range status {
		if !vault.Lists(sheet, nodes[i]) {
			continue
		}
		// A device of version 0.14.4 or before does not say which nodes have
		// the record: it gave it to those that were seen since.
		given := sheet.HeldBy == nil && d.lastSign().After(time.Unix(0, sheet.CreatedNs))
		if given || vault.HeldBy(sheet, nodes[i]) || slices.Contains(restoring, d.ID) {
			return nil, false
		}
		near = near || d.Connected || d.SeenVia != nil && now.Sub(d.SeenVia.At) < reportRefresh
		names = append(names, d.Name)
	}
	return names, near
}

// ---------------------------------------------------------------- restoring

const restoreSecret = "recovery-pending"

// pendingRestore is a restoration in progress: the recovery secret proves
// to the nodes that this new device holds the sheet.
type pendingRestore struct {
	Secret []byte   `json:"secret"`
	Nodes  []string `json:"nodes"`
	// Done lists the nodes that are not waited for any more: they accepted
	// this device, or the user gave them up.
	Done    []string  `json:"done,omitempty"`
	Started time.Time `json:"started"`
}

// waiting lists the nodes that have not accepted this device yet.
func (r *pendingRestore) waiting() []string {
	return slices.DeleteFunc(slices.Clone(r.Nodes), func(id string) bool { return slices.Contains(r.Done, id) })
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
	// Present lists the folders of the sheet that were already on this
	// device: they stay where they are.
	Present []string `json:"present,omitempty"`
	Nodes   []string `json:"nodes"`
	// Warnings: "sheet-corrected" (a character of the text was wrong, and was
	// put right) or "sheet-unchecked" (the sheet has no checksum: a wrong
	// character in a key would go unnoticed).
	Warnings []string `json:"warnings,omitempty"`
}

// restoreFolderName chooses a safe directory name for a restored folder.
// An absent or unsafe label gets a neutral name: using the folder ID here
// would make the existence of a same-named directory an oracle.
func restoreFolderName(label string, index int) string {
	if label == "" || label == "." || label == ".." || strings.ContainsAny(label, `/\`) {
		return fmt.Sprintf("folder-%d", index+1)
	}
	return engine.StorageName(label)
}

// restoreNames chooses the directory of each folder of a sheet: its name, and
// a number when a folder before it has the same one, on a disk that ignores
// case too.
func restoreNames(folders []*pb.SheetFolder) []string {
	used := map[string]bool{}
	names := make([]string, len(folders))
	for i, f := range folders {
		first := restoreFolderName(f.Label, i)
		names[i] = first
		key := func() string { return strings.ToLower(norm.NFC.String(names[i])) }
		for k := 2; used[key()]; k++ {
			names[i] = fmt.Sprintf("%s (%d)", first, k)
		}
		used[key()] = true
	}
	return names
}

// Restore starts restoring the folders of a recovery sheet into dir, one
// empty directory per folder, from the untrusted nodes it lists (SPEC.md
// §14). The files arrive as the nodes send them.
//
// The same sheet may be used again: to finish a restoration that was cut
// short, or to present it once more to a node that forgot this device.
func (n *Node) Restore(text, dir string) (RestoreResult, error) {
	if n.stopping.Load() {
		return RestoreResult{}, errNodeStopped
	}
	if n.selfUntrusted() || n.hasVaults() {
		return RestoreResult{}, errors.New("this device is an untrusted node, which must not get the keys of the sheet: restore on another one")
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
	switch {
	case sheet.Corrected:
		res.Warnings = append(res.Warnings, "sheet-corrected")
	case !sheet.Checked():
		res.Warnings = append(res.Warnings, "sheet-unchecked")
	}
	rec, err := vault.Record(sheet.RecoverySheet)
	if err != nil {
		return RestoreResult{}, err
	}
	miscopied := n.miscopied(rec)
	names := restoreNames(sheet.Folders)
	var places []config.Place
	for i, f := range sheet.Folders {
		if _, exists := cfg.Folder(f.Id); exists {
			if err := n.sameFolder(f, miscopied); err != nil {
				return RestoreResult{}, err
			}
			res.Present = append(res.Present, f.Id)
			continue
		}
		target := filepath.Join(base, names[i])
		// A directory is refused before anything is written.
		place, err := n.lookAt(target)
		if err == nil {
			err = emptyOrAbsent(target)
		}
		if err == nil {
			err = n.overlap(place)
		}
		if err == nil && slices.ContainsFunc(places, place.Overlaps) {
			err = fmt.Errorf("%s leads to the directory of another folder of the sheet", target)
		}
		if err != nil {
			return RestoreResult{}, err
		}
		places = append(places, place)
		res.Folders[f.Id] = target
	}
	var nodes []config.Peer
	for _, sn := range sheet.Nodes {
		id, _ := identity.DeviceIDFromBytes(sn.DeviceId)
		if id == n.id.ID || n.group.Revoked(id) {
			continue
		}
		// The sheet does not name the nodes: each gives its name once connected.
		nodes = append(nodes, config.Peer{ID: id.String(), Addresses: usable(sn.Addresses), Trust: model.Untrusted.String()})
		res.Nodes = append(res.Nodes, id.String())
	}
	if len(nodes) == 0 && len(sheet.Nodes) > 0 {
		return RestoreResult{}, errors.New("no node of the sheet can be used: they were removed from the group")
	}
	// The proof must be ready before the first dial.
	if err := n.startWaiting(sheet.Secret, res.Nodes); err != nil {
		return RestoreResult{}, err
	}
	if err := n.startRestore(sheet.Folders, rec, miscopied, nodes, res); err != nil {
		// What is done stays, and the same sheet does the rest.
		n.checkRestore()
		return RestoreResult{}, err
	}
	n.publish(model.Event{Type: "restore-started", Count: len(res.Folders),
		Message: fmt.Sprintf("restoring %d folders into %s", len(res.Folders), base)})
	return res, nil
}

// startRestore writes what a restoration needs. The keys come first: a folder
// added without them would wait for a trusted device to send them.
func (n *Node) startRestore(folders []*pb.SheetFolder, rec *pb.RecoveryRecord, miscopied [][]byte, nodes []config.Peer, res RestoreResult) error {
	for _, f := range folders {
		if err := n.importFolderKeys(f, miscopied); err != nil {
			return err
		}
	}
	n.recordCopy(rec)
	for _, p := range nodes {
		if err := n.presentSheet(p); err != nil {
			return err
		}
	}
	// One folder that cannot be added does not keep the others waiting.
	var errs []error
	for _, f := range folders {
		var err error
		if target, absent := res.Folders[f.Id]; absent {
			err = n.AddFolder(config.Folder{ID: f.Id, Label: f.Label, Path: target, Type: engine.SendReceive.String(), Devices: res.Nodes,
				MobileMaxFileSize: n.opts.MobileMaxFileSize})
		} else {
			err = n.shareWithNodes(f.Id, res.Nodes)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("folder %s: %w", f.Id, err))
		}
	}
	return errors.Join(errs...)
}

// sameFolder returns an error unless the folder this device has under the ID of
// one of a sheet is that folder: it has one of its keys, or none yet, and no
// other than the sheet as it is copied now.
func (n *Node) sameFolder(f *pb.SheetFolder, miscopied [][]byte) error {
	ring := n.keyring(f.Id)
	has := func(id []byte) bool { return ring.ByID(id) != nil }
	if slices.ContainsFunc(miscopied, has) {
		return fmt.Errorf("this device knows the same sheet with another key for folder %s: one of the two copies has a mistake; compare this one with the paper, and if it is right, remove the folder here before restoring it", f.Id)
	}
	if ring.Current() == nil || slices.ContainsFunc(f.Keys, func(k *pb.FolderKey) bool {
		key, err := vault.NewKey(f.Id, k.Generation, k.Key)
		return err == nil && has(key.ID)
	}) {
		return nil
	}
	return fmt.Errorf("this device already has another folder %s, whose key is not on the sheet", f.Id)
}

// presentSheet has a node of the sheet see its proof, which goes with a new
// connection. A node that this device knows may have moved since: it is also
// called at the addresses of the sheet.
func (n *Node) presentSheet(p config.Peer) error {
	id, err := identity.ParseDeviceID(p.ID)
	if err != nil {
		return err
	}
	known, ok := n.Config().Peer(id)
	if !ok {
		return n.AddPeer(p)
	}
	if all := mergeAddresses(known.Addresses, p.Addresses); len(all) > len(known.Addresses) {
		if err := n.AddPeer(config.Peer{ID: p.ID, Addresses: usable(all)}); err != nil {
			return err
		}
	}
	if s := n.session(id); s != nil {
		n.presentAgain(s)
	} else {
		n.dialAfresh(id)
	}
	return nil
}

// presentAgain opens another connection to a node that a restoration waits
// for, in the place of one without the proof, or that did not convince it.
func (n *Node) presentAgain(s *protocol.Session) {
	s.Close("presenting a recovery sheet")
	n.dialAfresh(s.DeviceID())
}

// presentEvery is how long a node may be connected without accepting the
// sheet of a restoration before it is shown again: it may have received the
// record of the sheet since.
const presentEvery = 5 * time.Minute

// presentSheets shows the sheet of a restoration again to the nodes that have
// been connected for that long without accepting it.
func (n *Node) presentSheets(after time.Duration) {
	for _, s := range n.restoreWaits() {
		id, err := identity.ParseDeviceID(s)
		if err != nil {
			continue
		}
		if e := n.sessionEntry(id); e != nil && !e.ended() && n.now().Sub(e.since) >= after {
			n.presentAgain(e.s)
		}
	}
}

// usable returns the addresses that this version accepts: the others do not
// hold up a restoration, since nobody can correct a sheet.
func usable(addrs []string) []string {
	var out []string
	for _, a := range addrs {
		if a, err := config.Address(a); err == nil {
			out = append(out, a)
		}
	}
	return out
}

func (n *Node) shareWithNodes(folder string, nodes []string) error {
	var ids []identity.DeviceID
	for _, s := range nodes {
		id, err := identity.ParseDeviceID(s)
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	return n.ShareFolder(folder, ids...)
}

// emptyOrAbsent refuses a directory that holds anything: a restoration never
// writes over existing files. What an earlier restoration of the folder may
// have left there, without a file, does not count.
func emptyOrAbsent(path string) error {
	entries, err := os.ReadDir(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	}
	for _, e := range entries {
		if e.Name() != brand.ReservedDir {
			return fmt.Errorf("%s is not empty: a restoration only writes into an empty directory", path)
		}
	}
	return nil
}

// startWaiting notes a restoration from the sheet of this secret: its nodes
// have to accept this device.
func (n *Node) startWaiting(secret []byte, nodes []string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if r := n.restore; r != nil && !bytes.Equal(r.Secret, secret) {
		// Its secret would be lost, and nothing would say that the files of
		// these nodes will not come.
		for _, id := range r.waiting() {
			if !slices.Contains(nodes, id) {
				node, _ := identity.ParseDeviceID(id)
				return fmt.Errorf("the restoration started %s still waits for node %s: remove that node, or dismiss the problem, before using another sheet",
					formatSince(r.Started), node.Short())
			}
		}
	}
	if len(nodes) == 0 {
		return nil
	}
	before := n.restore
	n.restore = &pendingRestore{Secret: secret, Nodes: nodes, Started: n.now()}
	if err := n.saveRestore(); err != nil {
		n.restore = before
		return err
	}
	return nil
}

// stopWaiting takes nodes out of the restoration in progress, those waited
// for among them, and returns how many there were. The secret of the sheet is
// forgotten with the last one.
func (n *Node) stopWaiting(nodes ...string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.restore == nil {
		return 0
	}
	removed := 0
	for _, id := range n.restore.waiting() {
		if slices.Contains(nodes, id) {
			n.restore.Done = append(n.restore.Done, id)
			removed++
		}
	}
	if removed == 0 {
		return 0
	}
	if len(n.restore.waiting()) == 0 {
		n.restore = nil
	}
	if err := n.saveRestore(); err != nil {
		n.log.Error("save restoration", "err", err)
	}
	return removed
}

// restoreWaits lists the nodes a restoration in progress waits for.
func (n *Node) restoreWaits() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.restore == nil {
		return nil
	}
	return n.restore.waiting()
}

// checkRestore gives up the nodes of a restoration that this device does not
// know any more: version 0.14.4 went on waiting for a node that was removed.
func (n *Node) checkRestore() {
	n.stopWaiting(slices.DeleteFunc(n.restoreWaits(), func(s string) bool {
		id, err := identity.ParseDeviceID(s)
		return err == nil && n.model.IsKnown(id)
	})...)
}

// giveUpRestore stops waiting for a node, at the user's request. Without a
// name (empty) it is the only one waited for: of several, each may have files
// that no other one keeps.
func (n *Node) giveUpRestore(device string) (int, error) {
	if device != "" {
		return n.stopWaiting(device), nil
	}
	waits := n.restoreWaits()
	if len(waits) > 1 {
		return 0, fmt.Errorf("the restoration waits for %d nodes: say which one to give up", len(waits))
	}
	return n.stopWaiting(waits...), nil
}

// restoreAccepted records that a node of the restoration accepted this
// device.
func (n *Node) restoreAccepted(id identity.DeviceID) {
	if n.stopWaiting(id.String()) > 0 {
		n.publish(model.Event{Type: "restore-node-accepted", Device: id.String()})
	}
}

// restoreSecretFor returns the secret to prove to a node while a restoration
// waits, nil if there is none to: for the nodes it waits for, and for one the
// sheet does not list, which the user added since it was printed.
func (n *Node) restoreSecretFor(to identity.DeviceID) []byte {
	d, known := n.model.Device(to)
	n.mu.Lock()
	defer n.mu.Unlock()
	r := n.restore
	if r == nil || slices.Contains(r.Done, to.String()) {
		return nil
	}
	if !slices.Contains(r.Nodes, to.String()) && (!known || d.Trust != model.Untrusted) {
		return nil
	}
	return bytes.Clone(r.Secret)
}

// dialOptions adds the recovery proof when dialing a node of a restoration
// in progress.
func (n *Node) dialOptions(to identity.DeviceID) transport.Options {
	opts := n.transportOptions()
	if secret := n.restoreSecretFor(to); secret != nil {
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

// errSheetOutdated: a valid recovery proof, for a sheet that opens no vault
// of this node any more.
var errSheetOutdated = errors.New("recovery sheet out of date")

// acceptRecovery is called by an untrusted node for a client that presents a
// recovery proof, which it does not know, or knows through a sheet alone: if
// a sheet's record matches, the client is registered as trusted, here only,
// and given the vaults the sheet opens.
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
	opens := false
	var missing []string // those the client does not have yet
	for _, f := range n.Config().Folders {
		if f.Type == engine.Vault.String() && n.sheetOpens(keys, f.ID) {
			opens = true
			if !slices.Contains(f.Devices, p.ID.String()) {
				missing = append(missing, f.ID)
			}
		}
	}
	if !opens {
		return errSheetOutdated
	}
	known := n.model.IsKnown(p.ID)
	// Marked before it is added: it is never, even for a moment, an
	// ordinary trusted device of this node.
	if !n.limitToSheet(p.ID, keys, known) {
		return nil
	}
	if !known {
		if err := n.AddPeer(config.Peer{ID: p.ID.String(), Name: p.Name, Trust: model.Trusted.String(), Restored: true}); err != nil {
			n.mu.Lock()
			delete(n.restored, p.ID)
			n.mu.Unlock()
			return err
		}
	}
	n.saveState()
	var shared []string
	for _, id := range missing {
		if err := n.ShareFolder(id, p.ID); err != nil {
			n.log.Warn("share vault with restored device", "folder", id, "err", err)
			continue
		}
		shared = append(shared, id)
	}
	if known && len(shared) == 0 {
		return nil // nothing it did not have
	}
	n.publish(model.Event{Type: "device-restored", Device: p.ID.String(), Count: len(shared),
		Message: p.Name + " proved a recovery sheet: " + strings.Join(shared, ", ")})
	return nil
}

// limitToSheet limits a device to the keys of a sheet, and to those it had
// already. A known device is only so if it was already: the group may have
// announced it meanwhile, and false is returned.
func (n *Node) limitToSheet(id identity.DeviceID, keys []restoredKey, known bool) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	had, limited := n.restored[id]
	if known && !limited {
		return false
	}
	all := slices.Clone(had)
	for _, k := range keys {
		if !slices.ContainsFunc(all, k.is) {
			all = append(all, k)
		}
	}
	n.restored[id] = all
	return true
}

// markRestored: the configuration says that the device is restored. It has
// no key until the state gives those of its sheet, and none if it was lost.
func (n *Node) markRestored(id identity.DeviceID) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.restored[id]; !ok {
		n.restored[id] = nil
	}
}

// flagRestored writes in the configuration whether the device is restored.
// Called with n.cfgMu held.
func (n *Node) flagRestored(id identity.DeviceID, restored bool) error {
	_, err := n.updateConfig(func(c *config.Config) error {
		p, ok := c.Peer(id)
		if !ok || p.Restored == restored {
			return errNoChange
		}
		p.Restored = restored
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	return err
}

// restoredKey is a folder key a recovery sheet covers, or one that the device
// restored from it made since (purgeAsked).
type restoredKey struct {
	Folder string `json:"folder"`
	KeyID  []byte `json:"keyId"`
}

func (k restoredKey) is(o restoredKey) bool {
	return o.Folder == k.Folder && bytes.Equal(o.KeyID, k.KeyID)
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
	if !n.isRestored(id) {
		return
	}
	// The configuration first: stopped in between, this node still knows
	// what the sheet of the device opens, and takes nothing from it.
	n.cfgMu.Lock()
	err := n.flagRestored(id, false)
	if err == nil {
		n.mu.Lock()
		delete(n.restored, id)
		n.mu.Unlock()
	}
	n.cfgMu.Unlock()
	if err != nil {
		n.log.Error("restored device stays limited to its sheet", "device", id.Short(), "err", err)
		return
	}
	n.saveState()
	n.publish(model.Event{Type: "device-restored", Device: id.String(), Name: n.deviceName(id),
		Message: n.deviceName(id) + " is no longer limited to its recovery sheet: " + why})
}

// purgeAsked lets a restored device renew a key by itself: what its sheet opens
// is about to be forgotten, and the new key is added to those of the sheet. Only
// if no other device seals with that one: the renewal is then the other one's,
// which puts out whoever holds a sheet (docs/CRYPTO.md §6.7). Written before
// anything is forgotten: stopped in between, this node would take the vault away
// from the device when it starts again.
func (n *Node) purgeAsked(from identity.DeviceID, vp *pb.VaultPurge) error {
	keys, restored := n.restoredKeys(from)
	key := restoredKey{Folder: vp.Folder, KeyID: vp.KeepKeyId}
	if !restored || slices.ContainsFunc(keys, key.is) {
		return nil
	}
	r, err := n.runner(vp.Folder)
	if err != nil {
		return err
	}
	if r.store == nil {
		return nil
	}
	if alone, err := r.store.OnlyFrom(from, vp.KeepKeyId); err != nil || !alone {
		return err
	}
	n.stateSaveMu.Lock()
	defer n.stateSaveMu.Unlock()
	if !n.limitToSheet(from, []restoredKey{key}, true) {
		return nil // an ordinary device meanwhile
	}
	err = n.writeState()
	if err != nil {
		n.mu.Lock()
		n.restored[from] = slices.DeleteFunc(slices.Clone(n.restored[from]), key.is)
		n.mu.Unlock()
	}
	return err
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
		// With the state lost, no key is known: the device gets nothing until
		// it presents its sheet again, but it stays a restored one.
		lost := len(keys) == 0
		why := "the recovery sheet of %s no longer opens %s"
		if lost {
			why = "this node lost its state: %s must present its recovery sheet again to have %s"
		}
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
				Message: fmt.Sprintf(why, n.deviceName(id), f.ID)})
		}
		if known && (left > 0 || lost) {
			// Version 0.14.4 had it in the state only.
			n.cfgMu.Lock()
			if n.isRestored(id) {
				if err := n.flagRestored(id, true); err != nil {
					n.log.Error("mark restored device", "device", id.Short(), "err", err)
				}
			}
			n.cfgMu.Unlock()
			continue
		}
		if known {
			n.forgetPeer(id, d)
			n.publish(model.Event{Type: "recovery-refused", Device: id.String(), Name: d.Name,
				Message: d.Name + " removed: its recovery sheet opens no vault of this node any more"})
			continue
		}
		n.mu.Lock()
		delete(n.restored, id)
		n.mu.Unlock()
		n.saveState()
	}
}
