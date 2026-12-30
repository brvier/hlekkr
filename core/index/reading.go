package index

import (
	"database/sql"
	"slices"
	"strings"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// Changes counts what was written since the database was opened: what was read
// of it still holds while the count is the same.
func (d *DB) Changes() (int64, error) {
	var n int64
	err := d.db.QueryRow(`SELECT total_changes()`).Scan(&n)
	return n, err
}

// NeededEntry is a needed name with its local entry (nil if none) and the
// remote ones.
type NeededEntry struct {
	Name    string
	Local   *pb.FileInfo
	Remotes []RemoteEntry
}

// NeedPage returns up to limit needed names after `after`, in name order,
// with their local entry and every remote one. Left aside: the deletions, and
// what none of devices announced.
func (d *DB) NeedPage(devices []identity.DeviceID, after string, limit int) ([]NeededEntry, error) {
	if len(devices) == 0 {
		return nil, nil
	}
	in, args := deviceList(devices)
	args = slices.Concat([]any{after}, args, []any{limit})
	return scanNeeded(d.db.Query(`SELECT n.name, l.fi, r.device, r.fi,
			EXISTS(SELECT 1 FROM sealed s WHERE s.device=r.device AND s.name=r.name) FROM
		(SELECT name FROM need WHERE deletion=0 AND name > ? AND
			EXISTS (SELECT 1 FROM remote WHERE device IN `+in+` AND name=need.name)
			ORDER BY name LIMIT ?) n
		JOIN remote r ON r.name = n.name
		LEFT JOIN local l ON l.name = n.name
		ORDER BY n.name, r.device`, args...))
}

// deviceList is the list of devices for an IN condition, and its arguments.
func deviceList(devices []identity.DeviceID) (in string, args []any) {
	for _, dev := range devices {
		args = append(args, dev[:])
	}
	return "(?" + strings.Repeat(",?", len(devices)-1) + ")", args
}

// scanNeeded reads rows of a name, its local entry if any, a device if any,
// the entry of this device and whether it is sealed, ordered by name.
func scanNeeded(rows *sql.Rows, err error) ([]NeededEntry, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NeededEntry
	for rows.Next() {
		var name string
		var lb, dev, rb []byte
		var sealed bool
		if err := rows.Scan(&name, &lb, &dev, &rb, &sealed); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Name != name {
			e := NeededEntry{Name: name}
			if lb != nil {
				if e.Local, err = unmarshal(lb); err != nil {
					return nil, err
				}
			}
			out = append(out, e)
		}
		if dev == nil {
			continue
		}
		id, err := identity.DeviceIDFromBytes(dev)
		if err != nil {
			return nil, err
		}
		fi, err := unmarshal(rb)
		if err != nil {
			return nil, err
		}
		last := &out[len(out)-1]
		last.Remotes = append(last.Remotes, RemoteEntry{Device: id, File: fi, Sealed: sealed})
	}
	return out, rows.Err()
}
