# SPEC: Hlekkr peer-to-peer synchronization tool

This document is the reference specification of the project. It is meant to be read by Claude Code
at the start of each session. The name `hlekkr` (former working name: `syncd`) is defined in a
single place in the code (`core/brand`); keep it configurable (module, binary and socket names).

## 0. Working rules for Claude Code

1. Work **phase by phase** (section 12). Do not start a phase before the acceptance criteria of the
   previous one are met and `go test ./...` passes.
2. At the end of each phase: stop, summarize what was done, list the deviations from this spec, and
   wait for approval.
3. **Never invent cryptography.** Only the Go standard library (`crypto/tls`, `crypto/mldsa`,
   `crypto/ed25519`, `crypto/sha256`; and, for untrusted nodes, `crypto/aes`, `crypto/cipher`,
   `crypto/hkdf`, `crypto/hmac`, `crypto/rand`). No home-made primitive, no "degraded" mode without
   post-quantum. Any assembly of primitives is described in `docs/CRYPTO.md` **before** it is coded.
4. **Verify instead of assuming** for anything that moves fast: installed Go version and exact API
   of `crypto/mldsa`, Omarchy shell plugin format (read the documentation and the plugins installed
   on the machine), target Android API, state of gomobile. In case of a deviation from this spec,
   report it rather than silently working around it.
5. External dependencies kept to the strict minimum; each addition must be justified in
   `docs/DEPENDENCIES.md`.
6. Any architecture decision not covered here is recorded in `docs/DECISIONS.md` (a short entry:
   context, choice, rejected alternative).
7. Absolute priority: **never lose user data**. When in doubt, keep a copy and raise a visible
   error.
8. Code, identifiers, comments and documentation in English; interface text in French.

## 1. Context and goal

Replace Syncthing for personal use with a simpler, more readable tool, with post-quantum encryption.
Shortcomings observed in the existing tool: silent synchronization errors, laborious pairing, no
post-quantum guarantee on the key exchange.

Target devices:

- Linux machines running Omarchy (Arch, Hyprland, Quickshell shell);
- an always-on hub node at home (Raspberry Pi 4, arm64, Linux), reachable from the Internet;
- Android phones, including away from home on 4G/5G.

Goals:

- synchronize folders between paired devices, peer to peer, without a third-party server;
- automatically back up the photos and videos taken by the phone;
- pair a device by scanning a QR code;
- be able to add a node that is not trusted, which stores only encrypted data (section 14);
- make **every abnormal state visible** (error, conflict, absent peer, pending file).

## 2. Out of scope (version 1)

- NAT traversal (hole punching), third-party relays, global discovery.
- Intra-block differential synchronization (rsync), deduplication across files.
- Windows, iOS. macOS came after version 1, for the daemon, `hlekkrctl` and the desktop
  application, built and tested by the CI (`docs/DECISIONS.md` D57, D58, D241).
- Sharing with third parties, multi-user management, web interface.
- Encryption at rest on trusted devices (disks are assumed to be encrypted by the OS). Untrusted
  nodes, on the other hand, store only encrypted data (section 14).
- Publication on the Play Store (direct installation of the APK).

## 3. Architecture

```
            +-------------------------- core (Go) --------------------------+
            | identity | transport | protocol | index | engine | discovery |
            +---------------------------------------------------------------+
                 |                    |                         |
        cmd/hlekkrd (daemon) cmd/hlekkrctl (CLI)      mobile/ (gomobile -> AAR)
                 |                                              |
     Unix socket (HTTP+JSON, event stream)             Android app (Kotlin)
                 |
        Quickshell plugin (Omarchy)
```

A single Go core, shared by the Linux daemon and the Android application. No synchronization logic
is duplicated in Kotlin or in QML.

### Repository layout

```
core/brand/        project name and derived names (binaries, socket, URL scheme, mDNS service)
core/identity/     keys, device identifier, key storage
core/transport/    hybrid TLS 1.3, authentication, listening and dialing
core/protocol/     messages, encoding, session state machine
core/index/        SQLite database, version vectors
core/engine/       scan, comparison, block transfer, conflicts, trash
core/discovery/    local mDNS, known addresses
core/pairing/      tokens, QR code payload
core/vault/        untrusted nodes: entry sealing, block encryption, store
core/api/          local API (Unix socket)
cmd/hlekkrd/       daemon
cmd/hlekkrctl/     command-line client
mobile/            gomobile binding
shell/             Quickshell plugin for Omarchy
android/           Android application
sim/               multi-node simulation bench
docs/              DECISIONS.md, DEPENDENCIES.md, PROTOCOL.md, CRYPTO.md
packaging/         systemd user unit, PKGBUILD, launchd agent and application bundle (macOS),
                   F-Droid recipe
```

## 4. Identity and cryptography

### Device identity

