package model

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// Share is what a device last said of a folder shared with it, the zero value
// when it said nothing yet. It is kept in the index of the folder: a device
// that is away, or was before a restart, is still judged by it.
type Share struct {
	// Stopped: the device does not have the folder, or no longer. Whatever
	// it announced before, it keeps nothing for it. A node that may still be
	// creating its vault is taken for one that said nothing yet.
	Stopped bool
	// SendOnly: the device takes no change of the others.
	SendOnly bool
	// ReceiveOnly: the others take none of its changes.
	ReceiveOnly bool
	// InClear: the device is an untrusted node, and has the folder as a
	// trusted device does, which it was before it was removed and adopted
	// again. Nothing is exchanged with it.
	InClear bool
	// VaultOnly: the other way round, a trusted device that only has the
	// vault it kept as an untrusted node.
	VaultOnly bool
}

// Keeps reports whether the device counts among those that keep the folder.
// One that said nothing yet does.
func (s Share) Keeps() bool { return !s.Stopped && !s.InClear && !s.VaultOnly }

// otherForm reports whether a device that lists a folder under this type has
// it in the form that goes with the other trust level: a device that is
// removed, then adopted again with another trust, keeps what it had.
func otherForm(is pb.FolderType, trust Trust) bool {
	switch is {
	case pb.FolderType_FOLDER_TYPE_UNSPECIFIED:
		return false
	case pb.FolderType_VAULT:
		return trust == Trusted
	}
	return trust != Trusted
}

func shareMeta(dev identity.DeviceID) string { return "share:" + dev.String() }

// The values of shareMeta: that of a device that does not have the folder, or
// the type of the folder there. An untrusted node that never had it may still
// be creating its vault: when it first answered follows shareNone, in seconds.
const shareNone = "none"

// vaultWait is how long an untrusted node that is offered a folder has to
// create its vault. It answers at first that it does not have the folder, and
// a recovery sheet that is asked for at that moment must not leave it out.
const vaultWait = time.Minute

// stopped reports whether a value of shareMeta is that of a device that does
// not have the folder, and had the time to create its vault.
func stopped(said string, now time.Time) bool {
	since, first := strings.CutPrefix(said, shareNone+" ")
	if !first {
		return said == shareNone
	}
	at, err := strconv.ParseInt(since, 10, 64)
	waited := now.Sub(time.Unix(at, 0))
	return err != nil || waited < 0 || waited >= vaultWait
}

// Share returns what a device last said of a folder.
func (m *Model) Share(folder string, dev identity.DeviceID) (Share, error) {
	eng, ok := m.Folder(folder)
	if !ok {
		return Share{}, nil
	}
	v, err := eng.DB().Meta(shareMeta(dev))
	is := pb.FolderType(pb.FolderType_value[string(v)]) // unspecified for the other values
	d, known := m.Device(dev)
	other := known && otherForm(is, d.Trust)
	return Share{
		Stopped:     stopped(string(v), m.now()),
		SendOnly:    is == pb.FolderType_SEND_ONLY,
		ReceiveOnly: is == pb.FolderType_RECEIVE_ONLY,
		InClear:     other && is != pb.FolderType_VAULT,
		VaultOnly:   other && is == pb.FolderType_VAULT,
	}, err
}

// OtherForm lists the trusted devices that take this one, for a folder and by
// what they said last, for what it no longer is: an untrusted node although it
// has the folder in clear, or a trusted device although it only has a vault. A
// device says whom it shares a folder with to the trusted ones only.
func (m *Model) OtherForm(folder string) []identity.DeviceID {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.folders[folder]
	if f == nil {
		return nil
	}
	var out []identity.DeviceID
	for _, d := range f.spec.Devices {
		p := m.lastSaid(d)
		if p == nil || p.listed[folder] == nil || !m.isTrusted(d) {
			continue
		}
		l := p.listed[folder]
		if l.Type != pb.FolderType_VAULT && (len(l.Devices) == 0) == (f.vault == nil) {
			out = append(out, d)
		}
	}
	return out
}

// Offerers lists the connected trusted devices that share a folder with this
// one, whether it has it or not.
func (m *Model) Offerers(folder string) []identity.DeviceID {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []identity.DeviceID
	for d, p := range m.peers {
		if p.listed[folder] != nil && m.isTrusted(d) {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b identity.DeviceID) int { return bytes.Compare(a[:], b[:]) })
	return out
}

// saying lists the known devices that said something of a folder. It is all
// there is of one that never had it.
func (m *Model) saying(f *folder) (out []identity.DeviceID) {
	if f.eng == nil {
		return nil
	}
	for _, d := range m.Devices() {
		if v, err := f.eng.DB().Meta(shareMeta(d.ID)); err == nil && v != nil {
			out = append(out, d.ID)
		}
	}
	return out
}

// noteShare keeps what a connected device says of a folder shared with it.
// One that it shares without exchanging it for now is as it last said. One
// that a device of version 0.14.4 or before does not list may only be held by
// its network: it does not say so, and less is promised rather than more.
func (m *Model) noteShare(p *peer, f *folder) {
	id, dev := f.spec.Engine.ID, p.conn.DeviceID()
	// Held from the reading of what it says to the record of it: of two calls
	// at once, the last one goes by the latest list.
	f.noting.Lock()
	defer f.noting.Unlock()
	m.mu.Lock()
	l, held, trusted := p.listed[id], p.shared[id], m.isTrusted(dev)
	said := p.listed != nil && m.peers[dev] == p && slices.Contains(f.spec.Devices, dev)
	m.mu.Unlock()
	if !said || f.eng == nil || l == nil && held {
		return
	}
	db := f.eng.DB()
	v, err := db.Meta(shareMeta(dev))
	was, is := string(v), shareNone
	switch {
	case l != nil:
		is = l.Type.String()
	case was == "" && !trusted:
		is = fmt.Sprintf("%s %d", shareNone, m.now().Unix())
	case strings.HasPrefix(was, shareNone):
		is = was // since its first answer
	}
	if err == nil && was != is {
		err = db.SetMeta(shareMeta(dev), []byte(is))
	}
	if err != nil {
		m.log.Warn("note what a device shares", "folder", id, "device", dev.Short(), "err", err)
	}
}
