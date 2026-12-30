# Local API

The daemon exposes an HTTP/JSON API on a Unix socket, `$XDG_RUNTIME_DIR/hlekkr.sock` when that
variable is set, and otherwise `~/.local/state/hlekkr/hlekkr.sock`. The fallback never uses a shared
temporary directory, and the socket's parent directory must belong to the user and not be writable
by group or other users. The socket has permissions `0600`: only the user who runs the daemon has
access to it. There is no further authentication; no API listens on the network. When the socket
cannot be opened, the daemon synchronizes without it, writes the reason in its log and tries again
every minute.

`hlekkrctl` is its client, and `hlekkrctl --json …` prints the responses as they are. The
Omarchy panel uses it this way; the Android app calls the same routes through `mobile.Call`
without going through a socket.

```sh
curl --unix-socket "${XDG_RUNTIME_DIR:-$HOME/.local/state/hlekkr}/hlekkr.sock" http://x/status
```

On failure, the response has a 4xx or 5xx code and the body `{"error": "…"}`:

| Code | Case |
|---|---|
| 400 | invalid body or parameter, body that is not UTF-8, new folder whose path does not exist and holds U+FFFD (the sign of a name that was not UTF-8), request refused (folder already configured, order given to a paused folder, pairing token refused by the other device) |
| 404 | unknown request, folder, device or conflict copy |
| 500 | internal error (writing the configuration, the keys, or an answer) |
| 503 | what is asked needs a folder that is being opened, or started again after a change of its settings: the same request may succeed in a moment |

A refused request changes nothing, but for a restoration that stops halfway: the folders added by
then stay, and the same sheet does the rest. A change of a folder that is accepted is saved; the
folder starts again with it as soon as what it was doing has ended, and the answer waits for that
for 10 s at most. In a path, an identifier is percent-encoded. A list without elements is `[]`,
never `null` or absent.

## Status

| Route | Response |
|---|---|
| `GET /status` | overall state: `state` (`ok`, `syncing`, `warning`, `error`), `deviceId`, `name`, `version`, `api` (see below), `started` (when this daemon started: the pairing codes made before are worth nothing any more), the numbers of `folders`, of known `devices` and of those `connected`, `problems`, `offered` (folders offered by a peer and absent here: `id`, `label`, `device`, and the `time` of the offer), `ignored` (offered folders set aside: `id`, `label`, `device`; D45), `listen`, `refusedConnections` (connections closed before the handshake by the per-address limit), `network` on a phone (last reported network: `unmetered`, `metered` or `none`) with `mobileData` (mobile data for the month: `month`, `used` in bytes, `cap`, `capReached`), `untrusted` when the group takes this device for an untrusted node (`ignored` then lists the vaults removed there), and `hub` for a hub or if `ddns_command` is configured (see below) |
| `GET /folders` | list of folders (see below) |
| `GET /folders/{id}` | one folder |
| `GET /devices` | list of devices: `id`, `name`, `trust`, `hub`, `addresses`, `connected`, `address` and `since` (from where and since when it is connected), `lastSeen`, `seenVia` (`at`, `device`, `name`: the latest sign through another device, when not connected and more recent than `lastSeen`, D64), `problem`, `introducedBy` |
| `GET /events?since=N&follow=1` | events, one JSON line per event (`application/x-ndjson`); with `follow`, the connection stays open and an empty line is sent every 30 s |

`api` is `1`, and absent from a daemon of version 0.14.4 or before, which an update leaves running
until it is restarted. It goes up when a request starts to say something that an older daemon would
ignore while it answers `ok`. Look at it before a request that relies on one of these:

| `api` | What the daemon takes into account since |
|---|---|
| 1 | the `count` of `POST /folders/{id}/confirm-deletions` (before, all that waits is applied); what is left out of `POST /devices` for a known device, which keeps it (before, it is lost, and the device becomes trusted) |

`hub`: `hub`, `publicAddress`, `selfTest` and `selfTestOk` (last self-test, last successful one),
`selfTestError`, `lastExternal` (when a known device was last connected from a non-local
address: now, as long as one is), `ddns`, `ddnsOk`, `ddnsError` (`docs/HUB.md`).