- An Ed25519 key pair and an ML-DSA-65 key pair, generated on first launch.
- `DeviceID = SHA-256(pubEd25519 || pubMLDSA65)`, displayed in base32 in groups.
- Private keys: `0600` file in `$XDG_STATE_HOME/hlekkr/` on Linux; on Android, an
  application-private file encrypted with a Keystore key.

### Transport

- TLS 1.3 only, over TCP.
- `CurvePreferences = [X25519MLKEM768]` and nothing else. A peer that does not offer it is refused:
  **no fallback** to a classical exchange.
- Self-signed Ed25519 certificate on each side, mutual authentication. Validation by a certificate
  authority is replaced by an explicit identity check (below).

### Session authentication

After the TLS handshake, each peer sends `Auth`:

- its ML-DSA-65 public key;
- an Ed25519 signature **and** an ML-DSA-65 signature of a value derived from the channel
  (`ExportKeyingMaterial`, project-specific label), with a distinct context string.

The remote peer checks: Ed25519 key from the TLS certificate + received ML-DSA key => expected
`DeviceID`; both signatures are valid; the `DeviceID` is in the list of paired devices (except in a
pairing session, section 5). Any failure closes the connection without a detailed error message.

### Requirements

- A test checks that the connection fails if either side offers only X25519.
- A test checks the rejection of an unknown `DeviceID` before any application message.
- Fuzzing (`go test -fuzz`) of message decoding and of the authentication phase.

## 5. Pairing

1. Device A (already in the group) generates a random single-use token, valid for 5 minutes, and
   displays a QR code.
2. Payload: `hlekkr://pair?id=<DeviceID of A>&token=<token>&addr=<addresses of A>&hub=<public
   address of the hub>`.
3. Device B scans, connects to A, checks that A's identity matches the `DeviceID` in the QR code,
   **and only then** sends `PairRequest{token, device name}`.
4. A validates the token, registers B, and sends it the list of devices in the group and of the
   folders offered by default.
5. A announces B to the other devices of the group. They accept it because A is trusted, and emit a
   visible event ("nouvel appareil ajouté par A" (new device added by A)).
6. Revocation: removing a device on any member propagates the revocation.

Fallback without a camera (Linux to Linux): `hlekkrctl pair <string>` with the same payload as text,
or `hlekkrctl pair -`, which reads it on the standard input, out of sight of the other accounts.

### Trust level

The token carries the trust level granted to the new device: `trusted` by default, `untrusted` for
an untrusted node (section 14). The level is chosen on the device that is already a member and
restated in the pairing event on both sides.

### Pairing a headless device

A hub with no screen and no camera is often the only one of the two that is reachable. The direction
is then reversed: the new device N generates the token and displays the string
`hlekkr://join?id=<DeviceID of N>&token=<token>&addr=<addresses of N>`. A member A runs `hlekkrctl
adopt <string>` (or scans the QR code), connects to N, checks that N's identity matches the
`DeviceID`, **and only then** sends the token. N accepts A only if the token is valid. The rest is
identical to steps 4 to 6, with A acting as the member.

### Signed announcements and revocations

`DeviceAnnounce` and `DeviceRevoke` are statements signed (Ed25519 **and** ML-DSA-65) by a trusted
device. They can therefore be kept and relayed by any node, including an untrusted one, and are
verified end to end.

- A statement is accepted only if its signer is a trusted device that is already known and not
  revoked. What a device signed stops counting when it is revoked: the remaining members state
  again, under their own signature, the revocations and the introductions it had made.
- A statement issued by an untrusted node is ignored and produces a visible event.
- A revocation is final: only a new explicit pairing brings the device back. Its announcement
  names the revocations it replaces; dates never decide between the two.
- A removed device is told, at once or when it calls next, and cut off at once: nothing more is
  sent to it nor taken from it, even when the removal cannot be written yet (full disk). A problem
  then stays until it is.
- Two devices that revoke each other are both out, whichever revocation a member hears first, until
  one of them is paired again with a device that is still in: a stolen device must not stay in the
  group by removing first the one that removes it. The members report it.
- An untrusted node refuses to remove a device: the group would not follow it. A trusted one removes
  even a device that it does not know, given its full identifier: after a restore, that is how the
  lost devices leave the nodes, which still trust them.
- A removed device brings nobody into the group. When it joins another one, it leaves the former for
  good: it no longer lists its devices, nor shares anything with them.

## 6. Discovery and connectivity

- Local network: mDNS announcement and lookup (`_hlekkr._tcp`), direct connection.
- Outside the local network: outgoing connection to the hub's public address (DNS name + port).
- Order of attempts: known local addresses, mDNS, the hub's public address. Reconnection with capped
  exponential backoff.
- A device that changes networks, or wakes up, does not wait for its connections to expire: within
  seconds, it ends those that are dead and calls every device again. An interface that comes and
  goes beside them (container, VPN) ends none.
