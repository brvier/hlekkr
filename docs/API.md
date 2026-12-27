# Local API

The daemon exposes an HTTP/JSON API on a Unix socket, `$XDG_RUNTIME_DIR/hlekkr.sock` when that
variable is set, and otherwise `~/.local/state/hlekkr/hlekkr.sock`. The fallback never uses a shared
temporary directory, and the socket's parent directory must not be accessible by group or other
users. The socket has permissions `0600`: only the user who runs the daemon has access to it. There
is no further authentication; no API listens on the network.

`hlekkrctl` is its client, and `hlekkrctl --json …` prints the responses as they are. The
Omarchy panel uses it this way; the Android app calls the same routes through `mobile.Call`
without going through a socket.

```sh
curl --unix-socket "${XDG_RUNTIME_DIR:-$HOME/.local/state/hlekkr}/hlekkr.sock" http://x/status
```

On failure, the response has a 4xx or 5xx code and the body `{"error": "…"}`:

| Code | Case |
|---|---|
| 400 | invalid body or parameter, request refused (folder shared with an untrusted device before phase 4, pairing token refused by the other device, already configured) |
| 404 | unknown folder, device or file |
| 500 | internal error (writing the configuration, the keys) |

## Status

| Route | Response |
|---|---|
| `GET /status` | overall state: `state` (`ok`, `syncing`, `warning`, `error`), `deviceId`, `name`, `version`, number of folders and devices, `problems`, `offered` (folders offered by a peer and absent here), `ignored` (offered folders set aside: `id`, `label`, `device`; D45), `listen`, `refusedConnections` (connections closed before the handshake by the per-address limit), `network` on a phone (last reported network: `unmetered`, `metered` or `none`) with `mobileData` (mobile data for the month: `month`, `used` in bytes, `cap`, `capReached`), and `hub` for a hub or if `ddns_command` is configured (see below) |
| `GET /folders` | list of folders (see below) |
| `GET /folders/{id}` | one folder |
| `GET /devices` | list of devices: `id`, `name`, `trust`, `hub`, `addresses`, `connected`, `address`, `lastSeen`, `seenVia` (`at`, `device`, `name`: the latest sign through another device, when not connected and more recent than `lastSeen`, D64), `problem`, `introducedBy` |
| `GET /events?since=N&follow=1` | events, one JSON line per event (`application/x-ndjson`); with `follow`, the connection stays open and an empty line is sent every 30 s |

`hub`: `hub`, `publicAddress`, `selfTest` and `selfTestOk` (last self-test, last successful one),
`selfTestError`, `lastExternal` (last session opened by a known device from a non-local
address), `ddns`, `ddnsOk`, `ddnsError` (`docs/HUB.md`).

A folder contains its configuration (`id`, `label`, `path`, `type`, `devices`, `paused`,
`network`: `any` or `wifi-only`, `mobileMaxFileSize`: maximum size per file on mobile data, in
bytes, 0 for none), its state (`state`, `localFiles`, `localBytes`, `needFiles`, `needBytes`,
`needDeletions`, `pendingDeletions`, `errors`, `conflicts`, `lastScan`, `lastSync`), `waiting`
(items expected from each absent device, or held back by size for files that are too large),
`waitingNetwork` (the current network forbids this folder: it exchanges nothing), `sizeLimit`
(maximum size in effect here, on mobile data), `heldFiles` (files that the last receive left for
another network, because of this limit or that of the device that has them), `keyGeneration`
(0 as long as no key is known) and the progress information (`lastProgress`, `lastPull*`).

Untrusted node (`docs/CRYPTO.md` §6):

- on a trusted device, `nodes` lists the untrusted nodes that keep the folder: `device`,
  `tampered` (tampering detected), `lastTamper`, `lastTamperAt`, `unreadable` (entries sealed
  with a key absent here), `keyRetired` (the node refuses the current key);
- on the node, a vault has `type` `vault`, its state directory as path, and `vault`: `entries`
  (deletions included), `deleted`, `blocks`, `bytes`, `needed`, `neededBytes`. There,
  `localFiles` counts the entries that are not deletions.

### Problems

Each problem has `level` (`warning` or `error`), `kind`, `message`, and depending on the case
`folder`, `name`, `device`, `since` and `action` (the command that resolves it).

The problems of this device come first, then those that the other devices reported
(`DECISIONS.md` D38). The latter also have `source` (the device that has the problem),
`sourceName` and `reported` (the time of its list); they count in `state`. Of their actions, only
`dismiss` remains: it goes through `POST /problems/dismiss` with `source`. A problem about this
very device is not repeated, nor is a problem already present that concerns a device, or a
conflict or a recovery sheet.

