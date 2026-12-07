# Acceptance runs

Results of the acceptance criteria of `SPEC.md` §12, phase by phase: what was verified, how, and
what was not.

## Phase 1: core, two Linux machines, local network (2026-12-03)

Machine: Linux x86_64, 12 cores, Go 1.27.4. Both daemons run on the same machine and talk over
the loopback; no test between two physical machines.

| Criterion | Check | Result |
|---|---|---|
| Sync in both directions: creation, modification, rename, deletion, subfolders | `test/e2e` `TestBasicOperations` (real binaries, `hlekkrctl`), `core/node` `TestTwoNodesSyncBothWays` | OK; the deleted file is found in the trash on the other side |
| 2 GiB file | `make e2e-big` (`TestKill9DuringTransferResumes`) | OK |
| 10,000 small files | `TestManySmallFiles` | OK: 21 s on an idle machine, 44 s to 1 min 47 s under load or with the race detector |
| Abrupt stop (`kill -9`) of the receiver mid-transfer | `TestKill9DuringTransferResumes`: stopped at 513 MiB of 2,048 MiB | OK: resumed, identical file (SHA-256), no temporary file left |
| Network cut mid-transfer | `TestNetworkCutDuringTransferResumes`: TCP proxy cut at 257 MiB of 1,024 MiB, restored 3 s later | OK: automatic reconnection, identical file |
| Concurrent modification: both versions on both sides | `TestConcurrentModification`, `core/node` `TestConcurrentEditKeepsBothVersions` | OK; conflict reported in the status of both devices |
| Refusal: no hybrid | `core/transport` `TestClassicalOnlyRefused` (client and server), `TestRefusals` (real daemon) | OK |
| Refusal: unknown `DeviceID` | `TestUnknownDeviceRejectedBeforeAnyMessage`: the server sends nothing after the rejection (under 100 bytes, the TLS alert); `TestRefusals`: `device-rejected` event | OK |
| `sim/` bench: 3 nodes, random operations, partitions, stops, 1,000 seeds | `make sim SEEDS=1000` | OK; also 3,000 scenarios with 4 nodes and 400 steps |
| Fuzzing of decoding and authentication | `make fuzz`: `FuzzReadMessage`, `FuzzVerifyAuth`, `FuzzServerFirstMessage` | OK (short runs of 10 to 15 s per target) |

Defects found and fixed during the acceptance run:

- two devices could diverge without error when conflict resolutions led to the same version
  vector for two different contents (simulation, seed 100886; D8);
- a folder added after the session was opened never sent its index to the peer
  (`core/model` `TestFolderAddedAfterConnection`);
- the conflict copy created locally only entered the index at the next scan.

Open issue (resolved in phase 3, `docs/DECISIONS.md` D19): during a run of `TestManySmallFiles`
on a heavily loaded machine (checks, simulation and fuzzing in parallel), the receiver stayed
stuck with about 2,700 files to receive for 10 minutes. Cause not found; not reproduced in nine
runs, three of them under the same load conditions. As a result: the status now reports
`stalled` (sync stuck) when a folder has items to receive from a connected device with no
progress for 10 minutes, and the acceptance test dumps the stacks of all the daemons' goroutines
on failure.

Not verified in phase 1: two distinct physical machines on a real local network.

## Phase 2: pairing and panel (2026-12-03)

Same machine as phase 1; the `test/e2e` daemons are the real binaries (built with the race
detector), on the loopback except for local discovery, which goes through the machine's network
interface.

### Pairing without editing a file

| Criterion | Check | Result |
|---|---|---|
| Pairing by string, `pair` direction, with a granted folder | `TestPairingBetweenDaemons`: `hlekkrctl pair --folder f` then `hlekkrctl pair <string>` on the other daemon; the folder is offered, added, synced, its key received (generation 1) | OK |
| `join` direction (device without a camera) adopted as untrusted | same test: `hlekkrctl join`, `hlekkrctl adopt <string> --trust untrusted` | OK; adoption with a folder is refused (D9) |
| QR code | terminal (`hlekkrctl pair`), matrix in the panel decoded by `zbarimg` from the screenshot, `core/pairing` `TestQRDecodes` | OK |
| Token: single use, cancellation, wrong token, wrong identity | `TestPairingBetweenDaemons`, `core/node` `TestPairingRefusals` | OK |
| Announcements: the third device is known to all without a new pairing | `TestPairingBetweenDaemons` ("introduit par" (introduced by) in `hlekkrctl devices`) | OK |
| Revocations: by a trusted member, applied everywhere; by an untrusted device, ignored and reported | same test, and `core/node` `TestPairingBothDirections` | OK |
| Local discovery with no configured address | `TestLocalDiscovery` (real mDNS), `core/discovery` `TestTwoServices` | OK |

### Section 11 states

Each state is triggered by a test, checked in `hlekkrctl status` (JSON and French text) and in
the desktop notification received (a fake `notify-send` records the calls).