- Mobile devices initiate. They listen only while the application is running, and announce
  themselves only during a pairing or on a network where they have found a known device (D40): a
  computer behind a firewall then calls them.
- Local firewall (ufw): no rule to add between devices on the same local network, phones and pairing
  included (simultaneous open, phone announcements, `docs/PROTOCOL.md`). A ufw profile is provided
  for the other cases (network without multicast).

### Hub node

Same binary, option `hub = true`:

- listens on a public port (IPv6 and IPv4);
- full peer: keeps a copy of all the folders shared with it;
- updates the dynamic address through a configurable external command (`ddns_command`), with no
  hard-coded provider;
- limits the number of handshakes per source address;
- `linux/arm64` build target.

Several hubs are possible. The `hub` option is independent of the trust level: an untrusted hub
(section 14) relays encrypted data between trusted devices that cannot reach each other directly.

## 7. Data model

### Device

`id` (`DeviceID`), name, trust level (`trusted`, `untrusted`), `hub`, known addresses, last contact,
device that introduced it.

### Folder

`id`, `label`, local path, type (`sendreceive`, `sendonly`, `receiveonly`; always `vault` on an
untrusted node), list of devices, exclusion patterns (below), network policy (section 10),
folder key and its generation (section 14).

### Exclusion patterns

Each device has its own list for a folder. A pattern without `/` (`*.log`, `node_modules`)
excludes what is called so anywhere in the folder; one with a `/` (`src/build`, or `/build` for a
name at the root) is a path from the root of the folder, where `**` stands for any number of
directories. Each name is a glob (`*`, `?`, `[a-z]`). A directory is excluded with all it holds.
What other tools write otherwise (`!exception`, `{a,b}`, a comment) is refused, and a folder whose
configuration has a pattern that cannot be used is not synchronized until it is corrected: what was
meant to stay on the device would leave otherwise.

What is excluded is neither announced, received nor served:

- it is not watched either: a log written all day does not have the folder scanned, and a directory
  of dependencies takes none of the places the system has for watched directories;
- a file excluded once it is synchronized stays where it is, on every device; the others are told
  not to count on this one for it;
- when a pattern is removed, the files are compared again. One that was deleted here meanwhile is
  received again, never deleted elsewhere;
- a directory deleted on another device stays here if it holds excluded files, without an error.

### File (index entry)

Relative `path` (NFC-normalized, `/` separator; on macOS a decomposed name of the disk is read
composed, D67), `type` (file, directory, symbolic link), `size`, `mtime`, `mode`, `deleted`,
`version` (version vector, one counter per device and local index, D75), `blocks` (list of SHA-256
hashes of fixed-size 1 MiB blocks), `ancestors` (digests of the earlier contents this version was
made from, D62).

### Storage

SQLite, one database per folder, in the application's state directory (never in the synchronized
folder). Prefer a driver without cgo if cross-compilation and gomobile allow it; record the choice.

Reserved directory in each synchronized folder: `.hlekkr/` (trash, temporary files), always excluded
from synchronization.

A folder never holds the files that make a device what it is (identity, indexes, configuration,
socket), nor lies in the state directory, and two folders never overlap; symbolic links are followed
to tell. Such a folder is refused when it is added. A configuration that already has one still
starts: that folder shows an error and is not opened, the others run.

## 8. Synchronization engine

- **Local detection**: inotify (Linux) or FSEvents (macOS) with event batching, plus a full periodic
  rescan (1 h by default) and at startup. On Android: rescan on trigger (section 10). A scan walks
  the whole folder: as long as those that events cause find nothing (a program that only touches a
  file, files that were just received), they are spaced, by a minute at most and according to what
  they cost, until one finds something. A scan that is asked for does not wait. A change made here
  does not wait for the end of what is being received: the reception gives way to the scan, then
  goes on.
- **Memory**: a scan does not hold the index. It walks the folder in the order of the index's
  names and reads the index a page at a time, comparing the two as they go (D65).
- **Changed file**: a file is read again when its size, its date or its permissions have changed;
  and, with both unchanged, when its change time (ctime) has moved, so that a file put in place of
  another of the same size and the same date is seen (D63). A file that a reception does not
  replace, but whose date or permissions it changes, is read before and after, where the disk has
  change times: what the user writes at that very moment gets the same date.
- **Permissions and dates**: they are synchronized with the files, except by a device whose
  `sync_permissions` is `false`. When a folder opens, a trial in `.hlekkr/` tells whether its disk
  keeps permissions, how precisely it keeps dates, and the first and the last it has: what a disk
  shows of its own (NTFS, exFAT, FAT, the shared storage of Android) is never recorded nor sent, and
  a file changed there keeps the permissions the others know. The index tells the dates from 1677 to
  2262: a file of another year gets the nearest of these on the other devices. What comes without
  permissions, or to a device that wants none, gets `0644` or `0755` for a directory, whatever the
  umask of the daemon; `0600` or `0700` if its author shared it with no other account. A file that
  is already there keeps those it has. Of two concurrent versions of the same date, the one that
  says its permissions wins.
