package index

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// What a trusted device notes of the entries an untrusted node holds
// (docs/CRYPTO.md §6.6). The node may hold the same file under several keys
// and cannot tell: only this note says which entries are still the only copy
// of something.

// NodeState is what became of an entry presented by an untrusted node.
type NodeState int

const (
	// NodeRead: opened, and taken into account like the entry of any device.
	NodeRead NodeState = iota
	// NodeUnknownKey: sealed with a key this device lacked when it read it.
	NodeUnknownKey
	// NodeFailed: it did not pass the checks of docs/CRYPTO.md §6.4.
	NodeFailed
	// NodeIgnored: opened, but its key was retired or superseded too long
	// ago, or its content is not acceptable. This device will not take it.
	NodeIgnored
)

// NodeEntry is one entry held by an untrusted node.
type NodeEntry struct {
	FileID, KeyID []byte
	Generation    uint32
	State         NodeState
	Name          string // empty unless the entry was opened
	Version       *pb.Vector
	// Content identifies what the entry holds; empty for a deletion.
	Content []byte
}

// PutNodeEntries notes entries presented by dev.
func (t *Tx) PutNodeEntries(dev identity.DeviceID, entries []NodeEntry) error {
	for _, e := range entries {
		if _, err := t.tx.Exec(`INSERT INTO node_entries(device, file_id, key_id, generation, state, name, version, content)
			VALUES (?,?,?,?,?,?,?,?) ON CONFLICT(device, file_id) DO UPDATE SET key_id=excluded.key_id,
			generation=excluded.generation, state=excluded.state, name=excluded.name, version=excluded.version, content=excluded.content`,
			dev[:], e.FileID, e.KeyID, e.Generation, int(e.State), e.Name, marshalVector(e.Version), append([]byte{}, e.Content...)); err != nil {
			return err
		}
	}
	return nil
}

// NodeRead reports up to which sequence number dev's index was read with
// every entry noted. Not ok: the note is incomplete, what dev holds is not
// known (an index read before this note existed, or whose updates do not say
// what they follow).
func (d *DB) NodeRead(dev identity.DeviceID) (indexID []byte, seq uint64, ok bool, err error) {
	var q, noted int64
	err = d.db.QueryRow(`SELECT index_id, max_sequence, noted FROM remote_state WHERE device=?`, dev[:]).Scan(&indexID, &q, &noted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, false, nil
	}
	return indexID, uint64(q), q == noted, err
}

// RereadNode has the index of dev read again from its start: a key was
// received that opens what could not be, or its entries were not noted. The
// request is kept until the index was read again, whatever happens to the
// connection.
func (d *DB) RereadNode(dev identity.DeviceID) error {
	return d.Update(func(t *Tx) error {
		if _, err := t.tx.Exec(`DELETE FROM node_entries WHERE device=?`, dev[:]); err != nil {
			return err
		}
		_, err := t.tx.Exec(`UPDATE remote_state SET max_sequence=0, noted=0 WHERE device=?`, dev[:])
		return err
	})
}

// NodeUnread counts the entries of dev that this device had no key for when it
// read them.
func (d *DB) NodeUnread(dev identity.DeviceID) (n int, err error) {
	err = d.db.QueryRow(`SELECT COUNT(*) FROM node_entries WHERE device=? AND state=1`, dev[:]).Scan(&n)
	return n, err
}