A folder contains its configuration (`id`, `label`, `path`, `type`, `devices`, `paused`,
`network`: `any` or `wifi-only`, `mobileMaxFileSize`: maximum size per file on mobile data, in
bytes, 0 for none), its state (`state`, `localFiles`, `localDirectories`, `localBytes`, `needFiles`,
`needBytes`, `needDeletions`, `pendingDeletions`, `conflicts`, `lastScan`, `lastSync`), `errors`
(the files in error: `name`, `message`, and `time`, when it began), `receiveOnlyChanges` (changes
made here in a `receiveonly` folder, which are not sent: up to date, it can differ from the others),
`sequence` (number of the last change in the index of the folder), `waiting`
(items expected from each absent device, or held back by size for files that are too large),
`undelivered` (the other way: the files that each device it is not exchanged with now has not in
their present version, and would take), `nowhere` (files that no other device has, as in
`GET /folders/{id}/backup`), `originalsGone` (the `conflicts` whose original does not exist any more,
see Problems),
`waitingNetwork` (the current network forbids this folder: it exchanges nothing), `sizeLimit`
(maximum size in effect here, on mobile data), `heldFiles` (files that the last receive left for
another network, because of this limit or that of the device that has them), `keyGeneration`
(0 as long as no key is known), `unwatched` (why some changes made here are not noticed as they
happen) and the progress information: `lastProgress` (when something was last received, or nothing
was left to receive), `lastPull` (the end of the last reception), and how many items that one
applied, put off or failed on (`lastPullApplied`, `lastPullDeferred`, `lastPullFailed`). A folder
that cannot be opened or read keeps its configuration, with the `state` `error` and the reason in
`error`; `rootMissing` tells that its root is not there (`root-missing`). One that is being opened,
or started again after a change of its settings, is `scanning`, with what was last known of it.

`state` is `scanning`, `syncing`, `idle` or `error`. A folder is `syncing` while something it needs
can come now: a deletion to apply, or a file that a connected device has and may give. What waits
for an absent device, another network, a confirmation or the end of a pause leaves it `idle`, with
what it needs still counted in `needFiles` and `waiting`.

`undelivered` and `nowhere` are counted from the whole index. On a folder of thousands of files,
they are counted apart from the requests and for a fiftieth of the time at most: they come a little
after a change. They are absent just after the daemon starts.

Untrusted node (`docs/CRYPTO.md` §6):

- on a trusted device, `nodes` lists the untrusted nodes that keep the folder: `device`,
  `tampered` (tampering detected), `lastTamper`, `lastTamperAt`, `unreadable` (entries sealed
  with a key absent here), `keyRetired` (the node refuses the current key), `purgeBlocked`
  (entries that exist only under an older key: neither they nor that key are forgotten), `error`
  (why nothing more is sent to it for now);
- on the node, a vault has `type` `vault`, its state directory as path, and `vault`: `entries`
  (deletions included), `deleted`, `blocks`, `bytes`, `needed`, `neededBytes`, `damaged` (blocks
  that the disk of the node lost or altered, `vault-block-corrupt`). There, `localFiles` counts the
  entries that are not deletions.

### Problems

Each problem has `level` (`warning` or `error`), `kind`, `message`, and depending on the case
`folder`, `name`, `device`, `since` and `action` (what resolves it).

The action `give-up-node` means "wait no more for this node". It is a loss to agree to, not a
warning to clear: an interface asks first, and one that does not know this value offers nothing. The
request is `POST /problems/dismiss` with the `kind` and the `device`.

Of the files in error of a folder, and of its conflicts, about fifty are listed, in the order of
their names. An entry of the same `kind` and `folder`, without `name` nor `action`, then stands for
the others: `more` is their number. The `errors` and the `conflicts` of the folder have them all.
The same problems always come in the same order.

A `conflict` has `originalGone` when the original of the copy (`name`) does not exist any more: the
copy is the only version left, `original` is refused, and `conflict` is the only answer worth
offering. An original that is still to come from another device is not gone. The `originalsGone` of
the folder lists the same copies. Only the conflicts that the problems name are looked at. Nothing
is said of the others, nor of those of another device, nor by a daemon of version 0.14.4: an
interface then offers every answer.