| `kind` | Meaning | `action` |
|---|---|---|
| `root-missing` | the folder root no longer exists (disk not mounted?); nothing is propagated | none (the folder resumes on its own) |
| `folder-error` | the folder cannot be opened | none |
| `mass-deletion` | deletions awaiting confirmation (`SPEC.md` §8) | `confirm-deletions` |
| `file-error` | a file can be neither read nor written | none |
| `conflict` | conflict copy present | `resolve-conflict` |
| `waiting-peer` | changes are waiting for a device absent for more than `waiting_peer_hours` | none |
| `stale-device` | device not seen for more than `stale_device_days`, here or by a trusted device (D64) | none |
| `protocol-incompatible` | the device speaks an incompatible protocol version | none |
| `stalled` | items to receive from a connected device have made no progress for 10 min: no item applied, no block received | none |
| `untrusted-statement` | an announcement or a revocation signed by an untrusted device was ignored | `dismiss` |
| `key-rotation-needed` | a trusted device that knew the folder key was revoked | `rotate-key` |
| `self-revoked` | a group member revoked this device | `dismiss` |
| `hub-unreachable` | the hub cannot be found at its public address (two failed self-tests) and no device has connected to it from outside for an hour | none |
| `ddns-failed` | the dynamic DNS command failed twice in a row | none |
| `vault-tampered` | an untrusted node presented an entry or a block that was altered, swapped, replayed or forged; nothing was applied (level `error`) | `dismiss` |
| `vault-block-corrupt` | on the node: an encrypted block no longer matches its identifier (damaged disk?); it is not served, and is not repaired automatically (level `error`) | `dismiss` |
| `vault-key-retired` | the node refuses the current key of this device: a more recent key exists, to be received from a trusted device over a direct connection | none |
| `vault-unreadable` | entries of the node are sealed with a key that this device does not have | none |
| `no-recovery-sheet` | a node keeps this folder, but no recovery sheet covers its current key | `recovery-sheet` |
| `restore-pending` | restore started: this node has not yet accepted this device | none |
| `mobile-data-cap` | monthly mobile data cap reached, on mobile data: nothing more is exchanged before the next month or an unmetered network | none |
| `problems-truncated` | only from another device: its list exceeded 200 problems; `message` gives the number omitted | none |

## Folders