- **File being written**: do not index a file whose size or mtime changed during hashing, or that
  disappeared between the listing and the reading (renamed, removed); retry later, with no error.
  The reading stops at the first change. The attempts are 2 s apart, then twice as much each time,
  5 min at most; one comes a few seconds after the last change. A file that has been written for
  ten minutes is a visible error until it can be read.
  Android's media store temporaries (`.pending-*`, `.trashed-*`) are never synchronized, nor is
  what macOS leaves in folders (`.DS_Store`, `._*` and the like, D68).
- **Power cut**: the index never says what the disk could still lose. Before a scan or a reception
  writes a batch of entries, hence before the other devices hear of them, the files, their
  permissions and their directories are synced: otherwise the older state found after the cut would
  be taken for a change of the user's and replace the good copies elsewhere. So are the directories
  and the links that left their name and came back, which the index knew all along. A file that the
  disk does not take stays out of the index, with a visible error. So does the whole batch if the
  root is not there any more once all is synced: when a disk is removed, the directory it was
  mounted on takes the syncs in its place. A disk that was mounted again meanwhile may be back
  without what it had not written yet: the scan or the reception under way records nothing either,
  and begins again. The disk is held for as long as it lasts, and cannot be unmounted before,
  unless the folder is paused. If the disk has refused a part of its content only, a file is
  recorded as it was read, and in error until it is saved again: the other devices receive it while
  the memory still holds it.
- **Lost content**: what a disk has lost of a file is no change of its user's, and never replaces
  the good copies elsewhere. A file of which a block no longer reads as it was recorded, whose
  content the disk had refused, or whose size alone is another one after a start, its date and its
  change time being the same, keeps its entry. Its error lasts through restarts, until that block
  reads well, or the file is saved, restored or received again. A file whose date or permissions
  change elsewhere is received again if what it holds here is no longer what it should be; so is a
  damaged one that is to become a conflict copy.
- **Index written in time**: what has been received is recorded, and announced to the other devices,
  after a second or 64 MiB, and before a file of more than 8 MiB is asked for. A device that stops
  during a long reception does not take for changes of its own what it had already received, and
  one that relays does not wait for the end to pass it on. For what it had not recorded yet, the
  scan takes over the entry of another device that already says what the disk holds. What a scan
  reads is recorded and announced the same way, after 5 s or 256 MiB; the deletions come at its
  end, together, so that a mass deletion is seen as one.
- **Index exchange**: on connection, send the entries modified since the last sequence number known
  to the peer; then, incremental updates.
- **Decision** per file, by comparing version vectors: identical, remote newer (download), local
  newer (do nothing), concurrent (conflict). A concurrent version made from the content of the
  other replaces it, as a newer one would (D62): a folder that two devices already hold, copied by
  another tool, gives no conflict for what one of them then changes or deletes. A content the user
  came back to (a change undone, a file restored) is a change like any other, not an old copy, and
  stays one once merged with the copy of a device that never touched the file. The deletion of a
  file that a device never had is recorded there too, once its disk is seen to hold nothing of that
  name: it is passed on, and what is put there later is a new file.
- **Download**: request the missing blocks, reuse the blocks already present locally, write into a
  temporary file under `.hlekkr/tmp/`, verify each block and the whole file, `fsync`, then atomic
  rename. Resume at block granularity after an interruption, and after a change of the file
  elsewhere: there is one temporary file for a name, and what it holds serves the next version. A
  temporary file that the disk has refused a part of is thrown away: it still reads well from
  memory. One that serves no needed file any more is removed at the end of a complete reception. A
  file for which the disk has no room is refused before anything is asked for, with a visible
  error: 1% of the disk, between 16 MiB and 1 GiB, is left to its other uses. Below that, a file
  that takes less than 1% of what is free is still received, as long as 16 MiB remain. A block of
  zeros is neither asked for nor written: a sparse file stays one. Reading the whole file at the
  end, or comparing one that is already here, counts as progress; reading again what an unfinished
  download holds, after a restart, does not. All of it gives way to what the user asks for.
- **Directories** come before what they hold: one that is missing is made as its own entry says,
  with its permissions from the moment it has its name. What it is to hold waits as long as that
  entry could not be applied, or may still come. One that its own permissions protect from writing
  is only opened to its owner for the time of each change. Of two concurrent versions of a
  directory, the one that is the most closed to the other users wins, whatever their dates.