The problems of this device come first, then those that the other devices reported
(`DECISIONS.md` D38). The latter also have `source` (the device that has the problem),
`sourceName` and `reported` (the time of its list); they count in `state`. Of their actions, only
`dismiss` remains: it goes through `POST /problems/dismiss` with `source`. A problem about this
very device is not repeated (but for its clock), nor is a problem already present that concerns a
device, or a conflict or a recovery sheet. The last list of a device that is away may tell of a
conflict, a recovery sheet or a folder key to renew: it is left out once settled on this device.

| `kind` | Meaning | `action` |
|---|---|---|
| `root-missing` | the folder root no longer exists (disk not mounted?), or the directory in its place is another one (`message` says which); nothing is propagated, and the folder resumes on its own once the right one is back. A paused folder does not look for its disk | `rescan` |
| `no-file-access` | on a phone: the permission to see every file was withdrawn, and Android hides without an error those of the other apps; the folder is neither scanned nor received until it is given back | none (the folder resumes on its own) |
| `folder-error` | the folder cannot be opened (its path is the one of a file), scanned or written, one of its exclusion patterns cannot be used, or its index cannot be written (full disk), including with what the other devices announce, or its disk no longer answers (a network share whose server is off). It lasts as long as its cause: the folder is tried again on its own, less and less often (10 s, then up to 5 min), and at once on a rescan. With a `device`, an untrusted node: nothing more is sent to it, because what is encrypted for it cannot be recorded here | none |
| `mass-deletion` | deletions awaiting confirmation: over 500 files within an hour, over half of the folder when that makes three or more, or all of it (`SPEC.md` §8) | `confirm-deletions` |
| `file-error` | a file can be neither read nor written | none |
| `conflict` | conflict copy present | `resolve-conflict` |
| `waiting-peer` | changes are waiting for a device absent for more than `waiting_peer_hours`: to come from it, or to go to it when no other device has them. The latter are said of one device, the last one seen of those that would take them, and only while none of these is connected; what an absent device lacks and another one has is only in `undelivered` | none |
| `stale-device` | device not seen for more than `stale_device_days`, here or by a trusted device (D64) | none |
| `protocol-incompatible` | the device speaks an incompatible protocol version | none |
| `stalled` | items that a connected device can give, or deletions to apply, have made no progress for 10 min: no item applied, no block received | none |
| `untrusted-statement` | an announcement or a revocation signed by an untrusted device was ignored | `dismiss` |
| `key-rotation-needed` | a trusted device that knew the folder key was revoked | `rotate-key` |
| `self-revoked` | a group member (`device`) revoked this device, which is out of the group; gone when a member takes it back. Until then a device removed here stays in the group, unless it is that member: the problem says so, and comes back for it if it was dismissed. When it joins another group, it leaves the former one: the problem then has no `device`, and says with which ones nothing is shared any more | `dismiss` |
| `hub-unreachable` | the hub cannot be found at its public address (two failed self-tests) and no device has been connected to it from outside for an hour | none |
| `ddns-failed` | the dynamic DNS command failed twice in a row | none |
| `vault-tampered` | an untrusted node presented an entry or a block that was altered, swapped, replayed or forged; nothing was applied (level `error`) | `dismiss` |
| `vault-block-corrupt` | on the node: encrypted blocks are missing from its disk or no longer match their identifier (damaged disk?); they are not served, and asked again of the devices that have the files, until none is left (level `error`) | none |
| `vault-key-retired` | the node refuses the current key of this device: a more recent key exists, to be received from a trusted device over a direct connection | none |
| `vault-unreadable` | entries of the node are sealed with a key that this device does not have | none |
| `no-recovery-sheet` | a node keeps this folder, but no recovery sheet covers its current key, or the one that does lists none of the nodes that keep the folder now | `recovery-sheet` |
| `sheet-not-received` | a recovery sheet covers this folder, but none of the nodes that keep it has received its record: the sheet opens nothing until one of them has met a device that has it. Told of the latest sheet, and a minute after it is made when one of these nodes is connected | none |
| `restore-pending` | restore started: this node has not yet accepted this device. Once it is given up, the files that it alone keeps do not come back unless the sheet is presented again | `give-up-node`, on the device that restores only |
| `mobile-data-cap` | monthly mobile data cap reached, on mobile data: nothing more is exchanged before the next month or an unmetered network | none |
| `watch-unavailable` | the changes made to the folder's files are not all noticed as they happen (limit of watched directories reached, `fs.inotify.max_user_watches`, where excluded directories do not count, or watching impossible): only the periodic rescan sees the others. Tried again every 5 minutes, and at each rescan | none |
| `share-one-sided` | a device this folder is shared with does not share it back, or one shares it that it is not shared with here: nothing is exchanged with it. It goes by what the device last said since this one started, and stays while the device is away; a device that is away has yet to answer for a folder shared with it since it left. Goes away once the folder is shared on both sides (`POST /folders/{id}/devices`). For an untrusted node that said that it does not keep the folder, even before this device started: the folder was removed there, where it is to be added again, or the node no longer knows this device, restored from a recovery sheet that opens nothing any more, and is to be adopted again (`docs/UNTRUSTED-NODE.md`). Also for a trusted device that only has the vault it kept as an untrusted node: the folder is to be removed there, then accepted again | none |
| `folder-in-clear` | `device` is an untrusted node, and has this folder in clear since it was a trusted device: nothing is exchanged with it, and it does not count among the nodes that keep the folder. Goes away once the folder is removed there, which makes the node keep it encrypted. Shown on the node as well, with its own identifier in `device` | none |
| `vault-purge-blocked` | after a key change, entries of the node exist only under an older key, and this device does not take them: they are altered, came more than seven days after it got the new key, or are files it does not take, or not in that version (excluded, changed here in a receive-only folder, changed or deleted elsewhere in a send-only one). The node keeps them, and that key still opens them. Files on their way are not counted | none |
| `config-missing` | `config.toml` was missing or empty when the daemon started, although its state shows other devices or folders: nothing is synchronized any more, and nothing is written in its place. `message` has its path and what it named. Put it back and restart the daemon, or declare the folders and the devices again: the problem goes away with the first one (level `error`) | none |
| `config-changed` | `config.toml` was changed while the daemon runs: the daemon no longer writes to it, so as not to lose that change, and refuses what would change it; restart the daemon | none |
| `config-invalid` | a setting of `config.toml` cannot be used as it is written; `message` says which, and the value used in its place | none |
| `new-identity` | the state directory had no identity although the configuration names devices: this device has a new one, which they do not know | `dismiss` |
| `state-unreadable` | a file of the state directory could not be read; it is set aside under the name given in `name` (`….bad`), and what it held is forgotten. The other devices tell again who is in the group (`group.json`) | `dismiss` |
| `save-failed` | the file named in `name` (`config.toml`, `group.json` or `state.json`) cannot be written, on a full disk for example: what was decided since, such as the removal of a device, is in effect but a restart would undo it. It is written again every five minutes, and the problem goes away once that works (level `error`) | none |
| `revocation-conflict` | two devices of the group, `device` and `other`, revoked each other: both are out until one is paired again with a device that is still in | `dismiss` |
| `revocation-kept` | the device that was just removed had revoked this one, which stays out: pair it again if it was not meant to be | `dismiss` |
| `clock-skew` | the clock of `device` is more than five minutes ahead of this one's, or of the clock of `source`: one of the two is wrong, and dates, conflicts and announcements depend on them | none |
| `trust-mismatch` | a pairing or an announcement of the group gives a device another trust level than the one it has here, which stands | `dismiss` |
| `folder-key-missing` | this device lacks a key of the folder: it has none while an untrusted node should keep it (nothing is sent there), or the one that `device` sent cannot be saved, and is not used until it is | `rotate-key` in the first case |
| `problems-truncated` | only from another device: its list exceeded 200 problems (50 for an untrusted node); `message` and `more` give the number omitted | none |