// NodeLacked reports whether some of those are sealed with the given key.
func (d *DB) NodeLacked(dev identity.DeviceID, generation uint32, keyID []byte) (lacked bool, err error) {
	err = d.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM node_entries WHERE device=? AND state=1 AND key_id=? AND generation=?)`,
		dev[:], keyID, generation).Scan(&lacked)
	return lacked, err
}

func retiredMeta(dev identity.DeviceID) string { return "node-retired:" + dev.String() }

// purgedMeta names the retired keys whose entries were forgotten.
func purgedMeta(dev identity.DeviceID) string { return "node-purged:" + dev.String() }

// RetireNodeKeys records the keys dev declared retired: it no longer holds
// any entry sealed with them, and none is taken from it any more. A file last
// read under one of them is forgotten: dev does not have it, or has it under
// another key, which will be read in its turn.
func (d *DB) RetireNodeKeys(dev identity.DeviceID, keys [][]byte) error {
	known, err := d.NodeRetired(dev)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if len(k) == keyIDSize && !containsID(known, k) {
			known = append(known, k)
		}
	}
	list := bytes.Join(known, nil)
	if purged, err := d.Meta(purgedMeta(dev)); err != nil || bytes.Equal(purged, list) {
		return err
	}
	return d.Update(func(t *Tx) error {
		for _, k := range known {
			if _, err := t.tx.Exec(`DELETE FROM node_entries WHERE device=? AND key_id=?`, dev[:], k); err != nil {
				return err
			}
			const under = ` FROM remote WHERE device=?1 AND name IN (SELECT name FROM sealed WHERE device=?1 AND key_id=?2)`
			if _, err := t.tx.Exec(`INSERT OR IGNORE INTO dirty(name) SELECT name`+under, dev[:], k); err != nil {
				return err
			}
			if _, err := t.tx.Exec(`DELETE`+under, dev[:], k); err != nil {
				return err
			}
		}
		if err := t.setMeta(retiredMeta(dev), list); err != nil {
			return err
		}
		return t.setMeta(purgedMeta(dev), list)
	})
}

// NodeRetired lists the keys dev declared retired.
func (d *DB) NodeRetired(dev identity.DeviceID) ([][]byte, error) {
	b, err := d.Meta(retiredMeta(dev))
	if err != nil {
		return nil, err
	}
	var out [][]byte
	for ; len(b) >= keyIDSize; b = b[keyIDSize:] {
		out = append(out, bytes.Clone(b[:keyIDSize]))
	}
	return out, nil
}

// NodeMayHold reports whether dev may have an entry sealed with key, that
// current has replaced, and so ask for its blocks: it did not retire that key,
// and presented some entry sealed with it, or none yet sealed with current. A
// node presents what it has in the order in which it took it.
func (d *DB) NodeMayHold(dev identity.DeviceID, key, current []byte) (bool, error) {
	retired, err := d.NodeRetired(dev)
	if err != nil || containsID(retired, key) {
		return false, err
	}
	_, _, noted, err := d.NodeRead(dev)
	if err != nil || !noted {
		return true, err
	}
	var held, past bool
	err = d.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM node_entries WHERE device=?1 AND key_id=?2),
		EXISTS (SELECT 1 FROM node_entries WHERE device=?1 AND key_id=?3)`, dev[:], key, current).Scan(&held, &past)
	return held || !past, err
}

// keyIDSize is the size of a folder key identifier (docs/CRYPTO.md §6.1).
const keyIDSize = 16

func containsID(ids [][]byte, id []byte) bool {
	for _, k := range ids {
		if bytes.Equal(k, id) {
			return true
		}
	}
	return false
}

// NodeKey sums up what a node holds under one key, compared with what it
// holds under the current one.
type NodeKey struct {
	ID         []byte
	Generation uint32
	// States counts the entries by what became of them.
	States map[NodeState]int
	// Missing counts the entries that were not opened, or for which the node
	// has no entry at least as recent, for the same path, under the current
	// key. Stuck counts those among them that this device will not take, now
	// that it has looked at them: nothing moves them forward by itself.
	Missing, Stuck int
	// Crossed are entries among the missing ones in conflict with the one
	// under the current key, each followed by that one: this shows only once
	// the device takes both. Deletions are those of files this device has no
	// entry for, and so never sends; the version of the one under the current
	// key, if there is one, is included in theirs. The first ones only.
	Crossed, Deletions []NodeEntry
}

// maxNodeEntries bounds the entries of each list of a NodeKey.
const maxNodeEntries = 1000