- **Conflict**: the winning version (most recent mtime, then `DeviceID`) keeps the name; the losing
  one is renamed `name.conflict-<device>-<YYYYMMDD-HHMMSS>.ext` and synchronized like a normal file.
  If a copy already has that name, a digest of the content follows the date; a name that leaves no
  room for all this in 255 bytes is cut, with a digest of the whole.
  Never an overwrite. Between a directory and a file or a link, the directory keeps the name,
  whatever the dates; so does a directory another device replaced by a file while something was
  being added to it here.
- **Receive-only folder**: it follows the others and sends nothing. What is changed in it is
  counted, and stays until the others have a newer version of the file: it is then kept beside it
  as a conflict copy, on this device alone. Permissions alone are not counted, and this device
  still has the file for the others: those given in it stay until a newer version brings its own. A
  date alone is put back. A directory the others deleted stays for what only this device has in it.
  A conflict between two versions of the others is left to those that send: this one merges
  nothing, it takes the winning version as it is, and keeps the other in the same way if it had it,
  until their copy comes. What it made while it still sent gives way too where it only meets
  untrusted nodes, which settle nothing. Once the folder is set to send, these changes go out, its
  permissions too; what was deleted in it is received again.
- **Deletion**: `deleted` marker propagated. Deletion versus concurrent modification: the
  modification wins. When the disk, full or failing, has not taken a file, the deletion of another
  one that holds the same waits: it was moved, and its old place is all this device has of it. The
  others are applied. They make no room: what is deleted goes to the trash of the same disk, and
  stays there until the end of its retention, or until the trash is emptied by hand.
- **Trash**: any file overwritten or deleted **by synchronization** is moved into
  `.hlekkr/trash/<timestamp>/`; configurable retention, 365 days by default. The folder counts it
  on a clock of its own, which a clean-up (at each start, then every six hours) moves forward by
  the time since the last one, a day at most: a device whose date is wrong deletes nothing before
  its time, and the days when it is off do not count.
- **Mass deletion**: without a confirmation, a folder never loses to the other devices more than
  500 files within an hour, nor more than half of its files when that makes three or more, nor all
  of them. The files deleted within the last hour count with those to delete, so that nothing is
  emptied little by little; one that came back counts no more. When there are too many, those that
  were moved or renamed are left out: for each of them, another name holds the same content in the
  folder, or gets it in the same reception, and the old name goes only once it does. A confirmation
  is for the number of files shown, once. Nothing is deleted while the index of a device is still
  arriving.
- **Unmounted disk**: a folder whose root has disappeared goes into error and propagates **no**
  deletion. A marker file at the root serves as proof of mounting: it names the folder and holds a
  random token that the index knows too, so that neither the directory under the disk nor another
  disk can be taken for the root. It is read again before anything is recorded from the folder or
  written to it. The same goes for a disk mounted on a directory inside the folder: while it is
  away, its files are left as they were everywhere, with a visible error. A folder that version
  0.14.4 or an earlier one set up has no token before its first start with a later one. That start
  only takes the directory for the root if its files are the very ones that were indexed, as their
  change times tell, or if they are all there. Otherwise the folder waits, in error, and says what
  to do if it is the right directory after all.
- **Disk that no longer answers** (a network share whose server is off): whoever asks it something
  is kept waiting, for hours if need be. Only that folder waits. Neither the start and the stop of
  the daemon, nor the settings, nor the other folders do. The folder says so and goes on by itself
  once the disk answers. It is never opened a second time meanwhile: two engines at work on the same
  files could lose some. What is asked of it is saved, and done once the one before has ended.
- **Case sensitivity and forbidden characters**: a file that cannot be created on the target goes
  into a visible error; it is neither renamed nor silently ignored. The same goes, on the device
  that has it, for a name or the target of a link that the others would refuse (not NFC Unicode, a
  backslash): it is not indexed.
- **Untrusted node**: `vault` mode, described in section 14. The node scans nothing and decides
  nothing; it keeps and retransmits.

## 9. Protocol

Messages prefixed with their length on the TLS stream, with a bounded maximum size. Encoding format
of choice (protobuf or equivalent), to be recorded and documented in `docs/PROTOCOL.md`.

Messages: `Auth`, `PairRequest`, `PairResponse`, `ClusterConfig` (devices and shared folders),
`IndexUpdate`, `SealedIndexUpdate`, `BlockRequest`, `BlockResponse`, `DeviceAnnounce`,
`DeviceRevoke`, `Ping`, `Close`.

With an untrusted node (section 14), the index travels through `SealedIndexUpdate` and the requested
blocks are encrypted blocks. `DeviceAnnounce` and `DeviceRevoke` are signed (section 5).

Protocol version negotiated in `Auth`; incompatible version: connection closed with a visible error
on the interface side.

## 10. Android

- Kotlin, Compose user interface, Go core embedded as an AAR through gomobile.
- **Storage**: the Go core needs real paths. Request access to all files
  (`MANAGE_EXTERNAL_STORAGE`), acceptable because the application is not distributed through the
  Play Store. Without it, Android hides the files of the other applications and reports no error:
  the folders wait, in error, as when their disk is not mounted (section 8).
