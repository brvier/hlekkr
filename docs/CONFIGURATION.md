# Configuration file

`~/.config/hlekkr/config.toml` (`$XDG_CONFIG_HOME/hlekkr/config.toml` when that variable is set),
written by the daemon at its first start with the default values.

Almost everything is changed through `hlekkrctl`, the desktop application or the panel, and the
daemon then rewrites the file: comments are not kept. A few settings exist in this file only; they
are marked "file only" below.

To edit it by hand:

```sh
systemctl --user stop hlekkrd
$EDITOR ~/.config/hlekkr/config.toml
systemctl --user start hlekkrd
```

The daemon reads the file only when it starts. If the file is changed while the daemon runs, the
daemon does not overwrite it: it refuses the changes asked through its API and shows the problem
`config-changed` until it is restarted.

A file that is missing or empty names no folder and no device: nothing is synchronized. On a device
that had some, the problem `config-missing` says so, and nothing is written in place of the file:
put it back and restart the daemon. The files and the state of the device are not touched meanwhile.

An unknown key, a value of the wrong type or a trust level that cannot be read prevents the daemon
from starting, with a message that names it (`journalctl --user -u hlekkrd`).

Durations are written `"30s"`, `"10m"`, `"1h30m"`. Sizes are in bytes. In an address where a device
is called (`public_address`, `addresses`), the port may be left out, 22100 then, or be the name of
its service (`https`), replaced by its number: the other devices may not know that name. An address
that cannot be used is the problem `config-invalid`.

## `[device]`: this device

| Key | Default | Meaning |
|---|---|---|
| `name` | the machine's name | shown on the other devices |
| `listen` | `[":22100"]` | addresses to listen on, `host:port`; `[]`: none, this device only calls the others. File only |
| `hub` | `false` | this device is a hub, reachable from outside ([`HUB.md`](HUB.md)). File only |
| `public_address` | none | `name:port` under which the hub is reached from outside. File only |
| `ddns_command` | none | command run by `/bin/sh` at start, then every `ddns_interval`, to update a dynamic DNS record; it has one minute. File only |
| `ddns_interval` | `"10m"` | time between two runs of it. File only |
| `local_discovery` | `true` | announces this device on the local network and looks for the others there (mDNS). File only |
| `mobile_data_cap` | `0` (none) | phone: bytes exchanged on mobile data per calendar month |

## `[options]`: for the whole daemon, file only

| Key | Default | Meaning |
|---|---|---|
| `rescan_interval` | `"1h"` | time between two complete scans of a folder. Changes are seen as they happen; the scan catches what the system did not report |
| `stale_device_days` | `7` | a device not seen for this many days is a warning |
| `waiting_peer_hours` | `24` | files that wait for a device absent for this many hours are a warning |
| `trash_retention_days` | `365` | how long the trash of the folders keeps what was replaced or deleted, not counting the days when the device is off. An absent value or `0` selects the 365-day default, not "nothing kept" |

## `[[peers]]`: the other devices

Written by the pairing. `trust` is `trusted` or `untrusted`; it is given when the device is paired,
and an untrusted device becomes a trusted one only by being removed and paired again, not by editing
this file: the folder keys and the signed announcements of the group would not follow.

| Key | Meaning |
|---|---|
| `id` | identifier of the device |
| `name` | its name |
| `addresses` | addresses where to call it, `host:port` |
| `trust` | `trusted` or `untrusted` |
| `hub` | it announces itself as a hub |
| `introduced_by` | the device that announced it to this one |
| `restored` | on an untrusted node: a device known through a recovery sheet only |

## `[[folders]]`: the folders

| Key | Default | Meaning |
|---|---|---|
| `id` | | identifier, the same on all the devices: letters, digits, `.`, `_` and `-`, 64 at most. Two that differ by case only are two folders; where the disk ignores case, one of them does not start |
| `label` | the identifier | name shown |
| `path` | | absolute path, or `~/…`. It can hold neither the configuration nor the state of the daemon, nor overlap another folder |
| `type` | `sendreceive` | `sendreceive`, `sendonly`, `receiveonly`; `vault` on an untrusted node, without `path` |
| `devices` | `[]` | identifiers of the devices it is shared with |
| `ignore` | `[]` | names left aside, see below. Also given when the folder is added; file only afterwards |
| `sync_permissions` | `true` | sends and applies the permission bits of the files. A disk that keeps none, such as the shared storage of Android, is recognized and needs no setting. File only |
| `rescan_interval` | that of `[options]` | the same, for this folder. File only |
| `mass_delete_max` | `500` | number of files deleted elsewhere within an hour above which a confirmation is asked, as it is for more than half of the folder (`SPEC.md` §8). File only |
| `paused` | `false` | neither scanned nor synchronized |
| `network` | `any` | phone: `any`, or `wifi-only` for unmetered networks only |
| `mobile_max_file_size` | `0` (none) in the core/API | phone: a larger file waits for an unmetered network, both ways; Android-created and restored folders default to 25 MB |

`[[ignored_folders]]` (`id`, `label`, `device`) lists the folders that another device offers and
that were set aside here; on an untrusted node, the vaults that were removed there.

### Names left aside: `ignore`

```toml
ignore = ["node_modules", "*.tmp", "/build", "photos/raw", "**/cache/*.bin"]
```

- A pattern without `/` is compared with the name of each file and directory, at any depth.
- A pattern with a `/` is compared with the path from the root of the folder. A leading `/` does
  only that: `/build` is the `build` at the root, not the others.
- What is in a directory left aside is left aside with it.
- What happens to what is left aside is not watched: nothing is scanned for a log that is written
  all day, and a large directory of dependencies does not count in the system's limit of watched
  directories.
- `*` is any part of one name, `?` one character, `[a-z]` one of these characters, and `**` any
  number of directories. Upper and lower case differ.
- There is no negation (`!name`) and no comment (`# …`): such a pattern is refused.

These patterns are for this device only: they are not sent to the others. A name left aside here is
neither sent nor received, and whatever was already here under that name stays as it is. To keep a
name out of the group, set the pattern on every device that has it.

Always left aside: the folder's own `.hlekkr/`, the unfinished photos of Android and its trash
(`.pending-…`, `.trashed-…`), and what macOS leaves in folders (`.DS_Store`, `._…`).