// NodeKeys sums up what dev holds under every other key than keep.
func (d *DB) NodeKeys(dev identity.DeviceID, keep []byte) ([]NodeKey, error) {
	var out []NodeKey
	after := []byte{}
	for {
		k := NodeKey{States: map[NodeState]int{}}
		// One step per key, whatever the number of entries.
		err := d.db.QueryRow(`SELECT key_id FROM node_entries WHERE device=? AND key_id>? ORDER BY key_id LIMIT 1`, dev[:], after).Scan(&k.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		after = k.ID
		if bytes.Equal(k.ID, keep) {
			continue
		}
		if err := d.nodeStates(dev, &k); err != nil {
			return nil, err
		}
		k.Missing = k.States[NodeUnknownKey] + k.States[NodeFailed]
		k.Stuck = k.States[NodeFailed]
		if err := d.nodeMissing(dev, keep, &k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
}

func (d *DB) nodeStates(dev identity.DeviceID, k *NodeKey) error {
	rows, err := d.db.Query(`SELECT state, COUNT(*), MAX(generation) FROM node_entries WHERE device=? AND key_id=? GROUP BY state`, dev[:], k.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var state, n int
		var gen uint32
		if err := rows.Scan(&state, &n, &gen); err != nil {
			return err
		}
		k.States[NodeState(state)] = n
		k.Generation = max(k.Generation, gen)
	}
	return rows.Err()
}

// nodeMissing adds to k the opened entries not found again under keep. The
// usual case, the same entry sealed again, is settled by the database.
func (d *DB) nodeMissing(dev identity.DeviceID, keep []byte, k *NodeKey) error {
	// idle: this device is not about to take anything under this name. What it
	// has tells then whether it will: here is its entry, and retained the one
	// it kept of two that are in conflict.
	rows, err := d.db.Query(`SELECT name, state, version, content, now, now_content, idle,
			CASE WHEN idle THEN (SELECT fi FROM local WHERE name=m.name) END,
			CASE WHEN idle AND now IS NOT NULL THEN (SELECT fi FROM remote WHERE device=?3 AND name=m.name) END
		FROM (SELECT o.name, o.state, o.version, o.content, n.version AS now, n.content AS now_content,
				NOT EXISTS (SELECT 1 FROM need WHERE name=o.name) AND NOT EXISTS (SELECT 1 FROM dirty WHERE name=o.name) AS idle
			FROM node_entries o
			LEFT JOIN node_entries n ON n.device=o.device AND n.key_id=?1 AND n.name=o.name AND n.state=?2
			WHERE o.device=?3 AND o.key_id=?4 AND o.name<>'' AND o.state<>?5
				AND (n.version IS NULL OR n.version<>o.version OR n.content<>o.content)) m
		ORDER BY name`,
		keep, int(NodeRead), dev[:], k.ID, int(NodeFailed))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var state int
		var idle bool
		var old, now, content, here, retained []byte
		e := NodeEntry{KeyID: k.ID, Generation: k.Generation, Version: &pb.Vector{}}
		if err := rows.Scan(&e.Name, &state, &old, &e.Content, &now, &content, &idle, &here, &retained); err != nil {
			return err
		}
		e.State = NodeState(state)
		if err := proto.Unmarshal(old, e.Version); err != nil {
			return fmt.Errorf("index: corrupt version: %w", err)
		}
		var other *NodeEntry // the one under the current key, in conflict
		if now != nil {
			n := &pb.Vector{}
			if err := proto.Unmarshal(now, n); err != nil {
				return fmt.Errorf("index: corrupt version: %w", err)
			}
			order := Compare(e.Version, n)
			if order == Lesser || (order == Equal && bytes.Equal(e.Content, content)) {
				continue
			}
			if order != Greater {
				other = &NodeEntry{KeyID: keep, Name: e.Name, Version: n, Content: content}
			}
		}
		k.Missing++
		deleted := len(e.Content) == 0 && (other == nil || len(content) == 0)
		switch {
		case e.State == NodeIgnored:
			k.Stuck++
			continue
		case idle && here == nil && deleted:
			if len(k.Deletions) < maxNodeEntries {
				if other != nil {
					e.Version = Merge(e.Version, other.Version)
				}
				k.Deletions = append(k.Deletions, e)
			}
			continue
		case !idle && other == nil:
			continue
		}
		wanted := e.Version
		if other != nil {
			if len(k.Crossed) < maxNodeEntries {
				k.Crossed = append(k.Crossed, e, *other)
			}
			if retained == nil {
				continue
			}
			// The other one is read once this device has dealt with it.
			if wanted, _, err = versionOf(retained); err != nil {
				return err
			}
		}
		v, valid, err := versionOf(here)
		if err != nil {
			return err
		}
		if order := Compare(v, wanted); here == nil || !valid || order != Equal && order != Greater {
			k.Stuck++
		}
	}
	return rows.Err()
}

// versionOf reads the version of an encoded entry, and whether it is valid,
// without the list of its blocks: that of a large file is most of its entry.
func versionOf(entry []byte) (v *pb.Vector, valid bool, err error) {
	const version, invalid = 7, 12 // fields of FileInfo
	v, valid = &pb.Vector{}, true
	for len(entry) > 0 {
		field, typ, n := protowire.ConsumeTag(entry)
		if n < 0 {
			return nil, false, fmt.Errorf("index: corrupt entry: %w", protowire.ParseError(n))
		}
		entry = entry[n:]
		if n = protowire.ConsumeFieldValue(field, typ, entry); n < 0 {
			return nil, false, fmt.Errorf("index: corrupt entry: %w", protowire.ParseError(n))
		}
		switch {
		case field == version && typ == protowire.BytesType:
			b, _ := protowire.ConsumeBytes(entry)
			if err := proto.Unmarshal(b, v); err != nil {
				return nil, false, fmt.Errorf("index: corrupt version: %w", err)
			}
		case field == invalid && typ == protowire.VarintType:
			set, _ := protowire.ConsumeVarint(entry)
			valid = set == 0
		}
		entry = entry[n:]
	}
	return v, valid, nil
}

// Unsent is a local entry that could not be sent to a device: its content
// could not be read to be sealed, or it does not fit in a message.
type Unsent struct {
	Name, Reason string
	Since        time.Time
}

// SetUnsent records why an entry was not sent to dev; an empty reason
// forgets it. It outlives the connection, and the share of the folder: the
// entries that follow are sent, and the device will ask for what comes after
// them.
func (d *DB) SetUnsent(dev identity.DeviceID, name, reason string, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if reason == "" {
		_, err := d.db.Exec(`DELETE FROM unsent WHERE device=? AND name=?`, dev[:], name)
		return err
	}
	_, err := d.db.Exec(`INSERT INTO unsent(device, name, reason, since) VALUES (?,?,?,?)
		ON CONFLICT(device, name) DO UPDATE SET reason=excluded.reason`, dev[:], name, reason, now.Unix())
	return err
}

// SendAgain gives the local entries of these files a new number: a device gets
// them again whatever it already received.
func (d *DB) SendAgain(names ...string) error {
	return d.Update(func(t *Tx) error {
		for _, name := range names {
			if err := t.sendAgain(name); err != nil {
				return err
			}
		}
		return nil
	})
}

func (t *Tx) sendAgain(name string) error {
	var b []byte
	var ctime int64
	err := t.tx.QueryRow(`SELECT fi, ctime FROM local WHERE name=?`, name).Scan(&b, &ctime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	fi, err := unmarshal(b)
	if err != nil {
		return err
	}
	return t.PutLocalCtime(fi, ctime)
}

// Sent tells what dev may lack of the index it is sent. Every entry of the
// index IndexID that it was not sent is noted (SetUnsent), as far as files of
// up to Limit bytes go (0: all of them). Of another index, nothing is known:
// an earlier version sent it, which made no note.
type Sent struct {
	IndexID []byte
	Limit   int64
}

func sentMeta(dev identity.DeviceID) string { return "node-sent:" + dev.String() }

// SentTo returns what is known of the index dev is sent.
func (d *DB) SentTo(dev identity.DeviceID) (Sent, error) {
	b, err := d.Meta(sentMeta(dev))
	if err != nil || len(b) < 8 {
		return Sent{}, err
	}
	return Sent{IndexID: b[8:], Limit: int64(binary.BigEndian.Uint64(b))}, nil
}

// SetSentTo records it.
func (d *DB) SetSentTo(dev identity.DeviceID, s Sent) error {
	if known, err := d.SentTo(dev); err != nil || bytes.Equal(known.IndexID, s.IndexID) && known.Limit == s.Limit {
		return err
	}
	return d.SetMeta(sentMeta(dev), append(binary.BigEndian.AppendUint64(nil, uint64(s.Limit)), s.IndexID...))
}

// Lacking are local entries a node may never have been sent, a page at a time.
type Lacking struct {
	Names []string
	// Next is the number to go on from; 0 after the last page.
	Next uint64
}

// NodeLacks looks among the local entries numbered above after and up to last
// for those dev has no entry for, under the key keep and at least as recent.
// Those that are noted as unsent, or invalid, are not lacking; nor are the ones
// that want leaves out. dev must have been read to its end (NodeRead). One page
// covers up to limit entries, fewer when many are large.
func (d *DB) NodeLacks(dev identity.DeviceID, keep []byte, after, last uint64, limit int, want func(*pb.FileInfo) bool) (l Lacking, err error) {
	rows, err := d.db.Query(`SELECT l.sequence, l.fi, n.version FROM local l
		LEFT JOIN node_entries n ON n.device=?1 AND n.key_id=?2 AND n.name=l.name AND n.state=?3
		WHERE l.sequence>?4 AND l.sequence<=?5 AND l.name NOT IN (SELECT name FROM unsent WHERE device=?1)
		ORDER BY l.sequence LIMIT ?6`, dev[:], keep, int(NodeRead), int64(after), int64(last), limit)
	if err != nil {
		return l, err
	}
	defer rows.Close()
	n, size := 0, 0
	for ; rows.Next(); n++ {
		var seq int64
		var b, held []byte
		if err := rows.Scan(&seq, &b, &held); err != nil {
			return l, err
		}
		l.Next = uint64(seq)
		fi, err := unmarshal(b)
		if err != nil {
			return l, err
		}
		if fi.Invalid || !want(fi) {
			continue
		}
		if held != nil {
			v := &pb.Vector{}
			if err := proto.Unmarshal(held, v); err != nil {
				return l, fmt.Errorf("index: corrupt version: %w", err)
			}
			if Compare(fi.Version, v) != Greater {
				continue
			}
		}
		l.Names = append(l.Names, fi.Name)
		if size += len(b); size > pageBytes {
			return l, nil
		}
	}
	if n < limit {
		l.Next = 0
	}
	return l, rows.Err()
}

// Unrecorded lists, by name, the local files numbered up to seq that have a
// block whose encrypted ID under a key is not recorded: up to limit names
// after the given one.
func (d *DB) Unrecorded(keyID []byte, seq uint64, after string, limit int) ([]string, error) {
	return scanNames(d.db.Query(`SELECT DISTINCT b.name FROM blockmap b JOIN local l ON l.name=b.name
		WHERE b.name > ? AND l.sequence <= ?
		AND NOT EXISTS (SELECT 1 FROM vault_blocks v WHERE v.key_id=? AND v.hash=b.hash)
		ORDER BY b.name LIMIT ?`, after, int64(seq), keyID, limit))
}

// LastSendable is the highest sequence number among the local entries that
// dev will be sent.
func (d *DB) LastSendable(dev identity.DeviceID) (uint64, error) {
	var seq int64
	err := d.db.QueryRow(`SELECT sequence FROM local WHERE name NOT IN (SELECT name FROM unsent WHERE device=?)
		ORDER BY sequence DESC LIMIT 1`, dev[:]).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return uint64(seq), err
}

// UnsentTo lists the entries that could not be sent to dev, by name.
func (d *DB) UnsentTo(dev identity.DeviceID) ([]Unsent, error) {
	return d.unsent(`SELECT name, reason, since FROM unsent WHERE device=? ORDER BY name`, dev[:])
}

// Unsent lists up to limit entries that could not be sent to one of these
// devices, by name.
func (d *DB) Unsent(devices []identity.DeviceID, limit int) ([]Unsent, error) {
	args := make([]any, 0, len(devices)+1)
	for _, dev := range devices {
		args = append(args, dev[:])
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(devices)), ",")
	return d.unsent(`SELECT name, reason, MIN(since) FROM unsent WHERE device IN (`+marks+`) GROUP BY name ORDER BY name LIMIT ?`, append(args, limit)...)
}

func (d *DB) unsent(query string, args ...any) ([]Unsent, error) {
	rows, err := d.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Unsent
	for rows.Next() {
		var u Unsent
		var since int64
		if err := rows.Scan(&u.Name, &u.Reason, &since); err != nil {
			return nil, err
		}
		u.Since = time.Unix(since, 0)
		out = append(out, u)
	}
	return out, rows.Err()
}