- **Photos**: camera folder as `sendonly` by default. A job triggered by MediaStore changes starts a
  rescan and an upload. Per-photo indicator: "sauvegardée sur N appareils" (backed up on N devices),
  distinguishing trusted devices from untrusted nodes. A device counts when it has announced this
  exact content, in this version or a newer one (D26), for as long as it has the folder.
- **Background**: no permanent connection by default. WorkManager with a network constraint;
  periodic wake-up (15 min) to receive, through an alarm allowed in deep sleep (D34); foreground
  service with a notification only during an active transfer. Guide the user through the battery
  optimization exemption and through the setting that stops an unused app. Option "Rester
  connecté" (Stay connected), disabled by default (D46): permanent foreground service, on Wi-Fi or
  always, alongside the periodic wake-up.
- **Per-folder network policy**: `wifi-only`, `any`, or `any` with a maximum size per file on mobile
  data, announced to peers (D32; 25 MB by default); optional monthly cap on mobile data (D33).
  `wifi-only` means "unmetered network"; the application reports the network to the core, which has
  no access to it (D25).
- **Pairing**: QR code scanning with a library without Google services; display of a QR code to add
  another device.
- **Screens**: global status, folders (status, pending files, errors, conflicts), devices (last
  contact), pairing, settings.
- **Recovery sheet** (section 14): display for printing, and scanning to restore.
- **Binding with the core**: `mobile/` exposes the same JSON contract as the local API (section 11)
  and the same event stream; no second API.
- No Google service required (no FCM).

## 11. Linux: daemon, local API, panel

### Daemon

- `hlekkrd` as a systemd user service; TOML configuration in `$XDG_CONFIG_HOME/hlekkr/`.
- Structured logging to journald.
- On macOS: a launchd user agent, the same paths, the log in `~/Library/Logs/hlekkrd.log`. The
  desktop application carries the daemon and its agent (D241).

### Local API

HTTP + JSON over the Unix socket `$XDG_RUNTIME_DIR/hlekkr.sock` (permissions `0600`; in the state
directory without `XDG_RUNTIME_DIR`, as on macOS):

- `GET /status`: global state (`ok`, `syncing`, `warning`, `error`);
- `GET /folders`, `GET /folders/{id}`: state, pending files, errors, conflicts;
- `GET /devices`: connected or not, last contact, address in use;
- `POST /pairing`: creates a token for a given trust level and returns the payload and the QR code
  (SVG or PNG, and module matrix for the panel);
- `POST /pairing/adopt`: reverse pairing from a `join` string (section 5);
- `POST /folders`, `DELETE /folders/{id}`, `POST /folders/{id}/rescan`;
- `POST /conflicts/resolve`: keep one, the other, or both;
- `POST /folders/{id}/confirm-deletions`;
- `POST /folders/{id}/rotate-key`: renews the folder key (section 14);
- `POST /recovery-sheet`: produces the recovery sheet; `POST /restore`: restores all the folders of
  the sheet from an untrusted node, each into an empty directory;
- `GET /events`: event stream (one JSON object per line).

`hlekkrctl` is a client of this API; it is also used by the tests. `hlekkrctl ui` is its full-screen
version, in a terminal: what the panel's management window does, also over SSH on a headless device
(D42).

### States to report (the project's reason for being)

Each condition gives a `warning` or `error` state, shown by every interface, and a desktop
notification (one for all those of the same kind on the same device). What happens at a given moment
(conflict, file in error, mass deletion, tampering) is also an event; what depends on the time that
passes (absent device, files waiting, missing recovery sheet) is worked out when the state is read:

- file in error (permission, invalid name, disk space, or no longer readable as it was recorded:
  the disk is damaged, which the device that asks for the file cannot know);
- conflict created;
- device not seen for N days (7 by default), by this device or by any trusted device (D64);
- folder with files waiting for a peer absent for more than N hours, to come from it, or to go to it
  while no other device has them;
- hub unreachable from outside (periodic self-test if possible);
- mass deletion awaiting confirmation;
- missing folder root;
- folder that cannot be opened, scanned or recorded (full disk, damaged index, disk that no longer
  answers), for as long as it lasts;
- changes in a folder not all noticed as they happen (limit of watched directories);
- incompatible protocol version;
- tampering detected on an untrusted node (invalid entry or block);
- on the untrusted node itself: damaged encrypted block on its disk (never served);
- folder that an untrusted node still has in clear, from the time when it was trusted: nothing is
  exchanged with it, and it does not count among those that keep the folder;
- announcement or revocation issued by an untrusted node (ignored);
- folder key to renew after the revocation of a trusted device;
- no recovery sheet produced while a folder is entrusted to an untrusted node, or one that no node
  has heard of yet: it opens nothing until then.