## Folders

| Route | Body | Effect |
|---|---|---|
| `POST /folders` | `{"id", "path", "label"?, "type"?, "devices"?, "ignore"?, "network"?, "mobileMaxFileSize"?}` | adds a folder; for an offered folder, even an ignored one, `devices` and `label` are taken from the offer. `ignore` lists exclusion patterns (`SPEC.md` §7). Refused, and then nothing is left of it, when the path holds the identity or the configuration of this device, overlaps another folder, is not a directory, cannot be opened or is on a disk that does not answer, when an exclusion pattern cannot be used, and for the type `vault` on a trusted device. On an untrusted node, `{"id", "type": "vault"}` takes back a vault that was removed there, with the entries and blocks it had |
| `POST /offered/{id}/ignore` | none | stops offering this folder here, including after a restart (`ignored_folders` in the configuration), nor does an untrusted node keep it by itself; `POST /folders` still accepts it |
| `DELETE /folders/{id}` | none | stops syncing; the files remain. While its disk does not answer, the folder cannot be added again: what was at work on it has not ended. Added again later, the folder merges with those of the other devices: what was deleted from it in between comes back. A vault that is removed on an untrusted node is also added to `ignored_folders`, and the answer has `"ignored": true`: the node does not take it back by itself |
| `POST /folders/{id}/rescan` | none | immediate rescan, even while the folder receives files (the reception goes on afterwards). A folder that could not be opened is tried again first: the response is the reason if it still cannot be. Refused for a paused folder |
| `POST /folders/{id}/confirm-deletions` | none or `{"count"?}` | applies the pending mass deletion, and no other one: deletions that come before it is applied make a new confirmation necessary. Refused when none is pending, when more deletions are pending than `count`, the number the user was shown, or for a paused folder |
| `POST /folders/{id}/pause`, `…/resume` | none | pauses or resumes |
| `POST /folders/{id}/devices` | `{"device"}` | shares the folder with a device |
| `DELETE /folders/{id}/devices/{device}` | none | removes the share |
| `POST /folders/{id}/rotate-key` | none | creates a new key generation, sends it to the trusted devices and seals everything again for the nodes; responds `{"generation"}` |
| `POST /folders/{id}/network` | `{"network"?, "mobileMaxFileSize"?}` | network policy: `any` (default) or `wifi-only`, and maximum size per file on mobile data (bytes, 0: none). Without `network` but with `mobileMaxFileSize`, the policy does not change; if one is refused, neither is applied |
| `GET /folders/{id}/conflicts` | none | conflict copies of the folder: `name` (the copy), `original`, `size`, `modified`, `by` (device that wrote the losing version, read from the copy's name), `originalExists`, `originalSize`, `originalModified`, `originalBy`, `originalGone` (it does not exist any more; with neither this one nor `originalExists`, it is still to come from another device) |
| `GET /folders/{id}/files?after=NEXT&limit=N&sort=recent&only=nowhere` | none | local files in name order, or with `sort=recent` by the date of their last change, the latest first; `only=nowhere` keeps the files no other device has, trusted or not. `limit` is 200 by default, 1,000 at most; `after` is the `next` of the previous page (in name order, any name will do). Another `sort` or `only` is refused. Responds `{"files", "next"?}`; each file has `name`, `size`, `modified`, `trusted` and `untrusted`: the trusted devices and the untrusted nodes that have announced exactly this content for it, in this version or a newer one |
| `GET /folders/{id}/backup` | none | backup summary: `files`, `bytes`, `onTrusted` (on at least one trusted device), `onNodesOnly` (on untrusted nodes only), `nowhere` and `nowhereBytes` (nowhere else) |

The copy count is based on the received indexes: a copy announced by a device that is now
disconnected still counts, a copy being transferred does not count yet. A device that last said it
does not have the folder, or no longer shares it with this one, does not count, whatever it
announced before. Nor does what an untrusted node kept under a folder key that it has retired since:
the node erased it, and what replaced it counts once this device can read it.

A folder of type `vault` (vault of an untrusted node, without `path`) is created by itself when
a trusted device shares one with a node that knows it is untrusted; removing it keeps its
entries and its blocks.

## Recovery sheet and restore

| Route | Body | Effect |
|---|---|---|
| `POST /recovery-sheet` | none | on a trusted device: new sheet for the folders kept by an untrusted node. Responds `{"text", "qr"?: {"size", "rows"}, "folders", "nodes", "connected", "created"}`; there is no `qr` for a text too long for one; `connected`: those of the `nodes` that receive its record at once, without which the sheet opens nothing (`sheet-not-received`). The secret is kept nowhere except on the sheet. 500 when the record cannot be written: there is then no sheet |
| `POST /restore` | `{"sheet", "dir"}` | restores each folder of the sheet into `dir/<label>` (`<label> (2)` for a second folder of the same name, `folder-N` for a label that cannot name a directory, D72; on a phone, the characters its storage refuses in a name become `_`), which must be empty or absent, from the nodes of the sheet. Responds `{"folders": {id: path}, "present"?, "nodes", "warnings"?}`; the files arrive afterwards. `present`: the folders of the sheet already on this device, which stay where they are; the same sheet can thus be used again. `warnings`: `sheet-corrected` (one character of the text was wrong, and was put right) or `sheet-unchecked` (a sheet of version 0.14.4 or before, without a checksum: a wrong character in a key goes unnoticed). Refused on an untrusted node |

## Conflicts and warnings

| Route | Body | Effect |
|---|---|---|
| `POST /conflicts/resolve` | `{"folder", "name", "keep"}` | `name` is the conflict copy; `keep` is `original`, `conflict` or `both`. What is discarded goes to the trash; `both` renames the copy without the conflict marker. Responds `{"kept"}` |
| `POST /problems/dismiss` | `{"kind", "folder"?, "device"?, "source"?}` | clears the already read warnings of this kind; responds `{"removed"}`. With `source`, those of that device: the request is forwarded to it, directly or through a connected trusted device (error if there is no path), and they disappear here at once. For `restore-pending`, gives up the node `device`; without `device`, the only node waited for, and refused when there are several; refused with the `source` of another device |

## Devices and pairing

| Route | Body | Effect |
|---|---|---|
| `POST /devices` | `{"id", "name"?, "addresses"?, "trust"?}` | declares a device by hand (`trust`: `trusted` by default; for one that is missing here and that the group still announces, as after the loss of `config.toml`, the level of the group, and another one is refused). For a device that is already known, changes the name and the addresses given, and nothing else; another `trust` than its own is refused, and so is a device that was removed from the group: both take a new pairing |
| `DELETE /devices/{id}` | none | removes the device: it is cut off at once, and the signed revocation is sent to the whole group. 500 when that cannot be written (`save-failed`): the device is out all the same, and asking again writes it. Refused on an untrusted node, which the group would not follow. On a device that was itself removed from the group, the removal is local. A device that is not known here is removed in the same way, for the others that may know it (`UNTRUSTED-NODE.md`), and the key of every folder is then to be renewed; 404 for one that is already out of the group, and wherever this device could only remove it for itself |
| `POST /pairing` | `{"kind"?, "trust"?, "folders"?}` | creates a token: `kind` is `pair` (default, this device invites) or `join` (this device, without a camera, asks to be adopted). Responds `{"kind", "payload", "expires", "trust"?, "folders"?, "qr": {"size", "rows"}, "svg"}`, with what the code grants; `rows` is the QR code matrix, one string of `0` and `1` per row, quiet zone included |
| `DELETE /pairing` | none | cancels the pending tokens |
| `POST /pairing/use` | `{"payload", "trust"?, "folders"?}` | uses the string of another device. With `hlekkr://pair?…`, this device joins the group of the other one, which chose what it grants and is trusted here: `trust` `untrusted` or `folders` are refused. With `hlekkr://join?…`, same as `/pairing/adopt`. Responds `{"device", "name", "trust", "selfTrust"?, "already"?}`: `trust` is the level of the other device here, `selfTrust` the one this device was granted |
| `POST /pairing/adopt` | `{"payload", "trust"?, "folders"?}` | adopts the device that displayed `hlekkr://join?…`, with this trust level (without `trust`: `trusted` for a new device, unchanged for one that is known or that the group still announces) and these folders; refuses a `pair` string. Same response |

A token is valid for 5 minutes and can be used only once; an attempt with a wrong token does not
consume it. `trust` is `trusted` (default) or `untrusted`. An untrusted device that receives
folders keeps them as encrypted vaults. The construction is described in `docs/CRYPTO.md` §4
and §5.

A string used between two devices that are already paired shares the folders it grants; `already`
then says that each of them knew the other. It never changes the trust level of a known device,
which has to be removed first. An untrusted node makes no `pair` string and adopts nobody: it is
adopted with its own `join` string.

## Network (phone)

A Linux daemon never reports a network: all its folders sync on any network. The Android app
calls these routes through `mobile.Call`.

| Route | Body | Effect |
|---|---|---|
| `POST /network` | `{"network", "addresses"?}` | current network: `unmetered` (unmetered Wi-Fi), `metered` (mobile data, or metered Wi-Fi) or `none`, and the addresses of the device on that network (what its pairing codes announce). On `metered`, the `wifi-only` folders no longer exchange anything; the peers keep what they know of them; the others exchange only the files below their `mobileMaxFileSize`, and nothing more once the monthly cap is reached. When the device leaves a network, for one of another kind or for another one of the same kind (its addresses tell), the open sessions are closed; on each change, all devices are called again |
| `POST /discovered` | `{"device", "host", "port"}` | a known device found on the local network by the system's discovery (`NsdManager`) |
| `POST /mobile-data` | `{"cap"}` | monthly mobile data cap in bytes (0: none); responds like `mobileData` in the status. Beyond it, all folders are held back on mobile data (D33) |
| `GET /exchanged` | none | `{"done", "reason", "transfer"}`: `done` when no folder is being scanned, no connected device can provide anything more and each one has everything that is local and that it would take (background sync). Left aside are the files held back by a size limit, here or at the peer, what a send-only peer never takes, the local changes of a receive-only folder, and what waits for something else than time: a folder in error, an item refused here since the last scan, deletions to confirm. `transfer`: files remain to be received from a reached device or to be delivered to it |

## Events

Each event has `id` (increasing, across restarts too), `type`, `time`, and depending on the case
`folder`, `name`, `device`, `message`, `data`. `since=N` first gives the recorded ones after the
event `N`: the last 1,000 since the daemon started, all of them without `since`, none from 2^62
on. Types:

- daemon: `started`, `events-lost` (to one reader: events that followed the one of this `id` are
  missing, because it did not read them fast enough, or because they are no longer recorded; what
  it knows from events has to be read again);
- folders: `folder-added`, `folder-removed`, `folder-paused`, `folder-resumed`,
  `folder-devices-changed`, `folder-offered`, `folder-offer-ignored`, `share-one-sided` (`device`
  shares a folder that is here but not shared with it), `folder-state`,
  `folder-error`, `watch-error`;
- sync: `remote-entry-rejected`, `conflict`, `conflict-resolved`, `file-error`,
  `mass-deletion-pending`, `mass-deletion-confirmed`;
- network: `network-changed` (`message`: the network), `folder-network` (`message`: the policy,
  or the new maximum size on mobile data), `mobile-data-cap` (`message`: the new monthly cap);
- devices: `device-added`, `device-connected`, `device-disconnected`, `device-rejected`,
  `unexpected-peer`, `protocol-incompatible`, `pairing-created`, `device-paired`,
  `pairing-refused`, `device-introduced`, `device-revoked`, `self-revoked`,
  `untrusted-statement`, `statement-rejected`;
- keys: `folder-key-received`, `folder-key-conflict`, `folder-key-rejected`,
  `key-rotation-needed`, `key-rotated`;
- hub: `hub-unreachable`, `ddns-failed`;
- group: `remote-problems` (`device`: the device whose problem list changed, `message`: their
  number);
- untrusted node, trusted device side: `vault-tampered`, `vault-unreadable`,
  `vault-purge-requested`, `vault-purged-key` (`count`: entries of the node ignored because they
  are sealed with a key the current one replaced, once the node declared that key retired or seven
  days after the key change), `recovery-sheet-created`, `restore-started`,
  `restore-node-accepted`;
- untrusted node, node side: `vault-updated`, `vault-entry-refused`, `vault-purged`,
  `vault-block-corrupt`, `vault-block-repaired` (`count`: damaged blocks received again),
  `device-restored` (a device proved a recovery sheet, `message`: the
  vaults it opens; or a restored device became an ordinary trusted device), `recovery-refused`
  (a recovery sheet no longer opens a vault of the node, `folder`, or opens none: made before
  the last key change), `untrusted-statement` (also for a statement signed by a restored device).

The daemon also sends desktop notifications for the new problems present at two checks in a row, and
for pairings and revocations. What is of one kind on one device is told together, with its number,
and at most once a minute. The command is `notify-send`, or the one of the option `-notify-command`
(empty to disable), called with `--app-name=…`, `--urgency=normal` or `critical`, `--`, the title
and the text, which may be several lines. When it fails, because no session is open for instance, or
does not end within ten seconds, what it had to tell is told later: it is tried again after a
minute, then less and less often, up to an hour.
On macOS, the desktop application sends those of the problems (D241).