| Route | Body | Effect |
|---|---|---|
| `POST /folders` | `{"id", "path", "label"?, "type"?, "devices"?, "ignore"?, "network"?, "mobileMaxFileSize"?}` | adds a folder; for an offered folder, even an ignored one, `devices` and `label` are taken from the offer |
| `POST /offered/{id}/ignore` | none | stops offering this folder here, including after a restart (`ignored_folders` in the configuration); `POST /folders` still accepts it |
| `DELETE /folders/{id}` | none | stops syncing; the files remain |
| `POST /folders/{id}/rescan` | none | immediate rescan |
| `POST /folders/{id}/confirm-deletions` | none | applies the pending mass deletion |
| `POST /folders/{id}/pause`, `…/resume` | none | pauses or resumes |
| `POST /folders/{id}/devices` | `{"device"}` | shares the folder with a device |
| `DELETE /folders/{id}/devices/{device}` | none | removes the share |
| `POST /folders/{id}/rotate-key` | none | creates a new key generation, sends it to the trusted devices and seals everything again for the nodes; responds `{"generation"}` |
| `POST /folders/{id}/network` | `{"network"?, "mobileMaxFileSize"?}` | network policy: `any` (default) or `wifi-only`, and maximum size per file on mobile data (bytes, 0: none). Without `network` but with `mobileMaxFileSize`, the policy does not change |
| `GET /folders/{id}/conflicts` | none | conflict copies of the folder: `name` (the copy), `original`, `size`, `modified`, `by` (device that wrote the losing version, read from the copy's name), `originalExists`, `originalSize`, `originalModified`, `originalBy` |
| `GET /folders/{id}/files?after=NAME&limit=N` | none | local files in name order, starting from the one that follows `after` (`limit`: 200 by default, 1,000 at most). Responds `{"files", "next"?}`; each file has `name`, `size`, `modified`, `trusted` and `untrusted`: the trusted devices and the untrusted nodes that have announced exactly this content for it, in this version or a newer one |
| `GET /folders/{id}/backup` | none | backup summary: `files`, `bytes`, `onTrusted` (on at least one trusted device), `onNodesOnly` (on untrusted nodes only), `nowhere` and `nowhereBytes` (nowhere else) |

The copy count is based on the received indexes: a copy announced by a device that is now
disconnected still counts, a copy being transferred does not count yet.

A folder of type `vault` (vault of an untrusted node, without `path`) is created by itself when
a trusted device shares one with a node that knows it is untrusted; removing it keeps its
entries and its blocks.

## Recovery sheet and restore

| Route | Body | Effect |
|---|---|---|
| `POST /recovery-sheet` | none | on a trusted device: new sheet for the folders kept by an untrusted node. Responds `{"text", "qr"?, "folders", "nodes", "created"}`; the secret is kept nowhere except on the sheet |
| `POST /restore` | `{"sheet", "dir"}` | restores each folder of the sheet into `dir/<label>`, which must be empty or absent, from the nodes of the sheet. Responds `{"folders": {id: path}, "nodes"}`; the files arrive afterwards |

## Conflicts and warnings

| Route | Body | Effect |
|---|---|---|
| `POST /conflicts/resolve` | `{"folder", "name", "keep"}` | `name` is the conflict copy; `keep` is `original`, `conflict` or `both`. What is discarded goes to the trash; `both` renames the copy without the conflict marker. Responds `{"kept"}` |
| `POST /problems/dismiss` | `{"kind", "folder"?, "device"?, "source"?}` | clears the already read warnings of this kind; responds `{"removed"}`. With `source`, those of that device: the request is forwarded to it, directly or through a connected trusted device (error if there is no path), and they disappear here at once |

## Devices and pairing

| Route | Body | Effect |
|---|---|---|
| `POST /devices` | `{"id", "name"?, "addresses"?, "trust"?}` | declares a device by hand |
| `DELETE /devices/{id}` | none | revokes the device: the signed revocation is sent to the whole group |
| `POST /pairing` | `{"kind"?, "trust"?, "folders"?}` | creates a token: `kind` is `pair` (default, this device invites) or `join` (this device, without a camera, asks to be adopted). Responds `{"kind", "payload", "expires", "qr": {"size", "rows"}, "svg"}`; `rows` is the QR code matrix, one string of `0` and `1` per row, quiet zone included |
| `DELETE /pairing` | none | cancels the pending tokens |
| `POST /pairing/use` | `{"payload"}` | uses the `hlekkr://pair?…` string of another device; responds `{"device", "name", "trust", "selfTrust", "already"}` |
| `POST /pairing/adopt` | `{"payload", "trust"?, "folders"?}` | adopts the device that displayed `hlekkr://join?…` |

A token is valid for 5 minutes and can be used only once; an attempt with a wrong token does not
consume it. `trust` is `trusted` (default) or `untrusted`. An untrusted device that receives
folders keeps them as encrypted vaults. The construction is described in `docs/CRYPTO.md` §4
and §5.

## Network (phone)

A Linux daemon never reports a network: all its folders sync on any network. The Android app
calls these routes through `mobile.Call`.

| Route | Body | Effect |
|---|---|---|
| `POST /network` | `{"network", "addresses"?}` | current network: `unmetered` (unmetered Wi-Fi), `metered` (mobile data, or metered Wi-Fi) or `none`, and the addresses of the device on that network (what its pairing codes announce). On `metered`, the `wifi-only` folders no longer exchange anything; the peers keep what they know of them; the others exchange only the files below their `mobileMaxFileSize`, and nothing more once the monthly cap is reached. On each change, the open sessions are closed and all devices are called again |
| `POST /discovered` | `{"device", "host", "port"}` | a known device found on the local network by the system's discovery (`NsdManager`) |
| `POST /mobile-data` | `{"cap"}` | monthly mobile data cap in bytes (0: none); responds like `mobileData` in the status. Beyond it, all folders are held back on mobile data (D33) |
| `GET /exchanged` | none | `{"done", "reason", "transfer"}`: `done` when no folder is being scanned, no connected device can provide anything more and each one has everything that is local and that it would take (background sync). Left aside are the files held back by a size limit, here or at the peer, what a send-only peer never takes and the local changes of a receive-only folder. `transfer`: files remain to be received from a reached device or to be delivered to it |

## Events

Each event has `id` (increasing), `type`, `time`, and depending on the case `folder`, `name`,
`device`, `message`, `data`. Types:

- daemon: `started`;
- folders: `folder-added`, `folder-removed`, `folder-paused`, `folder-resumed`,
  `folder-devices-changed`, `folder-offered`, `folder-offer-ignored`, `folder-state`,
  `folder-error`, `watch-error`;
- sync: `local-index-changed`, `item-synced`, `remote-entry-rejected`, `conflict`,
  `conflict-resolved`, `file-error`, `mass-deletion-pending`, `mass-deletion-confirmed`;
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
  are sealed with a key the current one replaced, after the purge was asked or seven days after
  the key change), `recovery-sheet-created`, `restore-started`, `restore-node-accepted`;
- untrusted node, node side: `vault-updated`, `vault-entry-refused`, `vault-purged`,
  `vault-block-corrupt`, `device-restored` (a device proved a recovery sheet, `message`: the
  vaults it opens; or a restored device became an ordinary trusted device), `recovery-refused`
  (a recovery sheet no longer opens a vault of the node, `folder`, or opens none: made before
  the last key change), `untrusted-statement` (also for a statement signed by a restored device).

The daemon also sends a desktop notification (`notify-send`) for each new problem present at two
checks in a row, and for pairings and revocations (option `-notify-command`, empty to disable).