A device's problems are also visible from its trusted devices, which relay them to each other: a
headless hub or untrusted node is monitored from the laptop or the phone, with the name of the
device reporting the problem (`docs/DECISIONS.md` D38).

### Quickshell plugin (Omarchy)

- Omarchy shell plugin, installable from a git repository. **Read the actual plugin format on the
  machine before writing anything.**
- Bar widget: three-state icon (up to date, in progress, problem) with a problem counter.
- Panel: folders, devices, list of problems with the associated action, "Appairer" (Pair) button
  showing the QR code, adding a folder.
- Management window, opened from the panel: everything `hlekkrctl` allows on folders and devices
  (share a folder with a device or remove it from that device, create a folder for chosen devices,
  stop a folder, remove a device, pair with granted folders, adopt a headless device), without a
  command line (D41).
- Follows the current Omarchy theme. No business logic in QML: everything goes through the local
  API.
- The plugin queries the local API through `hlekkrctl --json` run as a subprocess, like the plugins
  shipped with Omarchy (`panels/dropbox`, `panels/tailscale`).
- `omarchy plugin add` expects `manifest.json` at the root of the cloned repository: the content of
  `shell/` is published in a dedicated repository. Check with `omarchy plugin validate`.

## 12. Phases and acceptance criteria

### Phase 0: bootstrapping and de-risking

Content: repository, layout, `docs/`; throwaway experiments on what could block later: hybrid TLS
handshake alone and dual-signature `Auth`, cgo-free SQLite driver on `linux/arm64`, minimal gomobile
AAR opening an SQLite database on a real phone.

Acceptance: the three experiments pass, or the chosen fallback is recorded in `docs/DECISIONS.md`.

### Phase 1: core, two Linux machines, local network

Content: identity, transport, protocol, index, engine, `hlekkrd`, `hlekkrctl`, manual configuration
of peers (no QR code pairing yet), simulation bench. From this phase on, the protocol schema
reserves the trust level and the sealed messages (section 14).

Acceptance:

- two daemons synchronize a folder in both directions (creation, modification, rename, deletion,
  subfolders, 2 GiB file, 10,000 small files);
- network outage or abrupt stop of a daemon in the middle of a transfer: resumption without
  corruption;
- concurrent modification: both versions exist on both sides;
- refusal tests: no hybrid, unknown `DeviceID`;
- `sim/` bench: 2 to 4 devices, random operations, injected partitions and stops, and in each
  scenario a few circumstances out of the ordinary, drawn by its seed: settings that change, a disk
  that fails or goes away, a power cut that loses what was not synced, an index or a whole device
  back to an earlier day, users who work during a scan or a pull. Convergence verified and no
  content lost, over at least 1,000 scenarios with a reproducible seed.

### Phase 2: pairing and panel

Content: pairing (QR code and text string, in both directions), trust level, signed announcements
and revocations, distribution of folder keys, mDNS, complete local API, Quickshell plugin, systemd
unit, PKGBUILD.

Acceptance: pair two machines without editing a file; each state of section 11 is triggered by a
test and visible in `hlekkrctl` and in the panel.

### Phase 3: hub node

Content: `hub` mode, public listening, `ddns_command`, rate limiting, arm64 build, port opening
documentation (IPv6 and IPv4), fuzzing of the exposed surface.

Acceptance: a client outside the local network synchronizes through the hub; a port scan and an
arbitrary TLS client obtain no information beyond the handshake.

### Phase 4: untrusted node

Content: `vault` mode, entry sealing, block encryption, relay between trusted devices, recovery
sheet and restore, key renewal, extended `sim/` bench.

Acceptance:

- no plaintext name or content in the state directory of an untrusted node;
- two trusted devices that never connect directly converge through the node;
- complete restore, bit-for-bit identical, with the recovery sheet and the node alone;
- a malicious node (tampered block or entry, swapped or replayed entries, forged deletion, false
  announcement) is detected, produces a visible error and modifies no data;
- `sim/` bench with an honest untrusted node and a malicious node, 1,000 scenarios.

### Phase 5: Android, photo upload

Content: gomobile binding, application, pairing by scanning, camera folder as `sendonly`, MediaStore
trigger, network policy.

Acceptance: a photo taken on 4G/5G reaches the hub without opening the application; the "sauvegardée
sur N appareils" counter is accurate; `wifi-only` is respected.

### Phase 6: Android, bidirectional synchronization

Content: `sendreceive` and `receiveonly` folders, periodic wake-up, conflict and error screens,
mobile data cap.

Acceptance: a file modified on the PC appears on the phone in less than 20 minutes with the screen
off; battery consumption measured and recorded over 24 h.

## 13. Known risks to keep in mind

- The reliability of the engine (not the cryptography) is the main risk: invest in `sim/` before
  adding features.