| State | Triggered by | Result |
|---|---|---|
| file in error | unreadable file (`TestProblemStates/file-error`) | OK |
| conflict created | modification on both sides (`TestConcurrentModification`); resolved by `hlekkrctl resolve --keep both` | OK |
| device not seen for N days | last contact moved back 10 days, the other daemon stopped (`waiting-peer-and-stale-device`) | OK; disappears when the device comes back |
| files waiting for an absent peer | folder paused while a change arrives, then peer absent (same test) | OK |
| hub unreachable | - | phase 3 |
| pending mass deletion | 15 of 21 files deleted (`mass-deletion`); `confirm-deletions` | OK; nothing deleted before confirmation |
| folder root missing | folder renamed (`root-missing`) | OK; the root is not recreated |
| incompatible protocol version | daemon started with `-protocol-range 90-99` (`protocol-incompatible`) | OK |
| tampering on an untrusted node | - | phase 4 |
| announcement or revocation from an untrusted node | the untrusted device revokes a member (`TestPairingBetweenDaemons`) | OK; cleared by `hlekkrctl dismiss`, does not come back on reconnection |
| folder key to rotate | revocation of a trusted device that shared the folder | OK; cleared by `hlekkrctl rotate-key` (generation 2) |
| no recovery sheet | - | phase 4 |

### Panel

- `omarchy plugin validate shell/`: OK. `qmllint` (Qt 6.12): no warning specific to the plugin.
  JavaScript model tests (`node --test shell/tests/`, in `make check`): OK, including the
  presence of a label for each daemon problem kind.
- Loaded in the real Omarchy shell (symbolic link, `omarchy plugin enable`): the shell log shows
  the plugin loaded and its calls to `hlekkrctl`.
- Screenshots (`docs/img/`): the screen was asleep during the acceptance run, `grim` could not
  capture anything. The screenshots come from a separate Quickshell instance rendering
  offscreen, which loads the same `Panel.qml` with the installed shell's components; only the
  popup window (layer shell, unavailable offscreen) is replaced by a simple container. The data
  comes from two demo daemons: problems with their actions, offered folder, devices, pairing QR
  code (decoded by `zbarimg`), bar icon with counter, up-to-date status.
- Not checked visually: the real popup window under the bar, the icon animation during a sync,
  the keyboard in the panel.

### Package

`make dist` then `makepkg` in a temporary directory: package built, `check()` (tests) passed,
`0.2.0` binaries, `hlekkrd.service` unit validated by `systemd-analyze --user verify`. Built
with `--nodeps`: Go comes from mise, not from a pacman package. Not installed on the machine.

### Other checks

`make check`, tests with the race detector of `core/` and `cmd/`, `make sim SEEDS=1000` (30 s),
`make fuzz FUZZTIME=10s` (six targets, including the three new ones: pairing string, signed
declaration, mDNS packet), `make e2e` (5 min 33 s): OK.

`make e2e-big`: everything passes (2 GiB file, `kill -9` and network cut during the transfer)
except `TestManySmallFiles`, which reproduces the phase 1 open issue: after 10 min, the receiver
still has 2,434 files to receive, connected, without error. This run writes to the real disk
(`~/.cache`), whereas `make e2e` writes to `/tmp` (in memory). Analysis and fix in phase 3.

Defects found and fixed during the acceptance run:

- deadlock: applying a revocation restarted a folder, whose configuration reload went back
  through the processing of declarations, already locked;
- an untrusted token granting folders was accepted (the sharing error was only logged);
- a cleared warning came back at each reconnection of the untrusted device (D10);
- the message of a file error contained the folder's absolute path;
- cost of computing the status: `TestManySmallFiles` took 258 s with notifications versus 124 s
  without, the full status (reading the whole index) being recomputed every second. The status
  now reuses its summary of the index as long as the index has not changed, counts the items to
  receive in SQL, and notifications only recompute it after events: 126 s;
- `state` property of the QML service that shadowed the one of `Item` (flagged by `qmllint`).