- Android: background restrictions vary by manufacturer and version; measure on the real device, do
  not rely on the emulator.
- The hub's public port is the only remote attack surface: keep it minimal.
- Unaudited project: do not present it as "secure" in the documentation; describe what is guaranteed
  and what is not.
- The encryption meant for untrusted nodes is a home-made assembly of standard primitives: it is the
  part that most needs an external review.
- Lost recovery sheet and no trusted device left: unrecoverable data.
- cgo-free SQLite driver and gomobile: compatibility to be established in phase 0, not in phase 5.
- Home connection without a public IPv4 address (CGNAT): the hub is then reachable only over IPv6.

## 14. Untrusted nodes

An untrusted node is a device of the group to which data is entrusted without trusting it: a rented
server, a relative's machine, a hub away from home. It stores and sees only encrypted data, but
remains useful as an off-site backup and as a relay between trusted devices that cannot reach each
other directly.

### Principle

- Trust is an attribute of the device (`trusted` or `untrusted`), set at pairing (section 5) and
  independent of the `hub` option. A hub can be trusted (the Raspberry Pi at home, plaintext copy)
  or untrusted (encrypted copy).
- An untrusted node **never** receives a folder key, a file name or plaintext content. It keeps its
  folders in `vault` mode: every one that a trusted device shares with it, except those that were
  removed there.
- It can neither announce nor revoke a device, nor create, modify or delete a file: it keeps and
  retransmits what trusted devices have produced.
- Turning an untrusted device into a trusted one requires a new pairing, never a mere update
  received from the network.

### Keys

- A random 256-bit folder key, generated when the folder is created. It is transmitted only to
  trusted devices, in `ClusterConfig`, and stored like the private keys (section 4).
- Distinct subkeys derived by HKDF-SHA-256: names, metadata, data.
- Each folder key carries a generation number, visible in the sealed entries, to allow its renewal.

### What an untrusted node sees and stores

For each file:

- an opaque identifier, `HMAC-SHA-256(name key, path)`, stable from one version to the next;
- a sealed entry: the complete index entry (section 7) encrypted with AES-256-GCM;
- a plaintext envelope, authenticated together with the sealed entry: opaque identifier, version
  vector, key generation, hashes and sizes of the encrypted blocks;
- the blocks encrypted with AES-256-GCM, addressed by the SHA-256 of the ciphertext.

The key of a block is derived from the hash of its plaintext content: the same block produces the
same ciphertext on all trusted devices. Only modified blocks are sent again, and an interrupted
transfer resumes at block granularity.

Storage on the node: a block store and an SQLite index, with no file tree. Blocks that are no longer
referenced are kept for the trash retention period (section 8) before being deleted.

### Reading from an untrusted node

A trusted device verifies and decrypts each sealed entry, then handles it as an index entry received
from the device that produced it: the decision (section 8) is unchanged, safeguards included. Each
block is verified twice: hash of the ciphertext, then hash of the plaintext after decryption. Any
failed verification is a visible error, and nothing is written.

### Guarantees and limits

Guaranteed:

- confidentiality of the contents, names, tree structure and dates of the files;
- detection of any tampering, substitution or fabrication of an entry or a block;
- impossibility for the node to cause a deletion or to add a device.

Not guaranteed, to be documented as such:

- the node sees the sizes, the number of files, the activity times and whether two blocks are equal;
  it also has the description of the group, like every device: the identifier, the name, the
  addresses, the trust level and the hub flag of each device, and when each one joined or left;
- it can withhold data or present an old state. A device that already knows a newer version never
  goes back, but a device restored from this node alone cannot know whether it is missing the latest
  changes;
- it can stop responding or erase everything: it is only one copy among others.

### Recovery sheet

- Document to print (QR code and text) containing the folder keys and their generations.
- With the sheet and an untrusted node alone, a new device restores all of the folders. The node has
  to have heard of the sheet, from any device of the group: a warning says when none has.
- A sheet copied with a mistake is recognized: one wrong character is put right, more are refused.
- Without a sheet and without a surviving trusted device, the node's data is unrecoverable. The
  interface says so clearly and warns as long as no sheet has been produced.

### Revocation of a trusted device

A revoked trusted device knew the folder keys. Each affected folder goes into `warning` until its
key is renewed: new generation, distribution to the remaining trusted devices, complete re-upload to
the untrusted nodes, then deletion of the old generation on them. Manual trigger in version 1; the
recovery sheet must be reprinted.

### Requirements

- A test checks that no plaintext name or content appears in the state directory of an untrusted
  node, nor in what is transmitted to it.
- One test per kind of tampering: modified block, modified entry, swapped entries, replayed old
  entry, forged deletion, announcement or revocation issued by the node.
- Fuzzing of the decoding of sealed entries.
- The complete construction is described in `docs/CRYPTO.md` **before** it is coded.