Not verified in phase 2: pairing between two physical machines (local discovery was tested on a
single machine), reading the QR code with a phone (phase 5), installing the plugin with
`omarchy plugin add` from a dedicated repository (not published: the author's decision, D15).

## Phase 3: hub node (2026-12-03)

Same machine (x86_64). The hub used in the acceptance run is the `linux/arm64` binary, run
through the kernel's `qemu-user` emulation (`binfmt_misc`); the other devices run the native
binary.

### A client outside the local network syncs through the hub

`TestHubRelay`: a hub (`hub = true`, `public_address = "localhost:<port>"`) and two devices that
do not listen and do not look for anyone on the local network, like phones. They are paired with
the hub "at home", then "leave": in their configuration, the hub's local addresses are replaced
by a private address that does not answer. They then reach the hub through its public address
alone, learned when the session opened and kept in their state, and sync in both directions
through it without ever connecting to each other (each knows the other through the hub's
announcement). The hub finds itself at its public address ("auto-test : réussi" (self-test:
passed)). Result: OK.

Limit: everything happens on one machine. The "public address" is a name that leads to the
loopback; no port forwarding, no home router firewall, no mobile network is crossed. The real
test (phone on 4G to the Pi at home) is the one in phase 5.

### What a port scan and an arbitrary TLS client get

| Probe | Result |
|---|---|
| TLS 1.3 client with `X25519MLKEM768` and an arbitrary certificate (`TestHubExposure`, and `openssl s_client` from OpenSSL 3.6.5) | handshake completed; self-signed certificate with empty subject and issuer; no bytes afterwards; disconnected after 10 s |
| TLS client without a certificate | `certificate required` alert, nothing else |
| TLS client without the post-quantum group (X25519 only) | `handshake failure` alert (7 bytes) |
| HTTP request | connection closed, 0 bytes |
| `nmap -sV --version-all` (7.992) | `ssl/unknown` |
| 14 rapid connections from the same address | 10 closed before any handshake, counted in `refusedConnections` |
| IPv6 (`[::1]`) | the port answers too: listening on both families |

Fuzzing of the exposed surface: `FuzzServerRawBytes` (new: arbitrary bytes before TLS; the
server must neither panic nor send its name, the software's name or its ML-DSA key),
`FuzzServerFirstMessage`, `FuzzVerifyAuth`, `FuzzReadMessage`: 2 min each, no failure;
`FuzzAdvertisedAddress` (addresses advertised by a peer): 10 s.

### Hub states

`TestHubProblems`: a public address that leads nowhere produces "pivot injoignable à son adresse
publique" (hub unreachable at its public address), a failing DNS command "mise à jour du DNS
dynamique en échec" (dynamic DNS update failed) with the last line of its output; visible in
`hlekkrctl status` and as a desktop notification; both disappear once the configuration is
fixed. Result: OK.

### arm64 build

`make build-arm64`: static ELF aarch64 executables, without cgo. The arm64 daemon passes the hub
acceptance tests under emulation. Not verified on a real Raspberry Pi.

### IPv4 / IPv6 findings for the connection

Seen from the machine: a global IPv6 address assigned by the provider, a private IPv4 address
behind the home router. Knowing whether the home router has a public or shared (CGNAT) IPv4
address requires its interface or an external service; neither was consulted (D16). To note in
the home router's interface: "WAN" IPv4 address (`docs/HUB.md`).

### Phase 1 open issue: resolved

Reproduced on the first try on the real disk, this time with the daemons' logs and stacks kept
(the bench now keeps the directory of a failed test). It was not a hang but very slow
reception: status reads that monopolized the single SQLite connection, writing the index and
`fsync` after each file. Analysis and fixes: D19. 10,000 small files on the machine's disk: over
10 min (failure) → 2 min 01 s in the acceptance run; in `/tmp` with the race detector: 126 s →
84 s.

### Other checks

`make check`; tests with the race detector of `core/` and `cmd/`; `make sim SEEDS=1000`; 3,000
scenarios with 4 nodes and 400 steps (seeds 200000 to 202999); `make fuzz FUZZTIME=10s` (eight
targets); `make e2e` (6 min 07 s) and `make e2e-big` (5 min 23 s): OK. Package 0.3.0 built by
`makepkg`, `check()` tests included.

Defects found and fixed during the acceptance run:

- configuration read without a lock when a folder starts (`runner.go`), flagged by the race
  detector as soon as a session modifies the configuration (`hub` flag learned);
- first version of batched writing: deferred sync of a directory deleted in the meantime
  (`sim/` bench, seeds 201540 and 202518, added to the regressions);
- the TLS certificate carried the software's name (`CN`), readable by any client.

Seen once, not reproduced: during a `makepkg` run at the same time as fuzzing (load above 10 on
the machine), `TestConcurrentEditKeepsBothVersions` did not see its two nodes connected within
10 s. No failure in 240 runs afterwards, eight of them as parallel processes. The test now dumps
the state of both nodes on failure.

Not verified in phase 3: a real Raspberry Pi, a real port opening on the home router (IPv4 and
IPv6), a truly external client (4G), the dynamic DNS command of a real provider.

## Phase 4: untrusted node (2026-12-04)

Same machine, real daemons (`test/e2e`, `TestUntrustedNodeAcceptance`, 75 s): `alpha` and `beta`
trusted devices, a node adopted as untrusted that receives folder `f` (label "Documents": 5 files
including one of 5 MiB, a directory, a symbolic link, `0600` permissions), then `delta`,
`epsilon` and `zeta`, new devices.

### Nothing readable on the node

After the initial send, and again after the relayed exchanges, the node's whole directory
(configuration, state, SQLite database and its WAL journal, blocks, logs) is scanned: no file or
directory name, no content, neither the link target nor the folder label, neither in the paths
nor in the bytes. The `sim/` bench additionally checks **everything transmitted** to the node
(sealed indexes, served blocks, configuration) in every scenario. Result: OK.

What the node sees, as documented (`docs/UNTRUSTED-NODE.md`): folder and device identifiers,
number of entries, sizes, identical blocks, times.

### Relay between trusted devices that never connect

`alpha` stops listening, `beta` does not listen: they cannot reach each other, and the test
checks that they are never connected. A file created on `alpha` arrives on `beta`, a file
created and a file modified on `beta` arrive on `alpha`, a deletion on `alpha` is applied on
`beta`; the two trees end up identical. Result: OK.

### Restore from the sheet and the node alone

`alpha` produces the sheet (the "fiche de secours à imprimer" (recovery sheet to print) warning
disappears), then `alpha` and `beta` are stopped. `delta`, a new device, receives the sheet file
(the full output of `hlekkrctl recovery-sheet`, text and QR code) and an empty directory: tree
identical to `alpha`'s, contents (SHA-256), permissions, symbolic link and modification times
included; the "restauration en attente" (restore pending) warning disappears. Result: OK.

A restore into a non-empty directory is refused (single-process node test).

### Malicious node

| Attack | How | Result |
|---|---|---|
| Tampered block | daemon built with the `malicious_node` tag (serves its blocks without checking them), one byte changed in an encrypted block of the 5 MiB image; `epsilon` restores | error "données altérées par un nœud non fiable" (data tampered with by an untrusted node); `image.raw` never written, the other files restored |
| Tampered entry | one byte of the sealed entry changed in the node's database | detected, nothing applied |
| Swapped entries | envelopes and sealed entries of two files crossed | detected, nothing applied |
| Forged deletion | a file's envelope switched to "deleted", original sealed entry | detected, nothing applied |
| Old entry replayed | original entry of a file modified since then, presented again | detected, nothing applied |
| Fake revocation | `hlekkrctl device remove beta` on the node | ignored, warning on `alpha`, `beta` still there |
| Fake announcement | the node pairs `zeta` and announces it to the group | ignored, warning on `alpha`, which does not know `zeta` |

The entry tampering is done in the database of the stopped node, as its operator would do it,
with new sequence numbers so that the entries get sent. `alpha` detects at least five; the error
stays displayed; `alpha`'s tree is identical before and after. Result: OK.

### `sim/` bench

`make sim SEEDS=1000`: 1,000 scenarios without a node, then 333 scenarios per mode with an
untrusted node (`honest`: node that keeps a copy; `relay`: the trusted devices reach each other
only through it; `malicious`: entries tampered with, swapped, replayed, withheld, forged
deletions and blocks tampered with in transit). Each scenario checks convergence, no loss, that
the honest node keeps the current state of each file, the absence of plaintext in everything the
node stores and receives, and that each injected tampering was detected. 842 tamperings
injected, 842 detected. Result: OK.

### Key rotation

Single-process node test: after `rotate-key`, the node receives everything again, sealed with
generation 2, then forgets the first one; the "fiche de secours à imprimer" warning comes back.
The restored device, paired with the node beforehand and which never meets `alpha`, does not
receive the new key and shows "clé de dossier refusée par un nœud non fiable" (folder key refused
by an untrusted node): this is the documented limit (a key only travels between trusted devices
over a direct connection). A device the node knows through the sheet alone loses the vault once
the node has forgotten the keys of its sheet, and is removed when none is left to it. Not tested
with real daemons.

### Observed limits

- A key only travels between directly connected trusted devices (above).
- A restored device cannot detect that an old but valid version is presented to it instead of
  the latest one (`SPEC.md` §14, D23).
- The restored device is trusted only in the node's eyes; it must be paired to join the group.
- An honest node whose disk corrupts a block refuses to serve it and shows it as an error
  ("bloc chiffré abîmé sur le disque de ce nœud" (encrypted block damaged on this node's disk),
  verified by the single-process node test). The block is not repaired automatically; on the
  trusted device's side, the file remains to be received from this node (not verified with real
  daemons).

### Other checks

`make check`; tests with the race detector of `core/` and `cmd/`; `make fuzz FUZZTIME=30s` (ten
targets, including the new `FuzzUnseal` and `FuzzDecodeSheet`); `make e2e` (7 min 24 s);
`make build-arm64`; plugin validated (`omarchy plugin validate`, `qmllint`). Package 0.4.0 built
by `makepkg`, `check()` tests included.

Defects found and fixed during the acceptance run:

- the sheet printed with its QR code could no longer be read back (decoding took the QR code's
  characters for the rest of the text);
- a block damaged on the node's disk was refused without reporting anything: it is now an error
  visible on the node;
- the fake announcement by the node was only tested at the level of the group rules: it is now
  tested with real daemons;
- the comment of the rotation test described a wrong behavior (fixed, and the limit is now
  checked).

## Phase 5: Android, photo upload (2026-12-04)

With no phone plugged in, the acceptance run uses the Android 16 emulator (AVD `hlekkr`, x86_64,
4 GB); the hub is a daemon on the host machine (`hub = true`, port 22350), reached from the
emulator at the host's local address. The limits of this emulator and their workarounds are in
D31. The "photos" are 600 KiB JPEGs dropped into `DCIM/Camera` then indexed by MediaStore, which
is what the camera does.

### Pairing and camera folder

- The hub shows a code (`hlekkrctl pair --trust trusted`); opened as an `hlekkr://` link on the
  phone, it fills in the pairing screen, and "Rejoindre" (Join) pairs the two devices ("Appairé
  avec pivot-recette" (Paired with pivot-recette)).
- "Dossiers" (Folders) tab, "Sauvegarder les photos" (Back up photos) with the hub checked:
  folder `photos-x46ncoc`, send-only, "Wi-Fi seulement" (Wi-Fi only). The hub sees it offered
  and accepts it as receive-only (`hlekkrctl folder add photos-x46ncoc … --type receiveonly`).

### A photo goes out without opening the app

App stopped (process killed, not force-stopped: the scheduled jobs remain), a photo is taken:

| Network | Folder policy | Result |
|---|---|---|
| Wi-Fi | Wi-Fi only | on the hub in 6 s, identical; the system restarted the process, foreground service allowed, sync finished in 2 s |
| emulator mobile data | Wi-Fi only | the job waits for an unmetered network: the app is not even started; nothing arrives in 75 s |
| Wi-Fi back | Wi-Fi only | on the hub 6 s after Wi-Fi came back |
| emulator mobile data | any network (unchecked with one tap) | on the hub in 6 s, identical |

### App open

- Switch from Wi-Fi to mobile data: the phone reports "no network" then "metered", reconnects
  once; the hub immediately replaces the old session, whose closing never reached it.
- Photo taken on mobile data: "En attente du Wi-Fi" (Waiting for Wi-Fi), "Pas encore
  sauvegardée" (Not backed up yet), summary "1 nulle part ailleurs" (1 nowhere else). Wi-Fi
  back: on the hub in 6 s.

![Camera folder waiting for Wi-Fi](img/android-attente-wifi.png)
![All photos backed up](img/android-sauvegardees.png)

### "sauvegardée sur N appareils" (backed up on N devices) counter

Exact at every step on the emulator (1 trusted device, then "Pas encore sauvegardée" while
waiting). The separate count of untrusted nodes, the pagination and the summary are checked by
`TestNetworkPolicyAndCopies` (a phone, a trusted hub, an untrusted node, real cores in one
process); the gomobile binding by `mobile.TestCore`.

### Not verified

- Real 4G or 5G all the way to the hub's public address: the emulator's mobile network goes
  through the host machine. The path from outside is the one from phase 3.
- A real phone: deep sleep (Doze), manufacturer-specific restrictions, real camera, reading a
  QR code with the camera (the emulator only has a simulated scene; the `hlekkr://` link was
  used instead).
- The battery (phase 6).

### Defects found and fixed during the acceptance run

- The hub refused every reconnection of a phone that had just changed network, and the phone
  redialed in a loop (D30).
- A photo whose transfer had been interrupted waited for the hub's next attempt, up to 5 min,
  instead of going out at reconnection (D30).
- On network loss, the app still reported the network that was disappearing (it asked again for
  the active network instead of reading the callback): the core saw no change.
- Unchecking "Wi-Fi seulement" changed neither the displayed status nor the background job's
  constraint until the folder restarted (the status read a copy of the configuration); a job
  armed under the old policy is now replaced at launch.
- Only the body of a folder card opened its detail, not its title.
- `hlekkrctl folder add --device` only accepted a full identifier, contrary to the help.

### Other checks

`make check` (including `mobile/strings_test.go`: each problem kind has its label in the app);
tests with the race detector of `core/`, `cmd/` and `mobile/`; `make sim SEEDS=1000`;
`make fuzz FUZZTIME=30s` (ten targets); `make e2e` (7 min 06 s, thirteen tests);
`make build-arm64`; `make android-apk`; plugin validated (`omarchy plugin validate`). New core
tests: `TestNetworkPolicyAndCopies`, `TestRedialAfterSilentDrop`, `TestReconnectResumesPull`,
`TestWiFiBackAfterSilentDrop`, `TestShortSessionsBackOff` and `mobile.TestCore`; each of the last
four fails without the fix it covers.

A first threshold of 10 s for the redial delay (D30) took the untrusted node acceptance test
from 75 s to 116 s: lowered to 2 s, it is back to 74 s.

## Phase 6: Android, two-way sync (2026-12-04)

Same test bench as in phase 5: Android 16 emulator (AVD `hlekkr`), hub `pivot-recette` on the
host machine. The hub shares a `Documents` folder (send and receive) with the phone.

### Accepting a folder

The offered folder appears in the "État" (Status) tab; "Accepter" (Accept) opens the form:
location `/storage/emulated/0/Documents`, send and receive, any network with at most 25 MB per
file on mobile data. The hub's two files are on the phone by the end of the acceptance.

![Folder acceptance form](img/android-accepter.png)

### Criterion: a file modified on the PC arrives in under 20 minutes, screen off

App killed (process killed, without force stop), screen off, phone unplugged
(`dumpsys battery unplug`), **deep sleep forced** (`dumpsys deviceidle force-idle deep`),
battery optimization exemption granted; then `courses.txt` is modified on the hub.

| Wake-up | File | Arrival | Sync |
|---|---|---|---|
| WorkManager periodic job alone | `courses.txt` modified | **nothing in 25 min** | never started |
| alarm allowed while idle (D34) | `courses.txt` modified | 14 min 39 s | 2 s |
| alarm, next wake-up | `rapport.bin`, 3 MB, new | 14 min 32 s, identical | 2 s |

The first attempt failed: the job was ready but its delay constraint was never lifted.
WorkManager waits out its delay with an alarm that Android postpones, in deep sleep, to the next
maintenance window (`dumpsys alarm`: `*job.delay*` pushed back by 34 min, to 1 h after entering
idle), despite the exemption. Hence the `setExactAndAllowWhileIdle` alarm, exact without any
extra permission thanks to the exemption (`exactAllowReason=allow-listed`). The periodic job
remains for reboots; launched at the same time as the alarm, it is skipped ("another one just
ran").

The delay is at most 15 minutes plus the sync, 7 min 30 s on average.

### Battery: not measured over 24 h

The criterion asks for consumption measured over 24 h, which only a real phone allows: the
emulator does not model consumption (`Computed drain: 0`) and never suspends its processor.
Indicators collected by `dumpsys batterystats` over **1 h** under the conditions above (screen
off, deep sleep, reception of the 3 MB file included):

| Measure | Value over 1 h |
|---|---|
| wake-ups (alarm) | 4 |
| sync duration | 8.1 s in total (2 s each) |
| wake locks | 8.5 s |
| app CPU time | 1.13 s (916 ms user, 215 ms system) |
| network | 3.02 MB received (the file), 111 kB sent |

Extrapolated to 24 h: 96 wake-ups, about 3 min 15 s of activity and 27 s of CPU. The real cost
depends mostly on the radio (Wi-Fi or 4G woken up 96 times), to be measured on a phone.

### Conflict and files in error

Phone without network: `reunion.md` is modified on the phone, then on the hub; the hub also
creates `notes: v2.txt`. When the network comes back:

- the "État" tab shows "Conflit" (Conflict) and "Fichier en erreur" (File in error), with
  "Ouvrir le dossier" (Open folder);
- the folder detail shows both versions (46 B, by pivot-recette; 55 B, by the phone) and the
  three choices;
- "Garder le fichier" (Keep the file): the conflict copy goes to the phone's trash, then to the
  hub's; `reunion.md` keeps the PC version on both sides.

![Conflict and file in error](img/android-conflit.png)

`notes: v2.txt`: Android shared storage refuses `:`. The file was downloaded in full then refused
at rename, with a system message ("operation not permitted"). It is now reported before any
download, with this reason (D35); checked with `plan: v3.txt`: no temporary file created.

### Mobile data

`Documents` folder limited to 5 MB per file, phone switched to mobile data; the hub adds
`petit.bin` (1 MB) and `gros.bin` (10 MB), the phone `video.bin` (8 MB).

- `petit.bin` arrives; `gros.bin` waits: "1 fichier(s) de plus de 5.0 MB attendent le Wi-Fi"
  (1 file(s) over 5.0 MB waiting for Wi-Fi). The hub does not request `video.bin` and counts the
  phone as "en attente" (waiting) for it.
- Both folders are "à jour" (up to date), not "en synchronisation" (syncing): nothing moves in
  them (defect found here, fixed, see D32).
- "Réglages" (Settings), "Données mobiles" (Mobile data): "1.1 MB utilisés" (1.1 MB used) (the
  1 MB file and the exchanges' headers).
- Wi-Fi back: `gros.bin` on the phone and `video.bin` on the hub in 6 s, identical.

![File held back on mobile data](img/android-limite-mobile.png)

The monthly cap (all folders held back, `mobile-data-cap` problem, lifted by Wi-Fi or in the
following month) is checked by `TestMobileDataCap` and `TestMobileDataMonth`, not on the
emulator: the smallest cap offered is 500 MB.

### Not verified

- Battery over 24 h and a real phone: deep sleep triggered by the system (immobility) rather
  than forced, manufacturer-specific restrictions, real 4G radio.
- Transfer notification during a background reception: the acceptance run's transfers last less
  than the 2 s interval at which the core is polled.
- The label of dates and of the month follows the system language (English on the emulator:
  "December 2026"), whereas the app is in French.

### Defects found and fixed

On the emulator:

- reception blocked in deep sleep until the maintenance window (D34);
- folder "en synchronisation" endlessly when only files held back by the size limit remained
  (D32);
- file with a name refused by Android downloaded in full before failing, with a message that did
  not give the reason (D35).

Through the tests, during development:

- the author of a conflict copy was sometimes the device that had indexed it first (flaky test,
  D35);
- a background sync could last nine minutes for a device that never takes a file (D34);
- a file identical to a local block passed the size limit without requesting anything, which
  skewed the test (distinct contents since then; the behavior is intended, D32);
- the hub reported `stalled` for files held back by the phone's limit (D32).

### Other checks

`make check`; tests with the race detector of `core/`, `cmd/` and `mobile/`;
`make sim SEEDS=1000`; `make fuzz FUZZTIME=30s` (ten targets); `make e2e` (7 min 10 s, thirteen
tests); `make build-arm64`; `make android-apk`; plugin validated. New tests:
`TestMobileSizeLimit`, `TestMobileDataCap`, `TestMobileDataMonth`,
`TestExchangedIgnoresWhatNoOneTakes`, `TestRefusedNameFailsBeforeDownload`,
`mobile.TestSyncOnceEndsWithoutProgress`, `mobile.TestMobileSettings`, and the author of the
versions in `TestConcurrentEditKeepsBothVersions`. New command `hlekkrctl conflicts ID`.

## Local firewall traversal (D37, 2026-12-05)

Starting point: ufw is active on Omarchy and drops incoming connections. Two laptops could not
reach each other without opening port 22100, pairing included.

### Behind a firewall that drops every incoming connection

`TestFirewallTraversal` runs two nodes in a network namespace of their own (`unshare -rn`,
without root rights), on a dummy interface, behind an nftables rule that drops every new
incoming TCP connection (`meta l4proto tcp ct state new drop`, the equivalent of ufw's policy).
The test first checks that an ordinary connection does not get through.

| Step | Result |
|---|---|
| Pairing: B uses A's code; A cannot accept it, and calls it back when B announces the code it is using | paired in 10 ms |
| Ordinary session, folder offered, accepted, file received | 2.1 s after pairing |
| Session cut, twice, with the address pair still in `TIME_WAIT` | reconnected in 1.3 s then 0.8 s |

Defects found by this test and fixed:

- local discovery did not open its IPv4 socket on a machine without a default route
  (`net.ListenMulticastUDP` first joins the group on the default interface);
- the creator of a code called back the link-local IPv6 address seen by mDNS, while the device
  using the code called the code's addresses: the address pairs did not match. The device that
  uses a code now also calls the addresses where local discovery sees the creator.

### Preamble

`TestPreambleAcceptAndConnect`, `TestPreambleSimultaneousOpen` (16 simultaneous opens: both
sides always choose opposite roles, and each is the client part of the time),
`TestPreambleOtherDevice` (a preamble for another device, or a fake one, does not get a single
byte), `TestPreambleUnexpectedPeerAsServer` (the caller that the preamble makes the server
refuses any device other than the one it called), `FuzzServerRawBytes` (without a valid
preamble, the server sends nothing).

The hub seen from outside (`TestHubExposure`, to compare with the phase 3 table):

| Probe | Result |
|---|---|
| Arbitrary TLS 1.3 client, without a preamble | no bytes; connection closed by the hub |
| Client that knows the hub's `DeviceID` (preamble computed in the test according to `docs/CRYPTO.md` §2), with an arbitrary certificate | 32 bytes of preamble, then the handshake; certificate without a name; no bytes afterwards; disconnected after 10 s |
| The same without a certificate, or without the post-quantum group | `certificate required` alert, or `handshake failure` |
| HTTP request | 0 bytes |
| `nmap -sV --version-all` | `unknown` (previously `ssl/unknown`); the scan takes 5 min, each probe waiting for an answer that never comes |
| 14 rapid connections from the same address | 10 closed before any read |

### Other checks

`make check`; `make e2e` (12 min 41 s, fourteen tests; `TestHubExposure` goes from a few seconds
to 5 min 36 s, the time of the nmap scan); `make build-arm64`, Android and darwin builds; plugin
validated. The `TestFirewallTraversal` bench runs with `make check` when `unshare`, `ip` and
`nft` are available.

## Problems shared within the group (D38, 2026-12-05)

Request: see from the laptop the errors of the devices that nobody watches.

### With real daemons

`TestHubProblemsSeenElsewhere`: a hub whose public address points to a closed port, and a laptop
connected to it.

| Step | Result |
|---|---|
| The hub reports `hub-unreachable`; the laptop connects to it | the problem appears on the laptop under the hub's name, in `hlekkrctl status --json` (`source`, `sourceName`, `reported`) and as text |
| Desktop notification on the laptop | "pivot injoignable à son adresse publique (pivot)" |
| `hlekkrctl dismiss hub-unreachable --source pivot` from the laptop | 0 warnings cleared: it is a state of the hub, not a warning, so it stays |
| Public address fixed on the hub, hub restarted | the problem disappears from the laptop |

Output of `hlekkrctl status` on the laptop:

```
Problèmes (1) :
  [attention] (pivot) pivot injoignable à son adresse publique - localhost:35297: dial tcp [::1]:35297: connect: connection refused
      signalé par pivot (VVHQ-2C) le 2026-12-05 01:44:44
```

### Through the core tests

- `TestProblemsShared`: hub, laptop and phone; the laptop and the phone know each other but never
  reach each other. The phone sees the laptop's error through the hub; it clears the laptop's
  warning, the request goes through the hub, and the warning disappears everywhere. A problem
  that concerns the phone is not shown to the phone. The other devices' lists survive a restart.
- `TestProblemsUntrusted`: the untrusted node sends its problems, relayed to the second trusted
  device; it receives no list; a list it forges for another device, and its clear request, are
  ignored.
- `TestReportOrder` (an older list, or one with the same date, does not replace the most recent
  one), `TestProblemsFromPB` (invalid form discarded, texts cut on a character boundary),
  `TestProblemsToPBTruncates` (errors first, 200 at most, the number omitted last),
  `FuzzProblemsFromPB` (1 min, 840,000 lists); panel (`problems reported by another device`),
  notifications (the same problem on another device is a separate notification).

### Defects found and fixed

- `hlekkrctl status` followed the "fiche de secours" (recovery sheet) action with
  `%!(EXTRA …)`: it has no parameter, and it was formatted like the others;
- a problem with neither folder nor device was displayed with an empty location ("… :  -
  message");
- `docs/HUB.md` still described the hub as it was before the preamble (D37): handshake offered
  to any TLS client, `ssl/unknown` for nmap.

### Other checks

`make check`; `make e2e` (13 min 29 s, fifteen tests); Android build; plugin validated.

## Two real laptops, version 0.7.0 (2026-12-05)

The Arch package 0.7.0 is installed on two Omarchy laptops on the same Wi-Fi network, ufw active
on both (`systemctl is-active ufw`). These are the two machines that could not reach each other
in 0.6.0. No firewall rule was added, and the package's ufw profile is not enabled. The ufw rules
themselves were not read: that requires root.

| Step | Result |
|---|---|
| `hlekkrctl pair --folder test` on the first, `hlekkrctl pair CHAÎNE` on the second | paired; session opened within the same second, on both sides, between the global IPv6 addresses (port 22100 on each side) |
| Folder offered, accepted with `folder add` | first file received a few seconds later |
| Addition, modification, deletion, in each direction | 0.5 to 0.8 s, polling every 0.25 s |
| Random 5 MB file in a subfolder | same SHA-256 on the other side |
| Trash | each version replaced or deleted by the sync is in `.hlekkr/trash/<date UTC>/` on the side that received it |
| Unreadable file (`chmod 000`) on the second | the first shows `[attention] (x13) fichier en erreur : test/illisible.txt - open illisible.txt: permission denied`, then `signalé par x13 (JAE2-NY)` |
| File readable again, folder rescanned | problem gone from the first in 4.6 s |
| Omarchy panel enabled (`omarchy plugin enable fr.rvier.hlekkr`) | "à jour" icon in the bar; no QML error in the shell log |

Not verified: the desktop notification for the problem coming from the other machine. Omarchy's
notification server offers no history on the command line.

Only one thing came as a surprise: the trash is timestamped in UTC (`20261205-144723` for an
event at 15:47 Paris time), like conflict copies, and the documentation did not say so. The
README now states it.

## Real untrusted node, version 0.7.0 (2026-12-05)

An Ubuntu 24.04 x86_64 VM, on a different network from the laptops, reached through a VPN.
0.7.0 binaries identical to the laptops' ones, user service with `linger` (`docs/HUB.md`). On
the VM side `hlekkrctl join`, on the laptop side
`hlekkrctl adopt CODE --trust untrusted --folder test`.

| Check | Result |
|---|---|
| Adoption | "adopté, non fiable" (adopted, untrusted); both laptops see it connected, untrusted |
| Folder kept | vault of 10 entries (3 deletions) and 9 blocks, "aucune clé ici" (no key here) |
| Delay | a file created on a laptop arrives in the vault in 1.3 s |
| Nothing in plaintext | file names, texts and folder label searched for in the VM's data: absent |
| Recovery sheet | the laptop shows "fiche de secours à imprimer", as expected |

## Redesigned Android interface (D39, 2026-12-05)

On the emulator (Android 16, 1080×2400 phone), each screen walked through before and after:
État, Dossiers, folder detail, Appareils (Devices), Ajouter un appareil (Add a device), Montrer
un code (Show a code), Réglages, scanner (simulated camera, viewfinder frame).

| Flow | Result |
|---|---|
| Pairing link opened from elsewhere, to an address that does not answer (192.0.2.1) | confirmation request; "Connexion à JAE2-NY…" (Connecting to JAE2-NY...) while waiting; after 30 s, "L'appairage n'a pas abouti" (Pairing did not succeed), the reason in French, the core's message in small print, **Réessayer** (Retry) and **Scanner un autre code** (Scan another code) |
| Montrer un code | code at full brightness, remaining time counted down, copyable link |
| Relative dates on an emulator set to English | "Dernier échange hier" (Last exchange yesterday), no longer "Yesterday" |

Not verified: reading a real code with the phone's camera. The first attempt, before the
redesign, had shown nothing visible; it is to be redone on the Pixel 8.

`make check`; APK build; interface texts all defined and all used.

## Omarchy panel management window (D41, 2026-12-06)

Each view rendered offscreen by Quickshell (`QT_QPA_PLATFORM=offscreen`), with Omarchy's
components and the real data of xps's daemon (three devices, one folder, two offered folders),
then captured:

| View | Result |
|---|---|
| List | folders with status, offered folders with the device offering them, devices with trust and last contact, "Nouveau dossier" (New folder) and "Ajouter un appareil" entries |
| Folder | path, identifier and type; Ouvrir, Rescanner, Suspendre, Arrêter la synchronisation (Open, Rescan, Pause, Stop syncing); "Partagé avec" (Shared with) and one button per device to remove the share |
| Device | known addresses, copyable identifier, folders shared with it, removal from the group explained |
| Offered folder | offered path under the home folder, "Synchroniser ce dossier ici" (Sync this folder here) |
| Nouveau dossier | warning about folders with the same name, path, name, type, devices to check |
| Ajouter un appareil | trust, granted folders, code; string of a device without a screen |

Model tests: shares of a folder and of a device, identifier with a random suffix and valid,
arguments of `hlekkrctl folder add`, an adoption that only accepts a `join` string (`--socket …`,
a `pair` string, extra text: refused). `omarchy plugin validate`, `qmllint` (same warnings as
the panel, due to Omarchy's modules), `make check`.

Not verified: the window in the running shell, on click. The xps session was locked, and Omarchy
then refuses to restart the shell, which is needed for it to see the plugin's new files.

## Terminal interface `hlekkrctl ui` (D42, 2026-12-06)

Launched on xps against the real daemon (three devices, one folder, two offered folders, a
problem relayed by the phone), in a 110×30 tmux terminal then an 80×24 one, and read through
terminal captures:

| View | Result |
|---|---|
| List | problems, folders with status, "Nouveau dossier", offered folders with the device offering them, devices (● connected, ○ not), "Ajouter un appareil" |
| Problem | translated title, device reporting it and since when, message |
| Folder | status, number of files and size, path, identifier and type, "Partagé avec" and the status of each device |
| Device | last contact and trust, full identifier, known addresses, shared folders, removal from the group explained |
| Nouveau dossier | path entry with the warning about folders with the same name |
| Ajouter un appareil | code or adoption, trust, folders to check, explanations wrapped in a narrow window; cancelled with Esc before any call to the daemon |
| 80×24 | left column narrowed, truncation with "…", no line overflowing |

`q` quits and restores the terminal; an input that is not a terminal, or `--json`, is refused.
No action was launched on the real daemon: sharing, removing a share, stopping, removing a device
(after confirmation, and nothing on Enter or on `n`), creating a folder, accepting an offered
folder, adopting (a `pair` string refused), closing the code as soon as the device appears and
clearing a warning are played by the tests against a fake daemon that records each call. Other
tests: each screen line is exactly the terminal's width at all sizes, with a device name
containing escape sequences and a bidirectional mark (replaced by "?") and a label in wide
characters; keys split between two reads; no wrapped line starts with "»" or ":".

Not verified: over SSH from another device (yacastvm, the Pi), and in a terminal window on screen
(only tmux, detached).
