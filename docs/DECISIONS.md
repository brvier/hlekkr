# Architecture decisions

One entry per decision not covered by `SPEC.md`: context, choice, rejected alternative.

## D1. Project name: `hlekkr` (phase 0)

- Context: `SPEC.md` used the provisional name `syncd`, to be kept configurable.
- Choice: `hlekkr` (the repository name). Binaries `hlekkrd` and `hlekkrctl`, reserved directory
  `.hlekkr/`, scheme `hlekkr://`, mDNS service `_hlekkr._tcp`, socket `hlekkr.sock`, plugin
  `fr.rvier.hlekkr`, application `fr.rvier.hlekkr`. All derived from constants in `core/brand`.
- Rejected: `syncd`, too generic (likely collision with other tools and services).

## D2. SQLite driver: `github.com/ncruces/go-sqlite3` (phase 0)

- Context: we need a driver without cgo, to build the hub binary for `linux/arm64` without a cross
  compiler (absent from the machine), and one that works in the gomobile AAR.
- Trial (`poc/sqlite`): `modernc.org/sqlite` v1.64.0 and `github.com/ncruces/go-sqlite3` v0.38.2
  both build with `CGO_ENABLED=0` for `linux/arm64` and `android/arm64`, and the gomobile AAR (arm64
  and x86_64) builds with either one.
- At run time on the Android x86_64 emulator, `modernc.org/sqlite` kills the application: `SIGSYS`
  (seccomp), system call 6 = `lstat`. Its libc, translated to Go, makes its system calls itself and
  uses calls that are forbidden to Android applications on x86_64. `ncruces` goes through Go's `os`
  package and works: `ok sqlite=3.54.1`.
- Choice: `github.com/ncruces/go-sqlite3` everywhere (Linux, hub, Android), a single driver. Since
  v0.38, SQLite is compiled to WebAssembly in it and then translated to Go: no embedded runtime.
- Rejected: `modernc.org/sqlite` (the crash above; on a real arm64 phone the `lstat` call does not
  exist and the problem would probably not arise, but the emulator would become unusable for tests);
  `github.com/mattn/go-sqlite3` (cgo); two drivers depending on the platform (two behaviors to
  test).

## D3. gomobile: `tool` directive in `go.mod` (phase 0)

- Context: the current version of `gomobile bind` requires `golang.org/x/mobile` to be in the
  dependency graph of the bound module (go.dev/issue/77183).
- Choice: `go get -tool golang.org/x/mobile/cmd/gobind`, which adds a `tool` directive to `go.mod`.
  Does not affect the Linux binaries.

## D4. Android: build toolchain versions (phase 0)

- Choice: Gradle 9.9.3 (versioned wrapper), Android Gradle Plugin 9.5.3 (Kotlin built into AGP),
  Kotlin and Compose plugin 2.5.0, Compose BOM 2026.12.00, `compileSdk` 37.2, `targetSdk` 36,
  `minSdk` 30. Gradle runs with the JDK shipped with Android Studio (`/opt/android-studio/jbr`, JDK
  25), since the system JDK (27) is newer than what Gradle accepts.
- `minSdk` 30 (Android 11): this is the level where `MANAGE_EXTERNAL_STORAGE` exists; below it, a
  second storage access path would be needed for devices more than six years old.
- The `android-37.2` platform was installed in the SDK: current AndroidX libraries require it for
  compilation.

## D5. Phase 0 verified on an emulator, not on a phone (phase 0)

- Context: no phone was plugged in during phase 0.
- Choice: the AAR + SQLite trial runs on an x86_64 emulator (API 36.1, Play Store image, 4 GB of
  RAM: with the default 2 GB, the guest kernel stops on "System is deadlocked on memory"). That is
  enough to validate the gomobile toolchain and the SQLite driver; it is not a measurement of
  background behavior, which remains to be done on a real device (`SPEC.md` §13).
- The emulator's software rendering (`-gpu swiftshader`) brings down `surfaceflinger` shortly after
  the application starts; unrelated to the Go core, but to keep in mind for screenshots.

## D6. Protocol encoding: protobuf (phase 0)

- Context: `SPEC.md` §9 leaves the choice open (protobuf or equivalent).
- Choice: protobuf (`google.golang.org/protobuf`), with the generated Go code committed to the
  repository so that the build does not depend on `protoc`. Robust decoding, already proven by
  fuzzing, and optional fields for the evolution of the protocol.
- Rejected: a home-made binary encoding (more code to fuzz, no gain); JSON (blocks in base64, +33%).

## D7. Omarchy plugin: `hlekkrctl --json` as a subprocess (phase 0)

- Context: the plugins shipped with Omarchy 4.5 (`panels/dropbox`, `panels/tailscale`) read the
  state of external tools through `Process` + `SplitParser`; none of them opens a socket.
- Choice: the plugin runs `hlekkrctl --json …` and `hlekkrctl events --json` (one JSON line per
  event). The QML contains no business logic.
- Rejected: an HTTP client over a Unix socket in QML, not available without a native module.

## D8. Equal versions, different contents: treated as concurrent (phase 1, amended by D80 and D90)

- Context: resolving a conflict records the merge of the version vectors, without a new event. The
  simulation bench (seed 100886, 4 devices) showed that two devices that resolve conflicts from
  different partial views can obtain the **same vector** for two different states (deleted on one,
  present on the other). Compared on the vector alone, they believed they were up to date and
  diverged forever, with no visible error.
- Choice: two entries with the same vector are considered identical only if everything they say
  about the file is identical (canonical encoding without the sequence number). Otherwise they are
  concurrent and settled by the usual rule (modification before deletion, most recent date, author,
  then encoding), and the loser keeps its conflict copy. Exception: a local modification in a
  receive-only folder, marked invalid, is still grouped by vector alone (replaced by D80).
- Rejected: incrementing the counter of the device that resolves a conflict. Each device resolving
  the same conflict would produce a different vector, concurrent again: the resolutions would
  restart endlessly.
- Verification: test `TestEqualVersionsDifferentContentConverge` (fails without the fix), seed added
  to the regression set of `sim/`, 1,000 standard scenarios and 3,000 long scenarios (4 devices, 400
  steps) without failure.

## D9. No folder for an untrusted device before phase 4 (phase 2, superseded by D20)

- Context: an untrusted device must only see ciphertext (`SPEC.md` §14); encryption of indexes and
  blocks only arrives in phase 4.
- Choice: configuration validation refuses any folder shared with an untrusted device
  (`config.ErrUntrustedShare`), as well as an untrusted pairing token that shares folders. The model
  sends it no folder, even if the configuration was edited by hand. The device can already be
  paired, announced and revoked.
- Rejected: sharing in the clear in the meantime (contrary to the specification).

## D10. Group declarations: acceptance rules (phase 2, amended by D52)

- Details: `docs/CRYPTO.md` §4. Summary: an announcement or a revocation is accepted only if its
  issuer is known and trusted, and both signatures are valid. An announcement never changes the
  trust of an already known device. A revocation is final against older announcements; only a later
  announcement brings the device back.
- A declaration from an untrusted device is ignored and reported only once: its fingerprint is
  remembered (the last 256), otherwise each reconnection, which resends all known declarations,
  would bring back the dismissed warning.
- `device remove` revokes (a signed declaration sent to the group) instead of a simple local
  removal: a silent removal would be undone by the next announcement received from another member.
- The declarations code lives in `core/pairing`, with no dependency on the node, so that it can be
  tested and fuzzed on its own.

## D11. Two keys for the same generation: the smallest wins (phase 2)

- Context: two devices that create the same folder before having talked to each other each create a
  generation 1.
- Choice: on receipt, the smallest key (byte order) replaces the other, everywhere; a
  `folder-key-conflict` event reports it. Without encrypted data (before phase 4), this costs
  nothing.
- To revisit in phase 4: a key already used to seal data on an untrusted node must no longer be
  replaced; sealing will wait until a single key exists in the group.
- **Revised in phase 4**: all received keys are kept (stored key format, version 2, automatic
  migration from version 1). The **current** key, which seals, is the one with the highest
  generation, then the smallest; all of them open. Thus an entry sealed with a "losing" key remains
  readable, and the group converges on the same current key without replacing anything. Waiting for
  a single key before sealing was rejected: a device alone with its node would never have sealed.

## D12. Local discovery and listening by default (phase 2)

- Choice: mDNS (`_hlekkr._tcp`) written with `golang.org/x/net/dns/dnsmessage`, multicast sockets
  shared with avahi. The instance carries the device identifier; the address used is the source of
  the packet and the port that of the SRV record: nothing in the packet can designate another
  machine. The announcement only suggests where to reach an **already known** device; the handshake
  always verifies its identity.
- A device only announces itself if it listens on all interfaces (otherwise the announced address
  would be unreachable), but always looks for the others. Without `listen` in the configuration, the
  daemon listens on `:22100`; `listen = []` turns listening off.
- A query is sent as soon as a new device becomes known (pairing, announcement), without waiting for
  the periodic query (1 min).
- Rejected: `hashicorp/mdns`, `grandcat/zeroconf` (broader dependencies for a few dozen lines);
  avahi over D-Bus (absent from Android and from the minimal Pi).

## D13. API paths for conflicts (phase 2)

- `SPEC.md` §11 mentions `POST /conflicts/{id}/resolve`. A conflict has no identifier of its own: it
  is designated by its folder and the name of its copy, which contains `/` characters. The route is
  therefore `POST /conflicts/resolve` with `{"folder", "name", "keep"}` in the body.

## D14. Omarchy panel: translations, `overview` command, notifications (phase 2, amended by D180)

- The plugin (`shell/`, identifier `fr.rvier.hlekkr`) carries its own translations
  (`shell/i18n/en.json`, `fr.json`) through `Commons.Translations`, as the shell intends: it follows
  the language chosen in Omarchy.
- `hlekkrctl --json overview` returns status, folders and devices in a single call: a single process
  per refresh. `hlekkrctl --json events --follow` triggers the refreshes.
- The project name appears, outside `core/brand`, in what cannot import Go: the manifest and the
  plugin's `CLI` constant, the files in `packaging/`.
- Desktop notifications: `notify-send` (option `-notify-command`), for each problem present on two
  consecutive checks (1 check every 5 s), so as to silence transient states; and for pairings and
  revocations.
- Logs: when `JOURNAL_STREAM` is set (systemd service), the daemon writes to journald through its
  native protocol, one field per attribute (`FOLDER=`, `DEVICE=`…), with no dependency.

## D15. MIT license and third-party component notices (phase 2, settled on 2026-12-04)

- Left open in phase 2, then chosen by the author: MIT, text in `LICENSE`. `packaging/arch/PKGBUILD`
  declares `MIT` and installs the text in `/usr/share/licenses/hlekkr/` (required by Arch for this
  license); the plugin manifest carries `"license": "MIT"`, like the plugins shipped with Omarchy.
  The future repository dedicated to the plugin will need to include a copy of `LICENSE`.
- Components contained in the binaries (surveyed with `go version -m` on the binaries and on the AAR
  library, and by resolving the Gradle dependencies of the APK), all compatible with MIT:
  - daemon, CLI and Go core of the application: Go standard library and runtime, `golang.org/x/net`,
    `x/sys` and `x/text`, `google.golang.org/protobuf` and `rsc.io/qr` (BSD 3-clause);
    `BurntSushi/toml`, `ncruces/go-sqlite3` and `ncruces/julianday` (MIT); `ncruces/go-sqlite3-wasm`
    (MIT-0, SQLite itself being in the public domain);
  - Android application only: `golang.org/x/mobile` (BSD 3-clause, binding code of `gomobile bind`);
    163 Android libraries (AndroidX, CameraX, Kotlin, kotlinx, ZXing, Guava and various
    annotations), all under Apache 2.0, except `checker-qual` (MIT); `camera-core` also contains
    code from libyuv (BSD 3-clause), and `jakarta.inject-api` provides a NOTICE file, to be
    reproduced under the Apache license. Licenses checked in the POM of each library.
  - The `go-cmp`, `x/tools`, `x/mod` and `x/sync` modules in `go.mod` only serve tests and tooling;
    the Gradle wrapper (Apache 2.0) is not distributed.
- BSD, MIT and Apache require their notice to be reproduced with a binary distribution:
  - `NOTICES`, produced by `make notices` (`internal/notices`) from the modules actually linked: the
    license text of each Go module, one copy per text. A test fails when it no longer matches the
    dependencies. The package installs it next to `LICENSE`;
  - the application shows `LICENSE`, `NOTICES` and its Android libraries (Réglages (Settings),
    Licences). The Gradle task `Notices` (`android/app/build.gradle.kts`) lists the libraries that
    Gradle resolves for the APK, and maps each one to a license through a table of prefixes; a
    library missing from the table makes the build fail, so that its license is checked before it is
    added. The texts come from the libraries themselves (`android/app/notices/`), except the one for
    libyuv, taken from its repository.

## D16. Hub: self-test, outside proof, dynamic DNS (phase 3, amended by D132)

- Self-test: the hub connects to its public address every 10 min (and after a successful DNS update)
  and must find itself there (`docs/CRYPTO.md` §3). This checks the name resolution, that the port
  is open, and that it is indeed the hub that answers.
- Limitation: seen from inside, the self-test does not always take the same path as an outside
  client. In IPv6, the connection to its own address stays within the machine and does not cross the
  home router's firewall; in IPv4, it depends on the home router's "hairpin NAT". Hence a second
  proof: a session opened by a known device from a non-local address ("dernière connexion depuis
  l'extérieur", last connection from outside). `hub-unreachable` only appears after two consecutive
  failed self-tests **and** no outside connection for an hour. Only a real client outside the local
  network proves that the port is open: this is what the phase 5 acceptance run will check.
- Dynamic DNS: `ddns_command` is passed to `/bin/sh -c` at startup and then every `ddns_interval`
  (10 min by default), with at most 1 min per run. No provider is known to the code; the command
  must be safe to run again without side effects. Two consecutive failures produce `ddns-failed`,
  with the last line of its output.
- Rejected: asking an outside service "what is my address" or "is my port open" (dependency on a
  third party, leaks the usage).

## D17. Announced public addresses, connection order and race (phase 3)

- A device announces its public address in each `ClusterConfig`; its peers keep it in their state,
  separate from the configuration addresses (which remain those of the user and of the pairing,
  never rewritten).
- Order of attempts (`SPEC.md` §6): known local IP addresses (private, loopback, link-local),
  addresses found through mDNS, then public names and addresses (configured or announced).
- Connections start in that order, each one 300 ms after the previous one or as soon as the previous
  one fails, and the first one that answers is kept: a phone away from home does not lose a timeout
  on the hub's local address before trying the public address. TCP connection timeout: 10 s.

## D18. Handshake rate limiting (phase 3)

- Before any handshake, per source (IPv4 address or IPv6 /64 prefix, the smallest block assigned to
  a subscriber): a credit of 10 connections, refilled by one every 2 s, and at most 4 simultaneous
  handshakes; 128 in total. Beyond that, the connection is closed without sending a single byte. The
  handshake and the authentication of an incoming connection have 10 s.
- Loopback and local addresses are limited like the others: the legitimate traffic of a device (one
  connection per peer, retried with exponential backoff) stays far below.
- Known limitation: an attacker with many /64 prefixes (a /48 contains 65,536 of them) can occupy
  the 128 slots and delay the real clients; it gains nothing else. The `refusedConnections` counter
  of `/status` makes it visible.
- The TLS certificate no longer carries a name (empty `CN`): an arbitrary TLS client does not read
  the name of the software in the certificate.

## D19. Receiving many small files: cause of the open issue from phase 1 (phase 3, amended by D88)

- Symptom (phase 1, reproduced by `make e2e-big` in phase 2): 10,000 small files, receiver
  connected, no error, still 2,000 to 3,000 files left to receive after 10 min.
- Cause: it was not a deadlock but slowness, measured with a profile (`core/node`
  `TestManySmallFilesProfile`, `HLEKKR_PROFILE_DIR`):
  - each status read (notifications every second during a sync, panel, `hlekkrctl`) looked up, for
    the "en attente d'un appareil absent" (waiting for an absent device) list, two index entries
    **per item to receive**: 20,000 queries for 10,000 files, on the single SQLite connection that
    the receiving side was waiting for (65% of the CPU);
  - receiving wrote the index after each file (two transactions, each with its `fsync`) and synced
    two directories per file. In `/tmp` (memory), `fsync` costs nothing, hence a test that passed
    with `make e2e` and failed on a real disk.
- Fixes:
  - the waiting list reads nothing when all the devices of the folder are connected, and otherwise
    makes a single query limited to the absent devices;
  - the index is written in batches of 100; a name is only read back after the batch is written if
    it is in it;
  - durability order preserved: file content synced, rename, directory synced, and only then the
    index. Syncing the directory of a **new** name is grouped before the batch is written; for a
    **replaced** name it stays immediate (otherwise, after a power cut, the name would be missing
    and the next scan would see a deletion).
- Measurements, 10,000 files on the machine's disk (encrypted btrfs): more than 10 min (failure) → 1
  min 43 s in a single process, 3 min 12 s in the acceptance run with other tests in parallel. One
  `fsync` per file remains, needed before its rename.
- The `sim/` bench (power cuts that lose whatever is not synced) found a bug in the first version: a
  directory deleted further along in the same pass can no longer be synced. Seeds 201540 and 202518
  added to the regressions.

## D20. The untrusted node seen as a remote device (phase 4)

- Details of the construction: `docs/CRYPTO.md` §6.
- An ordinary folder can now be shared with an untrusted device (D9 lifted): the link is then
  **sealed** (sealed entries, encrypted blocks) instead of being in the clear. The model
  distinguishes three links: in the clear between trusted devices, sealed between a trusted device
  and a node, none between two nodes.
- On the node, the folder is a **vault** (`type = "vault"`, no path): a database of sealed entries
  in `<state>/index/<id>.db` and a store of encrypted blocks in `<state>/vault/<id>/`. A node that
  knows it is untrusted (group announcement) accepts on its own a folder offered by a trusted
  device; it cannot read anything in it. Removing a vault deletes neither its entries nor its blocks
  (they may be the only remaining copies).
- On a trusted device, the unsealed entries of the node are stored like the entries of an ordinary
  remote device: they join the normal decision (versions, conflicts, deletions), with no parallel
  code. The encrypted block identifiers are kept separately (`sealed` table) so as not to change the
  comparison of entries.
- Rejected: a separate index format for the node on the trusted device side (two decision paths to
  maintain and test).

## D21. What the node decides: nothing beyond dominance (phase 4, amended by D99 and D103)

- The node keeps one entry per file identifier and only adopts a version if it strictly dominates
  its own, after having received all its blocks. A concurrent version does not replace its own: the
  trusted device that receives it sees the conflict and resolves it as usual; its resolution, which
  dominates both, then goes through the node.
- Blocks that are no longer referenced stay for the trash retention period (`trash_retention_days`),
  then are deleted.
- Purge of old keys: requested by a trusted device only when it is no longer waiting for anything,
  finds all its entries on the node sealed with the current key, and has no unreadable entry; once
  per node and per key (`docs/CRYPTO.md` §6.6).

## D22. Sealed index identifier bound to the current key (phase 4)

- The index identifier that a trusted device presents to the node is derived from its index
  identifier and the current key. When the key changes, the node sees a new index: it forgets what
  the device had sent it and receives everything again, sealed with the new key. Without this, an
  interrupted resend would leave entries under two keys with no way of knowing how far it had got.
- In the other direction, the device asks the node to resend its whole index (`resend`) after a key
  change, to read what was unreadable to it.

## D23. Restore from a recovery sheet (phase 4)

- The sheet contains the keys: whoever reads it can read the folders. It does not cover the keys
  created after it (warning "fiche de secours à imprimer" (recovery sheet to print) until the next
  one).
- The restored device is trusted only by the node that accepts it, and is announced to nobody: for
  it to join the group, it is then paired normally. The two devices can already sync through the
  node without knowing each other (phase 4 acceptance run).
- Restore only writes into empty or missing directories (one per folder, named after its label):
  never over files.
- Known limitation: a new device does not detect an old valid version presented in place of the
  latest one (nothing to compare it with).

## D24. Malicious node for the acceptance tests (phase 4, replaced by D101)

- An honest node verifies the hash of each block it serves: a block altered on its disk never
  reaches a trusted device (the node refuses to serve it and shows it as an error,
  `vault-block-corrupt`). It is not repaired automatically: the trusted devices still have the data,
  but a restore from that node alone would not have this file.
- To verify detection on the trusted device side with real daemons, the acceptance run builds a
  daemon with the `malicious_node` tag, which serves its blocks without verification; no release
  build uses it.
- The altered, swapped and replayed entries and the forged deletion are produced by modifying the
  database of the stopped node (as its operator would), then restarting it.
- The `sim/` bench covers the same attacks, plus blocks altered in transit, over thousands of
  scenarios (`-vault=malicious`).


## D25. Network policy: "Wi-Fi seulement" (Wi-Fi only) means "unmetered" (phase 5)

- Context: `SPEC.md` §10 provides `wifi-only` and `any` per folder; the Go core does not see the
  phone's network.
- Choice: the application reports the default network to the core (`POST /network`): `unmetered`,
  `metered` or `none`, based on `NET_CAPABILITY_NOT_METERED`. A metered Wi-Fi (tethering from
  another phone) therefore counts as mobile data, which is what the user wants. A Linux daemon
  reports nothing: all its folders stay on any network.
- A folder forbidden by the network is held back in the model, not in the configuration: it
  disappears from the `ClusterConfig` messages sent, its peers keep what they know about it and stop
  counting the device as a source or as present (no `stalled`). When an allowed network returns, the
  exchange resumes where it left off (`docs/PROTOCOL.md`). No new message.
- On each network change, the sessions are closed and all devices are redialed: on a phone, the
  connections of the old network are dead.
- The application also provides the addresses of the device, which Go cannot list on Android 11 and
  later (netlink denied to applications); these are the ones its pairing codes announce.
- Deferred to phase 6 (`SPEC.md` §12): the maximum file size on mobile data and the monthly cap.

## D26. "Sauvegardée sur N appareils" (Backed up on N devices): same content, based on the received indexes (phase 5, amended by D135)

- A device counts for a photo if it has announced an equal or newer version of it, not deleted,
  valid, of the same type, and with the same content (block hashes, or the target of a symlink). The
  content is required because two concurrent versions with the same content are merged without a
  conflict (D8): the version alone is not enough.
- The count is based on the received indexes: a copy announced by a device that is now disconnected
  still counts (it has it, barring a loss on its side); a copy being transferred does not count yet.
  Trusted devices and untrusted nodes are counted separately, with a summary per folder: on at least
  one trusted device, on nodes only, nowhere else.
- Rejected: asking the peers to confirm on the fly (traffic, and nothing for the absent ones).

## D27. Background: WorkManager, MediaStore trigger (phase 5, amended by D191 and D193)

- A unique task ("media") waits for a change in the MediaStore images or videos (batching delay 5 s,
  at most 60 s), with the "unmetered network" constraint if all the folders that send are
  `wifi-only`, "connected" otherwise. It re-arms itself at the start of each run, and the
  application re-arms it at launch if its constraint no longer matches the policies.
- The run starts the core if the process was killed, redials all devices, rescans the folders, then
  waits until everything that can be exchanged with the reachable devices is done (`GET /exchanged`,
  twice in a row), within 9 minutes at most (WorkManager allows 10).
- Foreground service (notification "Synchronisation en cours" (Sync in progress), type `dataSync`)
  only for the runs triggered by a photo, for the duration of the transfer. Android allows this from
  the background for an application exempted from battery optimization, which the Réglages screen
  offers.
- No periodic wake-up in phase 5: receiving is the subject of phase 6.

## D28. Local discovery on the phone with `NsdManager` (phase 5)

- Go multicast does not work in an Android application (interfaces cannot be listed, multicast
  lock). The application looks for `_hlekkr._tcp` with `NsdManager` while it is visible and during a
  background sync, and passes each known device it finds to the core (`POST /discovered`); the core
  checks that the instance name starts with the announced identifier.
- The phone does not announce itself in phase 5: it is the one that calls; the others reach it
  through the addresses in its pairing codes when it is on their network.

## D29. The camera folder (phase 5)

- "Sauvegarder les photos" (Back up photos) creates `DCIM/Camera` as send-only, shared with the
  chosen devices, with the identifier `photos-` followed by the first 7 characters of the phone's
  identifier in lowercase (unique per phone, valid for the configuration).
- "Wi-Fi seulement" is checked by default: without a maximum file size on mobile data (phase 6), a
  video could exhaust a data plan. One tap unchecks it; a photo taken on 4G then goes out at once.
  Replaced in phase 6 by `any` with 25 MB per file (D32).
- On the hub, the offered folder is accepted like the others
  (`hlekkrctl folder add ID CHEMIN --type receiveonly`): nothing is accepted automatically.

## D30. Replaced sessions, delayed redial, receiving restarted (phase 5)

Three defects found on the emulator when switching from Wi-Fi to mobile data:

- the hub kept the session whose closing had never reached it (sent through an interface that had
  disappeared) and refused every new connection from the phone, until its idle timeout (6 min 30 s);
  the tie-break by identifier, meant for two simultaneous crossed calls, was wrongly applied. Now a
  new connection replaces the existing session, except for a crossed call less than 10 s apart;
- the phone, once refused, redialed at once, dozens of times per second. A session shorter than 2 s
  now delays the redial, with a delay that doubles each time. A first threshold of 10 s slowed down
  the phase 4 acceptance run (node restarted several times in a row: 53 s for a step that takes 5);
- once reconnected, the phone does not resend what the hub already knows: a photo whose transfer had
  been interrupted waited for the hub's next attempt (up to 5 min). Connecting now restarts
  receiving for each shared folder.

Each one has its test (`core/node/redial_test.go`), which fails without the fix.

## D31. Android acceptance run on an emulator, following D5 (phase 5)

- Still no phone plugged in: the phase 5 acceptance run takes place on the emulator (Android 16,
  image 36.1), the hub being a daemon on the host machine.
- Image 36.1 is newer than the installed emulator (36.2.11, which reports it): reading back an image
  of the screen triggers an assertion in the guest graphics driver, which brings down
  `surfaceflinger` (navigation bar sampling) or `system_server` (snapshot of a task that was left,
  for example with the Home button). Workarounds: host GPU (`-gpu host`), three-button navigation,
  screenshots through the emulator console, application stopped with `run-as … kill` rather than
  left. Updating the emulator or installing another image is left to the user.
- The simulated Wi-Fi drops by itself from time to time, and sometimes only comes back when the
  emulator restarts.
- Not verifiable here: real 4G (the emulator's "mobile" network goes through the host machine, and
  the hub is reached at its local address, not at its public address), the behavior of a real phone
  in deep Doze, the battery (`SPEC.md` §13).

## D32. Maximum file size on mobile data, announced to peers (phase 6)

- Context: `SPEC.md` §10 provides "`any` with a maximum file size on mobile data". The phone can
  hold back what it receives, but what it sends is requested from it by the others.
- Choice: on a metered network, an `any` folder with `mobile_max_file_size` only exchanges files up
  to that size, in both directions. The limit in force goes out in each `ClusterConfig`
  (`max_file_size`, a new field, ignored by an earlier version): the peers do not request larger
  files from the phone and count it as absent for those files. The phone does not pull them, and
  refuses (`BLOCK_BUSY`) a request for a plaintext block that arrives during a change of limit.
- A held-back file is neither an error nor a lack of progress: it does not trigger `stalled`, and is
  shown ("N fichiers de plus de 25 Mo attendent le Wi-Fi", N files over 25 MB waiting for Wi-Fi). A
  folder where only held-back files remain is "up to date", not "syncing", on both sides: nothing
  moves in it (defect seen on the emulator, where the state stayed at syncing on mobile data). The
  peer waiting for these files keeps the phone in its "en attente de" (waiting for) list. The file
  goes out when an unmetered network returns or as soon as the limit is raised.
- A block already present locally (same content elsewhere in the folder) is copied without
  requesting anything: the file then goes through, without mobile data.
- An untrusted node applies the limit to the encrypted size of the entry, which is slightly larger:
  a file just under the limit may wait for Wi-Fi.
- Camera folder, and any new folder: `any` with 25 MB by default (D29 imposed Wi-Fi for lack of this
  limit). A photo goes out over 4G, a video waits for Wi-Fi.

## D33. Monthly mobile data cap (phase 6)

- The phone counts the bytes of its connections (TLS included, in both directions) while the network
  is metered, per calendar month in local time; the count is kept in `state.json` (every 30 s if it
  has changed, and on each network change: the process can be killed at any time).
- Cap reached: all folders are held back as if they were `wifi-only`, and the `mobile-data-cap`
  problem is shown as long as the network is metered. The following month or an unmetered network
  lifts the hold.
- The cap is exceeded by whatever was being transferred at that moment (a few 1 MiB blocks at most):
  it protects against an exhausted data plan, not to the exact byte. It only counts what the
  application does, not what the operator measures (IP headers, retransmissions).
- When the month goes back, because the phone changed time zone on the first night or because its
  clock was ahead, the count does not start again from zero: what that month had used before it was
  left (`before`, in `state.json`) and what was counted since are added. One month back only. The
  API does not show that figure. Verification: `TestMobileDataMonthGoesBack`.

## D34. Receiving on the phone: periodic wake-up (phase 6)

- Two triggers, every 15 minutes, with the "unmetered network" constraint if all active folders are
  `wifi-only`, "connected" otherwise:
  - an **alarm** allowed in Doze (`setExactAndAllowWhileIdle`), re-armed at each trigger and at the
    start of each sync, which enqueues an immediate sync;
  - the periodic task of WorkManager (15 min, the minimum), which survives a reboot, where alarms
    are lost: its first run re-arms the alarm.
  A periodic sync less than 5 minutes after another one is skipped.
- Why the alarm: the acceptance run on the emulator, in forced deep Doze, received nothing in 25
  minutes with the periodic task alone. WorkManager waits for the end of its delay with an alarm
  that is not allowed in Doze: Android postpones it to the next maintenance window (1 h after
  entering deep Doze, then up to 6 h), **even for an application exempted from battery
  optimization**. A phone left on a table overnight would have received at best once an hour.
- The battery optimization exemption remains necessary: it gives the application network access
  during Doze, and the right to exact alarms without any other permission (Android indicates this
  with `exactAllowReason=allow-listed`). Without it, the alarm is inexact (10 minutes, up to 3/4
  late) and Android may cut the network: the receive delay is no longer guaranteed. The Réglages
  screen offers it.
- The transfer notification (foreground service) is only shown if files are moving: the core
  indicates it (`Transferring`) as soon as there is something to receive from a reachable device or
  to deliver to it. A wake-up that finds nothing to do stays invisible.
- A background sync stops if nothing has moved for 60 s (no index message and no block exchanged): a
  device that never takes a file (paused folder, file in error on its side) no longer makes it last
  nine minutes every quarter of an hour. It also ignores what nobody will take: files held back by a
  limit, send-only peers, local changes in a receive-only folder.

## D35. Conflict and error screens (phase 6)

- A conflict is resolved from the folder detail screen: the file and its conflict copy, with size,
  date and author, and three choices (keep the file, keep the copy, keep both), those of
  `POST /conflicts/resolve`; whatever is discarded goes to the trash.
- The author of the copy is read from its name, which carries the device of the losing version: its
  index entry is that of the device that indexed the copy first, not necessarily the author (defect
  found by a flaky test).
- Files in error, mass deletions awaiting confirmation and local changes in a receive-only folder
  are shown on the same screen; a problem on the status screen that has an action on a folder leads
  there.
- A name that Android's shared storage refuses (`" * : < > ? \ |`, allowed on Linux) is reported as
  an error as soon as the decision is made, with that reason, without downloading the file: on the
  emulator, it was downloaded in full and then refused at rename ("operation not permitted"), on
  mobile data if that was the network.
- Accepting an offered folder opens a form: location (root of the shared storage followed by the
  label, editable), direction (send and receive by default), network policy.

## D36. Logo (2026-12-04)

- Two interlaced chain links ("hlekkr": link, in Old Norse), one per device: turquoise for one,
  purple for the other, each one interrupted where the other passes over it. Ellipses rather than
  straight-sided links: two straight links on the same axis have coinciding edges and do not cross
  cleanly. The logo does not contain the name of the project.
- `docs/img/logo.svg` (transparent background, README) and `docs/img/icone.svg` (dark tile). The
  tile carries a grid of dots: the post-quantum key exchange (ML-KEM) is based on lattices.
- Android: adaptive icon (`res/drawable/ic_launcher_*.xml`, with a monochrome variant for the themed
  icons of Android 13 and later) and a white notification icon with a thicker stroke. The paths are
  the same as those of the SVGs, checked in the emulator's launcher.
- The Omarchy panel keeps its status glyphs: its icon tells the sync state, not the product, and the
  plugin manifest has no icon field.

## D37. Local firewall traversal (2026-12-05)

- Observation: ufw is active on Omarchy and drops incoming connections; two laptops therefore could
  not reach each other without opening port 22100, pairing included. Syncthing gets through thanks
  to QUIC (UDP: two crossed calls from the same port traverse both firewalls) and to its public
  relays, to which it stays connected permanently.
- Choice: the same idea over TCP, TCP simultaneous open (`docs/PROTOCOL.md`, firewall traversal). A
  device that listens on all interfaces calls from its listening port; local discovery makes both
  sides call at the same moment. The preamble (`docs/CRYPTO.md` §2) decides which side is the TLS
  client, which TCP no longer provides. Pairing gets through too: the device using the payload
  announces itself with the creator's `DeviceID`, and the creator calls it back.
- The preamble is bound to the called `DeviceID` rather than to a fixed string: with a fixed string,
  published with the code, a scan of the Internet would recognize every hub. Thus a client that does
  not know the `DeviceID` gets nothing from the hub, not even the TLS handshake (`TestHubExposure`
  now checks this). The trade-off: a device that answers at a stale address closes without
  answering, and the `unexpected-peer` event no longer occurs in that case; the call fails as it
  would towards an unreachable address.
- ufw profile in the package (`/etc/ufw/applications.d/hlekkr`) for what simultaneous open does not
  cover: a phone does not listen and does not announce itself, so it only reaches a laptop behind a
  firewall if the laptop's port is open, or through the hub.
- `SO_REUSEPORT` would let a second daemon of the same user share the listening port (and even
  before that, its folders were already open: the busy port only stopped the second daemon
  afterwards). Hence a lock (`flock`) on the `lock` file of the state directory, taken before
  opening anything at all: a second daemon on the same state stops at once.
- No compatibility with previous versions: a device without the preamble no longer connects. None
  was deployed; the message version (`protocol.Version`) does not change, the preamble carries its
  own version in its label.
- Rejected: QUIC (absent from the standard library; `quic-go` and `x/net/quic` encrypt packets with
  their own code, contrary to the "cryptography: standard library only" rule); public relays (a
  third-party server, which the hub replaces); opening the firewall from the package itself (a
  package does not change the firewall without being asked to).
- Verification: `TestFirewallTraversal` runs two nodes in a network namespace (`unshare -rn`) where
  nftables drops any new incoming connection: pairing, then sync of a file. Skipped without
  `unshare` or `nft`.

## D38. Problems shared within the group (2026-12-05)

- Request: to see from a laptop the errors of the other devices, some of which (hub, untrusted node)
  have no screen and are watched by nobody.
- Each device sends the list of its problems (`ProblemReport`, `docs/PROTOCOL.md`) to its connected
  trusted devices: when the session opens, then whenever the list changes. It is recomputed after
  events, at most every 10 s, and every minute without events for the states that only depend on
  time (absent device).
- Trusted devices keep the last list of each device and relay it: the laptop sees the phone's
  problems through the hub, without ever reaching the phone. A list is only relayed if it is new,
  which stops the propagation (like declarations). Only the clock of the originating device dates
  its list: clock skew between devices has no effect; a clock that goes backwards does not block the
  following lists (the timestamp of the last one is kept in `state.json`).
- Never towards an untrusted node: problems name files. An untrusted node sends its own (damaged
  block on its disk…); a trusted device only accepts them from it if they are the node's own, and
  relays them.
- No signature by the originating device: the session that brings the list authenticates it, and
  only a trusted device can relay the list of another one. A trusted device could make up the
  problems of another one; it already has the files and the keys.
- Display: the problems of the device itself, then those of the others, with the name of the device
  that reports them and the time of its list. Omitted: a problem about this very device (the hub
  finds it absent, yet it is here); a problem already shown that is about another device or about
  what all the devices of a folder share (conflict, recovery sheet). The problems of the others
  count in the overall status and produce a desktop notification.
- The list of an absent device stays displayed, dated: it is its last known state, and the absence
  itself produces `stale-device`.
- Actions: those that act on files or keys stay on the device concerned. A warning that can be
  dismissed can be dismissed from another device (`DismissProblems`,
  `hlekkrctl dismiss … --source APPAREIL`), directly or through a trusted device connected to both:
  otherwise a warning from the hub would stay displayed everywhere until someone connects over ssh.
- Bounds: 200 problems per list, errors first; beyond that, the last one (`problems-truncated`)
  gives the number omitted. Message 1 KiB, file name 4 KiB; a problem with an invalid form (type,
  device) is discarded.
- Protocol version 2, for the two new messages. Version 1 is no longer accepted: it already no
  longer got past the preamble (D37).

## D39. Redesign of the Android interface (2026-12-05)

- Observation, on the first try on a real phone: "the scan to add a device does not seem to work".
  The code was read, then nothing more could be seen: the camera closed, the connection lasted up to
  30 s with no indicator, and the failure (in English, technical) was shown at the bottom of a
  screen that mixed "rejoindre un groupe" (join a group) and "ajouter un appareil" (add a device).
  Before that, image analysis at the default 640×480 reads poorly a pairing code that is dense
  (addresses and token) and shown on a screen.
- Scanner: analysis at 1600×1200 at most, try-harder decoding, a light code on a dark background is
  read too (`hlekkrctl pair` in a light terminal); a code that does not come from the application is
  reported and scanning continues. A code that has been read is enough on its own: the connection
  starts, with its progress, then its result; a link opened from elsewhere asks for confirmation.
  The scanner also accepts the `join` code of a device without a screen, which the phone adopts.
- Errors from the core stay in English (logs, CLI); the application translates those the user can
  act on (code refused, device unreachable, invalid string, permissions) and shows the original
  message in small print, for a bug report.
- Structure: four tabs, unchanged; the screens above them (folder, pairing, forms, sheet) form a
  stack, with a title bar and a back arrow, without the tab bar. The errors of an action go through
  a message at the bottom of the screen (snackbar), no longer at the bottom of the page.
- État (Status) screen: a sentence and a color for the status, the last exchange rather than "0
  appareil connecté" (0 devices connected; a phone only connects in order to exchange), then what
  awaits the person: missing permissions, offered folders, problems with their action. The device
  identifier moves to Appareils (Devices), the version to Réglages.
- A permission is requested where it blocks (file access to accept a folder, camera to scan), not
  only in Réglages.
- Icons drawn in the application (`ui/Icons.kt`), without an icon library: no extra dependency or
  license. Android dynamic colors; failing that, the turquoise of the logo. Relative dates formatted
  in French by the application: Android's follow the system language, and gave "Vu Yesterday" ("Vu":
  seen) on a phone set to English.
- Security: screenshots blocked while the recovery sheet is displayed; pairing link copied as
  sensitive content; code canceled when leaving the screen that shows it.

## D40. The phone announces itself, the computer behind a firewall calls it (2026-12-05)

- Observation: a phone did not pair with a laptop behind ufw without opening the laptop's port
  ("cannot reach … i/o timeout"), whereas two laptops get through since D37. The phone was already
  listening on its port and calling from it; it did not announce itself: the laptop could neither
  call it back during pairing, nor call it afterwards.
- Choice: the phone's core sends its mDNS announcements itself (`discovery.Announcer`), without
  querying or answering: Android keeps port 5353 for its own service, and the core cannot list the
  interfaces there. They go out from an arbitrary port, from each IPv4 address that the application
  gives to the core. Nothing changes on the computer side: a 0.7.0 daemon already calls back whoever
  announces `pair=`, and calls a known device that announces itself.
- Privacy: the phone only announces itself during a pairing, or on a network where the application
  has found a known device; a network change clears that finding (another network type, other IPv4
  addresses or another IPv6 prefix; a new temporary IPv6 address does not count as one). It
  therefore does not broadcast its `DeviceID`, which is fixed, on every public Wi-Fi; a scan of
  these networks does not find its port, and without the `DeviceID` nothing answers there (preamble,
  D37). This finding rests on an announcement that nothing authenticates: on a public network,
  whoever knows the `DeviceID` of a computer in the group can announce it and make the phone
  announce itself. And a computer announces its own on every network it goes through.
- Deviation from `SPEC.md` §9 ("mobile devices never listen"): the phone was already listening while
  the application was running; it is now also called, on the local network. The spec is updated.
- Rejected: announcing with `NsdManager`. Android's service announces as long as the registration
  exists, including when the application is frozen in the background, and does not allow repeating
  the pairing announcement every 3 s. The core, on the other hand, only announces when it is
  actually running.
- Limitations: IPv4 only; a network that does not relay multicast (guest Wi-Fi) still requires the
  ufw profile or the hub; a computer may call in vain, for up to 15 minutes, a phone that Android
  has frozen.
- Verification: `TestFirewallPhone` (firewall on the computer's port only, phone without mDNS in the
  core): pairing, sync, reconnection after a network cut. Without the announcements, the same test
  fails as on the real phone. `TestAnnouncer`: nothing outside of pairing as long as no known device
  is seen, one announcement per IPv4 address.

## D41. A management window in the Omarchy plugin (2026-12-06)

- Observation: on a computer, sharing a folder with a device, unsharing it, stopping a folder or
  removing a device could only be done with `hlekkrctl`. A phone thus created a second "Hlekkr"
  folder instead of receiving the one from the computer: nothing indicated that a folder is shared
  from the device that has it, nor how.
- Choice: a window in the existing plugin (type `panel` in addition to `bar-widget`,
  `shell/Manager.qml`), opened by the "Gérer les dossiers et les appareils" (Manage folders and
  devices) button of the panel (key `m`) or by
  `omarchy-shell shell summon fr.rvier.hlekkr '{"folder": "ID"}'`. On the left the folders, the
  offered folders and the devices; on the right the details of the selected item, with its actions.
  Same rule as the panel: no business logic in QML, everything goes through `hlekkrctl`
  (`Service.qml`), and the pure functions are in `Model.js`, tested with node.
- Rejected: a Qt application in C++ (one more build toolchain for the same thing); a web interface
  served by the daemon (out of scope, `SPEC.md` §2, and an attack surface to protect); a terminal
  interface (an extra dependency or extra display code; added later, D42). The window only works in
  the Omarchy shell.
- Actions that are hard to undo ask for confirmation, with "Annuler" (Cancel) preselected: stopping
  a folder (its files stay), removing a device (revocation sent to the group). Sharing and unsharing
  do not ask: one undoes the other.
- A folder created from the panel or the window now has an identifier with a random suffix
  (`musique-ab12c`), as on Android: two devices that create "Musique" must not get the same
  identifier by chance, hence the same folder with two keys.
- Adoption only accepts a `…://join?…` string: pasted text never becomes another command or an
  option of `hlekkrctl`.
- Omarchy keeps the list of a plugin's files as seen at its startup: after an update that adds files
  to the plugin, `omarchy restart shell`.

## D42. A full-screen interface in the terminal: `hlekkrctl ui` (2026-12-06)

- Observation: the management window (D41) only exists in the Omarchy shell. On the hub, on yacastvm
  or on a headless node, sharing a folder or removing a device remained a series of `hlekkrctl`
  commands with identifiers to copy by hand.
- Choice: a `hlekkrctl ui` command, with the same functions as the window: folders, offered folders,
  devices and problems on the left, details of the selected item on the right, keyboard actions,
  choices and input in the right column. It reads the local API every two seconds, like the panel,
  and calls the API directly (`internal/tui`), without going through subprocesses.
- No extra dependency: raw mode and terminal size through `golang.org/x/sys/unix`, already present
  for inotify; display with ANSI sequences (alternate screen, full redraw of the screen on each
  change, synchronized update to avoid flicker). Terminal interface libraries (bubbletea, tcell)
  would bring in about ten modules for a two-column screen.
- State and display are tested without a terminal: a key goes in, a screen of text comes out, a fake
  daemon records the calls.
- The same confirmations as the window (stopping a folder, removing a device, applying deletions),
  with "non" (no) by default: only the `o` key (or `y`) confirms.
- What comes from other devices (names, labels, problem messages) goes through a filter before
  reaching the terminal: control characters and bidirectional direction marks are replaced with "?".
  Otherwise a device name could change the window title, move the cursor or disguise the display.
- The path suggested for an offered folder is `~/` followed by its label, without separators or a
  leading dot: a ".." label no longer leads outside the home directory. Same fix in the panel
  (`Model.suggestedPath`).
- Outside Linux, the command replies that it only exists on Linux, like the daemon.

## D43. Sharing, unsharing and removing a device from the phone (2026-12-06)

- Observation: the application showed whom a folder is shared with, without being able to change
  that list or to remove a device from the group; a computer was needed. Stopping a folder existed,
  but only in the ⋮ menu, where it is hard to see.
- Choice: the same actions as the management window (D41) and `hlekkrctl ui` (D42). On the detail
  screen of a folder, a cross per device under "Partagé avec" (Shared with) and "Partager avec un
  appareil" (Share with a device). A device detail screen, opened from the Appareils tab: folders
  shared with it (crosses, "Partager un dossier" (Share a folder)), full identifier to copy,
  addresses, "Retirer du groupe" (Remove from group). "Arrêter la synchronisation" (Stop syncing) is
  also at the bottom of the folder detail screen.
- Difference from the computer: unsharing asks for confirmation on the phone. On a touch screen a
  cross is easily tapped by mistake, and the removed device receives nothing more until the folder
  is shared with it again. The confirmation reminds the user that the removal only applies to this
  phone: another device that shares the same folder with it keeps doing so.
- Sharing does not ask: it is undone with the cross.


## D44. Android lint without errors; nothing leaves the phone through Android backups (2026-12-06)

- Observation: `lintDebug` reported 6 errors and 68 warnings. Lint is not part of `make check`; it
  is run with `./gradlew lintDebug` in `android/`.
- Backups and device transfer: since Android 12, `allowBackup="false"` no longer prevents copying to
  a new phone. The secrets would not follow (Keystore, `noBackupFilesDir`), but the indexes and the
  configuration would: the new phone would have created a fresh identity for itself next to the
  history of the old one. Choice: exclude everything, cloud backup as well as transfer
  (`res/xml/data_extraction_rules.xml`, and `backup_rules.xml` for Android 11). A new phone pairs as
  a new device, which was already the case after an uninstall.
- Strings read during composition (`stringResource`, `LocalResources`) and not through the
  `Context`, which does not follow a configuration change.
- Labels of the API values (states, problems, trust…): listed in `ui/Labels.kt` instead of being
  looked up by name (`getIdentifier`), which is invisible to compilation and to lint, which thought
  they were unused. `mobile/strings_test.go` also checks this list. The `state_*` labels, actually
  unused (the status screen has its own sentences), are removed.
- Plurals where a number of files or days could be 1 ("1 fichiers"); the backup caption names the
  files ("12 fichiers sur au moins un appareil de confiance", 12 files on at least one trusted
  device). `tools:locale="fr"`: lint's spell checker was reading the strings as English.
- `core-ktx` declared: the application already called `androidx.core`, brought in by the other
  libraries (`docs/DEPENDENCIES.md`).
- Kept, with their reason stated where they occur: the exact alarm without `SCHEDULE_EXACT_ALARM`
  (it comes from the battery exemption, checked with `canScheduleExactAlarms()`, which lint cannot
  see) and the long path of the icon's dots (drawn once by the launcher).
- `OldTargetApi` remains: the application targets Android 16 (API 36) and platform 37 is installed.
  SDK 37 brings the `ACCESS_LOCAL_NETWORK` permission, which comes with the local network protection
  of Android 17; targeting Android 17 should make it mandatory for discovery and local connections,
  the heart of the application. That move will be made separately, with the permission request and
  tests on the phone.

## D45. A folder offer disappears with its folder; it can be ignored (2026-12-06)

- Observation: "Hlekkr", stopped on the phone, was still offered on the xps. The daemon never
  cleared an offer: only a restart made it disappear. And no interface allowed dismissing an offered
  folder that one does not want on this device.
- Withdrawal: when a peer's `ClusterConfig` no longer lists a folder, that peer's offer disappears;
  another connected trusted peer that still lists it takes it over. The same goes for a device
  removed from the group. A "Wi-Fi seulement" folder from a phone that switched to mobile data
  therefore disappears from the offers and comes back with Wi-Fi: that is the moment when it could
  sync, and no interface sends a notification for an offer.
- Ignore: `POST /offered/{id}/ignore`, `hlekkrctl folder ignore ID`, `x` in `hlekkrctl ui`, "Ne pas
  synchroniser ici" (Do not sync here) in the Omarchy window, "Ne pas synchroniser sur ce téléphone"
  (Do not sync on this phone) on Android, after confirmation everywhere (only the command line and
  the Android application allow going back on it). The choice is kept in the configuration
  (`[[ignored_folders]]`: identifier, name and the device that offered it): it holds across a
  restart, and a new offer of the same folder produces no event.
- Going back on that choice means accepting the folder: `POST /folders`
  (`hlekkrctl folder add ID CHEMIN`, "Dossiers ignorés" (Ignored folders) section on Android)
  removes it from the list. Even if the device that offers it is absent, the folder is shared with
  it and waits for its key, based on what the configuration kept, instead of creating a new one.
- `GET /status` gives the `ignored` list. No separate "stop ignoring": one only goes back on it to
  accept.

## D46. "Rester connecté" (Stay connected) option on Android (2026-12-06)

- Deviation from `SPEC.md` §10 ("no permanent connection"), on request: between two wake-ups (D34),
  the phone is unreachable; a change made elsewhere waits for up to 15 minutes, and a computer that
  receives the photos only moves forward at wake-ups (on 2026-12-06, the xps reported
  "synchronisation bloquée" (sync stalled) on the copy of the phone's photos, 20 GiB remaining,
  while the application was not open).
- Choice: an option, off by default: **Non**, **En Wi-Fi**, **Toujours** (No, On Wi-Fi, Always). It
  starts a foreground service that keeps the process, and therefore the core, alive and not frozen.
  The core keeps its sessions (ping every 45 s) and stays reachable on its port. Notification on a
  minimum-importance channel, imposed by Android for a foreground service.
- Type `specialUse` and not `dataSync`: since Android 15, a `dataSync` service is limited to 6 h per
  24 h for an application that targets API 35 or higher. `specialUse` has no limit; the
  justification (`PROPERTY_SPECIAL_USE_FGS_SUBTYPE`) only matters for the Play Store.
- The service transfers nothing itself: when a folder goes to `syncing` (files to receive), it
  starts the usual sync, which keeps the phone awake (WorkManager's wake lock) and shows its
  transfer notification until the end.
- En Wi-Fi: on a metered network, the service stops and a WorkManager task with the "unmetered
  network" constraint starts it again. The periodic wake-up and opening the application also start
  it again if it is missing. Android refuses this start from the background without the battery
  optimization exemption: only the wake-ups then remain, as without the option.
- No start at boot: the periodic task of WorkManager survives a reboot and starts the service again
  at the first wake-up, within 15 minutes.
- To be measured: the consumption over 24 h, with the option on in Wi-Fi mode (`SPEC.md` phase 6).

## D47. Android: a single home screen, in the style of the author's website (2026-12-06)

- Requested: the interface was found austere, and four tabs for an application that one mostly opens
  to check that everything is fine was too much. Replaces, in D39, the four-tab structure and
  Android's dynamic colors.
- A single screen: the status in one sentence, the problems to fix, the folders (offered and ignored
  ones included), then the first three devices, connected ones first, with **Tout voir →** (See
  all). A **+** menu (add a device, a folder, the photo backup) and a gear icon leading to Réglages,
  which now holds the phone's identifier. Pulling down syncs: the dedicated button goes away.
- Style taken from the author's website (Gruvbox "Runes" theme): background, bordered cards with 12
  dp corners, yellow for what acts, orange for the runes, aqua for what is safe, red for errors;
  very bold titles, names and dates in monospace; a section title preceded by its first letter as a
  rune. The light theme uses the author's light variant of Gruvbox. A few hues are darkened (light
  theme) or lightened (red of the dark theme) to keep a contrast of 4.5:1 on text.
- The status sits at the center of a dark "stone" in both themes, like the home page of the website:
  two circles and, between them, the name of the application followed by those of the group's
  devices in runes, which rotate during a transfer, with a glow in the color of the status. The
  runes are computed from the text (`runes()`), with the name of the application coming from
  `core/brand`; they are decorative, hidden from screen readers.
- No embedded font: Inter and the rune font of the website are web files, and would be one more
  dependency with its own license. The system fonts (Roboto, monospace, Noto runes) are enough.

## D48. Icon: the rune stone of the author's website (2026-12-06)

- Requested with D47: the turquoise and purple icon of D36 no longer matched the application.
  Replaces the colors and the tile of D36; the two interlaced links stay, the notification icon too.
- The links in Gruvbox yellow and orange, in the middle of the "stone" of the home screen: a dark
  disc, two circles and, between them, the name in runes three times, with an orange glow. Unlike
  D36, the icon now carries the name, written in runes only.
- `docs/img/icon.py` (`make icon`) draws `icone.svg`, `logo.svg` and the three layers of the
  adaptive icon from one geometry. The name comes from `core/brand` and goes through the table of
  `runes()` in the application; a rune the script cannot draw stops it, instead of drawing a gap.
- Vector drawables cannot use a font: each rune is a few strokes, drawn by the script. The stone (33
  dp radius) fits the 66 dp safe zone of the adaptive icon, so no launcher mask cuts the runes; the
  monochrome layer keeps the links and the two circles.
- Checked in the emulator's launcher, at the size of the home screen: the runes stay readable as
  texture, the links carry the icon.

## D49. A file gone during the scan is not an error; media store temporaries (2026-12-07, amended by D83)

- Seen on the phone: "Fichier en erreur" (file in error) on
  `.pending-1797198798-PXL_….jpg`, "no such file or directory". The camera writes a photo under
  that hidden name, then renames it once complete; the scan had listed the folder in between.
- A file or directory that disappears between the listing and the reading is treated like a file
  being written: skipped, no deletion inferred, and a new scan right away, which finds it under its
  new name or records its deletion.
- An error found by a scan is forgotten by the next complete scan that does not find it again: the
  error of a file since removed no longer stays until a restart. Errors of the pull are unchanged:
  cleared when the file is applied.
- `.pending-<digits>-*` and `.trashed-<digits>-*` names are ignored in every folder, as
  `.hlekkr/`: Android's media store hides behind them a photo still being written and the photos in
  its trash. Synchronizing them would send a half-written photo, then a second copy of every photo
  put in the trash. Ignored on Linux too, so that the devices agree on what the folder holds.

## D50. Light theme: a light stone, less yellow (2026-12-07)

- Requested: in the light theme, the black stone of the home screen (D47) stood out as a dark block,
  and the yellow of the background was too much.
- The stone follows the theme: in light, a pale card with Gruvbox light's rings (bg3) and gray
  runes, the glyph and its glow in the shades of the light theme. Dark stays as on the site.
- Background in Gruvbox light's "hard" variant (bg0_h), cards and tiles paler than Gruvbox's own:
  the yellow stays in the accents. Contrasts checked: 4.5:1 or more for text on the page and the
  cards.

## D51. Icon: a chain of three links (2026-12-07)

- Requested: a third link. Replaces the two links of D36 and D48 in the icon and the logo; a chain
  of three reads as a group of devices rather than a pair. The notification icon keeps two links:
  at 24 dp, three would no longer be told apart.
- Gruvbox yellow, orange and aqua, one per link. Shorter, closer links than before, with a thicker
  stroke, so that the chain keeps its size inside the stone and reads at launcher size.
- `docs/img/icon.py` computes the links instead of copying two paths: each one is interrupted where
  its neighbor passes over it (under the previous link at their upper crossing, under the next at
  the lower one), the end of the stroke at the same distance from the link above it as in D36. The
  number of links, their size and their colors are constants of the script.

## D52. Review of the cryptography: fixes to the logic around the primitives (2026-12-07, amended by D99, D141, D142, D147 and D149 and D237)

Requested: check the cryptographic part for flaws and implementation errors, and that it is
hybrid, post-quantum and elliptic curve. The hybrid holds on both axes (key exchange
`X25519MLKEM768` only; Ed25519 and ML-DSA-65 both required for sessions, statements and restore
proofs), and no error was found in the use of the primitives. The defects are in the logic
around them: six from the review, then fourteen from an independent second reading of the first
fixes, which were too narrow. `docs/CRYPTO.md` was changed first each time.

Group statements (§4):

- **A revocation could be made ineffective.** The date of the issuer decided between a
  revocation and an announcement, so a trusted device that was compromised could announce itself
  with a date in the future and have its later revocation refused as stale. Dates no longer
  decide between the two kinds: an announcement brings a revoked device back only if it names,
  by their hashes, every revocation recorded for it, which cannot be known before they exist. A
  revocation is dated after the same issuer's previous one only, never after an announcement: a
  first fix dated it after the recorded announcement, which a postdated announcement turned into
  a revocation the other devices refused as too far ahead. Statements more than 24 hours ahead
  are refused. Rejected: bounding the dates only, which leaves a window as wide as the bound.
- **What a revoked device signed stops counting.** A revoked device is not an issuer, also for
  what it signed before: a device that joins later cannot verify it. The members that remain
  state it again under their own signature: a trusted device takes over the revocations still in
  effect (its own revocation, which names the old one), and announces again the devices the
  revoked one had introduced. Without this, a device revoked by a member that was revoked later
  came back on every newcomer, an announcement that named a revocation the newcomer could not
  obtain stayed incomplete for ever, and the revocations to name grew without bound (now bounded
  by the number of trusted members; beyond 64 the pairing is refused). Rejected: keeping the
  statements of revoked issuers valid for ever, which makes a compromised key a permanent
  authority over the group.
- **Effects are applied after the whole batch.** A device that one batch announces and revokes
  was added, then removed: connected for a moment, with the folder keys sent. The registry is now
  brought to its fixed point first, revocations before announcements.
- **Revocations are never dropped for room.** The list sent to a peer holds every revocation
  first, then the most recent announcements; the registry file holds everything.
- The member that pairs a device announces every device it knows under its own signature: the
  newcomer trusts that member only and could not verify an announcement by another one. Found
  while testing: a device paired through the second member of a group did not learn the first.
- At startup, a device of the configuration that the registry holds revoked is removed.
- Limits kept, documented in §4: a pairing names only the revocations its device knows; a
  device away during a takeover may revoke again a device paired since; a revocation deleted
  with its issuer is valid again if that issuer is paired again; revoking a device does not
  revoke the devices it introduced.
- Compatibility: versions up to 0.10.1 compare dates, name nothing and keep one revocation per
  target. A group must run one side of this change: update every device before pairing or
  revoking. The registry file keeps its format; what it holds is read under the new rules. A
  device that was revoked, then paired again under such a version, is therefore held revoked
  (its announcement names nothing) and removed at startup: it is paired again. Rejected: bringing
  it back on its own at the first start, which no later start could tell from a revocation
  recorded just before a crash.

Untrusted node (§6):

- **Purged keys stayed accepted** (§6.4, §6.6). After a rotation, an entry sealed with an old
  key under a version that dominates was still taken from the node, a deletion included: whoever
  kept an old key and controlled the node could alter a folder. A superseded key is now refused
  once this device asked for the purge, and seven days after it first saw the current key in any
  case: the purge waits for the node to hold everything under the new key, which a hostile node
  never reports. Seven days: longer than a device is usually away, short next to the life of a
  key. Such entries are skipped with an event and no tampering alarm.
- **The purge request was sent once.** Lost with the connection, it was never repeated: it is
  now sent once per session, and a node that has nothing to remove says nothing.
- **A new index of the node erased the regression check** (§6.4), and a first fix let a rebuilt
  node walk a file back through the other branch of a conflict. The device keeps, for each path,
  the join of the versions it retained from that node, across indexes; a version below the join
  is tampering (same key) or skipped (other key). A rebuilt node that lost the latest version of
  a file is reported until a device sends it a version that is not earlier.
- **A sheet made before a rotation stayed valid on the nodes** (§6.7), and a sheet that still
  opened one vault gave its holder the others: it was registered as a trusted device of the
  node. A device known through a sheet is now *restored*: it gets the vaults its sheet opens,
  creates none, and its statements and recovery records are ignored; a vault the sheet no longer
  opens is taken away after the purge. It becomes an ordinary device once paired with the node
  or announced by a trusted device. Consequence, to do after a restore that follows the loss of
  every other device: pair the restored device with the node before pairing others.

Sessions (§3, §5):

- **The client named itself before checking the server.** The Ed25519 key the registry holds
  for the dialed device is now compared during the TLS handshake, when the server certificate
  arrives: an impostor gets neither the client's certificate nor its `Auth`. A first contact
  still sends both: no key is known yet.
- **Pairing sessions were not bounded**: while a token is valid, any device could open one and
  have 16 MiB read. A request must arrive within 5 s and hold 2 MiB at most; twenty sessions wait
  at a time, and a further one closes the one that waited longest. Rejected: refusing when full,
  which lets strangers keep the device that holds the token out (the handshake limiter counts
  per source address).
- Not changed: on Linux the secrets are files in mode `0600`, as documented (§1).

## D53. Android: a tour at first use (2026-12-07)

- Requested: a tutorial the first time the app is used.
- Four pages, swiped or stepped through: what the app does, how devices are linked (and what an
  untrusted node is for), what is shared and where deletions go, and the three permissions that
  background work needs, granted from the last page. Each page is the stone of the home screen
  around its subject, a title, a sentence and three lines at most.
- It opens by itself once, in place of the home screen, on a phone that has no device and no
  folder. It ends on **Ajouter un appareil** or **Plus tard**, and **Passer** leaves it from any
  page. Left without an answer (the app was closed), it comes back at the next start.
- An install that already has a device or a folder (the app was updated) is not a first use: the
  tour counts as seen. Someone who opens the app through a pairing link is already being led: no
  tour in front of the link; it shows at the next start if the phone is still linked to nothing.
- **Réglages › Premiers pas** opens it again, where it only closes.
- That it was seen is a preference of the app (`intro`), not part of the core's state: it says
  what this phone showed, nothing about the group. Rejected: hints laid over the home screen,
  which depend on what the screen holds and have nothing to point at on an empty one.
- Checked on the emulator, in both themes: update of a linked install, first start, skip, end on
  the pairing screen, restart, Back key, reopening from the settings.

## D54. GitHub Actions: checks, builds and releases (2026-12-08)

- Requested: build automatically with GitHub's CI, with releases and artifacts.
- `.github/workflows/ci.yml`, on every push to `main` and every pull request: `make check` (plus
  the macOS build of the daemon and the CLI, which is not shipped yet), the Linux binaries
  (amd64 and arm64, static), the Arch package and the debug APK, each kept as an artifact of the
  run.
- A tag `vX.Y.Z` also publishes the GitHub release: the two Linux archives, the Arch package,
  `SHA256SUMS`, and the version's section of `CHANGELOG.md` as notes. The job fails when the
  tag, `pkgver` and the changelog disagree. A release is still prepared locally (its commit and
  its tag); pushing the tag is what publishes it.
- The APK stays out of the release: the CI signs it with a debug key made for the run, Android
  refuses an update signed with another key, and uninstalling the app loses the phone's
  identity. It joins the release once a signing key is chosen (open).
- `make e2e` runs on demand and once a week (`e2e.yml`), not on every push: a quarter of an
  hour.
- Only GitHub's own actions, pinned by commit; the token is read-only except in the release
  job, which uses `gh`, already on the runners.
- Left to the local machine: the panel's checks (`omarchy plugin validate`, `qmllint`), which
  need Omarchy and Qt, the simulation and the fuzzing.
- Checked locally before the first run: the helper scripts, the static build, the archives, the
  pinned gomobile. The workflows themselves only run once pushed.

## D55. Desktop application: Qt Quick, a client of the local API (2026-12-08)

- Requested: an interface for Linux, with macOS and Windows likely to follow. Chosen with the
  user: Qt Quick, over Wails, Flutter, Compose Multiplatform and Fyne. One code for the three
  systems, native on Wayland, and the panel's QML, model and texts to build on.
- `desktop/`: a window on what the daemon knows. On the left its problems, the folders offered
  to this computer, its folders and the devices of the group; on the right the one that is
  chosen, with what can be done about it. It replaces neither the daemon nor the panel: the
  daemon synchronizes with or without it.
- It talks to the local API itself, over the daemon's socket (`QLocalSocket`, a named pipe on
  Windows), where the panel has to run `hlekkrctl`: it follows the events and needs no other
  program. HTTP/1.0, one connection per request, so that a reply ends with its connection and
  is never chunked.
- Shared with the panel, not copied: `shell/Model.js` and the catalogs of `shell/i18n`, compiled
  into the binary. The requests are in `desktop/src/Requests.js`, pure and tested with node
  like the model.
- Its icons are drawn, in the family of the Android app's (24-unit grid, round strokes): no
  icon font to install on macOS or Windows.
- On Omarchy it takes the current theme's palette and Hyprland's rounding, live; elsewhere, a
  dark Gruvbox palette. Its language is the one asked for (`--language`), else Omarchy's, else
  the system's: French or English.
- Built with qmake (`make desktop`). `make desktop-test` runs without a display, against a fake
  daemon; it also loads the window and each view, and fails on any QML warning. Neither is part
  of `make check`, which must not need Qt.
- It does what the panel's management window does: the state, the problems and their actions,
  folders (create, pause, share, stop), devices (share, remove from the group), offered folders
  (accept, ignore), pairing (a code to scan with the trust and the folders it gives, adopting a
  device without a screen). One thing more, for a computer that joins a group: using the
  string of a code shown by another device (`POST /pairing/use`).
- Leaving the pairing view cancels the code it shows.
- Packaged apart, as `hlekkr-desktop`, from the same PKGBUILD: a machine without a screen
  installs the daemon without Qt. It brings the launcher entry and the icon. The CI runs the
  desktop tests in its Arch job, whose Qt is the one the application is written for, and keeps
  a picture of each view.
- Qt is LGPL-3.0, linked dynamically and not shipped on Linux (`docs/DEPENDENCIES.md`).
- Still to come: a tray icon, then what macOS and Windows need on the daemon's side.

## D56. Website: one static page per language, built from the repository (2026-12-08)

- Requested: the product's website, to be served at `hlekkr.rvier.fr`.
- `site/` holds one page, in English at the root and in French under `/fr/`. `site/build.js`
  (node, no dependency; `make site`) writes it into `site/dist` from one template
  (`site/src/index.html`) and one catalog of strings per language (`site/i18n`), as the panel
  does. The reader changes language with a link: nothing redirects them.
- What the page says about the project is read where it is written, so that nothing has to be
  kept in step by hand: the name in `core/brand`, the version and its day in `CHANGELOG.md` (the
  download links follow the latest release, with no version to bump), the pictures in
  `docs/img`, which are the README's, of a group where all is well.
- It says what the README says and no more, the limits included: unaudited, Android acceptance
  run on an emulator only, no APK published yet.
- A sibling of the author's site: dark Gruvbox only, the icon's stone with its ring of runes
  turning slowly, mono labels. Each of the six sections starts with one rune of the name, in
  order. The runes are drawn, not typed: `docs/img/icon.py` also writes `pierre.svg` (the stone
  without its tile) and `runes.svg` (one symbol per letter of the name) from the icon's
  geometry, and the page includes them. No font is needed for them, and none is loaded for the
  text either: the page uses the reader's own.
- The page runs no script, sets no cookie and loads nothing from another site; the commands it
  shows are copied by hand. French punctuation gets its non-breaking spaces from `build.js`,
  the catalogs are written with plain ones.
- `site/src/card.png` is the picture shown when a link to the site is shared. `make site-card`
  draws it again with Chromium from `site/src/card.html`; it is committed, so that building the
  site needs no browser.
- `site/tests` is part of `make check`: the same strings in every language, each one shown,
  none with markup where an attribute takes it, every link inside the site leading somewhere,
  nothing loaded from elsewhere, the version of the changelog, and the name written nowhere in
  `site/`.
- Hosted on GitHub Pages, like the author's other product site, but published from this
  repository by `.github/workflows/site.yml` instead of a second repository to keep in step.
  The workflow runs on demand, for a change to the page between two releases, and after each
  release: the CI's tag run starts it on the default branch once the release is published, so
  that the page never names files that are not there yet. It checks that every download link
  answers before publishing.
- The domain is set in the repository's Pages settings (a deployment by workflow takes no
  `CNAME` file); its DNS record is a CNAME to `brvier.github.io`.
- `404.html` answers a missing address. It has no text but the names of the languages, each a
  link to that language's page, and its links start at the root: it is shown at any address.

## D57. macOS: the daemon and the CLI, built and tested by the CI alone (2026-12-09, amended by D67 and D68)

- Requested: a macOS version built by the CI, with the file change notification and a launchd
  agent. The author has no Mac: GitHub's are the only ones this code has run on, and nobody has
  used it. `SPEC.md` §2 is amended; iOS stays out (an application to write, and no background
  synchronization there).
- File changes come from FSEvents (`core/node/watch_darwin.go`): one stream for a folder's whole
  tree. As with inotify, any event only asks for a scan, and what happens in the reserved
  directory is dropped. Events name files by the path the system itself gives them (links
  followed, letters in the disk's case), so the root is asked for in that form (`F_GETPATH`)
  before paths are compared.
- Rejected: kqueue through `golang.org/x/sys`, which needs no cgo. A watched directory only tells
  of its entries: seeing a file written in place takes one open file per file of the folder,
  thousands for a folder of photos, against the limit of the process.
- The price is cgo on macOS, for that one file, and so a build on a Mac (`make build-macos`).
  Without cgo the macOS build still compiles, as from Linux, and has no notification: the
  hourly rescan alone, and a visible `watch-error`. The CI checks that what it ships has cgo.
- One binary for both processors, for macOS 13 and later (Go 1.27's own floor), signed by
  nobody: enough for Apple's processors to run it, not for macOS to trust a download. No
  notarization: it takes a paid Apple account.
- `packaging/macos/fr.rvier.hlekkrd.plist` is the launchd user agent: started with the session,
  started again when it fails, its log in `~/Library/Logs`. launchd expands neither `~` nor
  variables, so the installation writes the home folder into it. Rejected: `sh -c` around the
  daemon to expand `$HOME`, which the system would then list as `sh`.
- Same paths as on Linux (`~/.config`, `~/.local/state`), so that the documentation holds for
  both. The socket alone moves, into the state directory: macOS has no runtime directory, and
  clears old files out of its temporary ones, the socket of a running daemon included.
- `hlekkrctl ui` runs there too: only the two requests that read and write a terminal's
  settings differ.
- The CI's `macos` job vets and tests with cgo (the watcher's test runs against the real
  FSEvents, as it runs against inotify on Linux), builds, checks the binary (both processors,
  signature, oldest macOS, cgo), then `.github/macos-check.sh` installs the archive as the
  README says and lets launchd start the daemon: it answers the CLI, sees a new file with no
  rescan asked, is started again after a kill, and the terminal interface opens. `e2e.yml` runs
  the acceptance tests on a Mac too, once its loopback interface has the addresses the hub test
  dials from. A release gains `hlekkr-X.Y.Z-macos.tar.gz`.
- macOS lets a program that the person at the screen has not allowed send nothing to the local
  network, multicast included ("no route to host"). Nobody can allow it on the CI's Macs
  (actions/runner-images#10924): the discovery tests skip themselves there (the one of the
  package and the one between two daemons), and the job runs the first again as root, which is
  not asked, where it must pass. On a real Mac the daemon stays alone until it is allowed in the
  system's settings, and says so once in its log (`discovery.Reachable`).
- Not ported: dialing from the listening port (D37), so a device behind a firewall has to call
  the Mac; desktop notifications (`notify-send`). The desktop application came next (D58).
- Known then, and settled since: applications on a Mac often write accented names in decomposed
  Unicode, which the engine reported and did not synchronize (D67); the Finder's
  `.DS_Store` files were synchronized like any other (D68). What macOS asks the person at the screen
  (access to Documents, to the local network, the unidentified developer) is not known.

## D58. macOS: the desktop application, in a disk image that carries Qt (2026-12-09)

- Requested, after D57: the window too. There is still no Mac: GitHub's build the application,
  test it and open it, and nobody has clicked in it.
- The code is the one of Linux (D55). What a Mac needed: a bundle with the name people read, for
  both processors, whose properties are `packaging/macos/Info.plist`; an icon; a hint that names
  launchd where the Linux one names systemd, when the daemon does not answer; build scripts that
  take the Qt to use (`QMAKE`). The socket was already looked for where the daemon puts it (D57).
- The icon is `packaging/macos/app.icns`, drawn by `docs/img/icon.py` from the same geometry as
  the others: the tile takes 824 of the 1024 pixels, the margin the icons of a Mac keep. The
  script writes the file itself, PNG pictures behind a header, so that no tool of a Mac is
  needed; the CI's Mac reads it back with `iconutil`.
- A Mac has no Qt. The application is built with the Qt Project's own builds for macOS, version
  6.12.1, the minor version it is written with on Arch: both processors in each library.
  `.github/qt-macos.sh` fetches the three archives it needs (qtbase, qtdeclarative, qtsvg) from
  `download.qt.io` and holds their names and their SHA-256. Rejected: Homebrew's Qt, for one
  processor and for nothing older than the macOS of the machine that builds; `aqtinstall` or an
  action that wraps it, a program and its own dependencies inside the job that builds what a
  release ships, for what a few lines of shell do; building Qt, which takes hours.
- The price: macOS 14.4 or later for the application, Qt's own floor, where the daemon runs from
  macOS 13.
- `macdeployqt` puts Qt inside the bundle. The database drivers it brings along are removed:
  they want libraries no Mac has, and the application stores nothing in a database.
- Carrying Qt means carrying its license (LGPL-3.0). `Contents/Resources/licenses`, which the
  disk image shows as `Licenses`, holds the license texts, the application's own, a note that
  says which Qt this is, where its source is and how to put another build in its place, and the
  Qt Project's own account of each module (SPDX). Qt stays a set of separate libraries, and a
  signature by nobody lets anyone sign again after replacing them. This is the author's reading
  of the license, not a lawyer's.
- Signed by nobody and not notarized, as the daemon (D57): macOS refuses to open a downloaded
  copy until the person at the screen allows it.
- A release gains `hlekkr-X.Y.Z-macos.dmg`, beside the daemon's archive. The application does not
  install the daemon, as `hlekkr-desktop` does not on Linux. Rejected for now: the daemon inside
  the application, which would register it with the system itself; it is code for macOS alone
  that nobody could try.
- The bundle names its two languages, so that the system gives it the person's among them, and
  English to everyone else.
- The CI's `macos` job fetches Qt and runs the desktop tests (the fake daemon on a real socket,
  each view drawn with the system's fonts). `.github/macos-app.sh` then builds the disk image,
  mounts it and checks: every program in it is for both processors and needs nothing outside the
  application and the system; the signature holds; the system reads the properties and the icon.
  With Qt's own directory moved away, the application says its version, on each processor's
  side. Opened by `open`, as the Finder does, next to a daemon of its own that it finds without
  being told where, with French asked for in its preferences, it shows a window, stays open and
  writes no QML error. Pictures of each view and of that window are kept with the run.
- The pictures showed what the tests could not. The texts stayed in English: the language was
  taken from the region whose dates and numbers the person uses, which a Mac sets apart from the
  languages they read; it is now the first of those (`QLocale::uiLanguages`), on Linux too. The
  window's frame, the system's, was light around the dark palette: on macOS the application now
  tells the system which side its palette is on. The device was named after the machine with the
  `.local` macOS adds: the daemon leaves it out. And over the window, the system's own question,
  "Allow "hlekkrd" to find devices on local networks?": the first thing a person will have to
  answer (D57).
- Not known: what a person sees and does beyond that. The system's refusal of an unsigned
  application and the way around it, the file dialog, the menu bar, a trackpad.
- 157 MB once installed, 68 MB as a disk image: `macdeployqt` brings every style of Qt Quick
  Controls, not Material alone. Left as it is: what could be removed can only be tried by
  running the application without it.

## D59. Android: ready to be sent to F-Droid (2026-12-09)

- Requested: prepare the Android app for a publication on F-Droid. F-Droid builds an app from its
  source, with a recipe kept in its own repository, and reads the app's page from the app's
  repository at the commit of a release. Sending the recipe is a merge request on
  `gitlab.com/fdroid/fdroiddata` under the author's account: it is not done here.
- The page is `fastlane/metadata/android`, the layout F-Droid reads at the root of a repository:
  title, short and full descriptions in English and in French, what each version changes
  (`changelogs/<versionCode>.txt`), and in English's directory only, the one F-Droid falls back
  on for every language, the icon and four screenshots. The icon is drawn by `docs/img/icon.py`:
  the APK's own is a vector drawing, which a store's tools may not turn into a picture. The
  screenshots are copies of the documentation's, of a group where all is well.
- `mobile/store_test.go` holds F-Droid's limits (50, 80, 4000 and 500 characters, no dot after
  the short description), wants the text of the version code that `build.gradle.kts` names, and
  compares the screenshots with the documentation's. A release that does not say what it changes
  for the phone fails `make check`.
- The page says what an English reader has to know before installing: the interface is in French
  only, the app is of no use without another device that runs the daemon, the cryptography is
  not audited.
- F-Droid builds the release variant, without a signature, then signs it. `make android-release`
  builds that APK, and the CI does on every push: its checks (lint's fatal ones) are not the
  debug variant's.
- `packaging/fdroid/fr.rvier.hlekkr.yml` is the recipe to send, a draft: Go as `go.mod` wants it,
  fetched from go.dev against its SHA-256 because Debian's is older; gomobile and gobind at the
  version of `go.mod`; the NDK of the Makefile; then `make android-aar` and Gradle. F-Droid's own
  tools have not run it: nothing here installs them.
- Checked against F-Droid's inclusion policy: the MIT license; no library that is not free
  (AndroidX, CameraX, ZXing, from Google's Maven and Maven Central); no address of any service in
  the app, which only talks to the person's devices; no compiled code in the repository but the
  Gradle wrapper; none in the Go modules the app links (SQLite is there as Go source, translated
  by a machine from its WebAssembly build, with a file of data).
- Not met yet: the policy wants an app "actively developed for at least 3 months in public". The
  repository is public since 2026-12-05. The policy lists exceptions (an app that has users, an
  author who maintains other apps on F-Droid, an app made for an event).
- The published APK carries F-Droid's signature, its default: chosen by the author. Android then
  refuses to replace an app installed from another source without uninstalling it, data
  included: a phone that runs a build of this repository has to be linked again. Rejected: a
  reproducible build, which F-Droid checks against an APK the author signs and publishes, and
  which keeps one signature everywhere. It needs a release key and a build that gives the same
  bytes on two machines, which was not tried; changing to it later means uninstalling again.

## D60. `stalled`: a block received is progress, and the delay starts when something appears (2026-12-10, amended by D88)

- Seen on 2026-12-10: a 1.5 GiB file put into a folder on the x13; the xps, connected and
  receiving it, reported "synchronisation bloquée" (sync stalled) to the whole group, phone
  included, from the announcement to the end of the file, less than a minute later: "1 items to
  receive, no progress since 05:30 (last pull: 0 applied, 0 deferred, 0 failed)". The untrusted
  node reported one problem over the three minutes its copy took, presumably the same: its text
  was not read.
- Two causes. Progress was counted per item applied, and a file is applied once whole: one that
  takes more than the 10 minutes of `StallAfter` was stalled by definition. And the delay ran
  from the last progress, which for a folder with nothing to receive is its last pull: after 15
  quiet minutes, whatever came was 15 minutes late at once.
- Choice: `LastProgress` of a folder, and of a vault, is the latest of an item applied, a block
  received and written (not one found again in a partial download: a download that fails over
  and over at the same block does stall), and a change that came while nothing was to receive.
  The last is noted by the engine before it writes what is needed, in the one place where needs
  change (`refreshNeedsLocked`; `ApplyRemote` for a vault), so that no status read sees the new
  need with the old time.
- A change that comes while something already waits moves nothing: what waits for a connected
  device that does not send it is still reported after 10 minutes.
- Rejected: starting the delay when the runner is asked for a pull, or starts one. The need is
  visible before the request (the hook follows the index write) and the runner may be scanning: a
  status read in between, or the report sent to the group every 10 seconds, still said stalled.
  Rejected: a longer `StallAfter`, which only moves the size of file that triggers it and hides
  a real stall for longer.

## D61. The recovery sheet from its warning, in every interface (2026-12-10)

The "no-recovery-sheet" warning carried the `recovery-sheet` action, but only the Android app
acted on it. The terminal interface sent the person to the command line, the panel and the
desktop application had no button.

- The terminal interface: Enter on the warning asks, then creates the sheet and shows it on the
  whole width, the text in groups as `hlekkrctl recovery-sheet` prints it (`vault.SheetLayout`, moved
  from the command so both use it) and its QR code; Escape forgets it.
- The desktop application: a view of its own, opened by the warning's button. It explains, creates
  the sheet only on request, shows it, and prints it through the system's print dialog, which lists
  the printers or offers a PDF file. That dialog is a widget: the application becomes a
  `QApplication` with Qt Widgets and Qt Print Support, both part of `qt6-base` (and of the qtbase
  the macOS disk image carries). The page is drawn by the application (`Printer::paintSheet`),
  checked by a test on a picture.
- The panel: the warning's button opens the desktop application on that view (`hlekkr --view
  sheet`), only when it is installed; the panel can neither print nor show a sheet safely in a bar.
  Running `hlekkrctl recovery-sheet` from the panel was rejected: it creates a sheet that nobody
  sees, and the warning goes away.
- Only the device's own warning offers it: one reported by another device is created there, with
  that device's keys.
- Rejected: copying the sheet to the clipboard, where clipboard managers keep it. Rejected: the
  desktop portal's print dialog, which macOS does not have; and printing straight to `lp`, which
  fails where no printer is set up.

## D62. A version made from the content of another replaces it without a conflict (2026-12-10)

- Seen on 2026-12-10: `~/Projects` (586,000 files), until then copied between two laptops by
  another tool, was added on both. Files were then changed on one laptop only. 210 conflict copies
  came out. Every one that could be compared was an older state of the same file (40 sources,
  against the history of their repository, and 11 of git's own files); 146 were build products. A
  file deleted there came back, and the `.go` copies broke the build of this repository on both
  laptops.
- Cause: version vectors order two versions only between devices that have exchanged the file.
  Each laptop gave its copy a version of its own. Until the two had merged them, file by file
  (hours, for that many), a change on one was concurrent with the untouched copy of the other: the
  most recent won, the other became a conflict copy, and a deletion lost against the untouched copy
  (`SPEC.md` §8, the modification wins). The merge then made a second round: an earlier state,
  merged on the other laptop, came back concurrent with what its author had written since.
- Choice: an entry lists the digests of earlier contents it was made from (`FileInfo.ancestors`).
  `engine.ContentDigest` is SHA-256 over the type, the size and the block hashes, or the target of a
  link; a deleted entry has none. A change found by a scan adds what the file held before; a pull
  copies the entry it applies, list included. Among concurrent versions, one whose content is in
  the list of another, directly or through a third, is dropped: no conflict copy, no date compared,
  and a deletion made from it applies. What it held goes to the trash, as for any replaced file.
  The version recorded is still the merge of all of them, as for a conflict (D8). Two versions each
  made from the other (a change undone on one side, redone on the other) are both kept.
- The list is bounded to 16: the first, which is the content the changes began with and what a
  copy made by another tool holds, then the latest 15. Past that, an earlier state that comes back
  is a conflict again.
- What does not change: two copies that already differ when the folder is shared, and a file
  changed on both sides, are conflicts. A file changed before its device has indexed it once is
  not known in its earlier state: it conflicts with the copy of the other device.
- What changes beyond such folders: a deletion made after an edit beats that edit when it comes
  back under a merged version. The file stays deleted; before, it came back.
  `TestEqualVersionsDifferentContentConverge` needs 16 more changes to reach the state of D8.
- The digests are computed on the plaintext: they are sealed with the entry and never put in the
  envelope (`docs/CRYPTO.md` §6.4). An untrusted node learns nothing new and decides as before, on
  vectors alone. If it presents an old sealed entry again, that entry wins only over a content it
  really was made from.
- The protocol only gains a field: an older version ignores it, relays it with the entry, and
  decides as before.
- Rejected: a version derived from the content when a file is first indexed, which two devices
  would give alike with nothing to merge. The vector is in the envelope: the node would learn a
  digest of the content; keyed, it needs the folder key before the first scan. Rejected: taking the
  later version of the same author as made from its earlier one: only true as long as no merge
  raises a counter above the state it carries.
- Found by the simulation: a scan compares size and date, and does not see a file replaced by
  another of the same size and the same date. Settled in D63.
- Verification: `core/engine/ancestry_test.go`. `sim/` gains `Twins`: every device starts with the
  same files, indexed, nothing exchanged; a twin changed by one device must have no conflict copy.
  Without the rule, 495 of 1,000 such scenarios fail. With it, none of 1,000 standard and 2,000
  long ones (4 devices, 400 steps), and none of the scenarios without twins: 1,000 standard, 3,000
  long, 1,000 with an untrusted node.

## D63. A file of unchanged size and date is read again when its change time has moved (2026-12-11, amended by D92)

- Context: a scan tells a changed file by its size and its modification date. A file put in place
  of another of the same size and the same date (a rename, a copy that keeps dates, a build that
  sets a fixed date) was never read again: its entry described the other file for good, its
  content reached no other device, and a version coming from elsewhere replaced it as if it had
  not changed, to the trash and without a conflict. Found by the twin scenarios of D62 (seeds 658
  and 574: twins of the same date, one renamed over another). Asked for: settle it by comparing
  checksums.
- Rejected: comparing the checksum of every file at every scan. `~/Projects` is 114 GiB, read in
  full each time. And a content that differs while nothing was written is a disk that lost data:
  recorded as a new version, the loss would replace the good copies of the other devices.
- Choice: the index keeps beside each local entry, on this device only (column `ctime` of
  `local`), the change time its file had when it was indexed: the time of the last change to its
  content, its name or its attributes, which the kernel sets and no program can
  (`fsys.ChangeTime`). When size and date are unchanged and the change time has moved, the scan
  reads the file. Other content is a change like any other; the same content only records the new
  change time. A pull records the change time of each file as it leaves it, and does not write
  over a file whose change time has moved: the scan reads it first.
- A change time unknown on either side (entry of an earlier version, filesystem without one) is
  recorded as first seen and nothing is read: the first scan after an update writes one number
  per file. The schema version stays at 1: the column has a default, and an earlier version still
  opens the database.
- A change of attributes alone (owner, extended attribute, a link added) costs one reading of that
  file. A folder copied or restored elsewhere is read once in full.
- Limits: change times are a few milliseconds coarse, and two changes within the same tick are
  not told apart. Not on Android: the shared storage goes through FUSE, and what its change times
  follow has not been measured on a phone, where one that moves on its own would cost a reading
  of every photo. Left off there (`sysChangeTime` returns 0), to be measured.
- Verification: `core/engine/replaced_test.go`, which fails with the change time ignored, on a
  real filesystem too (`TestPulledFileChangeTimeOnDisk`, `fsys.TestChangeTime`). The twins of
  `sim/` all have the same date again: seeds 658 and 574 pass, and 1,000 scenarios of each kind.

## D64. A device is absent when no trusted device has seen it (2026-12-14, amended by D236)

- Seen on 2026-12-14: the Pixel showed "yacastvm not seen since never", and yacastvm "Pixel 8
  not seen since never". They never reach each other: yacastvm is only reachable through a VPN
  the phone does not have, and nobody can call a phone. Yet the photos went from one to the other
  every day, through the xps, which keeps the folder and sees both. A device was only present for
  another one if a session between the two had opened within `stale_device_days`.
- A hub would not change it: it keeps and passes on data, it does not join connections (no relay,
  `SPEC.md` §2), and a node behind a VPN cannot be one for the phone.
- Choice: the list of problems a device sends (D38) also says when it was last in contact with
  each other device (`Contact`, `docs/PROTOCOL.md`): no date for a device connected when the list
  was made, so that the list only changes when a session opens or closes. It is made again when an
  hour old although unchanged: its date is the sign that its device was there, and connected to
  those it lists as connected. A device is then present when connected here, seen here, or seen
  by a trusted device within the delay, or when a list of its own reached here within it. The
  absence warning gives the latest of these dates and the device it came through.
- Contacts are kept from a trusted device only: an untrusted node could make a device look
  present for good. Its own list still shows it was there. A contact is never later than its list
  nor than the time it arrives: a clock ahead does not make a device present for longer. Clocks
  that differ by minutes do not matter against a delay counted in days.
- Nothing goes to an untrusted node, as for the problems: when the phone syncs, and with whom,
  is not its business. It therefore still finds the phone absent, and says so to the others; a
  device that knows the phone present does not show that warning. On the node itself
  (`hlekkrctl status` over ssh), it stays.
- What the interfaces show: a device never seen here, or seen here longer ago, is "vu via xps il
  y a 5 min" (`seenVia` in `GET /devices`) instead of "jamais vu".
- What it costs: one list per device and per hour while nothing changes, relayed to the trusted
  devices, a few hundred bytes each.
- What does not change: files waiting for an absent device (`waiting-peer`) still count the
  sessions of this device only.
- Verification: `TestPresenceThroughAnotherDevice` (a laptop and a phone that never meet, a hub
  between them; then the phone gone for good, absent through the hub), `TestReportContacts`
  (bounds of contacts, an untrusted node's left out, its warning not shown).

## D65. A scan reads the index a page at a time (2026-12-17, amended by D88)

- Seen on 2026-12-17: `hlekkrd` held 1.2 GB on both laptops, after peaks of 2.9 GB and 3.8 GB.
  All of it in the Go heap (`/proc/PID/smaps`); the memory of SQLite, which is apart, held 9 MB.
- Not a leak. `~/Projects` has 725,518 entries. A scan loaded them all in a map for its duration:
  458 MB kept, 660 bytes an entry, 605 MB at the highest (measured on a copy of that index).
  Reading the index was itself done in one piece, before the first entry was used: the summary of
  a folder for the interfaces (487 MB each time the index had changed) and the deletion guard of
  every pull did the same. A second folder is larger still, a change of a file starts a scan of
  its folder, builds write in `~/Projects` all day, and the collector lets the heap double.
- Choice: the index is read by pages of 1,000 entries in the order of its names
  (`index.LocalAfter`), and the scan walks the folder in that same order: the order of the bytes
  of the whole path, where the content of a directory comes after the names that sort before its
  own followed by `/` (`a.txt` is before `a/b`). The two are compared as they go. An entry of the
  index the walk goes past without meeting it has no file any more. A scan holds a page, the
  directories being walked, and the names of the files that are gone.
- What makes a subtree unknown (a directory that cannot be read, an invalid name) is found before
  the walk reaches the names under it: nothing is taken for deleted there, as before. What the
  scan writes never lands beyond what it has read of the index, and the end of the index is
  final.
- The deletions are still recorded after the changes: a file that moved is known at its new
  place before it leaves the old one. Among the changes, the sequence now follows the names
  instead of the order the directories were listed in; it stays the same from one run to another.
- `LocalAll` reads by pages too: an entry written meanwhile is met if its name comes after the
  page being read. Its users only count, with the folder's lock or a tolerance for a count a few
  entries off. The deletion guard counts the folder's files only when there are enough deletions
  for their share to matter.
- Measured, the same scan of the real folder against a copy of its index: 1,085 MB resident at
  the highest before, 29 MB after, 6.5 s both, the same 21 changes recorded. The summary: 487 MB
  before, 3 MB after.
- What does not change: the format of the index, the protocol, what a scan records.
- Left as it is: a scan still walks the whole folder at each change (6.5 s here); scanning only
  the directories that changed is another piece of work. A pull still lists all it needs at once
  (an entry a file to receive), and the check before an old key is forgotten still reads the
  whole index (after a key renewal only).
- Verification: `TestScanFollowsIndexOrder` (names around `/`), `TestScanRandomTrees` (random
  names, several pages, files and subtrees removed), `TestScanMemoryDoesNotFollowTheIndex` (4 MB
  at most for 40,000 entries; 24 MB with the index loaded). The simulation: 1,000 scenarios.

## D66. Names that differ only by case collide only where the filesystem folds case (2026-12-26)

- Seen on 2026-12-26: the Ubuntu VM `benoit-dev2` (ext4) refused 7 files of a folder that x13
  (ext4 too) holds without trouble, `name collides with "…/Python" on a case-insensitive
  filesystem` for `…/python`, and the folder was reported stalled. The pull compared every new
  name with the listing of its directory in lowercase, whatever the filesystem: a name that
  differed from a neighbour only by case was refused on Linux as well.
- And where the filesystem does fold case (APFS, Android's shared storage), the check was never
  reached: it ran only for a name absent from the disk, and there `lstat` finds the neighbour.
  The entry then took the neighbour for itself: a pull deferred without end when the contents
  differed, an index entry with no file of its own when they were the same (which the next scan
  sends as a deletion), the neighbour put in the trash when one was a directory and the other not.
- Choice: each pull asks the filesystem whether it folds case, by looking the mount marker up in
  capitals. Where it does not, nothing is checked. Where it does, each element of the name is
  looked up in the listing of its directory, before anything is done: one that is on disk in
  another case is a visible error on the file (SPEC.md §8), and nothing is created, overwritten,
  written into or removed there. The listings are cached for the pull and read again when they
  do not hold the name as is.
- Rejected: an option in the folder's configuration (one more thing to get wrong, for a property
  the disk can answer); renaming the file that arrives (SPEC.md §8 forbids it).
- Left as it is: ext4 directories with case folding enabled one by one (`chattr +F`) are seen as
  case-sensitive, like the rest of their filesystem. Unicode normalization (APFS also treats `é`
  composed and decomposed as one name) is another question.
- Verification: `TestCaseVariantsOnCaseSensitiveFS` (both names arrive), and
  `TestCaseCollisionOnCaseInsensitiveFS` on a `MemFS` that folds case (`FoldCase`): a file, a
  directory and a name pair received together go into an error, the entries already there keep
  their content, nothing goes to the trash.

## D67. Accented names on a Mac: the composed form, whatever the disk holds (2026-12-24)

- Applications on a Mac often write accented names decomposed ("e" then an accent). The index and
  the protocol know the composed form only (NFC, `SPEC.md` §7): such a file was in error and
  stayed on the Mac (D57). In French, that is a good part of a Documents folder.
- Apple's filesystems (APFS, HFS+) find one file under both forms. So a directory is read with its
  names composed (`fsys.BasicFS.ReadDir`), on macOS alone, and everything above works on the
  composed name. The file keeps on the disk the name it had: nothing is renamed.
- A foreign or network disk may tell the forms apart. A name is given composed only when the
  composed name leads to the very same file (`os.SameFile`); otherwise it stays as it is and is
  reported, as before. The check costs one `lstat` per decomposed name.
- Rejected: renaming the files on the disk to the composed form, which changes a person's files
  under the application that wrote them; normalizing on Linux too, where the two forms are two
  files.
- Verification: `TestDecomposedNames`, on the real disk of a Mac: sent, changed elsewhere, deleted.

## D68. What macOS leaves in folders is not synchronized (2026-12-24)

- Requested. The Finder writes a `.DS_Store` in each folder it shows, and changes it for a window
  moved: D57 left them synchronized like any other file. They mean nothing elsewhere, and two Macs
  would make conflicts of them.
- Ignored in every folder and on every system, as Android's media store temporaries (D49), so that
  the devices agree on what the folder holds: `.DS_Store`, `.localized`, the `Icon` file of a
  folder (its name ends with a carriage return), `._<name>` companion files, and what is at the
  root of a disk (`.Spotlight-V100`, `.Trashes`, `.fseventsd`, `.TemporaryItems`,
  `.DocumentRevisions-V100`), with all that is under them.
- Nothing is deleted: those already synchronized stay where they are, on each device.
- One exception, to the trash as always: a directory deleted elsewhere in which only such files are
  left. Ignored, they would keep it on the Mac, in error ("directory not empty").
- The price: a file a person would name `._something` is not synchronized, and nothing says so.
- Rejected: an exclusion pattern added to new folders, which each device would have to have, and
  which a person can remove without knowing what it was for.
- Verification: `TestMacMetadata`, `TestMacMetadataDoesNotKeepADirectory`.

## D69. Pairing payloads have one checked encoding path (2026-12-27)

- Context: a payload could be rendered by `Payload.String` without applying the same size, address and
  token checks as parsing. A large or invalid payload could therefore be put on a QR code or sent to a
  peer and then rejected by its recipient.
- Choice: `Payload.Marshal` validates and returns the encoded payload; the unchecked renderer is
  private to the pairing package. Pair creation and all tests use the checked API. Parsing remains the
  boundary check for untrusted input.
- Rejected: keeping an unchecked public string encoder, which would make the safe API easy to bypass.
- Verification: `TestPayloadRoundTrip`, `TestPayloadValidateRejectsOversized`, the pairing fuzz target,
  and the node pairing tests.

## D70. Secret files and the local socket use private, descriptor-based filesystem checks (2026-12-27, amended by D178)

- Context: a secret was found with `lstat` and then read by name, leaving a substitution window. The
  socket parent was checked by path, and a socket was chmodded after listening. A shared temporary
  directory could also be pre-created by another local user.
- Choice: `internal/securefs` opens and validates a private directory through `os.Root`, opens regular
  files without following a final symlink, checks the opened descriptor against the directory entry,
  and writes secrets by an exclusive temporary file and rename in that directory. Secret files are
  mode 0600 and belong to the current user where Unix ownership applies. For an existing state
  directory owned by that user but left accessible by an older version, `FileStore` removes the
  group/other permission bits through a verified directory descriptor; it never repairs another
  user's directory or follows a symlink. `LoadWithRepair` provides the same one-time migration for
  an owned legacy secret file while direct `FileStore.Load` remains strict. The socket parent has the
  same ownership and strict
  permission checks; the socket is mode 0600, and cleanup removes only the same directory entry that
  was created. Old stale sockets are cleaned up even if their mode came from an older umask. Without
  `XDG_RUNTIME_DIR`, the socket remains in the state directory, never in `/tmp`.
- Rejected: a path-based check followed by a path-based read or chmod, and following a symlink because
  its target happens to be inside the state directory.
- Verification: `TestFileStore`, `TestLoadOrCreateRepairsLegacySecretPermissions`,
  `TestFileStoreRejectsUnsafeDirectory`, the securefs symlink and atomic-replacement tests, and the API
  socket tests.

## D71. A persisted group registry is revalidated against current trust (2026-12-27, amended by D142)

- Context: `group.json` signatures were checked while loading, but a validly signed statement from an
  unknown or untrusted issuer could still become effective when the registry was loaded. Keys and
  statements also needed to be made coherent after damaged or partial input.
- Choice: after the model, configured peers and restored state are available, the node revalidates the
  registry before using it for problem reports, startup revocation handling or relay. It rechecks
  signatures and current trust, removes statements from unknown or untrusted issuers, prunes
  unjustified keys, and preserves legitimate orphan revocations used by the takeover protocol. A
  postdated statement is retried by `Evaluate`, never deleted merely because the local clock is behind.
  A partially unreadable file with valid loaded entries is rewritten with its valid subset; a wholly
  unreadable file is preserved for diagnosis.
- Rejected: treating possession of a valid signature as proof that the issuer is trusted, or discarding
  all revocations from a revoked issuer instead of preserving the protocol's takeover state.
- Verification: `TestGroupRevalidateKeepsSignedStatements`, `TestGroupRevalidateRejectsBadSignature`,
  and `TestUnreadableGroupRegistryIsPreserved`.

## D72. Restoration names are neutral when a label is unsafe (2026-12-27, amended by D105)

- Context: a recovery sheet supplies folder labels, but an empty or unsafe label must not become a path
  outside the restoration directory or reveal whether a folder-ID-named directory exists.
- Choice: unsafe or empty labels become `folder-N`; duplicate and colliding destinations are refused,
  and every destination must be absent or empty. Existing empty directories are accepted, while a
  nonempty directory is never overwritten.
- Rejected: using the folder ID as a fallback name, which would make directory existence an oracle.
- Verification: `TestRestoreFolderName`, `TestRestoreGivesEachFolderADirectory`,
  `TestRestoreRejectsUnsafeNames`,
  `TestRestoreUsesNeutralNamesAndAcceptsEmptyDirectories`, and the existing untrusted-node restoration
  integration test.

## D73. Problem reports have a bounded clock skew (2026-12-27, replaced by D172)

- Context: a report dated far in the future could suppress later, valid reports and freeze the last
  list retained by a node.
- Choice: `maxReportClockSkew` is five minutes. Far-future report dates are rejected; small advances
  are bounded before a report is retained or relayed.
- Rejected: accepting an unbounded issuer timestamp, which lets one peer prevent updates from every
  other peer.
- Verification: the problem-report tests, including the untrusted-node and future-date cases.

## D74. Node lifecycle calls are serialized and CI exercises the race and acceptance paths (2026-12-27, amended by D126 and D209)

- Context: incoming handlers could outlive `Stop`, and concurrent `Start`/`Stop` calls could race while
  adding work and waiting on the same WaitGroup. The full race suite also needed a bounded parallel
  invocation, while the complete e2e campaign was too expensive for every pull request.
- Choice: `Start` and `Stop` share a lifecycle mutex; `connMu` makes session/dialer/folder registration
  and `WaitGroup.Add` atomic with cancellation, and folder opens are awaited before the shutdown
  snapshot. `cfgMu` and `secretsMu` drain configuration and secret writes, while a `stopping` flag
  rejects new ones. Delayed pairing callbacks carry a lifecycle generation and cannot cross a restart.
  `Stop` is idempotent, clears runtime entries and waits for incoming handlers. State and group saves
  are serialized and use unique temporary files. `make race` runs
  `go test -race -p=2 ./... -count=1`. CI has a race job and a targeted
  real-daemon smoke job; the full Linux/macOS e2e matrix remains on demand and weekly. Android's
  host-side Gradle unit-test task runs in CI, and an on-demand emulator job installs the built APK and
  checks that the application launches without a fatal exception.
- Rejected: running the complete e2e matrix or the emulator on every push; the full Android acceptance
  campaign remains the manual campaign in `docs/ACCEPTANCE.md`.
- Verification: `TestStopWaitsForIncomingHandler`, `TestConcurrentStartStop`,
  `TestConcurrentStartCalls`, `TestConcurrentFolderAddAndStop`, `TestRestartRecreatesRuntimeEntries`,
  `TestDialSoonDoesNotSurviveRestart`, `TestConcurrentStateAndGroupSaves`, the race job, `make e2e-smoke`,
  and the on-demand Android emulator job.

## D75. The counter of a version vector names a device and its index, not the device alone (2026-12-28)

- Context: a device that starts again from a new index (folder removed and added again, state lost)
  no longer knows which versions of its own the others hold, yet it went on under the same counter,
  its short identifier, from the clock of the day. An old copy of the files put back in the folder
  before adding it again (last month's backup, an old disk) counted as newer than every file that
  this device had been the last to change: it replaced them everywhere, with no conflict copy and
  the state "ok". With a late clock it was the opposite: the work done outside of the folder counted
  as older, and was replaced.
- Choice: the counter is the first 8 bytes of SHA-256(label, device, `index_id`). A version from a
  new index is concurrent with what the device had written before, and the rules for that case
  apply: same content, nothing to do; content the other one was made from (D62), replaced; otherwise
  a conflict copy. The author of a version, `modified_by`, is still the short identifier. Nothing to
  migrate: a vector keeps the counters it has, for version 0.14.4 and before they are numbers like
  any other.
- Rejected: asking the others for the last counter before scanning (none may be connected, and the
  files are already on the disk); a random counter for each index (two devices whose state was
  copied from one to the other would share it).
- Verification: `core/engine/rejoin_test.go` (an old backup after a change by this device and by the
  other, new work with a late clock, the vector of a file changed under two indexes).

## D76. Replacing a file never leaves its name empty nor drops what it held (2026-12-28, amended by D153)

- Context: the pull moved the old content to the trash, then renamed the new one into place. A file
  the user wrote in between was overwritten without a trace; a power cut in between left the name
  empty, which the next scan took for a deletion and spread; a conflict moved the local version away
  before its winner was here. A simulation where the user writes, creates and deletes during a pull
  lost something in 268 scenarios out of 300.
- Choice: nothing of the folder moves before all that is needed is on this disk. The new content is
  put where the old one is to go (the trash, or the name of a conflict copy), then the two are
  swapped in one step (`RENAME_EXCHANGE`, `RENAME_SWAP`). Where the filesystem cannot swap, a note
  on the disk says where the old content goes before it moves, and the next start gives it back its
  name. Every other rename refuses an existing target (`RENAME_NOREPLACE`, `RENAME_EXCL`). What was
  moved is compared with what the pull had looked at: a version the user wrote at that very moment
  goes back, and waits for a scan. The root is checked before each file and each batch written to
  the index. When the disk refuses a file for want of room, the deletion of another one that holds
  the same content waits. A pull gives way to an action of the user at once, and to a scan after ten
  seconds.
- Rejected: locking files (other programs ignore the lock); copying the old content first (twice the
  room, and the user can still write after the copy).
- Verification: `core/engine/replace_test.go` (a crash before each change to the disk, with and
  without swap; the user writing at each step), `core/fsys/rename_test.go`, and the simulator with
  `-only=midpull`, 0 failure out of 540 scenarios in both modes.

## D77. An exclusion pattern means the same thing everywhere, also for what was already synchronized (2026-12-28)

- Context: a pattern was compared with the whole path and with its last name. `node_modules` kept
  the scan out of that directory, but what another device announced below it was received here; the
  scan then did not find these files where it looks, and announced their deletion: they were gone
  from every device. A pattern that was malformed, or written as for another tool (`build/`,
  `!keep`), excluded nothing and said nothing. A file excluded once it was indexed stayed announced
  and was no longer served: a new device waited for it for ever.
- Choice: one function (`ignored`) answers for the scan, the decisions, the reception and the blocks
  served to the others. A directory is excluded with all it holds. A pattern without `/` is a name,
  anywhere; one with a `/` is a path from the root of the folder, where `**` stands for any number
  of directories; each name is a glob (`SPEC.md` §7).
- What would be understood otherwise than it was meant is refused (`CheckPattern`), and a folder
  whose configuration already has such a pattern is not synchronized until it is corrected, with a
  visible error. Leaving the pattern out would send what was meant to stay here.
- A file excluded once it is indexed stays where it is. Its entry is announced again under the same
  version, flagged `invalid`: 0.14.4 already takes that for an entry that is not for it, and stops
  counting on this device. In the index, its change time is -1, which tells it from a change made in
  a receive-only folder. Once the pattern is removed, the file is compared: the same content is
  valid again under the same version, another one is a new version. If the file is not there any
  more, its entry is a deletion without a version, `invalid` too: nothing is known here of what
  became of it, and it is received again. It is never spread as a deletion.
- The type of the folder and the patterns its needs were computed with are kept in the index: when
  they have changed at the opening, the names concerned are decided again. A folder that only sends
  has no needs any more: it was shown as synchronizing, then stuck, as soon as another device
  changed a file.
- A directory deleted elsewhere in which only excluded files are left stays here without an error,
  and its deletion is recorded: the scan does not announce it as a new directory as long as it holds
  nothing else. What macOS leaves in it still goes to the trash (D68).
- Rejected: the whole syntax of `.gitignore` (with exceptions and an order of the lines, it is hard
  to tell what is excluded, and a mistake here sends or deletes); deleting what a new pattern
  excludes; a field of its own in the protocol (0.14.4 would take these entries for ordinary ones).
- Limits: a device that excludes a file it never had tells nobody: at the end of a background
  synchronization, a phone still waits for it to take that file. So does a device left on 0.14.4 for
  a file excluded since.
- Verification: `core/engine/ignore_test.go`, `excluded_test.go`, `settings_test.go`,
  `core/node/safeguards_test.go`, and the simulator with patterns added and removed at random: 139
  scenarios out of 150 failed before.

## D78. The root of a folder is known by a token that its index holds too (2026-12-28)

- Context: the marker proved that a directory had been set up for a folder, not that it was this
  folder nor this disk. A folder set up one day without its disk leaves a marker in the directory
  under the disk: started again without the disk, the daemon found every file deleted and said so to
  the others. The disk of another folder mounted in its place had the same effect, and its files
  were sent to the wrong devices. The marker was also read once, before a scan: when the disk went
  during the scan, what had not been read yet was recorded as deleted.
- Choice: the marker says which folder it is for and holds a random token, which the index holds
  too. `Init` writes them, the marker first. Another folder, another token or no marker: the root is
  missing, and the message says what is there instead. The marker is read again (`checkRoot`, about
  10 µs, it never writes) before each batch of a scan is recorded, at each deletion and before each
  file is received.
- What a scan has not met is looked for again before it is recorded as deleted: nothing has its
  name, and the root is still there. A file that is there although its directory does not list it is
  a visible error: Android hides the files of the other applications from one that has lost its
  permission, and gives no error.
- A folder set up by 0.14.4 gets its token when it is first opened, in the directory that the change
  times of its files tell (D238). A marker that cannot be written (disk full or read-only) proves
  what it did before; the token is tried again at the next opening.
- A folder that has not held anything yet has no file to be recognized by. Its directory is not made
  again when it is not there, and one that has no marker is only taken if it holds something.
- A disk mounted on a directory inside the folder is known by its device number, and the name of the
  directory is kept in the index. When the directory is back on the filesystem of its parent, what
  the disk held is left as it was everywhere, with a visible error, and nothing is received there.
  The disk is forgotten once the directory holds the same files itself, is deleted or is excluded.
- Rejected: the identifier of the filesystem instead of a token (it changes from one mount to the
  next on some, and the files of a disk that is replaced would be refused without a way to say it is
  the right one); a marker in the directory of a nested disk (the scan would write among the files
  of the user).
- Limits: a copy of the whole disk has the same token as the disk. An automounter that removes the
  directory of a nested disk along with it cannot be told from a user who deletes it.
- Compatibility: 0.14.4 only looks whether the marker is there: it opens a folder set up by this
  version, and the other way round.
- Verification: `core/engine/root_test.go`, `absent_test.go`, `mounts_test.go`,
  `core/node/safeguards_test.go`; real disks mounted and unmounted in a namespace of their own, and
  the simulator with the disk unplugged in the middle of scans and receptions.

## D79. Mass deletion is counted over an hour and confirmed for the number shown, once (2026-12-28)

- Context: the guard judged each reception alone. An index that arrives in several messages, or a
  device that deletes little by little, emptied a folder without going over the limit once: 1,486
  files out of 2,000 at 100 files per second. Nothing was asked for fewer than ten files, whatever
  they were of the folder. A confirmation was a permission without an end: given twice, or when
  nothing waited, it let the next mass deletion go through, months later.
- Choice: the deletions applied within the last hour count with those that wait. More than 500
  files, or more than half of the files there were before them if that makes three or more, or all
  of the files, need a confirmation. A folder whose only file is renamed is not emptied: the same
  reception brings one.
- The time of each deletion applied is kept with its entry in the index, in the place of a change
  time. A file that comes back replaces the entry and no longer counts, and there is no other count
  to keep right after a crash.
- While deletions wait, the hour does not pass and the number of files they are compared with does
  not change: they would go through on their own otherwise, an hour later or once enough files have
  arrived.
- Everything that ends in the removal of a file counts, a conflict won by a deletion included. A
  deletion that appears during a reception waits for the next one, which counts it with the others.
  None is applied while the index of a connected device is still arriving.
- A confirmation is for the files that wait, no more than the number shown. The deletions use it up
  as they are applied, also over several receptions, and it is dropped as soon as more files wait.
  What it let through does not count in the hour.
- Rejected: a count kept beside the index (files that come back, or a crash, would make it wrong);
  holding every deletion back in small folders; a limit for each device (what is lost is the same
  whoever deletes).
- Limits: up to 500 files, or half of the folder, still go to the trash before the guard steps in
  when the deletions come little by little: this is the rule. Files that were moved or renamed do
  not count (see the entry on moved files).
- Verification: `core/engine/guard_test.go`, `TestMassDeletionInParts` between real nodes.

## D80. A receive-only folder takes the winning version as it is, and keeps its own work beside it (2026-12-28)

- Context: a receive-only folder resolved conflicts like any other one. Between two concurrent
  versions of the others it recorded and announced the merge of both, which replaced theirs on their
  own disks, while the conflict copy it had made, flagged invalid, never reached them: the losing
  edit survived on the one device that sends nothing. A file changed there took part in conflicts
  too, by its date or through a merged version, and could win over the others; or it left for the
  trash without a word when a newer version came. Setting such a folder to send again left its
  changes invalid for ever, and gave no way back to the count of local changes, even with the file
  put back as it was.
- Choice: an entry flagged invalid is never a candidate. Among the versions of the others, the
  winner is taken with the version it has: nothing is merged, the devices that send do it
  (`follow`). If this one held a losing version, it keeps it as a conflict copy, on this device
  alone: its author may never come back, or only receive by now, and it would be left in the trash.
  The copy that a device that sends makes has the same name and the same content: it is that one
  from then on, and no local change any more. A change made here stays as long as the others have
  the version it was made from; when a newer one comes, what the file holds becomes a conflict copy
  on this device alone, with its event (`decision.saveLocal`), unless that version was made from the
  same content. A file put back as the others have it, or made then removed, is no change any more.
  A directory the others delete stays, as a change of this folder, when something in it is this
  device's own; one they replace by a file is an error until its content is moved, as the file would
  otherwise be missing in silence. Once the folder sends, the next scan gives a version to each
  change; what was deleted in it is received again instead of being spread as a deletion.
- What the device made while the folder still sent, and that no other one has, is a version like
  theirs: they settle that conflict once they receive it. Where the name is only known from
  untrusted nodes (`RemoteEntry.Sealed`), nobody would, as a node keeps the version it has: it gives
  way to that one, whichever is the newest, and is kept in the same manner.
- This replaces the exception at the end of the choice of D8 (an invalid entry grouped by vector
  alone).
- Rejected: keeping the local version under its name and the newer one beside it (the folder would
  no longer follow the others); having what was made while the folder sent give way everywhere (two
  receive-only folders take each other's version for ever); spreading the deletions made meanwhile
  (in doubt, the file is kept); an action to give up every local change at once (to be proposed on
  its own).
- Limits: a device left on v0.14.4 goes on announcing the merges it makes, and those it has already
  recorded are still announced after its update. A date changed alone counts as a change until the
  next reception, which puts back that of the others (D239).
- Verification: `core/engine/receiveonly_test.go`, `TestReceiveOnlyDirectoryDeletedElsewhere`, and
  `go test ./sim -args -only=types`, with a device that only receives, then sends again: 39
  scenarios out of 40 fail before.

## D81. A content the user came back to is a change, not an old copy (2026-12-28)

- Context: D62 drops, without a conflict copy nor a look at the dates, a version whose content is
  among those another one was made from. A change undone and a file restored after its deletion are
  such contents: against a concurrent change or deletion made elsewhere, what the user had just put
  back went to the trash of every device without a word.
- Choice: the list of the contents a version was made from now says which way the file went. A
  content held several times is there as many times (it was moved to the end before). A version
  whose content is in its own list came back to it: another one replaces it only if its list has the
  same way back, content after content. Otherwise both are kept, one as a conflict copy. The
  untouched twin of D62, which lists nothing or did not come back, is replaced without a copy as
  before.
- When two versions that hold the same are merged, and one of them came back to that content, the
  merged entry has the list of that one, whichever wins by its date or its author. The copy of a
  device that never touched the file made the way back forgotten: the earlier deletion, or a change
  made to the untouched file, then took away what the user had put back.
- Compatibility: the field and its bound (16) are unchanged. A list made by v0.14.4 holds each
  content once: against it, a return is a conflict copy at worst, never a silent loss. v0.14.4 reads
  the new lists as it did.
- When the merge of a conflict is a version that a losing entry already has, the result gets a
  version of its own: v0.14.0 to v0.14.4 and an untrusted node, which decide by other rules or by
  vectors alone, would keep that entry for ever.
- Rejected: marking a return in a new field (older devices relay the entry without knowing it, and
  the list says it already); comparing dates again (a restored file often has an old one).
- Limit: a content the history of the device does not know of (a file restored from elsewhere to a
  state only the others had) cannot be told from an old copy, and gives way to what was made from
  it. Once the device has learned that this content was deleted elsewhere, putting it back is a
  change.
- Verification: `core/engine/returned_test.go` (a table of histories, in both orders; the same
  through devices, with an untouched copy on a third one), `go test ./sim -args
  -only=undo,snapshot`, with users who undo changes and restore files, with the date of the day or
  the old one: 5 scenarios out of 40 lose something before.

## D82. A directory keeps its name against a file or a link, and stays while something in it is in use (2026-12-28)

- Context: between a directory made on one device and a file made under the same name on another,
  the newest date won. The directory was not empty: it could be neither replaced nor put in a
  conflict copy, and both devices stayed in error, each with its own. The same happened when a
  directory was deleted, or replaced by a file, while another device was adding something to it.
- Choice: a live directory wins over a file or a link, whatever the dates (`wins`); the file is a
  conflict copy for everybody. A directory that is to go, and still holds something once every
  deletion in it is applied, stays under a new version if what it holds was unknown to the devices
  where it is gone; what replaced it there becomes a conflict copy. That version says that it was
  made from what replaced the directory (D62): two devices that keep it and two that do not would
  otherwise go on correcting each other. If those devices still announce it, its deletion is on its
  way and is waited for. An untrusted node announces entries, not a tree: it is never waited for. A
  deletion below a name that has become a file or a link is recorded: nothing is left to delete.
- Nothing exists below a file nor below a link, on a real disk as on the simulated one (`fsys.FS`):
  a real one gave another error there, and the pull that had just replaced a directory failed as a
  whole, recording nothing of what it had written. What a directory holds waits with it when it is
  to take the place of a file, and an error names what is in the way.
- Rejected: renaming the directory (all it holds would be sent again, under names nobody chose);
  letting the newest win (the file could only take the place of a directory by emptying it).
- Limits: against a device left on v0.14.4, the two may stay as they are, in error, until it is
  updated. So they do where the directory is on a device that only sends or only receives, and which
  settles nothing for the others: the user has to move one. Nothing is lost.
- Verification: `core/engine/directory_test.go`, `core/engine/livedir_test.go`,
  `core/engine/ondisk_test.go` (on a real disk), `core/fsys/below_test.go`; 3,000 random scenarios
  where files, directories and links take the same names settle without an error, 1,800 with crashes
  lose nothing.

## D83. The error of a file lasts as long as its cause, and is told once (2026-12-28)

- Context: an error met by a scan was cleared at the start of the next one and told again, with a
  new date, at each pass; one met by a pull stayed after the file had been deleted or given up
  elsewhere, until the daemon was restarted.
- Choice: two lists, for the scans and for the pulls. An error keeps the date it began and is told
  once as long as its message is the same (the date of the pull in the paths of the trash is left
  out of the comparison). One of a scan goes with the first complete scan that does not meet it; one
  of a pull goes when the file is applied or is not wanted any more. For a file in both, the scan's
  is shown.
- This replaces "Errors of the pull are unchanged: cleared when the file is applied" in D49.
- Rejected: a delay before an error is shown (it would hide those that last); clearing them all at
  each pass (the date and the notification start again).
- Verification: `core/engine/errors_test.go`.

## D84. A file being written is read less and less often (2026-12-28)

- Context: a file that changes while a scan reads it was read again from its start 2 s later, and so
  on for as long as it was written: a download or a virtual machine cost a disk and a core for
  nothing, without a word to the user.
- Choice: the reading stops at the first change (size, date or change time, looked at before each
  block). The next one comes 2 s later, then twice as much each time, 5 min at most, or as soon as
  the file has been left alone for 3 s (an eighth of the delay if that is more). A scan met in
  between does not read it, and says when to come back (`ScanStats.RetryAfter`). After ten minutes
  it is an error, "still being written", which goes away by itself. A pull that has something to put
  in the place of such a file does not ask for a scan. A file saved less than one step of the dates
  of its disk ago waits as well (2 s on FAT): saved again at once with the same size, it would not
  be seen to have changed.
- This completes D49, which only had the 2 s.
- Rejected: one delay for the whole folder (one file would hold the others back); sending what could
  be read (half a file); watching the file for a close (nothing tells on every system, and a program
  may keep it open for days).
- Verification: `core/engine/writing_test.go`, `TestSavedAgainSoonAfter`. A real daemon with a file
  of 314 MB written at 4 MB/s for 30 s: 6 scans, 0.0 GB read, 2% of a core.

## D85. A trial tells what the disk of a folder makes of permissions and dates (2026-12-28)

- Context: a disk for Windows, a memory card and the shared storage of Android show the same
  permissions for every file, and round dates. Every file received there was taken for a local
  change: a new version went out, with the permissions of the disk and the rounded date, and the
  scripts of the other devices lost their executable bit. `ModTimeWindow` existed for this and
  nothing ever set it. A device with `sync_permissions = false` sent the permissions of its own
  files with each edit, and gave to received ones those of the umask, 0600 under the packaged unit.
- Choice: when a folder opens, a file of `.hlekkr/` is given permissions and a date, then looked at
  (`storage.go`). Where permissions are not kept, they are neither given nor read, whatever the
  setting; dates are compared to within the step found. An entry changed there keeps the permissions
  the others gave; a file made there says none (0), a directory 0755. As long as the trial cannot be
  made (disk full or read only), nothing is concluded from a permission or a date.
- What comes without permissions, or to a device that wants none, is 0644, or 0755 for a directory,
  whatever the umask of the daemon: the directories above it say who may go that far. It is 0600 or
  0700 when its author keeps it to himself. A file that is already there keeps those it has. Between
  two concurrent versions of the same date, the one that says its permissions wins, so that a first
  pairing with a phone does not take them away.
- Rejected: a list of filesystem types (FUSE and network disks say nothing of what they keep); a
  trial during a scan, which never writes; taking an unmoved change time as proof that nothing
  changed (some FUSE and network disks do not maintain it); announcing 0644 for the files made there
  (a first pairing would impose it on private files and on scripts); removing `UMask=0077` from the
  unit (those installed by hand keep it, and it protects what the daemon writes for itself).
- Limits: a phone or such a disk left on v0.14.4 still imposes its permissions; those it has already
  spread stay until somebody changes them. Turning `sync_permissions` back on takes those of the
  disk for changes. When a file made there wins a conflict, nothing says its permissions: each
  device keeps those that it had for that name.
- Verification: `core/engine/storage_test.go` (five disks made to behave as FAT, exFAT, NTFS and the
  storage of Android), `core/engine/umask_test.go` on a real disk under several umasks, and a real
  NTFS volume mounted by ntfs-3g: nothing changed by its scan, nothing sent.

## D86. Names the others refuse are reported, and conflict copies get names that fit (2026-12-28)

- Context: a link whose target is not valid UTF-8 stopped the daemon at each scan, as its entry
  could not be encoded, and nothing named the link. A directory with a backslash in its name was
  indexed and announced, and every other device refused it. On the other side, a file whose name has
  more than 222 bytes had no room for its conflict copy: each device kept its version, with an
  error, for ever. Any name with ".conflict-" in it was listed as a copy, which no choice could
  settle.
- Choice: what `ValidateRemote` would refuse is a visible error of the scan and is never indexed;
  the subtree below such a name is unknown, so that nothing in it is taken for deleted. The others
  keep the entry they have.
- The name of a conflict copy that would pass 255 bytes is cut on a whole character and ends with
  `~` and 8 digits of the SHA-256 of the whole name, before the usual suffix: every device makes the
  same one. The file it is a copy of is looked for beside it. Names that fit are unchanged: v0.14.4
  makes the same. Only a name with an author and a date after the marker is a copy.
- Rejected: replacing the bytes that are refused (a scan never renames, and two names could meet);
  cutting every name the new way (mixed versions would make two copies of each conflict); keeping
  the whole name in the copy itself.
- Limits: a name with a backslash that v0.14.4 has already indexed stays in the index until it is
  renamed; a filesystem with shorter names (143 bytes on eCryptfs) still has no room for the copy.
- Verification: `core/engine/names_test.go` (it panics before), `core/engine/conflictname_test.go`,
  `go test ./sim -args -only=longnames`, with names too long for a copy: 23 scenarios out of 40 fail
  before.

## D87. The index never says what the disk could still lose (2026-12-28)

- Context: a scan announced a file the moment it had read it, while its content was still only in
  the memory of the system, which writes it up to 30 seconds later. With a power cut in between, the
  disk comes back with what it held before, older than what the index and the other devices know.
  The next scan takes that for changes made by the user: the older content, the empty file or the
  missing name replaced the good copies everywhere, a restoration from an untrusted node included,
  and no device said anything. Shown in virtual machines cut for real, on btrfs (the whole folder
  goes back a few seconds) and on ext4 (new files are there, empty). What a pull puts in place had
  the same defect for names, permissions and dates.
- Choice: what a batch of entries says is on the disk before the index records it, in a scan as in a
  pull (`durable`, called before each batch is written). Files, directories, and the directories
  that hold a new, moved or deleted name are synced. Up to 15 of them, one at a time; beyond, with
  `syncfs`, only on Linux, on filesystems known to honour it and from Linux 5.8, the first version
  where it reports a refused write. On a Mac, each is given to the disk (`fsync`) and one
  `F_FULLFSYNC` ends the batch.
- A directory or a link that left its name and came back (a folder moved away and back, a branch
  changed twice) looks to the index as if nothing had happened, and the disk may have received the
  first half only: with the cut goes all that the directory held, on every device. Its change time
  is recorded too, and when it has moved within the last ten minutes, it is synced.
- A file the disk does not take stays out of the index, with a visible error: after a cut, the disk
  would be behind.
- The root is looked at before the syncs, and once more after them. A disk removed in between leaves
  the directory it was mounted on, which takes the syncs of the names and answers that all is well:
  a file just received was recorded, was not on the disk when it came back, passed for deleted by
  the user, and left every device. Found by the simulator, with disks that go away during a
  reception.
- A disk that leaves and comes back in the middle of a reception (a cable that moves, a box that
  starts again) is the right one, without what it had not written yet. What had been received was
  recorded all the same, 0.14.4 included: the next scan took the missing names and the older
  contents for the work of the user, and spread them. A scan had the same defect for what it had
  read, and took the directories of a disk that was back for those of another one, mounted inside
  the folder. Both now hold the disk (`holdDisk`): they keep the marker of the folder open, and each
  look at the root compares the number of its disk (`st_dev`) with that of the marker found by its
  path. The system gives this number to no other disk, nor to the same one mounted again, as long as
  a file of it is open. When it is another one, nothing of the batch is recorded, the folder says
  that its disk has left and come back, and all begins again a few seconds later.
- The price: a disk cannot be unmounted during a scan or a reception. Pausing the folder ends them.
  Android tells no such number, and stops a program that has a file open on a card that is taken
  out: nothing is held there, and a card that comes back in the middle of a reception is not
  recognized.
- Rejected, for a disk that comes back: the change times of the directories a reception writes in,
  older than it left them. Written first, and the simulator found what it misses: a user who works
  in the same directory once the disk is back, and a disk that kept a later change without an
  earlier one. A name missing right after it was received, taken alone for a loss: a program may
  consume a file as soon as it arrives. The identifiers of mounts: the system gives them again, and
  has had unique ones only since Linux 6.8.
- The marker itself is on the disk before the index relies on it, also when an earlier attempt wrote
  it and stopped there: a folder whose marker went with a power cut would wait for ever for a disk
  that is there.
- When the disk has refused a part of its content only, which a second sync tells (the name, the
  size and the date are then safe), the file is recorded as it was read, and in error until it
  changes. Its good content is still in memory, for a time: the other devices receive it meanwhile,
  as they did before. Later, what the disk gives back does not match what was recorded: it is not
  served, and it is no change (see what a disk has lost, below).
- The system tells of a refused write once, and answers that all is well when asked again: the
  folder remembers the refusal for as long as the file has not changed. Only the answer about the
  content of that file is remembered: one that could not even be looked at or opened, on a network
  share gone for a moment, is asked again.
- `syncfs` too tells it once, to the first who asks, whatever file it was for: the batch that hears
  of it may not be the one that holds the file. After a `syncfs` that went well, each file is asked
  for its own error, which Linux keeps apart (`sync_file_range`, without any access to the disk).
- Rejected: syncing at each change seen by the watcher (as many syncs as saves, and a scan still
  comes before them); waiting for the 30 seconds of the system before announcing (a delay for every
  file, and nothing says that it has passed); telling the older state found after a cut from a
  change of the user's (a restored backup looks the same).
- Rejected: leaving out of the index a file of which only the content was refused. Nobody receives
  it while it is still whole in memory, and it is new to the first scan of the next start: what the
  disk has instead, zeros, then goes to every device, in place of the last good version.
- Rejected: the filesystem as a whole on every system. FUSE, which is the shared storage of Android,
  answers that it is done and does nothing.
- Limits: a file its author never syncs can still be lost by this device in the seconds before a
  scan reads it, as without this program: nobody else has heard of it. `syncfs` also waits for what
  other programs have written on the same disk.
- Cost, in a virtual machine: 100,000 small files found by the first scan, then 1,000 new ones
  received, twice with each version, in turn, on a machine busy with other work (a measure varies by
  a factor of 4). First scan: more than 600 s and 613 s before, 281 s and 132 s now on btrfs; 246 s
  and 85 s before, 48 s and 181 s now on ext4. Reception: 44 s before, 8 s and 1 s now on btrfs; 10
  s and 1 s before, 2 s and 5 s now on ext4. Memory: 91 MiB at most before, 33 MiB now.
- Verification: `core/engine/durable_test.go` (a power cut after a scan, after a pull, after a
  return, whatever part of the unsynced changes the disk kept), `core/fsys/sync_test.go`, the
  simulator with power cuts, and virtual machines cut for real, on btrfs and on ext4: a computer
  whose only other copy is on an untrusted node, two devices that share new files, or files both
  had, permissions and dates that were received, links, empty directories and moves, a directory
  moved away and back. Nothing is lost nor deleted any more. Before, the last version of a document
  and a new one were gone, from the restoration as well, and all said "ok". Of eleven cuts at random
  moments, one alone cost nothing: 17 to 167 files went back on the other device with btrfs, 21 to
  30 were emptied with ext4. Of twelve with this, none changes anything, and both devices end the
  same. A disk that goes away right before the sync: `TestDiskGoneBeforeTheSync`. One that leaves
  and comes back: `TestDiskLeavesAndComesBack`, `TestDiskComesBackBeforeAScanRecords`,
  `TestDiskComesBackDuringAScan`, `TestDiskComesBackDuringADownload`,
  `TestDiskComesBackWithADirectoryOpen` and `TestDiskComesBackWithoutAConflictCopy`, and real
  daemons in a virtual machine whose disk is taken away and given back during a reception, on btrfs
  and ext4: before, a file that the user had moved left both folders, or a document went back to its
  first version on both, and all said "ok".

## D88. What is received or read is recorded as it goes (2026-12-28, amends D19, D60 and D65)

- Context: a pull wrote the index every 100 files, whatever their size, and a scan announced what it
  had read at its end. A device that stopped during the reception of a film had already put 20 small
  files in place without having recorded them. When it came back, it took them for changes of its
  own: if the others had undone these changes meanwhile, each file had a conflict copy, and files
  restored elsewhere were deleted again. A device that relays kept the others waiting for the end of
  a scan of several hours, and a scan that was stopped started from nothing.
- Choice: a pull writes its batch at 100 files, 64 MiB, one second after its first file, and before
  a file of more than 8 MiB is asked for. A scan writes its own at 500 entries, 5 seconds or 256
  MiB, and announces it at once. The batch is written between two files, never in the middle of one:
  an error of the index would be blamed on the file.
- The deletions of a scan still come at its end, by transactions of 10,000: a mass deletion must be
  seen as one by the guard of the other devices, which counts what one pull is asked to delete (500
  files), 0.14.4 included.
- For what was put in place and not recorded, the scan takes over the entry of another device that
  says what the disk holds (same content, permissions and date) and that comes after what was known
  here (`announced`). This completes D62: neither a version of its own, nor a conflict.
- A `stalled` folder (D60): reading a large file again to check it, once all of it is there, counts
  as progress, and so does comparing one that is already here. Reading what an unfinished download
  has left, after a restart, does not, since it brings nothing new; it counts for `Model.Activity`,
  which tells a background synchronization that the work goes on. A pause waits for none of these
  readings.
- Rejected: writing the index after each file (one transaction each, what D19 removed); recognizing
  an interrupted reception by the date of the files (the user may have saved one since).
- Verification: `core/engine/batch_test.go`, `core/engine/adopt_test.go`,
  `core/model/activity_test.go`, and real daemons: one stopped at once during the reception of a
  film, while the other undid the change of 20 files. 20 conflict copies before, none now, with the
  other device at 0.14.4 too.

## D89. One temporary file for each name, and none that the disk has refused (2026-12-28)

- Context: the name of a temporary file held a digest of the version. A file of 40 GB that changed
  during its reception started again from nothing, and each version left its temporary file behind
  for 7 days, on a disk that it could fill. A write that the disk had refused was reported once; at
  the next attempt the blocks were read from memory, found right, and the file put in place with
  zeros where the disk had taken nothing. A disk was filled to its last byte before the lack of room
  was reported, and the freed room was taken again at once.
- Choice: the temporary file is named after the file. What it holds serves the next version: each
  block is compared with the one wanted. It is removed at the end of a complete pull if no needed
  file has its name. After an error of the disk it is thrown away and received again (except when a
  file is too large for the filesystem, which the next attempt would only find again).
- The room is counted before anything is asked for: what is missing, plus a reserve of 1% of the
  disk, between 16 MiB and 1 GiB. The figure in the message is rounded: the same problem reads the
  same at each attempt.
- A block of zeros is neither asked for nor written: a disk image stays sparse. All devices know its
  digest.
- Temporary files left by 0.14.4 are removed, not taken over: what they were given is not known.
- Rejected: keeping a refused file and writing its bad blocks again (nothing says which ones: the
  error comes with the sync, for the whole file); one buffer of 1 MiB for each file read, which cost
  more than most files hold (they are shared now).
- Verification: `core/engine/download_test.go`, and a virtual machine whose disk refuses one write
  of the film it receives: 768 pages of zeros and no error before, the right file now, on btrfs and
  ext4. With real daemons and a disk of 100 MB for a film of 300 MB, the room that the user frees
  was taken again within ten seconds, and 88 MB stayed behind once the film was gone; nothing is
  taken now.

## D90. A missing directory is made as its own entry says, and the most closed one wins (2026-12-28, amends D8)

- Context: a file whose directory was missing had it made with ordinary permissions, 0755. The next
  scan recorded these as a change made here, more recent than the entry of the directory: a private
  directory (0700) became readable by everyone, on its own device too.
- Choice: a directory comes before what it holds. A missing one is made as its entry says, under a
  temporary name, and has its permissions when it takes its own. If its entry could not be applied,
  or may still come (an index is being received), what it is to hold waits. If nobody knows it any
  more, it has ordinary ones.
- Between two concurrent versions of a directory, the one that lets the fewest people in wins,
  before the date: that of a directory is the date of the last name put in it, and says nothing of
  its permissions. Everybody's rights are compared first, then those of the group; unknown
  permissions come last.
- What this changes: two copies that already exist and are shared for the first time take the most
  closed permissions of the two everywhere (0775 and 0755 give 0755). Opening a directory on purpose
  still works, also when the other device has not answered yet: the entry of a directory notes the
  permissions that it left, and the one that was opened again comes after the closed one.
- Limits: a directory closed, deleted, then made again open, all before the other device has
  answered, is closed; so is one that a device in 0.14.4 opened, since that version notes nothing.
- With 0.14.4: that version decides by the date and may choose the other one. The two agree because
  a settled conflict gets a new version when a losing entry already has the merged one; this
  decision depends on that one.
- Rejected: the date alone, with the permissions of the oldest entry (a directory closed on purpose
  after the other device had made it would open again).
- Verification: `core/engine/parent_test.go`, and real daemons sharing a private directory of 1,000
  files for the first time: open on both devices once out of three before, closed three times out of
  three now, and 12 times out of 12 with one of the two still at 0.14.4.

## D91. What a disk has lost of a file is an error where it is, never a change (2026-12-29, completes D63)

- Context: a scan does not read a file that has not changed. When a disk no longer gives back what
  it held, only the device that asked for the file noticed, and all it could say was that nobody had
  it. The device with the damaged disk said that all was well. Worse, after a power cut btrfs shows
  an empty file, with the same date and the same change time, where it had refused a write: another
  size was enough for the first scan to record it, and the empty file replaced the good copies
  everywhere.
- Choice: when a block cannot be read as it was recorded while the size, the date and the change
  time are still those of the index, the file is reported as an error by the device that holds it,
  with the reason given by the system or, if the content differs, the question whether the disk is
  damaged. Nothing is recorded: a damaged content must not become a version (D63).
- Another size with the same date and the same change time is the work of the disk, not of a
  program, which cannot set a change time. It is an error too, if the entry was recorded before this
  start: a program that writes twice within one step of the clock, while the folder is followed,
  does the same. Only where the disk has change times of its own, which the trial made when a folder
  opens tells.
- These errors are kept in the index, next to the entries, and written with them: they last through
  restarts, until the file is saved, restored or received again. When a block is known, the disk is
  asked for it again at each scan, once a minute at most: an error that passes goes away.
- A file known to be damaged is still damaged when its permissions or its name change here: another
  content with the same date is not recorded. When it is to become a conflict copy, the copy comes
  from a device that has that version, if there is one.
- If the file has changed unnoticed instead, a scan is asked for, at most when the last one and the
  change are both more than a minute old: until then the watcher is trusted.
- File errors are also written to the journal.
- Rejected: reading all files again from time to time. It is what would find a loss before the last
  good copy goes, and it is another piece of work: how often, on which devices, on battery.
- Limits: a silent loss shows when another device asks for the file, or when a pull is to change its
  date. A user who gives permissions to a file that nobody knows to be damaged still sends what is
  left of it, as a change (D63). A program that wrote a file twice within one step of the clock just
  before the daemon stopped gets the error, until the file is saved again.
- Verification: `core/engine/lost_test.go`, `core/engine/unreadable_test.go`,
  `core/model/serve_test.go`, and virtual machines: a damaged sector on btrfs; a disk that refuses
  one write among 1,200 photos, then a power cut. On btrfs 28 photos are then empty, on ext4 41 are
  full of zeros. Each is in error on the device that holds it, before the cut and after, and the
  other device keeps its 1,200 good ones; before, the empty ones replaced them, and both devices
  said "ok".

## D92. A file whose date or permissions a pull changes in place is read before and after (2026-12-29, amends D63)

- Context: when a pull finds in place the content it was about to receive (a date changed elsewhere,
  two copies shared for the first time), it only gives the file the date and the permissions of the
  other device. What the user wrote between the last look at the file and that moment took this date
  too: same size, same date, and the change time was recorded after the change, as the pull left the
  file. No scan ever saw it, no device received it, and the next version from elsewhere sent it to
  the trash as if it had been the previous one. Already so before the audit; found by the simulator,
  whose users write in the middle of a pull.
- Choice: what is already right is left alone, and nothing on the disk is touched. Otherwise the
  file is read once more after the change. If it holds something else, the change time recorded is
  the one it had before: the next scan sees that it has moved, and records what the user wrote.
- It is read before the change as well: the index says that it holds this content, and the disk may
  have lost it since. A scan that reads the file, because its change time has moved, would send what
  is left of it to everyone. A file that no longer holds what it should is received again instead,
  by blocks, from a device that has it.
- Cost: one reading of each file whose date or permissions alone have changed (the second one comes
  from memory), which the device where they were changed pays too (D63). Two identical copies shared
  for the first time cost less than before; when their dates differ, the files of one of them are
  read once more.
- Not on Android, where change times are not known (D63) and where no scan reads such a file again:
  there, a file whose content has just been compared is looked at once more before its date is
  changed, which leaves an instant, not a reading.
- Rejected: only that second look, everywhere (a shorter window, that the simulator still finds);
  leaving the reading to the next scan, which cannot tell a loss of the disk from a change.
- Verification: `TestUserWritesWhileADateIsReceived` and `TestIdenticalFileIsLeftAlone`
  (`core/engine/replace_test.go`), `TestDateOfADamagedFile`, `TestDateOfARefusedFile` and
  `TestDateOnAPhone` (`core/engine/lost_test.go`), and the simulator with changes made during pulls
  and power cuts: more than 60,000 seeds never played before, those of the other entries of this
  work included, of which the defects are corrected and played again.

## D93. A disk that does not say whether it tells the cases apart is taken for one that does not (2026-12-29)

- Context: a pull looks up the marker of the folder in capitals to know whether the disk ignores the
  case of names, and refuses what differs only by case if it does. A disk that failed at that very
  moment was taken for one that tells the cases apart: what other devices hold in "Photos" went into
  "photos" without a word. Once the user deleted that directory here, both left every device. Found
  by the simulator, on a disk that ignores case and fails now and then.
- Choice: only "no such file" says that the cases are told apart. After any other answer, this pull
  refuses the names that collide, with the usual error, and the next one asks again.
- For a deletion, the doubt goes the other way: a name that the disk finds without listing it is not
  taken for deleted, as before.
- The copy of a conflict goes beside its file, where the same question is asked: as long as the disk
  does not say what has the name of that file, nothing is made there, and the next pull asks again.
- Rejected: stopping the pull (the rest of the folder has nothing to do with it).
- Verification: `TestDiskThatDoesNotTellAboutCase` and `TestConflictBelowAnotherCaseOnAFailingDisk`
  (`core/engine/case_test.go`).

## D94. The name of a conflict copy is only emptied when the copy is there (2026-12-29)

- Context: when a file is replaced and its former version becomes a conflict copy, the new one waits
  under the name of the copy, then the two are swapped. A device cut in between has the version that
  wins under both names, and its scan sends the second one to the others like any file. When it came
  to settle the conflict, each device first moved it to the trash, then asked for the version that
  loses. If nobody had it at that moment, the name stayed empty, and the next scan spread a deletion
  that nobody had made: the version that wins had left every folder but that of its author.
- Choice: what waits there leaves when the copy is complete, right before it takes the name.
- If the machine stops at that very moment, or if the user saves the file right then, the name is
  empty until the next pull, which makes the copy: what had it is a second copy of the version that
  wins.
- A file that the user saves right before it is replaced goes back under its name. If the disk
  refuses that too, it becomes a conflict copy; it was in the trash only, with an error that went
  away.
- Verification: `TestWinnerUnderTheNameOfACopy` and `TestDiskRefusesToGiveBack`
  (`core/engine/replace_test.go`), and the simulator, which now takes any other disappearance of a
  conflict copy for a defect.

## D95. A deletion is recorded by the devices that never had the file too (2026-12-29, completes D62)

- Context: a device kept nothing of a deletion made elsewhere when it had no entry for that name.
  What was put there later had no past: a directory created under a name deleted long ago ("New
  folder", `build`), a file with a content already seen, photos copied again from a card. The other
  devices took it for the old copy of what they had deleted, their deletion won (D62), and it was
  gone from the new device in less than a second. Through such a device a deletion did not travel
  either: a third one, that only met this one, kept the file and sent it back.
- Choice: the deletion is recorded as the others made it, version, content history, date and author,
  once the disk of this device is seen to hold nothing of that name. What is put there later is then
  a new file, and the deletion is passed on. Several deletions made apart are recorded as one, whose
  version is the join of theirs.
- This is not a need, not a deletion that waits, not one that the guard counts, and shows nowhere.
- The names wait in a table of the index (`unheld`), with the time at which their deletion was heard
  of. They are looked for on the disk and recorded at the start of every scan and of every
  reception, a thousand at a time, with one announcement for all. A disk that is away, or a
  directory that cannot be read, leaves them waiting.
- A file that is already there when the deletion is heard of may be an old copy, as before (D62): it
  goes to the trash. One that got there after, before the disk was looked at, has a later change
  time: it is a new file. So is one put there between that look and the writing of the entry: the
  next scan finds a file under a deleted name. A stop in between loses nothing: the name still
  waits, with its time.
- A folder that only sends records them too: without that, what is created there under such a name
  is lost on the others. A name that is excluded here records nothing.
- Rejected: recording in the goroutine that receives the index, which does not hold the lock of the
  folder and must not wait for a disk; taking every file met under a deleted name for a new one,
  which would bring back, from a device that joins with an old copy of the folder, all that was ever
  deleted.
- Compatibility: 0.14.4 receives these entries like any deletion it already knows. A device left on
  0.14.4 goes on losing what is created on it under such names.
- Limits: the first opening of an index of 0.14.4 records all the deletions its device never had,
  and announces each to every device once, about 250 bytes for each. A new device keeps as many
  entries more as the folder has had deletions: with 500,000 of them, 55 s of processor at the first
  reception, 11 s instead of 5 for each complete scan, and an index of 320 MiB instead of 185. A
  filesystem without change times cannot tell an old copy from a new file that arrives between the
  news of the deletion and the look at the disk.
- Verification: `core/engine/unheld_test.go`, `core/index/unheld_test.go`,
  `TestNamesDeletedBeforeTheDeviceCame` and `TestNamesDeletedBeforeTheRestoration` between real
  nodes, 0.14.4 daemons on either side, and the simulator: seed 5162 with `-only=again` and seed
  5196 with `-only=unshare` failed before.

## D96. What is deleted for good after a while is dated by a clock of its own (2026-12-29)

- Context: the trash of a folder and the unused blocks of an untrusted node are kept for
  `trash_retention_days`, a year by default, by the date of the computer. That date may be wrong: a
  board without a battery starts in 1970 or on the day its system was built, a computer is set to
  the wrong year. A single clean-up on a day dated a year ahead deleted the whole trash, the only
  place left for what a synchronization had replaced. The other way round, what was dated in the
  future stayed until that date.
- Choice: each database, the index of a folder and that of a store, counts on a clock of its own. A
  clean-up moves it forward by the time since the previous one, by a day at most, never back. What a
  clean-up finds for the first time is dated by that clock.
- Why a day: a wrong date is then worth a day at most each time, and a daemon that is started once a
  day still counts every day, as it cleans up at each start, then every six hours. With a longer
  step, a board that starts at a random date would empty its trash in a few starts. The days during
  which the device is off do not count: nobody missed a file on it meanwhile.
- A database of 0.14.4 has no such clock. The age of a directory of the trash is then what its name
  says, and that of a block the date written beside it, as before, but nothing goes in the first
  seven days. With a new or lost index, everything is kept for the whole time again.
- The unfinished downloads (seven days) and the blocks of a store follow the same clock.
- Each reception has a directory of its own in the trash. A computer that starts at the same date
  each time came back to an old one, and what it put there went with it.
- A directory of the trash that cannot be deleted no longer keeps the ones after it from going.
- Rejected: the clock that only counts the time since the start of the system (it stops while the
  computer sleeps, and starts again from zero); the date of the disk (the same clock wrote it);
  refusing to clean up while the date looks wrong (nothing says so on a computer without network).
- Compatibility: 0.14.4 opens these databases and ignores the clock. The blocks that a newer version
  found unused have a date that it never reaches: it leaves them alone.
- Limits: a device that is only on once a week keeps its trash for seven times as long.
- Verification: `core/index/kept_test.go`, `core/engine/trash_test.go`,
  `core/vault/collect_test.go`.

## D97. The dates of files go from 1677 to 2262 (2026-12-29)

- Context: the index counts nanoseconds in 64 bits. A file dated 1601, as archives and some Windows
  programs make them, or 2500, was recorded with an arbitrary date in between: 1601 became 2185, won
  every conflict, and the file was given that date on the other devices.
- Choice: a date that the index cannot tell is taken for the nearest one it can, in whole seconds
  (1677-09-21 00:12:44 and 2262-04-11 23:47:16 UTC): a FAT disk or a network share keep those too.
  The file keeps its own date on the device where it was made.
- A disk has limits of its own: 1901 for ext4, 1980 for FAT and exFAT. What it makes of the first
  and of the last date of the index is learnt by the trial that already tells how it rounds them,
  and a file that shows that date where an earlier one was asked for is as it should be. Without it,
  a receive-only folder on a memory card that received a photo from before 1980 never settled.
- Rejected: the full range of the type, whose ends are not whole seconds (such a file would be read
  again at each scan of a disk that rounds dates) and whose opposite does not exist (0.14.4 would
  find a file from 1970 the same); the range that every disk has, which would change the dates of
  files that are right today.
- Compatibility: nothing changes in the protocol. A file with such a date is recorded once more by
  the first scan after the update.
- Limits: 0.14.4 goes on sending what it makes of these dates.
- Verification: `TestDatesFarAway`, `TestConflictOfDatesFarAway`, and daemons of both versions.

## D98. A file that was moved is no deletion for the guard (2026-12-29, amends the count of mass deletions)

- Context: a file that is moved or renamed arrives as one to create and one to delete. Since more
  than half of a folder needs a confirmation, when that makes three files or more, renaming a
  directory on the computer had every other device ask before it followed. A question asked for
  nothing is soon answered without a look.
- Choice: when the deletions are too many, and only then, those of files that the folder holds under
  another name are left out, one name for each: of ten files that hold the same, nine are deleted
  when the last one stays. The name that vouches for a file is neither to be deleted nor to be
  changed. What the same reception brings counts as well: the other device announces what it created
  before what it deleted, but both often come together.
- The old name only goes once the new one is there, in the index and on the disk, at that very
  moment. If it is not (a name that this disk refuses, or that the old one is in the way of), the
  file stays and counts like any other from the next reception on.
- Files left out are not counted in the hour either. The number shown and confirmed is that of the
  files found nowhere else, and as long as it waits for a confirmation, nothing is deleted.
- An empty file or a link has no content to be known by. It is taken for moved when it is where most
  of the files of its directory went, or when the same reception creates as many as it deletes.
- Cost: the files are looked up by the first block of those to delete, not by a pass through the
  index: 100,000 deletions held back take 6 s of processor instead of 3 for each attempt, and the
  attempts are further and further apart.
- Rejected: announcing a move in the protocol (0.14.4 would not know it, and the other devices know
  as much without it); counting a file as moved as soon as another one holds the same, however many
  are deleted.
- Limits: a file renamed and changed at once counts. A copy that was already there vouches as well
  as a new name. Below the limit nothing is looked up, and what was moved counts in the hour. A
  device left on 0.14.4 goes on asking, above the limits it knows.
- Verification: `core/engine/moved_test.go`, `TestStartingWith`, a directory of 700 files renamed
  between daemons of both versions, and 1,200 random series of moves, copies, deletions, failures
  and stops, in which no content was lost uncounted.

## D99. An untrusted node forgets a key only once each of its entries was found again (2026-12-28)

- Context: a trusted device asked the node to forget the older keys as soon as it had nothing left
  to receive from it. That proves nothing. With a recovery sheet copied with one wrong letter, the
  restored device could read none of the entries, had nothing to receive, and had the whole vault
  deleted; the exact sheet opened nothing afterwards. With an exact sheet, after the loss of a
  device in the middle of a key change, 279 files out of 300 were deleted from the node.
- Choice: a trusted device notes every entry the node sends (`node_entries`), and asks to forget a
  key only when it opened each of its entries and found, for the same path, one under the current
  key that is at least as recent. The request names the keys, the index and how far it was read. The
  node refuses it all if anything it can check does not fit (`docs/CRYPTO.md` §6.6). A key whose
  entries cannot all be found again stays, and the problem `vault-purge-blocked` says how many there
  are. Point 7 of §6.4 follows: a key is refused once the node declared it retired, or after seven
  days.
- Compatibility: the request of version 0.14.4 names no key and is refused; no request goes to a
  node of that version, which would delete the entries of every other key. The old entries stay
  until both are up to date.
- Rejected: a delay before the purge (a lost device does not come back within it); having the node
  compare the entries (the file identifier depends on the key, on purpose).
- Verification: `core/model/purge_test.go` (interrupted resend, wrong key, conflict across two keys,
  version 0.14.4 on either side), `core/vault/purge_test.go` (each refusal), and both losses
  replayed with real nodes: every file is given back.

## D100. A missed index update is noticed and asked again (2026-12-28)

- Context: a device recorded the highest sequence number it had received. An update lost between two
  sessions, or dropped while a folder was being reopened, was never asked again.
- Choice: an update says which entry it follows (`prev_sequence`), and a `ClusterConfig` where the
  index ends (`max_sequence`). One that does not follow what was received is kept but does not move
  the recorded number, and the rest is asked again once. An entry that cannot be sent (a file too
  large for one message, or that cannot be read to be sealed) no longer holds back the others nor is
  forgotten: it is recorded, shown, and tried again.
- Rejected: an acknowledgement for each update, which costs a round trip and changes the protocol
  for older devices.
- Verification: `TestMissedBatch`, `TestMissedUpdateIsAskedAgain`, `TestUnreadableFileIsSentLater`,
  `TestStoreNoticesMissedUpdate`.

## D101. A node asks again for the blocks its disk lost (2026-12-28)

- Context: D24 left a damaged block of a node unrepaired: the node refused to serve it, and a
  restore from that node alone lacked the file, although the trusted devices still had it.
- Choice: a block found missing or altered when it is read is recorded as damaged and asked again of
  the devices, by the same identifier. `vault-block-corrupt` counts the blocks still missing and
  goes with the last one; it can no longer be dismissed. A disk that refuses to write stops the pull
  at the first refusal, and the vault says why.
- Rejected: reading every block at regular intervals (hours of disk on a small node); it may come
  later as an explicit command.
- Verification: `TestDamagedBlocksAreFetchedAgain`, `TestDamagedBlockIsAskedAgain`,
  `TestFullDiskIsReported`.

## D102. No entry of an untrusted node stands in for another one across a key change (2026-12-28)

- Context: the node holds one entry per file identifier, and that identifier depends on the key:
  during a key change it holds two entries for the same file, and cannot know it. A trusted device
  kept one reference per path. An entry sealed with the new key by a device that had not seen the
  latest version hid the one sealed with the old key: the change was left on the node, where nobody
  saw it, and went with the purge. The same happened to a conflict whose two sides were sealed with
  two keys, to a deletion made elsewhere, and to a rebuilt node that presented again what it had
  left.
- Choice: between two keys the more recent version is retained; with equal versions, the one whose
  key comes first in the order that designates the current key, as the other one is what a purge
  removes. With concurrent versions the device takes one, reads the index of the node once more,
  then takes the other: it ends as a conflict like any other. An entry counts as found again under
  the current key only if its version is more recent, or equal with the same content (a digest is
  noted with it). A deletion this device has no entry for is sealed again as it was read; two
  deletions made apart become one. Entries that nothing will move forward by itself, such as files
  this device leaves out, are counted by `vault-purge-blocked`. A regression is judged under one key
  (`docs/CRYPTO.md` §6.4, point 6): an honest node was accused of tampering in the middle of a
  renewal.
- Rejected: a file identifier that does not depend on the key (the node, or whoever holds an old
  sheet, could follow a file across renewals); one reference per key and path kept for ever (what
  the node holds is noted already, in `node_entries`).
- Verification: `core/model/node_keys_test.go`; `TestSimulationKeys`: random groups renew their
  keys, one at a time or several at once, stop anywhere, lose devices for ever and restore new ones
  from the node, with versions 0.14.4 among them. What the node holds is never less than it was, and
  at the end a new device gets everything back. With the code before this change 1 scenario out of
  15 loses something.

## D103. A node forgets a block in two steps, and checks what it keeps before a purge (2026-12-28)

- Context: the blocks without an entry were taken out of the database, then their files deleted. A
  node that stopped in between left files that a retired key still opened, and that nothing would
  ever delete. A block received at that moment lost its file. Every reconnection deleted what had
  been received of a large file, which never arrived.
- Choice: the blocks to forget are noted (`doomed`) in the transaction that forgets them, and their
  files are deleted after it, in batches, by the purge or by the next clean-up. A lock keeps out the
  writing of a block during a batch, and one that was stored again in the meantime is kept. The
  blocks of an entry still being received are not without use. Before a purge the node looks for the
  file of every block of the entries to keep: if its disk lost one, the older key may open the only
  copy left, and the purge is refused until the block is back.
- Rejected: reading and checking every block before a purge (hours on a small node; the file and its
  size take seconds); a walk of the directory of the blocks to find the ones that nothing records.
- Verification: `core/vault/blocks_test.go`, where the node is stopped before each operation on its
  disk, of a reception as of a purge.

## D104. The text of a recovery sheet says when it was copied wrong (2026-12-28)

- Context: a sheet typed back from paper with one wrong character was read: base32 has no check.
  When the character was in a key, the restored device could open nothing, without a word; in an
  address or a node, it waited for ever.
- Choice: the sheet ends with a checksum of 8 bytes, 16 more characters. When it is wrong, every
  replacement of one character is tried, and the only one that makes it right is the sheet: the
  command says that a character was corrected. Otherwise the text is refused, saying where to look.
  `0`, `1` and `8` are read `O`, `I` and `B`. The checksum also tells where the text ends: what
  follows it on the page is ignored, whatever it is. A sheet too long for a QR code with the usual
  correction has one with the lowest.
- Compatibility: a sheet of version 0.14.4 is still read, with a warning that a wrong character goes
  unnoticed; that version reads the new sheets, and ignores the checksum.
- Rejected: an error-correcting code over the whole text (longer to type, and a second construction
  to maintain, for mistakes that a person finds by looking at the paper again); a new prefix (older
  versions would refuse the sheet).
- Verification: `core/vault/sheettext_test.go`: each character of a sheet replaced by each other one
  is put right, two mistakes are refused; `TestRestoreFromACopiedSheet` with real nodes.

## D105. A restoration gives each folder its directory, can be started again, and ends (2026-12-28, amends D72)

- Context: a sheet with two folders of the same name restored neither. A restoration that failed in
  the middle could not be started again: the folders already there, or the directory `.hlekkr` they
  had left, had it refused. It waited for ever for a node that no longer exists, and kept the secret
  of the sheet meanwhile; or it ended without a file, because a node that was being paired had
  answered.
- Choice: the second folder of the same name goes into `<name> (2)`, on a disk that ignores case too
  (D72 refused both). The same sheet can be used again: the folders of the sheet that are already
  there stay where they are (`present`), the others are added, and the sheet is presented to its
  nodes again. A node has accepted the device when it lists a folder. The wait for a node ends when
  that node is removed, or when `restore-pending` is dismissed for it. While it lasts, the sheet is
  also presented to the untrusted nodes that the user adds: one may have replaced a node of the
  sheet. A node that this device knows is also called at the addresses of the sheet, which may be
  newer; an address that this version refuses is left out, since nobody can correct a sheet. A
  directory that cannot hold a folder is refused before anything is written; after that, a folder
  that cannot be added does not hold up the others. A sheet is refused on an untrusted node, which
  would hold the folder keys.
- The record of a sheet names the nodes on it: `no-recovery-sheet` comes back when all of them were
  replaced. A new sheet is dated after the ones already known, and a record dated ahead counts as
  the latest known: with a wrong clock, a sheet was dropped by every other device or kept out those
  made later. A sheet that no device would keep is an error, not a page to print.
- Rejected: writing into a directory that holds something, even the files of the folder (nothing
  says that they are the ones of the sheet); ending the restoration by itself after a delay.
- Verification: `core/node/sheet_test.go`, `TestRestoreGivesEachFolderADirectory`,
  `TestRestoreRejectsUnsafeNames`, `cmd/hlekkrctl/restore_test.go`. By hand, with real daemons of
  version 0.14.4 and of this one in every mix of trusted device, node and restored device: backup,
  key renewal, restoration from the sheets made before and after it; then a group of 0.14.4 updated
  one device after the other, a renewal in the middle.

## D106. The configuration says that a device is known through a recovery sheet alone (2026-12-28)

- Context: that a device was restored, and what its sheet opens, was in `state.json` only. If that
  file was lost or unreadable, the device became an ordinary trusted device of the node at the next
  start: it could name others, and create folders.
- Choice: `restored = true` in `[[peers]]`, written with the device itself. A restored device whose
  sheet is not known any more keeps what it has and gets nothing new until it presents the sheet
  again. The mark goes when a trusted device announces it, or when it is paired with the node.
- Compatibility: `config.toml` of a node that has a restored device is refused by version 0.14.4
  (unknown key): going back to it means deleting that line first.
- Rejected: taking the device away when the state is lost (it may be the last one).
- Verification: `TestRestoredDeviceStaysRestored`, `TestRemovedDeviceIsNoLongerRestored`.

## D107. What is sealed for a node is recorded before it is announced, and never read twice for nothing (2026-12-28)

- Context: the files of a first backup were encrypted in batches of 200, and the identifiers of
  their blocks recorded at the end. A phone that is awake a few minutes at a time, or a link that is
  often cut, started again from the same file each time, and the backup never ended. When the
  identifiers could not be recorded (full disk), the entries were announced all the same: the node
  asked for ever for blocks that no device could find. A file that could not be read at first was
  sent later under the number it had, which the node had already passed: if the session ended just
  then, it was lost for the node.
- Choice: identifiers are recorded every 128 blocks and at the end of each message; nothing is
  announced before they are. When they cannot be, nothing goes to that node, which is an error of
  the folder (`folder-error`, with the node) and is tried again. What is ready leaves at the latest
  after 256 MiB. One sealing at a time per folder: it stops with its session, with the folder, or
  when the disk of the folder is away, and the next one goes on from there. Each block encrypted
  counts as activity, for a phone that is about to go back to sleep. A file sent later takes a new
  number (`SendAgain`), and so does an entry whose blocks were never recorded.
- The identifiers of the blocks that no local file has any more are forgotten with the six-hour
  clean-up: this device could not give these blocks to a node.
- Rejected: encrypting ahead of the sending, without a session (it doubles the reading of the files
  that change meanwhile, and a phone pays for it in battery); an acknowledgement of each entry by
  the node.
- Verification: `core/model/sending_test.go`, `core/node/sending_test.go`,
  `core/index/sealed_test.go`.

## D108. A node that still has a folder in clear is shown, and keeps nothing in the meantime (2026-12-29)

- Context: a device adopted as trusted by mistake, removed, then adopted again as untrusted, keeps
  its ordinary folder. Nothing was exchanged with it any more and both devices said that all was
  well. It was still counted among those that keep the folder, and the recovery sheet listed it: a
  restoration from that sheet gave back an empty folder.
- Choice: `ClusterFolder.type` already says how a device has a folder, in version 0.14.4 too. A
  device whose type does not go with its trust (`Share.InClear`, `Share.VaultOnly`) counts neither
  as a keeper nor as a source, and is not listed on a recovery sheet. Its index is not waited for
  either: that wait, of ten minutes at each session, held back the deletions of the others and the
  end of a background synchronization. What each device said last is kept in the index of the
  folder: a node that is away, or that said nothing yet, raises no alarm and does not stop being a
  keeper. Neither does one that has just been offered the folder: it answers at first that it does
  not have it, and has a minute to create its vault, by the time of that answer, kept with it (`none
  1798510135`). A recovery sheet asked for by a script right after the adoption, or a restart, thus
  lists the folder. A vault that is removed stops counting at once.
- Both sides show the problem `folder-in-clear`, with the folder, the device and what to do: remove
  the folder on the node. The vault is then created at once, and shared with every connected trusted
  device that lists the folder. The node does not touch the files that stay in clear on its disk:
  the message says that they are there.
- The other way round, a trusted device that only has the vault it kept as an untrusted node is
  shown as `share-one-sided`, on both sides.
- Rejected: a new field in the protocol, which version 0.14.4 would not fill; turning the ordinary
  folder into a vault without asking (its files would stay in clear beside it, or have to be
  deleted).
- Limits: the node only knows by the devices connected to it: when none is, it says nothing. A
  recovery sheet made while the folder is stopped on a node does not list that node.
- Verification: `core/model/other_form_test.go`, `core/node/in_clear_test.go` (with a restoration
  from a sheet made after the change of trust).

## D109. A vault removed on an untrusted node stays removed (2026-12-29, completes D20 and D45)

- Context: a node keeps every folder that a trusted device shares with it, without asking anyone.
  The one that its administrator had just removed came back at the next session, or as soon as
  another folder was shared.
- Choice: removing a vault adds its identifier to the folders set aside (`ignored_folders`, D45), in
  the same write of the configuration. A node takes back none of these by itself, whoever offers it,
  a device known through a recovery sheet included. `hlekkrctl folder ignore` works the same way
  there.
- Going back on it: `hlekkrctl folder add ID`, without a path, "Dossiers retirés" in `hlekkrctl ui`,
  or the end of the list of folders on a phone. The vault finds its entries and its blocks again,
  and is shared with every connected trusted device that offers it. The answer to the removal says
  so (`"ignored": true` in the API).
- Rejected: having the trusted devices stop sharing the folder with the node (a node gives them no
  order); a configuration key of its own (version 0.14.4 refuses a file that has a key it does not
  know).
- Limits: a node put back to version 0.14.4 takes the vault again, as before.
- Verification: `core/node/vault_removed_test.go`, `TestNodeCommands` (`cmd/hlekkrctl`),
  `TestRemovedVaultIsTakenBack` (`internal/tui`).

## D110. An untrusted node records what it receives in batches (2026-12-29)

- Context: a vault waited for its disk four times for each small file: the content of the block, its
  directory, the record of the block, the record of the entry. D19 had put an end to that for
  ordinary folders only. At about ten milliseconds each on a hard disk, a first backup of hundreds
  of thousands of files takes hours.
- Choice: the content of each block is synced as it comes, under a temporary name. A batch (100
  entries or blocks, 32 MiB, or 2 seconds) then gives the blocks their names, syncs the directories,
  and records blocks and entries in one transaction. Beyond 15 directories the filesystem is synced
  as a whole, where this can be relied on, as for ordinary folders (`durable`).
- A block is never recorded, nor an entry announced, before what it needs is on the disk. A stop in
  the middle of a batch only leaves work to do again. The blocks are noted in `doomed` before they
  get their names: those that a stop leaves without a record are deleted by the next clean-up, while
  a file that nothing records used to stay for ever.
- A purge may come while blocks of the key it retires are being received or recorded: they are not
  kept. They used to stay for the retention of the trash, readable with that key.
- Rejected: keeping the contents in memory until the batch is recorded (32 MiB for each folder, on
  small machines); deleting at once the files of a transaction that failed (it may have reached the
  disk all the same).
- Measurements, 5,000 files of 4 kB on an encrypted btrfs disk, machine busy: 20,256 writes waited
  for (4.05 per file) and 128 to 153 s before; 5,153 (1.03 per file) and 44 to 50 s after. Where the
  filesystem cannot be synced as a whole (macOS, Android), about 1.9 per file.
- Limits: while a block is being waited for, what came before it is neither recorded nor announced
  until that request ends. A pull of a single small file waits for the disk five times instead of
  four.
- Verification: `core/vault/batch_test.go`: the node stopped before the operations of its disk, with
  a power cut that keeps nothing, half or all of what was not synced; a disk that is full or refuses
  the names in the middle of a batch; a purge and a collection during a reception.

## D111. The folders restored on a phone have the limit of a new one (2026-12-29, completes D32)

- Context: a restoration creates its folders by itself, without the limit on mobile data that the
  form of the application proposes for a new one: on mobile data, a phone downloaded everything.
- Choice: on a phone, these folders are created with the 25 MB of D32
  (`node.Options.MobileMaxFileSize`, set by `mobile/`). Nothing changes on a computer, which has no
  mobile data.
- Verification: `TestRestoreOnMobileData` (`core/node`), `TestRestoredFolderHoldsLargeFilesBack`
  (`mobile`), which compares the limit with that of the application.

## D112. The numbers of an index begin at the clock, and an index that went back in time is renewed (2026-12-29)

- Context: a device asks for what comes after the last number it received. A database that goes back
  in time (a backup put back, a VM snapshot, a power cut on macOS, where `fsync` alone leaves the
  writes in the cache of the disk) gave the same numbers again: what was written under them never
  reached the devices that already had them, without a word. The versions were given again too: two
  contents under the same version.
- Choice: the first number given after an index is opened is the clock in microseconds, or the one
  after the last when that is higher; the numbers left out are recorded in the index (`left_out`). A
  device that shows a number beyond the last one, or among those left out, proves that the index
  went back. It then gets a new `index_id`, and everybody receives all of it again, at most once per
  opening, whatever the devices say. The versions given since then move to the counter of the new
  index: they are concurrent with those that were forgotten, and both contents are kept. The same
  for the store of an untrusted node. `fullfsync` and `checkpoint_fullfsync` are on: they only do
  something on macOS.
- Consequence: entry numbers are now large (about 1.8e15). A device of version 0.14.4 takes them as
  they are, and the two versions open each other's databases.
- Limits: a change already relayed through a third device before the return is noticed replaces the
  older content there, which goes to the trash; two runs without any contact, with a clock that went
  back in between, can give the same number twice.
- Rejected: comparing the last number only (an index that caught up in the meantime passes for a
  sound one, which is the usual case: the device works before it connects); a counter kept outside
  the database (it is in the same backup); a new index at each opening (everything sent again each
  time).
- Verification: `TestNumbersAreNeverGivenTwice`, `TestNumbersOfAnEarlierVersion`, `TestRenew`,
  `TestStatePutBack`, `TestChangeMadeOnStatePutBack`, `TestIndexThatLostItsLastWrites`,
  `TestNodePutBack`, `TestNodePutBackThatCaughtUp`, `TestStoreThatWentBack`,
  `TestWritesReachTheDisk`, `TestStoreReachesTheDisk`.

## D113. The elements of a message are counted before it is decoded (2026-12-29)

- Context: an empty element of a list takes two bytes in a frame and up to 280 in memory. One frame
  of 16 MiB, which any known device can send, an untrusted node included, made the decoder allocate
  from 0.8 to 2.4 GB: enough to have a phone or a small server kill the daemon.
- Choice: before decoding, the frame is walked through and its nested messages and strings of a list
  are counted, at every depth, those of the messages carried as bytes included. More than any device
  sends is refused: 500,000, and 40,000 in the only message read from a device that is not known
  yet. The refusal allocates less than 4 MiB, and the most expensive message that passes about 140
  MB.
- The bound is above what a file or a group can take: the entry of one file may fill the frame, with
  a block of 40 bytes per MiB; a configuration carries up to 1,000 statements, each naming up to 64
  others twice over. Refusing what a device relays, because it accepted it, would let one member cut
  all the others off from each other. For the same reason a version has 10,000 counters at most. A
  device lists 10,000 folders at most: they are kept in memory as long as its session.
- Rejected: a smaller frame (the entry of a large file needs it, and 0.14.4 sends batches of 4 MiB);
  a bound per field (a table to keep in step with the schema, for the same result).
- Verification: `TestTooManyElementsAreRefusedBeforeDecoding`,
  `TestLargeLegitimateMessagesAreAccepted`, `TestReadPairRequest`,
  `TestMalformedEnvelopeIsLeftToTheVault`, `TestValidateVectorCanonicalForm`,
  `TestFoldersListedWithoutEnd`.

## D114. Waits follow what the link carries (2026-12-29)

- Context: two minutes to write a message, two to answer a block request, whatever the link. On a
  slow one (16 KiB/s), four blocks of 1 MiB asked at once take longer than that: the request was
  given up, the block that arrived afterwards thrown away, and the file asked again forever.
- Choice: a message has two minutes to write each piece of 64 KiB, and the idle time to read each. A
  block request is given up when the connection moved nothing but pings for two minutes, or once it
  brought 256 MiB without the answer. A silent device is noticed as before.
- Rejected: longer delays (a silent device would hold a file for as long); asking for fewer blocks
  at a time according to the measured rate (more to get wrong, and 0.14.4 devices keep asking for
  four).
- Verification: `TestLargeMessageOverASlowLink`, `TestBlocksOverASlowLink`,
  `TestSilentPeerIsGivenUp`, `TestRequestLeftUnansweredIsGivenUp`.

## D115. A file is as large as its entry in a frame allows (2026-12-29)

- Context: the entry of a file lists the hash of each MiB of it. Past 16 MiB of entry, the message
  could not be built, the session was closed for it, opened again, and closed again: one huge file,
  or one name that is not UTF-8, stopped the synchronization of every folder.
- Choice: a message that cannot be built is the business of who sends it, and the session goes on.
  The entry of a file that does not fit is left out and reported on the device that has the file
  (`file-error`); the others go through. The limit is documented: about 400 GiB between trusted
  devices, about 140 GiB for an untrusted node: a large entry travels alone in its message.
- Rejected: an entry cut over several messages (a change of protocol, for files that nobody was able
  to synchronize until now); a larger frame (0.14.4 refuses it).
- Verification: `TestMessageThatCannotBeSentKeepsTheSession`, `TestEntryOfALargeFile`,
  `TestBatchesAreBoundedInBytes`, `TestPagesAreBoundedInBytes`,
  `TestPagesOfEntriesAreBoundedInBytes`, `TestEntryThatCannotBeWritten`.

## D116. The configurations of a device go in order, and no entry goes before the one that announces its index (2026-12-29)

- Context: a cluster configuration was built and sent by whoever had a reason to. Two of them could
  cross, and the peer went by the older one: a folder added stayed unknown to it until the next
  connection, a folder key arrived with a revocation that had not. Pausing a folder waited for a
  device that no longer read. After a key change, entries could go under an index that the peer had
  not been told of.
- Choice: for each connected device, one goroutine builds and sends the configurations one after the
  other; whatever changes meanwhile goes in the next. The caller waits for nobody. The configuration
  is the first message of a session, whoever is ready before, and nothing of an index goes before
  the one that gives its ID: the two are sent under the same lock. The index of a folder starts once
  both sides have listed it, in whichever order, and a single goroutine sends it. On reception, the
  statements of a message are applied before its folder keys are taken.
- An entry sent again never replaces a later one of the same index. What a device announced of a
  folder is forgotten once that folder is no longer shared with it, at the opening of the folder
  too: it remained "needed" from a device that nobody would ask.
- Rejected: a lock around building and sending (a device that no longer reads would hold the
  configuration of the daemon, hence every action of the user); a number in the configuration, for
  the peer to discard the late ones (0.14.4 does not send it).
- Verification: `TestConfigurationsGoInOrder`, `TestConfigurationGoesFirst`,
  `TestDeviceThatDoesNotReadBlocksNobody`, `TestRevocationsComeBeforeKeys`,
  `TestUpdateReadyWhenTheKeyChanges`, `TestUpdatesWhileTheFolderIsAway`,
  `TestLateConfigurationOfAnEarlierVersion`, `TestUpdateOfAReplacedSession`,
  `TestOlderEntryDoesNotComeBack`, `TestDeviceNoLongerSharingAFolder`,
  `TestDeviceRemovedWhileItsIndexIsRecorded`, `TestFolderStoppedWhileAnUpdateIsRecorded`.

## D117. A folder shared on one side only is shown on both (2026-12-29)

- Context: a folder added on both devices, but shared on one only, exchanges nothing, and nothing
  said so: both showed it up to date.
- Choice: a configuration says, besides the folders it exchanges now, every folder that the device
  shares with the recipient (`shared`), those that the network policy holds or that do not open
  included. Without that, a phone on mobile data would pass for one that shares nothing back. Both
  sides show `share-one-sided`, by what the other one said last, for as long as it is away too: a
  phone that comes and goes would otherwise bring a new notification each time. The one that is
  offered a folder it already has also gets it as an event. It goes away once the folder is shared
  on both sides. A folder removed here, that a connected device still shares, is proposed again at
  once.
- A device of version 0.14.4 does not say `shared`: only the side that is offered the folder shows
  it.
- Rejected: sharing back by itself (each device decides who receives its files).
- Verification: `TestShareOnOneSide`, `TestShareOnOneSideIsShownOnBoth`,
  `TestRemovedFolderIsOfferedAgain`.

## D118. The end of an index is waited for ten minutes after the last sign of it (2026-12-29)

- Context: deletions wait until the index of every connected device is known to its end
  (`max_sequence`). A device that announces an end which never comes, by an error or on purpose,
  would hold them back for good.
- Choice: a device is waited for as long as something of that index comes, and ten minutes after
  that. On a slow link, an update brings news of the index at each batch of 1 MiB at most.
- Limit: a hostile device that sends one entry every ten minutes still holds the deletions back. It
  removes nothing, and the user can stop sharing with it.
- Rejected: a total time (a first index of 200,000 files on a slow link takes hours); no bound.
- Verification: `TestIndexIsNotWaitedForWithoutEnd`.

## D119. A need remembers which devices have it (2026-12-29)

- Context: reading the state of the daemon, which the panel and the phone do every few seconds,
  decoded the entry of every file still waited for. With 200,000 files due from an absent device: 5
  s and 318 MB at each reading.
- Choice: each need keeps the first 8 bytes of the ID of the devices that have a version this one
  lacks (column `sources`), written when the need is computed. Counting is then one query, without
  reading an entry: 90 ms and 1 KB for the same 200,000. An earlier version opens the database and
  leaves the column empty: its needs are computed again at the next scan or reception.
- Rejected: a table of needs by device (60 % more disk for a first synchronization); keeping the
  counts in memory (to be kept in step with every write of the index, for the same query at each
  opening).
- Verification: `TestNeedsFrom`, `TestCountOfWhatWaitsForAnotherDevice`.

## D120. The identity of a device is created once (2026-12-29)

- Context: two daemons started at the same time for the first time each created an identity, and the
  second replaced that of the first: the one still running went on under a `DeviceID` that nobody
  would see again after its restart.
- Choice: the key is written whole to a temporary file, then put in place without ever replacing one
  that is there; whoever comes second reads the one of the first.
- Rejected: a lock file (left behind by a power cut).
- Verification: `TestFirstStartTwiceAtOnce`, `TestCreateKeepsWhatIsThere`.

## D121. What a device shows to someone who already watches it (2026-12-29)

- Context: `CRYPTO.md` promised that a client which does not know the `DeviceID` gets nothing from a
  device, and that an impostor learns nothing about the caller. Both are inexact: a preamble seen on
  the network can be sent again, and an impostor that knows both `DeviceID`s can choose to be the
  TLS client.
- Choice: the text says so. In both cases what is read is the Ed25519 key in the certificate: it
  does not change, so it lets someone recognize the device; neither its name, its version nor any
  message is read, and nothing is accepted.
- Rejected: remembering the preambles already seen (one sent to another address of the same device
  would still pass, and the clocks of two devices are not to be trusted for a date); refusing the
  role of TLS server to a caller (it is what two devices that call each other at once rely on, to
  cross firewalls without a rule).
- Verification: `TestOnlyTheKeyIsShownToAnotherDevice` holds what is written.

## D122. A folder never holds the files that make a device what it is (2026-12-28)

- Context: nothing kept a synchronized folder from holding `~/.config` or the whole home directory.
  The configuration of one device then replaced that of the other and, with the state directory, so
  did its identity: two devices with the same private key, each having received the other's in the
  clear.
- Choice: `config.CheckFolder` refuses a folder that contains the state directory, `config.toml` or
  the socket, or that lies in the state directory. Symbolic links are followed on the part of the
  path that exists, and directories are compared by what they are (`os.SameFile`): a disk that
  ignores case or is mounted at two places gives them several names. Overlapping folders are found
  out the same way. The check runs when a folder is added, and when it is opened: a configuration
  that already has such a folder still starts, that folder shows an error and is not touched, the
  others run.
- Also refused that way: an exclusion that cannot be read. What it was meant to leave aside must not
  be sent in the meantime.
- Rejected: setting these files aside from the scan and from what is received, as `.hlekkr` is: the
  user would believe that `~/.config` is synchronized whole, and an older version on the other side
  would still send its own. Refusing a folder that merely lies in the directory of `config.toml` or
  of the socket: nothing there is at risk, and `-config ~/x.toml` would forbid every folder of the
  home.
- Verification: `TestFolderKeepsOffOwnFiles`, `TestFolderKeepsOffLinkedConfiguration`,
  `TestFoldersOverlapThroughLinks`, `TestDirectoryWithTwoNames`, `TestAddFolderKeepsOffOwnFiles`,
  `TestFolderAroundOwnFilesDoesNotStart`.

## D123. Declaring a known device again changes its name and its addresses, nothing else (2026-12-28)

- Context: `POST /devices` replaced the whole entry, and a trust level left out meant "trusted".
  Giving a rented server its new address, as the README said to, made a trusted device of an
  untrusted node: it received the folder keys and the names of the files.
- Choice: for a known device, `AddPeer` changes what is given (name, addresses) and keeps the rest.
  A trust level other than the present one is refused, in both directions, and so is a device
  revoked in the group registry: the message sends to the pairing, which signs the level for the
  whole group. A trust level that cannot be read never means "trusted".
- Rejected: allowing a level to be lowered here. The folder keys are out already, and the signed
  announcement held by the other devices would still say "trusted".
- Verification: `TestAddPeerKeepsWhatIsNotGiven`, `TestAddPeerRefusesOtherTrust`,
  `TestAddPeerRefusesRevokedDevice`, `TestUnreadableTrustIsNotTrusted`.

## D124. config.toml belongs to the user (2026-12-28)

- Context: the daemon rewrote the file from what it held in memory. An edit made while it was
  running was lost at the next write, which the hub flag of a peer was enough to cause; a file that
  was a symbolic link (dotfiles) became an ordinary one.
- Choice: the configuration keeps the digest of the file it was read from or last written to. When
  the file is another one, it is not written: the change that was asked for is refused, and the
  problem `config-changed` says to restart the daemon. The digest is compared last, just before the
  replacement. A link is followed, and the file it leads to replaced in its own directory.
- A number or a duration out of its limits is replaced and reported (`config-invalid`), it does not
  keep the daemon from starting: a daemon that does not start synchronizes nothing. The value used
  does the least harm: `trash_retention_days = -1` keeps the trash for a century instead of emptying
  it. The API refuses the same values. Device identifiers are read in any form and written in one;
  an address without its port gets the usual one, and one that cannot be used is reported.
- Rejected: merging the edit with the change being saved (two people's intents in one file, resolved
  in silence); reading the file again while running (a folder half edited would start).
- Verification: `TestManualEditIsKept`, `TestSaveKeepsManualEdit`,
  `TestSaveNeverReplacesAnUnreadFile`, `TestLinkedConfigurationStaysLinked`, `TestSaveThroughLink`,
  `TestSettingsOutOfRange`, `TestTrashSurvivesRetentionOutOfRange`, `TestNegativeRescanInterval`,
  `TestDeviceIDInAnyForm`, `TestAddressesWithoutPort`.

## D125. A folder is added whole or not at all, and starts with an index of its own (2026-12-28)

- Context: a refused folder left a key behind, which could later take the place of the group's and
  make the recovery sheets out of date. The index of a removed folder could stay (daemon stopped
  during the removal, power cut, folder taken out of `config.toml` by hand): opened again with the
  folder, it made deletions to announce of all that had been deleted in between, and the files went
  to the trash of the other devices.
- Choice: `AddFolder` checks everything before it creates anything, and undoes everything if the
  folder cannot be opened, whose reason goes back to the caller. It deletes the index left by a
  folder of the same ID; `Start` deletes those of the folders that are no longer in the
  configuration, unless `config.toml` is missing or empty. The folder then merges with those of the
  other devices, as after an ordinary removal.
- The entries of a removed vault are in a file of the same name and may describe the only copies
  left: they are never deleted. What the database holds tells the two apart (`index.IsIndex`), not
  the directory of the blocks, which may be on a disk that is not mounted; one that cannot be read
  is left alone. When this device then synchronizes the folder itself, the entries wait in
  `index/vault/<folder>.db` and come back with the vault.
- Rejected: another file name for every vault, which each node would have to move at its next start,
  and which version 0.14.4 would not find if it was put back; removing the index before the folder
  leaves the configuration (a stop in between would start the folder from nothing, as if it were
  new).
- Verification: `TestRefusedFolderLeavesNothing`, `TestAddFolderThatCannotBeSaved`,
  `TestFolderAddedAgainIsMerged`, `TestFolderPutBackByHandIsMerged`,
  `TestIndexesOutliveALostConfiguration`, `TestIndexThatCannotBeDeleted`,
  `TestVaultMakesRoomForFolder`, `TestRemovedVaultOutlivesItsDisk`, `TestIsIndex`.

## D126. A device that went silent holds nothing up (2026-12-28)

- Context: since D74, `Stop` waited for the configuration lock before it closed the connections. A
  change of the configuration holds that lock while it tells the peers, up to two minutes for one
  that no longer reads: systemd killed the daemon before its state was saved. A peer could also have
  `config.toml` and `state.json` rewritten hundreds of times a second by changing its hub flag or
  its addresses.
- Choice: `Stop` cancels and closes the listeners, the sessions and the pairing connections first,
  then waits for the change in progress. What a peer says of itself is kept in memory by its session
  and written by a goroutine: at once, then at most once a minute, and at the end.
- The rest of D74 is unchanged: registrations stay atomic with the cancellation (`connMu`), and
  changes are still rejected once the one in progress is done.
- Rejected: a timeout on the configuration lock, which would leave a change half done; keeping the
  hub flag in the state only (the user reads and sets it in `config.toml`).
- Verification: `TestStopDoesNotWaitForSilentDevice`, `TestStopDoesNotWaitForSilentStranger`,
  `TestAdvertisedIsNotWrittenAtWill`, and the tests of D74.

## D127. A lost or damaged state is never replaced in silence (2026-12-28)

- Context: a `state.json` cut short was ignored, then overwritten: the folder keys to renew, the
  devices known through a recovery sheet alone and the public keys of the sheets were gone. When the
  whole state directory was lost, the daemon took a new identity and said "ok", while every other
  device refused it.
- Choice: a state file that cannot be read is renamed `state.json.bad` (then `.bad.1`, never over an
  older one) and reported (`state-unreadable`, one notice for each file, named in `name` without a
  folder); if it cannot be renamed, the daemon does not start. An identity created while the
  configuration names devices is reported (`new-identity`), as an error, until it is dismissed. A
  state that cannot be encoded leaves the last one in place.
- The need to renew the key of a folder that was removed is no longer shown, but it is not
  forgotten: the folder added again has the same key.
- Rejected: refusing to start without an identity. A device whose state is lost for good has to be
  paired again, and that takes a running daemon.
- Verification: `TestUnreadableStateIsSetAside`, `TestLostIdentityIsReported`,
  `TestStateIsNotReplacedByNothing`, `TestRotationWarningFollowsFolder`.

## D128. A folder that does not synchronize says why, and tries again by itself (2026-12-28)

- Context: a folder that could not be opened (disk full, mounted read-only) stayed in error until
  the daemon was restarted, with the message of the first attempt and without its type nor its
  devices. A scan or a reception that failed only left a line in the log, and the folder read as up
  to date. An update of another device's index that could not be recorded ended the session, which
  was opened again at once, for the same failure, and carried the other folders down with it.
- Choice: every failure is a `folder-error` with its reason, for as long as it lasts, and never "up
  to date". What failed is tried again after 10 s, then less and less often, up to every 5 minutes,
  and at once on a rescan. A paused folder shows none of it: its disk may be away on purpose, and is
  looked at again once it is resumed. An index update that cannot be recorded is left aside, with
  those that follow it in that folder, since they would hide the gap. The session goes on, for the
  other folders and for what the other device asks here; the rest of the index is asked for again at
  the same intervals. A device of version 0.14.4 does not say what its updates follow: from it, the
  rest takes a new session, no sooner than these intervals.
- A folder being opened, or started again after a change, shows `scanning`: it is not in error.
- Rejected: ending the session (what was done); trying again every few seconds, on a disk that is
  full for hours.
- Verification: `TestFolderOpensOnceItsCauseIsGone`, `TestFolderThatCannotOpenIsDescribed`,
  `TestIndexThatCannotBeWrittenIsReported`, `TestReceptionThatCannotBeRecordedIsReported`,
  `TestUnreadableRootIsReported`, `TestPausedWithoutItsDisk`, `TestUpdatesAfterOneNotRecorded`,
  `TestUpdateOfAFolderStartedAgain`.

## D129. A change made here does not wait for the end of a reception (2026-12-28)

- Context: scans and receptions of a folder take turns. During a first synchronization, which lasts
  hours on an ordinary link, what the user wrote was neither recorded nor sent. A scan that failed,
  or that was due while the root was missing, was forgotten until the next periodic one; a file
  written without a pause was read again in a row.
- Choice: a change noticed during a reception, or a rescan asked for, interrupts it after the 10 s
  that the engine gives it at least; the scan runs, then the reception goes on. What a reception
  writes is noticed as well: these scans take a tenth of the time at most, by what the last one cost
  without the contents it read, which the next one does not read again. In a folder so large that a
  change would wait for more than five minutes, they take half of it at most. A scan that is owed
  stays owed until one succeeds, and goes before anything is received. A file that was being written
  is read again after the delay that the engine gives, two seconds at least.
- Rejected: scanning while receiving. Each decides from the index and the disk that the other
  changes.
- Verification: `TestChangeLeavesDuringAPull`, `TestScanOwedOnceTheRootIsBack`,
  `TestFileBeingWrittenIsNotReadInARow`.

## D130. What is not watched is said, and watched again (2026-12-28)

- Context: past `fs.inotify.max_user_watches`, the whole watch of a folder was dropped, in silence.
  A disk unmounted then mounted again, a root replaced by another directory, or more events than the
  system keeps, left the folder unwatched until the daemon was restarted. Changes were then seen by
  the hourly rescan alone.
- Choice: the watcher (`core/node/watch.go`) says when it is lost and when it is incomplete, on both
  systems. A lost one is made again as soon as the root is back, and followed by a scan. An
  incomplete one keeps what it watches: the problem `watch-unavailable` names the limit, and the
  rest is tried again every 5 minutes and at each rescan. The path of a folder may be a symbolic
  link: what it leads to is watched, and so is the new target when the link changes.
- Rejected: raising the limit (it belongs to the administrator); reading everything more often
  instead.
- Verification: `TestWatchedOnceTheRootIsBack`, `TestWatchedThroughALink`,
  `TestWatchedOnceTheDiskIsMountedAgain` (a real mount, in a namespace), `TestWatchLimitIsShown`,
  `TestWatcherAfterAnOverflow`, `TestWatcherOfADirectoryMadeReadable`. On macOS, `watch_darwin.go`
  was only type-checked.

## D131. A device that leaves a network closes its sessions first, then calls again at once (2026-12-28)

- Context: when a phone changed networks, the folders were told first, which wrote to connections
  that no longer led anywhere: 32 s measured before anything else happened. From one Wi-Fi to
  another, of the same kind, the dead sessions were not even closed. The wait before a device was
  called again went up after each short session, up to a minute, whatever the network.
- Choice: changes of network are taken one at a time, the last one wins. A network was left when its
  kind changes, or when an IPv4 address or an IPv6 /64 prefix that this device had is gone; an
  address more, or none for a moment, says nothing. The sessions are then forgotten by the model and
  closed, before the folders follow the new network. The wait starts again at a second on any
  change, and after each session that lasted two seconds.
- Rejected: closing the sessions on every change of address (IPv6 temporary addresses change every
  day); relying on the ping, which takes minutes.
- Verification: `TestNetworkChangeDoesNotWaitForTheOldNetwork`, `TestWiFiToAnotherWiFi`,
  `TestNetworkReportsAtOnce`, `TestNetworkFlap`, `TestRedialAfterAShortSession`,
  `TestRedialWhileTheOldSessionEnds`.

## D132. The hub: what proves that it is reachable, and a DNS command that ends (2026-12-28)

- Context: the proof from outside (D16) was the start of a session. A phone connected for two days
  proved nothing after an hour, and the hub was said to be unreachable. A device of the same home,
  which goes by a public IPv6 address, was taken for a proof although it came from inside. The
  dynamic DNS command was killed after a minute, its shell alone: the program that hung kept the
  daemon from stopping.
- Choice: a session opened from outside proves for as long as it lasts, then for an hour. An address
  in one of the /64 prefixes of this device is local. The command runs in a process group of its
  own, killed whole after a minute or when the daemon stops. A program that a successful command
  leaves running is left alone.
- Verification: `TestHubReachedFromOutside`, `TestHubReachedFromItsOwnNetwork`, `TestFromOutside`,
  `TestDDNSCommandThatHangs`, `TestDDNSCommandLeavesAProgram`.

## D133. Event numbers go on after a restart, and a reader is told what it missed (2026-12-28)

- Context: events were numbered from 1 at each start. A reader that asked for what followed the last
  one it had seen (`since`) got nothing for a long time after a restart. One that did not keep up
  lost events without a word.
- Choice: the first number is the clock, in microseconds: it is greater than any number given
  before, without anything to save, and exact in the floating point numbers of some JSON readers.
  `events-lost` is sent to the reader that misses events, where they are missing: too slow, too long
  away, or a clock that went back. The recorded events (the last 1,000) can then be asked for again
  by their number.
- Rejected: saving the last number (a write for each event, or a number that goes back after a
  crash); a larger buffer, which only moves the limit.
- Verification: `TestEventNumbersAfterARestart`, `TestSlowReaderIsTold`.

## D134. A folder synchronizes, or is stuck, only over what can come now (2026-12-28)

- Context: a folder was `syncing` for as long as it needed anything: a file that only an absent
  device has, a paused folder, one held by the network. With another device connected, it became
  `stalled` after ten minutes, to the whole group, for something that nobody could give.
- Choice: `syncing` and `stalled` look at what a connected device has and may give now, and at the
  deletions to apply, which need nobody. The rest leaves the folder `idle`; what it waits for stays
  counted (`needFiles`, `waiting`). The delay of `stalled` (D60) also starts when something can come
  again, not with the wait of days before it. The answer comes from the index and is kept while the
  index and the connected devices are the same; while the index goes on changing, it is worked out
  again for a tenth of the time at most.
- Rejected: hiding a file refused here (`file-error`): it does not come, and that has to be seen.
- Verification: `TestAtRestWithoutTheDeviceThatHasTheFile`, `TestAtRestWhilePaused`,
  `TestAtRestWhileTheNetworkHolds`, `TestVaultAtRestWithoutTheDeviceThatHasTheFile`,
  `TestStuckOnAConnectedDevice`, `TestNotStuckWhenWhatIsMissingBeginsToCome`, `TestObtainable`,
  `TestObtainableAmongMany`.

## D135. A copy counts for as long as its device has the folder (2026-12-28)

- Context: copies are counted from the received indexes (D26). A device that had stopped the folder
  went on counting for ever, although its files could be deleted there without a word. So did, after
  a key change, what an untrusted node had erased with the old key.
- Choice: each device says which folders it shares with the other, those that it does not exchange
  for now included (`ClusterConfig.shared`, `docs/PROTOCOL.md`). What a device last said of a folder
  is kept in the index of that folder: a device that is away, or a daemon that restarts, changes
  nothing. A device that does not have the folder no longer counts, and nothing waits for it. Its
  index is kept: it may take the folder again.
- A device of version 0.14.4 does not say why it leaves a folder out. It is taken for one that
  stopped it, until it lists it again: a phone on mobile data, with a folder kept for the Wi-Fi,
  counts for less than it has until it is up to date. Saying that a photo is saved when it is not
  would be worse.
- What this device last read of an untrusted node under a key that the node has retired is
  forgotten, including what version 0.14.4 left there. It counts again once read under the current
  key.
- Rejected: asking the devices one by one (D26); deleting the index of a device that stopped the
  folder.
- Verification: `TestFolderStoppedElsewhereIsNoBackup`, `TestFolderHeldByTheNetworkIsABackup`,
  `TestFolderThatDoesNotOpenIsABackup`, `TestShare`, `TestHeldFolderIsStillSaidToBeShared`,
  `TestPurgedFilesAreNoBackup`, `TestEntriesOfARetiredKeyAreForgotten`.

## D136. Work that no other device has is said (2026-12-28)

- Context: `waiting-peer` only looked at what was to be received. On a laptop whose hub was away for
  weeks, everything read "à jour", while the work of these weeks was nowhere else.
- Choice: the state of a folder tells how many of its files no other device has (`nowhere`), and how
  many each device that it is not exchanged with lacks (`undelivered`). `waiting-peer` also covers
  the files that nobody else has, once the device seen last of those that would take them has been
  away for `waiting_peer_hours`: one warning, which that device ends when it comes back. There is
  none while one of them is connected, nor in a folder paused or held by the network. A device never
  seen counts from the day it was added.
- Counting takes the whole index, versions and contents included, which are only in the encoded
  entries. It is done once for the same index, and apart from the reading of states unless it takes
  less than 20 ms, for a fiftieth of the time at most. Measured on a busy laptop, 100,000 files of
  four blocks: 1.5 to 2 s for a reading, so one every minute and a half at most while the index goes
  on changing.
- Rejected: one warning for each absent device. It would last for ever for a phone used twice a
  year, and be false between two devices that only meet through a third one (D64). Columns in the
  index to count in SQL: a change of format of every index for a number that may be late.
- Verification: `TestFilesNobodyReceived`, `TestFilesOneDeviceReceived`,
  `TestFilesForADeviceNeverSeen`, `TestFilesNobodyTakes`, `TestChangesWaitingBothWays`,
  `TestSpread`, `TestSmallFolderIsCountedWhenRead`, `TestExchangedOnceForTheSameIndex`,
  `TestLackedBy`.

## D137. The list of problems is short, and does not move (2026-12-28)

- Context: a folder with thousands of unreadable files made as many problems, sent whole at each
  reading of the state, drawn by every interface, and notified one by one. Problems that came from
  maps changed places at each reading, under the pointer of who was about to click.
- Choice: the first fifty files in error, and the first fifty conflicts, of each folder, by name;
  then one entry that stands for the others (`more`). The folder has them all (`errors`,
  `conflicts`). The list sent to the other devices (200 problems, D38) counts them in what it leaves
  out. The same problems always come in the same order.
- Rejected: 200 for each: the list for the other devices would hold one kind of one folder. Bounding
  the lists of the folder too: the interfaces count from them.
- Verification: `TestThousandsOfFilesInError`, `TestLeftOutProblemsAreCounted`,
  `TestProblemsKeepTheirOrder`.

## D138. A folder whose disk does not answer holds up nothing else (2026-12-29)

- Context: a network share whose server is off, or a disk that fails, answers nothing, not even an
  error: whoever asks it something waits, for hours if need be. Folders were opened one after the
  other before the network was, and a change of settings waited for the engine at work with the lock
  of the configuration held. One dead share thus kept the daemon from starting, then from stopping,
  the settings of every folder from changing, and the messages of a session from being read.
  Meanwhile a folder being started again did not exist: "not found" for the commands, an empty state
  for the others.
- Choice: each folder has a keeper (`core/node/keeper.go`), the only one that opens it, and never
  before the engine it had has ended: two engines at work on the same files can lose some. What is
  asked of it meanwhile is saved, and done afterwards, the last settings first; nobody waits for it
  with a lock held, nor longer than 10 s. The start waits for the folders for 5 s, the stop for a
  minute at most, and not at all for a disk that is known not to answer; the state directory then
  stays locked until the last engine has ended.
- A disk is not judged by the time it takes, since a slow one may have a lot to do: after 30 s of
  use it is asked how much room it has, which no cache answers, and it "does not answer" after 10 s
  without a word. That is a `folder-error` for as long as it lasts, without a kind of its own: what
  the user can do about it, and what the interfaces show, are the same.
- Between two engines a folder is `scanning`, with what was last known of it, and what needs it is
  answered 503. That is neither a problem, nor announced to the group, nor notified.
- Blocks asked of a silent disk are refused, not kept waiting: 64 of them would take all the places
  of a session, and with them those of the other folders.
- Two folders that overlap are told apart by what the disk says of both, once: of the two, the first
  of the configuration still runs, and a removed folder keeps its place until its engine has ended.
- Rejected: giving up on a scan that lasts (a large folder on a slow disk takes hours); opening the
  folder again beside the engine that waits; a question every few seconds to every disk, which would
  keep those that sleep awake.
- Verification: `core/node/storage_test.go` (each test but `TestOfTwoFoldersTheFirstRuns` fails
  before this), `TestFolderBeingOpened`. By hand, with a FUSE mount that never answers: start in 5
  s, stop in 7 ms, the other folder exchanged in under a second.

## D139. A computer finds out by itself that it changed networks, or slept (2026-12-29)

- Context: only the phone's application reports the network (D25). A laptop that woke up elsewhere,
  or went from Wi-Fi to a cable, kept its dead sessions until the idle timeout, 6 min 30: both sides
  read "connected", nothing was exchanged, and the hub's other address was not tried.
- Choice: every 10 s, a node whose host reports no network compares its own addresses with those of
  before. The sessions that went through one that is gone are ended, then every device is called
  again and looked for on the local network, whose interfaces are listed anew. The clock tells of a
  sleep: it goes on meanwhile, and the timers do not. Past 30 s, each connected device is asked for
  a sign of life, as a phone does when it wakes up.
- The other sessions are left alone: the address says that they may go on, and a phone that is
  asleep would not answer. So the network of a container, or a VPN, that comes and goes ends none. A
  link-local address is the same on every network: there the other side is asked.
- Cost, measured on an idle daemon: 6 wake-ups a minute more (33 instead of 27), and less than 1 ms
  of processor a minute. One listing of the addresses takes 40 µs.
- Rejected: `TCP_USER_TIMEOUT` or a shorter idle timeout, which would end the session of a phone
  that is asleep; listening to the system's notifications (netlink, routing socket), code of its own
  on each system for a few seconds gained.
- Not seen: a cable pulled out where nothing removes the address (fixed address, no network
  manager), and another network that gives the very same address while the device is awake. The idle
  timeout remains.
- Verification: `TestComputerOnAnotherNetwork`, `TestComputerWakesUp`,
  `TestVirtualInterfaceCutsNothing`, `TestFateOfASession`, `TestNetworkReportedByTheHost`,
  `TestQueryOnAnotherNetwork`. By hand, two network namespaces: a file written after the change
  arrives in 9 s, instead of 390 s.

## D140. What is excluded is not watched, and scans that find nothing are spaced (2026-12-29)

- Context: any event in a folder has it scanned, and a scan walks it whole (D65). What the user had
  left out was watched like the rest: a log written all day, a build in progress. A device that only
  receives also paid a scan for each file it had just written itself, which found nothing.
- Choice: the watcher asks the engine what is excluded (`engine.Folder.Excluded`), on Linux and on
  macOS, and says nothing of these names. On Linux, where directories are watched one by one, the
  excluded ones no longer are, which leaves their places in `fs.inotify.max_user_watches` to the
  others. A directory goes by its new name as soon as it is renamed: watched and scanned if that one
  is synchronized, left alone if it is excluded, or if the directory is out of the folder.
- The patterns are read when the folder opens (nothing changes them while it runs), and its watcher
  is made after that: both always go by the same ones.
- The scans that events cause and that find nothing are spaced: 1 s, then twice as long each time,
  up to a minute, or a hundred times what a scan costs if that is less. A small folder thus stays as
  prompt as before, and a single file received delays nothing that shows. A scan that finds a change
  puts an end to it, and so do two calm minutes; one that only finds a file still being written does
  not, since the engine says when to look at that one again. What is asked for (`rescan`, a conflict
  settled) does not wait, and neither that nor the periodic scan counts as one of them. During a
  reception, the changes made here interrupt it no more often than that either.
- Rejected: recognizing the names that a reception has just written, since an event does not tell
  who wrote, and a change of the user at that very moment would be missed; pauses in proportion of
  the cost from the first scan on: on a folder that takes 6 s to scan, a change made on a laptop
  right after a file came from the other one would wait for a minute. Scanning only the directories
  that changed remains to be done (D65).
- Limit: in a large folder where files keep coming, a change made here may wait for a minute before
  it leaves.
- Measured on 50,000 files, the machine being busy with something else. A line a second in an
  excluded log: 29 scans and 27 s of processor a minute before, none after. A file touched every
  second without being changed: about 50 scans a minute before, 6 in the first minute then 1 or 2
  after. A small file received every 3 s: 20 scans a minute before, 7 in the first minute then 1
  after. The change made here right after that is seen in 12 s instead of 2, the next one in 1 s.
- Verification: `TestWatcherPassesOverWhatIsExcluded`, `TestExcludedDirectoriesAreNotWatched`,
  `TestExcludedNamesCauseNoScan`, `TestScansThatFindNothingAreSpaced` (these four fail before this),
  `TestPassedOver`, `TestSpacingOfScans`, `TestOnlyNoticesAreSpaced`. The macOS watcher was only
  type-checked here: its CI job runs the first one.

## D141. Who is in the group does not depend on the order in which the revocations arrive (2026-12-28)

- Context: a device is stolen. The user removes it on another device, and the thief removes that one
  from the stolen device. The first revocation to arrive decided alone: the group split, and the
  stolen device stayed a member, with new folder keys, wherever its revocation of the honest device
  was heard first. The result also depended on how the statements were split into messages.
- Choice (`docs/CRYPTO.md` §4): what a revoked device signed does not count, except its revocation
  of the device that revoked it. Both are then out, everywhere, until one of them is paired again
  with a member; the members show `revocation-conflict`. The exception holds only against a device
  that decided the revocation itself (one that takes over the revocations of another gives no such
  right), and only for a device that was announced as trusted. In a longer ring (A revokes B, B
  revokes C, C revokes A) nothing answers anything: a member that is shown revocations by a device
  that counts for others and not here signs its own, so that both sides end with the same devices
  out.
- A device that knows it is out signs nothing, except against those that revoked it.
- An untrusted node signs nothing that could settle a disagreement. It follows what a trusted device
  says of the group: it gives up a revocation, or an announcement, that the members do not count,
  three times at most for the same one.
- A batch of statements is judged as a whole (`pairing.Group.Receive`) and the effects are taken
  from what the registry holds in the end: a device revoked and announced again in one message loses
  nothing.
- Rejected: the date, or the smallest identifier, to choose between two devices that revoke each
  other: a thief sets the clock of the stolen device, and may have the smallest identifier. Keeping
  both in: a stolen device could never be removed.
- Limit: a thief that reaches a member before the revocation of the stolen device does can have the
  honest device put out with it. Pairing the honest device again on any member brings it back.
- Verification: `TestEveryOrderOfRevocations` (every order of delivery of up to four statements
  among two, three and four devices, with a member that was away and an untrusted node),
  `TestRandomHistoriesAgree` (random histories of six devices),
  `TestNodeBetweenMembersThatDisagree`, `TestMutualRevocationsAgree`,
  `TestRemovingAStolenDeviceKeepsTheOthers`, `TestGroupConverges` (real nodes, with restarts).

## D142. A statement is never deleted because of who signed it (2026-12-28)

- Context: at startup the registry dropped the statements whose issuer no longer counted (D71). An
  older `config.toml`, a device taken out of the file by hand or a device paired again as untrusted
  was enough to bring back every device it had removed; and an announcement dropped the same way
  took a member out, with its shares.
- Choice (replaces that part of D71): signatures are verified again at startup, and only what fails
  is deleted. The revocations of an issuer that is revoked, untrusted or missing stay in effect
  until a trusted device takes them over under its own signature, or until an announcement names
  them. Its announcements stay until a better one comes.
- The device that takes over the revocations of a device it removes shows `revocation-kept` for each
  target that nobody else had revoked: they may be the doing of a thief, and staying out is the safe
  choice.
- A registry that cannot be read is set aside (`group.json.bad`) and reported (`state-unreadable`).
  The other members tell again who is in the group; until then nobody is added from what could still
  be read, as a revocation may be what is missing. In the same way, without `state.json` (lost or
  unreadable), a member of the registry that is missing from the configuration stays out: nothing
  tells any more whether the user took it out by hand.
- Rejected: leaving an unreadable file in place, as before: the first statement received wrote over
  it.
- Verification: `TestGroupRevalidateKeepsSignedStatements`,
  `TestGroupRevalidateRejectsBadSignature`, `TestRevocationsOutliveTheirIssuer`,
  `TestStartupAppliesPersistedRevocations`, `TestUnreadableRegistry`,
  `TestUnreadableGroupRegistryIsPreserved`, `TestLostStateBringsNobodyBack`.

## D143. Statements say which revocations they carry on from earlier ones (2026-12-28)

- Context: a member that was away while a revocation was lifted, and its issuer removed, came back
  with that revocation, took it over under its own signature, and put the device out again. An
  untrusted node with an old revocation refused every later announcement of the device, for good.
- Choice: `StatementBody.restates` (field 13, 64 hashes at most). An announcement goes on naming the
  revocations that were lifted before, even when nobody holds them any more. A revocation that takes
  others over names the decisions it only repeats, and an announcement that names all of those lifts
  it: a new signature adds nothing to a decision that was lifted. Between two announcements of a
  member, the one that names more is kept, then the later one.
- A version up to 0.14.4 ignores the field and does not fill it. Its takeovers are read as repeating
  the revocations of their `supersedes`.
- Rejected: naming them in `supersedes`: a device waits for a revocation named there that it never
  saw, and a newcomer would wait for ever.
- Limit: a member left at 0.14.4 that comes back in the same situation still takes the old
  revocation over, and the device has to be paired again.
- Verification: `TestReturningMemberKeepsAPairing`, `TestLiftedRevocationStaysNamed`,
  `TestReturnThatTheDeviceCannotVerify`, `TestNodeHearsAgainOfARevocation`.

## D144. A member vouches for the others when a device that was away cannot verify them (2026-12-29)

- Context: a pairing announces the known devices again, and one announcement is kept for each
  device. The ones a member holds may in the end all be the work of others. An untrusted node that
  was off while the group grew then found nothing that led back to the only device it knows: it
  accepted none of the new members, for good. So did a member that was away while the issuer of some
  announcements was removed. Version 0.14.4 does the same.
- Choice (`docs/CRYPTO.md` §4): each device describes the group to the other when a session opens.
  The one that sees in that description that the other cannot verify a member announces that member
  itself. The length of the list does not matter: a node that was away may hold a single statement,
  or none. This is done once for a session.
- It signs nothing that the other would refuse because it holds a revocation which the new
  announcement would not name: two members would sign in turn, without end.
- An untrusted node gives up the answer to a revocation (crossed revocations) when the members do
  not announce its issuer as trusted, or hold the revocation that it answers as lifted: they cannot
  count that answer, and the node alone would keep a member out for good.
- Rejected: keeping every announcement, so that one always leads back to a known device: a statement
  weighs several kilobytes, and their number would grow with the square of the number of devices. A
  new message to ask who is a member: a device left at 0.14.4 would not know it, while it accepts
  these announcements.
- Verification: `TestNodeAwayWhileTheGroupGrew` (the registry, and real nodes),
  `TestReturnThatTheDeviceCannotVerify`, `TestAnnouncementTheNodeWouldRefuse`,
  `TestNodeFollowsAMemberThatNeverKnewTheOther`, `TestRandomHistoriesAgree`; by hand with real
  daemons, a node left at 0.14.4 included.

## D145. A removal takes effect at once, and is written as soon as it can be (2026-12-28)

- Context: with a full disk, a configuration edited by hand or a folder that named the device in
  lowercase, "device removed" was the answer although the device stayed connected and went on
  receiving files. A revocation received during a transfer was applied by the reader of the session:
  it waited for the folder to stop, which waited for blocks from that very session, and froze the
  configuration and the stop of the daemon for two minutes.
- Choice: the reader of a session only has the registry decide. A revoked device is cut off there
  and then: it is sent the revocations that name it, for 5 s at most, and nothing it sends is
  processed any more. The rest (configuration, folders, notices, relays, new signatures) is done by
  one task, one change at a time, from what the registry holds. Nothing is queued: a stop in between
  loses nothing, because the configuration follows the registry again at the next start.
- What comes with the statements is thus read before their effects, a renewed folder key first: they
  travel in the same message. The keys that a device knew are noted when the registry decides, or
  the key renewed because of its removal would be asked for again. A device taken back with another
  trust level is treated as gone until it is added again, or it would be given that key as a trusted
  device. The problem list of a device that was just announced is kept.
- What cannot be written holds in memory all the same. The caller gets an internal error, the
  problem `save-failed` names the file, and it is written again every five minutes, when the removal
  is asked again, and when the daemon stops.
- A device whose announcement was accepted but could not be written is added later. A device that
  was in the configuration once and that the user took out of the file by hand stays out: the mark
  kept in `state.json` for the presence warnings tells the two apart. It is also what keeps a
  removed device out when `group.json` alone could not be written.
- Rejected: a queue of effects, or of the messages that follow them: a member could fill it while a
  folder stops. Refusing the removal when nothing can be written: the device would go on receiving
  files. A reason given with the refused connection: version 0.14.4 would not read it, while it
  takes a `DeviceRevoke` at any time.
- A device that was off when it was removed, as a phone often is, is told by the first device that
  it reaches, an untrusted node included. That one lets it in for the time of the message, once a
  day at most, and takes nothing from it. The removed device learns the name and the public key of
  who answers, as during a pairing; it knows most of them since it was a member.
- Verification: `TestRevokeWithUnwritableFiles`, `TestRevokeAgainWritesTheRemoval`,
  `TestReceivedRevocationWithUnwritableFiles`, `TestRevokeDeviceTypedInLowercase`,
  `TestRevokedDeviceIsTold`, `TestRevokedDeviceIsNotServed`, `TestRevokedDeviceIsNotDialed`,
  `TestSessionGoesOnWhileARevocationIsApplied`, `TestInterruptedRemoval`,
  `TestRemovalWithoutTheRegistry`, `TestAnnouncementAppliedLater`,
  `TestKeyRenewedAlongWithARemoval`, `TestDemotedDeviceIsNotServed`,
  `TestListOfADeviceJustAnnounced`, `TestRemovedDeviceLearnsItWhenItCalls`,
  `TestRemovedDeviceIsLetInOnce`.

## D146. A removed device that joins another group leaves the former one (2026-12-29)

- Context: a removed device is now told that it is out. Paired into another group, it then stayed
  out for ever in its own eyes: nobody there could name a revocation that they had never heard of.
  It signed nothing, so its removals had no effect on the others, and did not take what the new
  group said of it: adopted as an untrusted node, it held no vault. It also brought the devices of
  its former group into the new one, where their revocation of it counted.
- Choice (`docs/CRYPTO.md` §5): a device that holds itself revoked judges first the group that the
  member describes, apart from what it knows. When the member names the revocation, or counts its
  issuer, it is the same group and nothing changes. Otherwise the device leaves its former group
  before anything else: the devices that the new group does not have go off its list and out of its
  folders, its registry is emptied, and only then is the description read. No file is touched. The
  vaults of a node stay, and serve again when the former group takes it back. `self-revoked` stays
  until the user dismisses it, and names the devices that nothing is shared with any more.
- A removed device brings nobody in. It refuses to adopt a device that its group never had, and
  refuses the one that uses its code, with the description of the group for that one to tell its
  user why. Neither keeps anything of the attempt.
- A device that holds itself revoked follows what a trusted device says of the group, as an
  untrusted node does: it may have been told by one that the members removed since.
- Rejected: forgetting the revocation of the device alone: it would go on vouching for its former
  devices, and their revocation would count in the new group. Signing a revocation of the former
  devices: it could put them out of their own group. Leaving the group when a newcomer uses the code
  of the removed device: that one believes that it joins the former group, and the removed device,
  which may still be taken back, would lose its list and its shares by it.
- Limits: a removed device left at 0.14.4 still brings its former group with it: it is updated
  first. Two devices that were both removed, and that each took the others off its own list, need
  two pairings; the first one is refused, and tells how to go on. A removed device does not hear
  that its remover is out too, when it took the device that removed that one off its own list: it
  comes back with the code of a member, or adopted by one, and not with a code of its own.
- Verification: `TestRemovedDeviceJoinsAnotherGroup` (the registry, and real nodes, both ways),
  `TestRemovedDeviceVouchesForNobody`, `TestRemovedDeviceBecomesTheNodeOfAnotherGroup`,
  `TestNodeThatChangesGroupKeepsItsVaults`, `TestFormerMemberFoundInAnotherGroup`,
  `TestCodeOfARemovedDevice`, `TestRemovedDeviceFollowsTheMembers`, `TestRemoverRemovedUnheard`,
  `TestNodeAndTheAnswerToALiftedRevocation`, `TestRandomHistoriesAgree`; by hand with real daemons,
  members left at 0.14.4 included.

## D147. A pairing names the removals that either of the two devices knows (2026-12-29)

- Context: the announcement that a pairing signs lifts the revocations that it names, hence those
  that the signing device had heard of. A computer that was off when a device was removed had heard
  of none: the pairing said "paired", and was undone as soon as the two devices described the group
  to each other. It had to be made twice.
- Choice (`docs/CRYPTO.md` §5): a device that was removed once tells what was signed about it, its
  revocations and its announcement: in its `PairRequest` for a `pair` code, in its `PairResponse`
  for a `join` code, or in the description of the group, which it sends anyway. When there is a
  revocation in it that the other one never heard of, that one processes these statements first, as
  if it had heard of them before, and signs then. It reads there only what is about that very
  device: a pairing changes nothing about a third one.
- The announcement goes with the revocations: the folders shared with a device that was removed,
  then taken back, stay shared.
- Rejected: naming the revocations without recording them. Version 0.14.4 refuses an announcement
  that names a revocation it was never shown, and nobody could show it.
- Limit: version 0.14.4 neither sends these statements nor reads them. With it, the pairing may have
  to be made twice, as before.
- Verification: `TestPairedAgainByAMemberThatWasOff`, `TestTwoRemovedDevicesPairAgain`,
  `TestPairingKeepsTheFoldersOfADeviceThatIsBack`, `TestRemovedDeviceComesBackAsANewOne` (real
  nodes, every way to pair); `TestRandomHistoriesAgree`; by hand with real daemons, one of the two
  left at 0.14.4 included.

## D148. An untrusted node refuses to remove a device (2026-12-28)

- Context: `device remove` on an untrusted node answered that the revocation was sent to the group,
  which ignored it and reported the node as suspicious.
- Choice: it is refused with the reason. A device that was itself removed from the group removes
  another one from its own list alone, and its `self-revoked` problem says that the group keeps it.
- Rejected: removing the device from the node alone: the user who removes a stolen device there
  would believe it done.
- Limit: a node whose trusted devices are all gone cannot drop them from its list by itself. A
  device restored from a recovery sheet removes them, by their full identifiers (D235). Without a
  sheet, they come out of `config.toml`, daemon stopped: out of `[[peers]]` and out of the `devices`
  of each folder.
- Verification: `TestNodeRevokesNobody`, `TestDeviceOutOfTheGroupRemovesForItselfAlone`,
  `TestPairingBetweenDaemons`.

## D149. A member cannot fill the registry of the others, nor hide the group from a newcomer (2026-12-28)

- Context: 1,001 revocations of devices that never existed pushed every announcement out of the
  description of the group: a new device learned nobody.
- Choice: 256 revocations of strangers and the announcements of 500 devices are kept for each
  issuer. A stranger is a device that is not known here, never connected and that nobody announced;
  the revocation of any other device is always taken. In the description (1,000 statements) the
  revoked devices have half of the room, the members the other half, each leaving to the other what
  it does not use, and the revocations of strangers come last.
- The date of a revocation is no reason to refuse it: it decides nothing, and a device whose clock
  is late would go on serving a removed one. An announcement dated more than 24 hours ahead waits. A
  device whose clock was wrong signs its own statements again once it is right.
- Verification: `TestFloodOfRevocations`, `TestStatementBounds`, `TestStatementsFromAFastClock`,
  `TestStatementsDatedAheadSignedAgain`, `TestRevokedDevicesLeaveRoomForTheMembers`.

## D150. A revocation that was lifted is never passed on alone (2026-12-29, completes D71)

- Context: a device that had been away learned together a revocation and the announcement that lifts
  it, and passed them on in two messages. The others followed the first one at once: they took the
  device out of their folders, asked for a new folder key, and cut the session that was to bring the
  second one. When the subject of the revocation was the one that passed it on, nobody was left to
  say that it was back: it stayed out for good. Messages sent to all devices could also overtake
  each other: each one had a goroutine of its own.
- Choice: when what was just accepted holds a revocation that no longer counts, the device sends its
  whole list again (`ClusterConfig`), which is judged as a whole, instead of the statements one by
  one. What is broadcast reaches each device in the order in which it was made.
- A device taken back while it is still being removed here is added again: the registry, not the
  removal under way, says who is a member.
- Rejected: sending the announcement first: it names a revocation that the other one never heard of,
  and is refused for that reason. A new message that holds both: 0.14.4 would not read it.
- Limit: a device left at 0.14.4 still passes them on one by one.
- Verification: `TestLiftedRevocationIsNotRelayedAlone`, `TestBroadcastsGoInOrder`,
  `TestBackWhileBeingRemoved`; `TestThirdMemberAfterMutualRemoval` failed 4 times out of 40 on a
  busy machine before, never in 200 now.

## D151. A trusted device tells the untrusted node which files it no longer offers (2026-12-29)

- Context: a trusted device sends the node nothing of an entry that is not for the others: a file
  that an exclusion covers now, or a local change in a folder that only receives. The node had often
  heard of the version before that one. A directory excluded while it was being sent (a cache, build
  products) left it waiting for blocks that nobody would give it any more: it was never up to date
  again, for ever.
- Choice: `SealedIndexUpdate` also carries the opaque identifier and the sequence number of each
  entry that became invalid (`withdrawn`, `docs/CRYPTO.md` §6.4). The node forgets what that device
  announced under this identifier, and nothing else: the entry and the blocks it keeps stay, and
  another device that still offers the file is still asked for it. A file that was never offered to
  anyone is not mentioned.
- The withdrawals count among the numbers that an update covers: one that is lost is asked for
  again.
- Rejected: having the node drop an entry whose block is refused to it. A file may be unreadable for
  an hour, and nothing would announce it again: the node would lack it without a word.
- Cost: the node learns which device stops sharing which of the files it knows by an opaque
  identifier.
- Limit: a node or a device left at 0.14.4 still waits.
- Verification: `core/model/withdrawn_test.go`; the simulator with exclusions next to an untrusted
  node, where 53 scenarios out of 399 never became quiet, and 22 more with a node that relays, now
  none.

## D152. The window asks before a recovery sheet that was not printed goes away (2026-12-29, completes D61)

- Context: the daemon keeps nothing of a sheet, and stops warning that there is none as soon as one
  is made. In the application, a click elsewhere, Escape, "Masquer" or closing the window lost it
  for good, with nothing left to say so.
- Choice: until it was printed, each of them asks first. The terminal does not change: there, the
  text of the sheet is in front of its reader, who has nothing else to do with it than to copy it
  (D61).
- Verification: `unprintedSheetGoesAwayOnlyOnceGivenUp` (`desktop/tests/window_tests.cpp`).

## D153. On a full disk, only what was moved waits to be deleted (2026-12-29)

- Context: a file that was moved arrives as one to create and one to delete. Version 0.14.4 applies
  the deletion although the disk has refused the new name: this device is left with neither, the
  content in its trash only. Holding every deletion back as soon as one file did not fit kept for
  ever all that had been deleted elsewhere since.
- Choice: only the deletion of a file whose whole content the disk has just refused under another
  name waits, with the directories above it. The others are applied: they have nothing to do with
  it. They make no room: what is deleted stays in the trash of the same disk until the end of its
  retention.
- The room is looked at before anything is written, also when the present network brings nothing: a
  file that was only moved is copied from its old name.
- A directory is not a content: it always goes once it is empty. One that cannot be made for want of
  room counts for all that was to go in it.
- Rejected: comparing the first or the last block only, to follow a file changed on its way: two
  backups of the same directory start alike, and the one that was deleted would wait for the other.
  What was changed on its way is in the trash meanwhile.
- The room left to the system (1% of the disk) is refused to large files only: a note still comes on
  a phone full of photos, as long as it takes less than 1% of what is free and 16 MiB remain.
- Limit: a file moved while another one took its name (`app.log` renamed to `app.log.1`, then
  written again) is replaced all the same when its old content does not fit under the new name. That
  content is then in the trash here, and on the other devices; the error says which file did not
  fit.
- Verification: `TestNoRoomKeepsDeletions`, `TestNoRoomForAFile`, `TestRoomLeftOnTheDisk`.

## D154. A protected directory is opened for the time of one change (2026-12-29)

- Context: a directory that its own permissions protect from writing (0555, as Go keeps its modules)
  received nothing in version 0.14.4 (`permission denied`, without end). Opened until the end of the
  pull, which may last hours, it stayed writable when the computer stopped meanwhile, and the first
  scan sent that to every device. Each attempt at a file that nobody had opened and closed it again,
  which the watcher took for a change: the folder was scanned in a loop.
- Choice: it is opened right before a name is changed in it, and closed as soon as that name is
  dealt with. Nothing is opened for what is only looked at. One that even its owner may not look
  into stays open to the end of the pull: what it holds is still to be synced.
- Limit: a stop between the two calls leaves it open: a few microseconds for each file, instead of
  the whole reception.
- When pulls keep meeting something that scans do not record, such as a file that cannot be read,
  the scans they ask for come later and later (10 s, then up to 5 min), and at once for a change
  that is notified.
- Verification: `TestReadOnlyDirectoryIsOpenedToWriteOnly`, `TestUnreadableFileIsNotLookedForInARow`
  (12 scans in 6 s before, one at most now).

## D155. What the user writes between two swaps stays in the folder (2026-12-29)

- Context: a file is replaced by swapping it with the new one. When it turns out that the user had
  just saved it, the two are swapped again. What came back from that second swap was taken for the
  file received, without a look: a second save, made in between, went to the trash, or was lost with
  the temporary file.
- Choice: what comes back is compared with what was made. If it differs it is the user's, and stays
  beside the file as a conflict copy.
- Choosing a conflict copy swaps it with the file, where the filesystem can: neither name is ever
  missing. In turn, a stop between the two left the content that the user had chosen in the trash
  only, and the deletion of its name went to the other devices.
- Such a choice takes away one of two versions. It is refused, and the folder scanned, when that one
  is no longer what the index holds, thus what the user was shown: they have just saved something
  there.
- A directory left under a temporary name by a stop (it had just been replaced by a file) is removed
  at the next start, or goes to the trash if it holds anything: it kept the next versions of that
  file from coming.
- The setgid and sticky bits of a directory are the disk's own and stay as they are: in a folder
  that a group shares, what was received in a new directory belonged to the user's own group, whom
  the others are not in.
- Verification: `TestUserWritesTwiceAtTheLastMoment`, `TestCrashWhileChoosing`,
  `TestChoiceBetweenWhatWasShown`, `TestDirectoryLeftByACrash`, `TestChmodOfASharedDirectory`.

## D156. What the group says of a device is followed in the end, whatever interrupts it (2026-12-29, completes D71)

- Context: a device that is removed, then adopted again as an untrusted node, has to leave the
  configuration of the others and come back there with its new level. When the daemon stopped in
  between, or could not write the file, the registry knew the new level and the file kept the former
  one, which stands for a known device: the device stayed trusted there, and got the folder keys. A
  small server that starts without a battery-backed clock refused every announcement as dated too
  far ahead. They came again only with the next session: until then it took itself for a trusted
  device.
- Choice: a return is noted in the state of the node (`returning`) until the configuration has the
  level that was announced. The next start, or the next write that succeeds, finishes it. An
  announcement dated too far ahead is kept in memory, 200 at most, and judged again as soon as the
  clock is seen to have moved by itself (looked at every ten seconds; every five minutes on a
  phone).
- What the user decides here still stands: declaring or adopting the device forgets the return that
  was noted. A configuration that gives a device more than the registry does, such as an old file
  put back by hand, is applied as it is, with the warning `trust-mismatch` at each start.
- A device that its group removed cannot bring its former untrusted node back by itself: the message
  says to be adopted by a trusted device first. The other way round, the node would come back as a
  trusted device.
- Rejected: following the registry over the configuration at each start: the file belongs to the
  user, and an announcement never changes the trust of a known device (D10).
- Verification: `core/node/returned_test.go`.

## D157. A conflict copy is not made in a directory of another case (2026-12-29)

- Context: on a disk that folds case, `Photos` and `photos` are one directory. The second name is an
  error to settle by renaming, and nothing is received in it. A conflict on a file of `Photos` still
  had its copy made on a device that only has `photos`: the copy went in that one, and showed up
  there on every other device.
- Choice: a conflict that makes a copy waits, like the rest, until the name is settled. One that
  makes none (the other side is a deletion) goes on.
- Verification: `TestConflictBelowAnotherCase` (`core/engine/case_test.go`); in the simulator, seed
  300247 with `-nodes=4 -only=foldcase,midpull`, where two copies were missing at the end.

## D158. Two folders whose IDs differ by case only never share an index (2026-12-29)

- Context: the index of a folder is a file named after its ID. On a disk that ignores case, as that
  of a Mac does, `docs` and `Docs` named one file for two folders: the files of one went to the
  devices of the other, and removing one deleted the index of both. A person writes such IDs in
  `config.toml`, or gave them to `hlekkrctl folder add` with version 0.14.4.
- Choice: the index is of the folder whose ID its name has to the letter and, before there is one,
  of the first in the configuration. The other one does not start, and its error says why. What the
  disk does is looked at, and not supposed: elsewhere they are two folders like any others, and an
  untrusted node keeps both vaults.
- Rejected: refusing such IDs everywhere, which would stop folders that work today; naming the
  indexes otherwise, which would have those of every installation renamed.
- Verification: `TestIDsThatDifferByCase` and, on a disk that ignores case,
  `TestIDsOnADiskThatIgnoresCase` (`core/node/namesake_linux_test.go`; the first one does it by
  itself on a Mac).

## D159. Only a pairing says a trust level to the group (2026-12-29, completes D71)

- Context: the level that one device gives another can differ from the one that the group gives it:
  an old configuration put back, a level changed by hand, a device that was off while the group
  removed the other one and took it back. What that device then signed about the group carried its
  own level: at its next pairing, an untrusted node became a trusted device for the newcomers, with
  the folder keys and the right to remove others. A device missing from the configuration alone,
  after the loss of the file, and declared again without a level became a trusted one the same way.
- Choice: a device never signs that another one is trusted when the announcement in the registry
  says that it is not: only a pairing raises a level. The other way round it signs the level that it
  has, the lower of the two. A pairing gives a known member no other level than the group's. A
  device that is missing here and that the group still announces comes back with that level. Another
  one is refused, with what to do. `trust-mismatch` says that the two levels differ, whichever is
  the higher one.
- Rejected: signing nothing at all, or the level of the registry, when the device here has a lower
  one: the user may have lowered it on purpose, and what is wrongly lowered loses no secret.
- A trusted device that is taken back as an untrusted node gives up the removals it had decided:
  they count for nobody any more, and it would go on refusing a member of its group.
- When two members take the same device back at the same time, the last announcement is the one that
  is followed.
- Verification: `core/node/levels_test.go`.

## D160. A reception goes on where the last one gave way (2026-12-29)

- Context: a reception gives way to a scan after ten seconds. Each one began with the first names
  again. Where something changes all the time, none ever went further than some tens of thousands of
  names that nothing could bring now: with 60,000 files that only an absent device has, a small file
  sent by a connected one, or a deletion, never came. Finding out that a file cannot be made of what
  is here takes as long as receiving a small one, and it was done again each time.
- Choice: the engine remembers, in memory, which names it looked at in vain since a reception last
  went to its end, and passes over them (`core/engine/tried.go`). What a connected device can give
  comes first, then what may still be made of the files that are here, then the deletions. What no
  connected device has is looked at again when one that has it connects, or after something changed
  here. No more than a twentieth of the time of the receptions goes to looking in vain.
- Rejected: leaving out all that no connected device has. A file moved by a device that has left
  since is made of the one that is here under its former name, and that one would go to the trash
  alone. Writing the memory in the index: it is only worth something for the devices connected at
  that moment.
- Verification: `core/engine/tried_test.go`. With 60,000 files that nobody connected has and a log
  written every second in the folder, a small file never came before; it takes a second now.

## D161. A disk mounted inside a folder is watched as soon as it is there (2026-12-29)

- Context: the system does not tell the watcher of a directory that a disk now covers it, and stops
  watching the one that leaves. What was written on a disk mounted inside a folder, or mounted there
  again, waited for the periodic scan, an hour later.
- Choice: on Linux, the watcher also waits for the mount table to change (`/proc/self/mountinfo`).
  When what is mounted below the root is no longer the same, the folder is scanned and watched
  again.
- Nothing of the kind on macOS, where the system tells itself of a disk mounted below a watched path
  (FSEvents). That was not tried.
- Verification: `TestNestedDiskIsWatched` (real mounts, in a namespace).

## D162. A copy that serves a second conflict is kept again (2026-12-29)

- Context: a conflict was settled by keeping its copy, while another device, away, went on with the
  file. The two then disagreed again, and the version that lost was the one that the copy held. The
  copy was still on the other device: no other was made. The deletion of that copy, part of the
  first settlement, then took it away. The version that the user had chosen was left in a trash,
  without a word.
- Choice: the copy that is there already and serves again gets a version of its own, after the
  deletion if it is known, beside it otherwise. The copy stays, on every device, until somebody
  deletes it again.
- Rejected: a second copy under another name: two of the same content on the devices that did not
  delete the first.
- Verification: `TestSettledWhileEditedElsewhere`.

## D163. A damaged temporary file does not stop its folder (2026-12-29)

- Context: an entry of `.hlekkr/tmp` or of the trash that the disk cannot describe any more stopped
  every scan and every reception of the folder, with an error that named nothing.
- Choice: it is left out. Only the note of a file that was being replaced stops the folder, which
  then names it: the file it speaks of may have no other name.
- Verification: `TestDamagedTemporaryFile`.

## D164. An empty folder that never held anything records no deletion (2026-12-29, completes D78)

- Context: a folder set up before its disk is mounted follows the disk, as long as it has held
  nothing. The deletions that another device had made before were recorded in it, and counted as
  something held: the folder stayed in error once the disk was there, until it was removed and added
  again.
- Choice: these deletions wait until something is in the directory.
- Limit: a hub whose folder is still empty does not pass on the deletions it heard of; it does from
  the first file.
- Verification: `TestSetUpBeforeItsDiskWithDeletions`, `TestDeletionsWaitForTheFirstFile`.

## D165. A member that an earlier version had put out comes back with the update (2026-12-29)

- Context: up to 0.14.4, a revocation taken over from a removed device counts although the user had
  brought its subject back since. This version reads the same registry otherwise: the device is a
  member again. It was still missing from the configuration, which looked like the choice of the
  user: its connections were refused, nothing said so, and pairing it again from another device
  changed nothing here.
- Choice: when the registry is read, the devices whose last revocation goes are noted, and added
  again as any new member. The registry is saved at once: taken out by hand afterwards, such a
  device stays out.
- Verification: `TestMemberLeftOutByAnEarlierVersion`, `TestTakeoverOfAnEarlierVersion`.

## D166. A pairing code works between devices that know each other, and brings a removed one back (2026-12-28)

- Context: a device removed from the group could not come back: its new code was answered by a
  revocation, or both devices said "paired" until the next start, when the registry took one of them
  out again. And a code used between two known devices did nothing at all, without a word: neither
  the folders it granted were shared, nor was the side that had forgotten the other told.
- Choice: a member is a device in the configuration that the registry does not hold revoked. While a
  token is valid, a device that is no member may open a pairing session, a revoked one included.
  Each side lifts the revocations it holds of the other by a signed announcement that names them;
  the new one does so before it reads the statements of the member. Between members the request
  travels in their session, or in one opened for it: the token is used up and its folders are
  shared. "Already paired" is told only when each side knew the other. A version up to 0.14.4 does
  not answer such a request: after 5 s the user goes on as before.
- A pairing never changes the trust level of a known device. Granted "trusted" while known as
  untrusted, it stays untrusted and gets sealed folders; the reverse is refused, the folder keys
  being out already. The problem `trust-mismatch` says so, also when a member announces another
  level than the one known here.
- The creator answers as soon as the device is registered, then shares the folders, which takes the
  time their transfers need to stop. A pairing refused for another reason than the token gives the
  token back, and the device that used it may ask again: it did not get the answer. One pairing at a
  time.
- Two devices that know each other often call at the same moment, and the creator then keeps one
  connection of the two by a rule of its own. The user of the code closes none before it has an
  answer, and asks again over the next one when the one it asked over ends, four times in all. The
  creator deals with one request at a time, and lets the device that used the code ask again
  meanwhile. A wrong code is refused in so many words, to tell a refusal from a lost connection; a
  creator that says nothing for 20 s has not refused, and the user is told to look at it before
  trying again.
- Rejected: declaring a revoked device by hand (`POST /devices`) as a way back: this device would
  sign for a device whose keys it never checked. Raising a level by a new code: a code meant for a
  phone would open to a rented server what it was only to keep sealed.
- Verification: `TestRemovedDevicePairsAgain` (both directions, one side or both having removed the
  other, and a restart), `TestCodeBetweenKnownDevices`, `TestOneSideForgot`,
  `TestPairingNeverChangesTrust`, `TestCodeOfOlderVersion`, `TestCodeUsedAgain`,
  `TestCodeWhenTheSessionDies`, `TestCodeWhenConnectionsCross`, `TestCodeWhenTheConnectionIsLost`,
  `TestRequestMadeAgain`, `TestCreatorThatDoesNotAnswer`, `TestWrongCodeRefusedOnce`,
  `TestPairingNotWritten`, `TestAnswerDoesNotWaitForFolders`; real daemons, some of them left at
  0.14.4.

## D167. An untrusted node vouches for nobody (2026-12-28)

- Context: an untrusted node could show a `pair` code. The device that used it held the node as
  trusted, and sent it the names of the files and the folder keys.
- Choice: a node neither makes a `pair` code nor adopts a device. It shows a `join` code, and a
  member adopts it. A device that uses the `pair` code of a node left at an older version sees that
  the node describes itself as untrusted, and stops there. The creator of a `pair` code alone
  chooses what it grants: a trust level or a folder given with that code on the other device is
  refused, not dropped in silence.
- Rejected: accepting the code and registering the node as untrusted: the user meant to enter a
  group, and the node cannot let anyone in.
- Verification: `TestNodeShowsNoPairCode`, `TestCodeOfOlderNode`, `TestPairCodeTakesNoGrant`.

## D168. A pairing code ends with the first of two clocks, and can always be shown (2026-12-28)

- Context: the monotonic clock stops while the device sleeps: a code shown before closing the lid
  was still valid the next day. A machine with many addresses (containers) could not make a code at
  all.
- Choice: the five minutes end when either the monotonic clock or the wall clock says so. The
  addresses are sorted by the chance that another device reaches them, the configured public one
  always among them, and what does not fit in the payload is left out, the last hubs first. In what
  other devices send, a port may be the name of a service, as up to 0.14.4: whether a statement is
  valid cannot depend on the device that reads it. In the configuration of this one, the number
  replaces the name.
- Rejected: the wall clock alone, which anyone at the keyboard can set back.
- Verification: `TestTokenLifetimeCountsSleep`, `TestCodeWithManyAddresses`, `TestPayloadFit`,
  `TestAddressRank`, `TestValidAddress`, `TestAddressWithoutPort`.

## D169. A folder key seals, opens and travels only once it is stored (2026-12-28)

- Context: a key that could not be written (full disk) was used and sent all the same. After a
  restart it was gone, with everything it had sealed on the nodes; or it was made again, another one
  for the same generation.
- Choice: any change to the keys of a folder holds only if it was saved, otherwise the former state
  stays. A renewal fails, a folder is not added, a key received is set aside, shown
  (`folder-key-missing`) and saved later. At startup a folder without a key gets one if no trusted
  device shares it; otherwise one of them may have it, and it is awaited. A folder that a node
  should keep and that has no key is a problem as well.
- Rejected: making the missing key in every case: two devices would each make theirs, and the
  recovery sheets would not open what the other one seals.
- Verification: `TestKeyOfANewFolderNotSaved`, `TestRenewalNotSaved`, `TestReceivedKeyNotSaved`,
  `TestFolderWithoutKey`, `TestFolderWaitsForItsKey`.

## D170. The generations of a folder key are bounded, and each device notes who has which (2026-12-28)

- Context: a trusted device could send a key of the last generation there is: nothing comes after
  it, and it went on sealing everything after that device was revoked. And a folder taken back from
  a device just before it was revoked was not reported as having a key that the device knew.
- Choice: a key more than 1000 generations above the highest known one is refused, and 500 keys at
  most travel in a message, the most recent ones. A renewal that finds no generation left fails and
  says so. Next to the keys of a folder, a device notes with whom it exchanged them and up to which
  generation (`holders`); a revocation asks for a renewal wherever the device has the current key,
  whether the folder is still shared with it or not. This is recorded before the device leaves the
  configuration: a stop in between leaves a warning too many, never one missing.
- Rejected: asking for a renewal each time a folder is taken back from a device that stays in the
  group: it is still trusted, and the warning would be dismissed without being read.
- Limit: a version up to 0.14.4 drops `holders` when it writes the file. When it is absent, the
  devices that a folder is shared with are taken to have its key.
- Verification: `TestKeyOfTheLastGeneration`, `TestNoGenerationLeft`, `TestKeysTaken`,
  `TestKeysSent`, `TestTakenBackThenRevoked`, `TestRenewalAskedBeforeTheDeviceLeaves`,
  `TestNoKeyForARevokedDevice`.

## D171. Only the latest problem list of a device is relayed, every ten seconds at most (2026-12-28)

- Context: each list received was written to `state.json`, published and sent to every member at
  once, one goroutine per message. A device sending them in a loop, even an untrusted node, kept the
  disks and the mobile data of the others busy, and a member that no longer read piled them up.
- Choice (completes D38): a list received is kept at once and saved and relayed at the next
  interval, so that only the latest one of each device is. Each session has one message about
  problems on its way; what comes next is picked when its turn comes. An untrusted node gets 50
  problems of 256 bytes each. A name that is not UTF-8 is sent with U+FFFD in place of what cannot
  be read: one such name kept the whole list from being sent, and closed the session.
- Rejected: refusing the lists of a device that sends too many: the last one tells its present
  state.
- Verification: `TestFloodOfLists`, `TestDeviceThatNoLongerReads`, `TestSizeOfANodesList`,
  `TestProblemListAlwaysEncodes`, `TestFileNameOutsideUTF8KeepsSessions`.

## D172. The date of a problem list orders it, a separate field tells the clock (2026-12-28)

- Context: D73 rejected the lists dated more than five minutes ahead. A hub whose clock was ahead
  had its errors shown nowhere, and nothing said why. A device whose clock was set back had its old
  problems shown until the former date was past, and a hub without a battery clock threw away, at
  each start, what the others had said.
- Choice (replaces D73, keeps D38): a future date is brought back to now, never a reason to drop the
  list. What a device says itself replaces what is known of it, whatever the dates: a session keeps
  its messages in order. Its lists go on growing in date when its clock is set back, because a
  version up to 0.14.4 only takes a later one. `ProblemReport.clock`, optional, is the clock of the
  device when it sends its own list: more than five minutes ahead of the clock of the recipient, it
  is the problem `clock-skew`, which names both devices, as nothing tells which one is wrong. A
  device whose clock is late sees the others ahead, and its own list tells them. The problem goes
  away by itself, whichever clock was set.
- Rejected: measuring the clock by the date of the list: it may be an hour old, or stand for a clock
  that was set since. Taking the late clock as proof on the side that is right: a message may have
  waited before it was sent.
- Verification: `TestListOfADeviceAhead`, `TestListAfterClockSetBack`, `TestListsInOrder`,
  `TestClockSetHere`, `TestClockToldWithAnOldList`, `TestDatesAfterClockSetBack`,
  `TestListsKeptWithALateClock`; real daemons with a clock two hours ahead, then set right, one of
  them left at 0.14.4.

## D173. A problem dealt with elsewhere is not shown again (2026-12-28)

- Context: an untrusted node ignored the request to forget one of its own warnings: dismissed on a
  computer, it came back with the next list of the node. The last list of a phone that was away went
  on showing a conflict settled on the computer since, a renewal already made, or a recovery sheet
  printed in the meantime.
- Choice: a node obeys a trusted device that asks it to forget its own warnings, unless it knows
  that device by a recovery sheet only; it passes nothing on. For a folder that this device has, a
  conflict, a missing recovery sheet or a renewal reported by another device is left out when it is
  settled here: the copy is deleted in the local index, or the key was renewed here since that
  device first asked for it: the generation that the key had here is noted with its list, whichever
  way that list came. For a sheet, one has to cover the current key, and either be made after the
  list or name an untrusted node that keeps this folder as far as this device knows: a node that the
  sheet does not name would not open to it, and the warning is then the only sign of that.
- Rejected: ageing the lists of absent devices: an error on a hub that no longer answers must stay
  visible.
- Limit: when the key that came here since is one that the revoked device had too, made before its
  removal and received late, the request of the other device is hidden here. It stays on that
  device, and in the lists of those that had this key already.
- Verification: `TestKeyRenewedForADeviceBehindAHub`, `TestDismissAtAnUntrustedNode`,
  `TestDismissRefusedByANode`, `TestConflictSettledWhileADeviceIsAway`,
  `TestSheetPrintedWhileADeviceIsAway`, `TestSheetWithoutItsNodesElsewhere`,
  `TestKeyRenewedWhileADeviceIsAway`, `TestProblemsOfOthersNotSettledHere`.

## D174. A recovery sheet is accepted when the node lists a folder (2026-12-28)

- Context: the secret of a sheet was erased as soon as a connection to each of its nodes had been
  open. A node that was being paired opens one to any device: the restoration ended there, without a
  file and without the secret needed to try again.
- Choice: a node has accepted a sheet when its cluster configuration lists a folder. A client that
  presents a proof does not come for a pairing: when the proof is refused, so is the client, pairing
  window or not. The cluster configurations of a peer leave in the order in which they are built: an
  older one could arrive last, without the folders that the sheet had just opened.
- Rejected: an explicit answer to the proof: a node left at an older version would never give it.
- Verification: `TestRefusedSheetStaysPending`, `TestSheetAcceptedByWhatItOpens`,
  `TestClusterConfigsInOrder`.

## D175. What another device named is text: filtered where it is shown, quoted where it is pasted (2026-12-28)

- Context: names, paths and messages come from other devices, an untrusted node included.
  `hlekkrctl` printed them as they were: escape sequences reached the terminal, up to its clipboard.
  The commands it suggests were built with them too: a quote in a file name made the command wrong,
  and a name chosen for it put its own command in the line to paste. In a notification, a message
  that starts with `--wait` was an option of `notify-send`, which then never returned.
- Choice: `internal/safe` holds the one filter (control characters and those that reorder the text
  become `?`) for the command line, the terminal interface and the notifications. In `hlekkrctl` all
  the output for a person goes through one `printf` that filters each argument, so that only the
  format makes lines. A suggested command quotes its words for the shell, puts a file name after
  `--`, and has the word `CHOIX` where the user has to choose: pasted without reading, it changes
  nothing. A name that the terminal cannot show is not suggested; the full-screen interface lists
  it. `notify-send` gets `--` before the title and the text, and no `<`. `--json` stays as it is.
- Rejected: refusing such names when they are received (they are valid names, and the files have to
  be synchronized); filtering in the daemon (the API's JSON is for programs, which need the exact
  name).
- Verification: `TestTextFromOtherDevicesIsFiltered` (every string of every answer),
  `TestSuggestedCommands` (run by a real shell), `TestNotificationTextIsText`.

## D176. A command refuses what it would ignore, and never changes a trust level in passing (2026-12-28)

- Context: `hlekkrctl device add ID --name x`, on a known untrusted node, sent `trusted` as well,
  which nobody had asked for: the node got the folder keys. `hlekkrctl pair --trust untrusted
  'hlekkr://pair?…'` ignored the option without a word, and the server declared untrusted became a
  trusted device with every folder in clear text. `folder docs pause` showed the folder and paused
  nothing, `device remove ""` revoked the device without a name.
- Choice: each command states how many arguments it takes, and refuses the others, an empty one and
  an option it does not have. Only what was typed is sent: `device add` and `adopt` have no trust
  level of their own, and the daemon keeps the one of a device it knows (see D123). `pair` refuses
  `--trust` and `--folder` with a string, and says what to do for an untrusted node; `pair` and
  `adopt` each refuse the string of the other. The answer to a pairing says the trust level on both
  sides. `confirm-deletions` sends the number of deletions it is about, so that the daemon refuses
  if more wait. `-h` after a command shows the help and does nothing.
- Rejected: a question before each dangerous command (the panel and scripts call them).
- Verification: `TestDeviceAddSendsOnlyWhatIsGiven`, `TestAdoptSendsOnlyWhatIsGiven`,
  `TestPairStringTakesNoGrant`, `TestArgumentsAreChecked`, `TestConfirmDeletionsSaysHowMany`.

## D177. A request of the local API is applied whole or not at all, and says what happened (2026-12-28)

- Context: `POST /folders/{id}/network` with a policy and a size saved the first when the second was
  refused. An unknown request got a text that is not JSON, or a redirection that the client followed
  as a success; the code 500 of the documentation never came; an answer that has no JSON form was a
  200 with half a body. A list was `[]` or `null`. A body that is not UTF-8 was read with other
  characters: `folder add docs /srv/caf\xe9` created and synchronized an empty directory next to the
  real one. `rescan` on a paused folder answered yes and did nothing.
- Choice: the settings of one request are one change of the configuration. Every answer is JSON,
  written once it is encoded, with `encoding/json/v2` from the standard library and the options of
  version 1, except that a list without elements is `[]`. What is not UTF-8 is refused by the client
  and by the daemon; a directory whose name is not UTF-8 cannot be synchronized, its parent can. An
  order that a paused folder cannot carry out is refused. The client takes a redirection for an
  error.
- Rejected: carrying such a name in another encoding (`config.toml` and the protocol hold UTF-8
  only).
- Verification: `core/api/requests_test.go`, `TestTextThatIsNotUTF8`, `TestPausedFolderSaysSo`.

## D178. The daemon synchronizes whether or not its local API can open (2026-12-28)

- Context: D70 refused a socket directory that others can list. `XDG_RUNTIME_DIR` is in mode 0755 on
  some systems, and the state directory is a link when it was moved to another disk: after the
  update, the daemon no longer started there, and nothing was synchronized any more.
- Choice, which amends D70 for the socket alone: its directory belongs to the user, and nobody else
  can write in it; that others can list it gives nothing, since the socket is private from its
  creation (its descriptor is in mode 0600 before it gets a name). Links that lead to the state or
  to the socket are followed once at the start, and the checks bear on the directory they lead to. A
  link that leads nowhere stops the daemon: the disk is not mounted, and a new identity or an empty
  configuration would make the device forget its group. When the socket cannot be opened, the daemon
  says so, synchronizes, and tries again every minute. Another daemon that already listens there
  still stops this one: both may work on the same folders.
- Rejected: repairing the mode of a directory that belongs to the system; giving up on the first
  failure (a server without a screen would stop being a copy, and nobody would see it).
- Verification: `cmd/hlekkrd/start_test.go`, `TestPrepareSocketDir`, `TestPrivateSocket`.

## D179. The first start writes its configuration, and an error of the daemon is seen where it was started (2026-12-28)

- Context: the documentation announced a `config.toml` created at the first start; there was none,
  and nothing to edit. Started by hand in a terminal of a systemd session, `hlekkrd` showed nothing,
  not even why it stopped: such a session passes `JOURNAL_STREAM` on to everything.
- Choice: the default configuration is written when neither it nor an identity exists. A device that
  has an identity is not a new one: nothing is written in the place of its missing configuration.
  The log goes to the journal, as in D14, only if `JOURNAL_STREAM` names the standard error of the
  daemon (device and inode, as systemd documents it). An error that stops the daemon, or keeps its
  API closed, is also written as a line on the standard error, since `systemctl status` does not
  show the fields of an entry.
- Verification: `TestFirstConfig`, `TestLinkToNothingIsNotAFirstStart`, `TestUnderJournal`,
  `TestFatalErrorIsSeen`.

## D180. Notifications of one kind are told together (2026-12-28, amended by D218)

- Context: D14 has one notification per problem. A directory that cannot be read made hundreds of
  them in a row, sent one after the other by the goroutine that also reads the events: while the
  command did not return, events were lost, a revocation among them.
- Choice, which amends D14: the problems of one kind on one device make one notification, with their
  number and the first three. The next one of that kind on that device comes a minute later at the
  earliest, even if the problem went away in between: an untrusted node decides when some of them
  come and go. Changes of the group are grouped in the same way, by type. A goroutine that does
  nothing else reads the events, and the command has ten seconds to return.
- Rejected: grouping everything in one notification (a revocation must not be the third line of
  something else); a limit without the number of what it holds back.
- Verification: `cmd/hlekkrd/notify_test.go`.

## D181. In the terminal interface, a pasted text is never a series of commands (2026-12-28, amended by D217)

- Context: a line break in a pasted text validated the prompt, and what followed it was read as keys
  on the list behind. An adoption string that a terminal had cut in two asked to remove a device
  with its `x`, and confirmed with its `o`. A choice could be made off the screen, signals got lost,
  and nothing worked while the daemon did not answer, Ctrl-C included.
- Choice: the terminal is asked to mark what is pasted (bracketed paste). In a prompt a pasted text
  is written on one line and waits for Enter; what the prompt cannot take is refused whole, since a
  path without its end is another path. Elsewhere a pasted text is ignored, and the screen says so.
  Not all terminals mark it: keys that follow each other in less than 20 ms are taken for a text
  too, and after one that did something the next ones are ignored until the terminal has been quiet
  for 300 ms. The screen always shows the choice that Enter would make. Requests run while the
  terminal is still served: Ctrl-C, signals and a new size do not wait for the daemon; the other
  keys are forgotten, since they were about what the screen showed before.
- Rejected: asking twice before removing a device (a long enough text answers twice as well).
- Verification: `internal/tui/input_test.go`, `internal/tui/screen_test.go`, and
  `internal/tui/term_linux_test.go` in a real pseudo-terminal.

## D182. A form is given a value once, and is kept until the daemon has accepted it (2026-12-28)

- Context: in the desktop application and in the panel, the place suggested for an offered folder
  was bound to the overview. Each refresh wrote it again over what had been typed: a folder meant
  for `/mnt/photos` went to `~/Photos`, next to files that were then shared with the group. A form
  was also emptied, or its view left, as soon as its request was sent: when the daemon refused (a
  place that overlaps another folder), everything had to be typed again, under a view that said the
  folder was about to appear.
- Choice: a field gets its first value by an assignment, when the form is made, and never by a
  binding. `Submission.qml` (one in each program) is the request a form sends: the form stays as it
  was typed until the daemon accepts it, the refusal is shown next to it, and the outcome is said in
  the report line when the form is gone before the reply. A view is made anew when another item is
  chosen, so that nothing typed for one stays for the next, and is only hidden while the daemon is
  away. While something is asked, and for the time of a double click, the buttons that ask are off.
- Rejected: writing the suggestion only as long as the field has not been edited (the field would
  still change under the eyes, and each field needs its own flag); several requests at a time (a
  double click would ask twice, on a list that has moved).
- Verification: `typedPathStays`, `refusedFolderKeepsTheForm`, `refusedOfferKeepsTheForm`,
  `doubleClickActsOnce` (`desktop/tests/window_tests.cpp`), the same cases in
  `shell/tests/qml/tst_manager.qml` and `tst_panel.qml`, and `shell/tests/texts.test.js`, which
  refuses a field whose text is a binding.

## D183. No pairing code stays valid out of sight (2026-12-28)

- Context: a code opens the group, and the folders chosen with it, to whoever has it. Closing the
  window, leaving the view, asking for another code or quitting left the last one valid for five
  minutes, and a code whose reply came after the view was gone was never seen nor cancelled.
- Choice: what talks to the daemon keeps the code (`Daemon` in the desktop application,
  `Service.qml` in the panel), as a small state: what is wanted (none, a new one, the one on show)
  and until when the last one given can be used. A code that can still be used is cancelled before
  anything else: when its view or its window goes, before the next one is asked for, when its reply
  comes too late, when the application ends (it waits for the answer, 3 s at most), when the shell
  unloads the plugin. A code that was used or that has expired is not cancelled: `DELETE /pairing`
  reaches every code of the daemon, those of `hlekkrctl` too. The panel closes at the first click
  elsewhere: a code copied from it is kept, since it is about to be pasted. What the code gives is
  chosen before it is shown, and hidden while it is.
- Rejected: a shorter life for every code (the other device may have to be fetched); a code tied to
  the connection that asked for it (the panel only runs commands that end). The events do not say
  which code a device used: with two codes at once, the use of one hides the other, which then lasts
  until it expires.
- Verification: `newCodeCancelsTheOneBefore`, `leavingBeforeTheCodeComes`,
  `closingTheApplicationCancelsTheCode`, `codeIsCancelledWhenItMust`, `test_codeGoesOutOfSight`,
  `test_codeGoesWithThePanel`, `test_newCodeCancelsTheOneBefore`, `test_usedCode`.

## D184. The recovery sheet is printed whole, on numbered pages, or said not to be (2026-12-28)

- Context: the sheet was drawn on one page. From about ten folders on, the end of its text was cut,
  then its QR code, without a word: a sheet that restores nothing, found out the day it is needed.
- Choice: the sheet is laid out line by line and goes on to the next page when a line, or the whole
  QR code, does not fit. Its text keeps its size, and a module of the QR code is never under half a
  millimeter. Each page has the date of the sheet, its number and how many there are. What could not
  be printed is said (printer, page or file in error; a PDF without its end), and a sheet that has
  no QR code says so.
- Rejected: a smaller font until everything fits (it has to be typed back from paper); a text cut in
  several QR codes (`restore` would have to know them).
- Verification: `longSheetTakesSeveralPages`, `missingPageIsAFailure`, `pdfReadsBack`,
  `printerThatFails`, `printedSheetIsToldAsItIs`. By hand: sheets of 1 to 20 folders printed to PDF,
  text read back with `pdftotext` and QR code with `zbarimg`, identical.

## D185. The programs of the desktop show what they receive as text, and not more than a screen of it (2026-12-28)

- Context: Qt guesses the format of a text unless it is told. A device name, a folder label or a
  file name that holds `<img src="http://…">` had the window fetch the address, and markup could
  rewrite a question. Thousands of files in error made thousands of rows, made anew at each refresh:
  the window froze, and the panel took the whole shell with it (more than 5 GB of memory with 3000
  conflicts and as many errors).
- Choice: every text is `Text.PlainText`; Qt's own controls, which cannot be told, only show our own
  words. `Model.parseOverview` takes control and reordering characters out of the names, but not out
  of a file name, which identifies the file. A list shows 20 problems of each sort (same device,
  folder and kind), then how many others there are, so that one sort does not hide another; the same
  goes for the conflicts and the errors of a folder. The daemon leaves problems out of its lists
  too, and says how many (`more`): they are in that number, and in the count of the bar and of the
  window.
- Rejected: a virtualized list (each row has its actions, and nobody goes through 3000 of them; it
  would still be read and parsed every two seconds); filtering in the daemon (names are needed as
  they are to synchronize).
- Verification: `namesAreNotMarkup` (a local server that nothing must reach), `longListsAreCut`,
  `test_longListsAreCut`, `test_longListIsCut`, "what the daemon leaves out of a list is counted"
  (`shell/tests/model.test.js`), and `shell/tests/texts.test.js`, which reads every QML file of both
  programs. By hand: 120 files that cannot be read, 20 of them shown, "et 100 autres".

## D186. Held deletions are applied for the number that was shown (2026-12-28)

- Context: one click on a button applied every deletion held back by the safeguard, whatever their
  number, including those that had come since the list was drawn.
- Choice: the panel, its window and the desktop application ask first, with the number and the name
  of the folder, "no" chosen at first. That number is sent (`count` in the API, `--count` for
  `hlekkrctl`), and the daemon refuses when more wait.
- Rejected: a list of the files in the question (there can be thousands, and each one goes through
  the folder's trash).
- Verification: `massDeletionIsAskedFirst`, `test_deletionsAreAskedFirst` in both windows, and by
  hand with two real devices: 45 deletions asked, applied and found in the trash.

## D187. A daemon that accepts and does not answer is said to be stuck (2026-12-28)

- Context: a stuck daemon still has its connections accepted by the system. The window and the panel
  waited for ever, showing the last overview as if it were current. An application closed while a
  reply came in read memory it had freed.
- Choice: a read waits 10 s and an action 90 s, more than the longest thing the daemon does (a
  pairing that finds nobody, one minute); any byte received starts the wait again. The state is then
  "Le démon ne répond pas", with the command that restarts it, apart from "Démon arrêté". Events
  that follow each other without a pause no longer put off the refresh: at most one a second.
- Rejected: a shorter wait for actions (a slow disk or a long pairing would be reported as a failure
  while it goes on).
- Verification: `requestGivenUpDuringItsReply` and `clientGivenUpDuringAReply` under
  `SANITIZE=address desktop/bin/test`, `stuckDaemonIsSaid`, `actionWithoutAnAnswer`,
  `eventsWithoutAPause`, and their counterparts in `shell/tests/qml`.

## D188. The panel is tested with stand-ins for the modules of the shell (2026-12-28)

- Context: only the panel's model had tests. Its windows need Quickshell and Omarchy's modules,
  which no CI machine has, and which open windows on the session of whoever runs them.
- Choice: `shell/tests/qml/modules` has a small stand-in for each module and each control the panel
  uses, with the behaviour of the real `Process` (checked against Quickshell 0.3). `qmltestrunner`
  drives the real QML files by the texts of their buttons, without a display and without starting
  any program. `node --test` runs it, hence `make check`, and skips it where Qt is not installed:
  the job of the CI that has Qt runs it alone (`make panel-test`).
- Rejected: Quickshell itself in the tests (it is not packaged where the CI runs).
- Verification: on the files of version 0.14.4 the same tests fail (28 of 35), on the present ones
  they pass. The two windows were also run by hand with the real modules, without a display, on a
  daemon of their own.

## D189. Without the all-files access, the folders of a phone wait (2026-12-28)

- Context: without the permission to see every file, Android's shared storage lists only the files
  the app wrote itself, and reports no error. The root and its marker, which the app wrote, are
  still there: the photos and the files of the other apps passed for deleted. On the emulator,
  withdrawing the permission was enough for the next background run to send eight photos to the
  computer's trash.
- Choice: the host tells the core whether the system shows all that a path holds
  (`node.Options.Access`, `mobile.StorageAccess`), asked each time a folder is about to be used, and
  again before what a scan has read is recorded: Android stops the app a moment after it takes the
  permission back. Without the access, the folder is in error (`no-file-access`), neither scanned
  nor received, on this phone and in the status of the others; what lies in the app's own
  directories goes on. The app asks the core to look again when it comes back to the screen, maybe
  from Android's settings.
- Rejected: a flag the app sets when something changes (withdrawn while the app does not run, the
  permission is missing before anything could say so); checking only that a missing name is really
  gone (it protects from the deletions, not from receiving into a folder whose content is unknown).
  The two protections add up.
- Verification: `TestAccessWithdrawn`, `TestAccessWithdrawnDuringScan`,
  `TestStorageAccessWithdrawn`, `TestStorageAccessMissingAtStart`; on the emulator, the permission
  withdrawn then given back.

## D190. A phone that wakes up checks the devices it believes connected (2026-12-28)

- Context: a session whose other end is gone without a word (power cut, a router that forgets the
  connection) lasts 6 min 30 s of the time the phone is awake: hours, by wakes of two seconds. Each
  of them ended with "everything is exchanged, one device connected".
- Choice: `Reconnect`, with which every background synchronization starts, asks each connected
  device for a sign of life. A `Ping` has no answer in any version, and giving it one would leave
  out the devices not yet updated: a `BlockRequest` that names no folder is refused by all of them,
  at no cost. Without an answer within 10 s the session is closed, and the device called again at
  once. What was already in the phone's buffers is not a sign of life; the bytes that arrive
  afterwards are, a whole message or not: on a slow link the answer comes behind what the device was
  sending.
- Rejected: closing every session at each wake (a double signature and the whole configurations
  again, every 15 minutes, for sessions that are nearly always good); a shorter ping (a sleeping
  phone does not send it).
- Verification: `TestReconnectEndsSilentSession`, `TestReconnectKeepsLiveSession`; on the emulator,
  a computer whose process is suspended, and one that stayed in the published version.

## D191. A background synchronization is over when nothing more can move (2026-12-28)

- Context: a file the phone refuses, or deletions waiting for a confirmation, left the folder with
  something "to receive" for ever. With "Rester connecté" (D46) each attempt, which says "syncing",
  started a synchronization of 60 s, whose own attempts started the next one: seven to nine hours a
  day of transfer notification, beyond the six Android 15 allows. Without it, each wake lasted 60 s
  instead of 2.
- Choice: `Exchanged` leaves aside what waits for something else than time: a folder in error, an
  item refused here since the last scan, deletions to confirm, deletions and directories the others
  lack. For what the phone cannot know (the other device refuses the file, its folder is suspended),
  the state on which a synchronization gave up is kept in memory (sequence of the folders, exchanges
  so far, network, devices connected). As long as it is the same, `SyncDue` starts nothing for
  "Rester connecté", no transfer is shown, and a wake ends after 10 s instead of 60; not while a
  part of the index is being prepared, which can be long for an untrusted node and shows nowhere.
- Android stops a work: the synchronization stops with it (`Sync.Stop`), it used to go on alone for
  up to nine minutes.
- The transfer notification of a run started by a photo also waits for the core to report a transfer
  (D27 showed it from the start): a picture received enters the gallery, which starts such a run,
  with nothing to send.
- Rejected: a minimum delay between two synchronizations (a real change would wait too).
- Verification: `TestExchangedLeavesAsideWhatCannotMove`, `TestStayConnectedRests`,
  `TestSyncGivesUpOnce`, `TestSyncStops`, `TestAnnouncing`; on the emulator, five minutes connected
  with a name the phone refuses: no synchronization, no notification.

## D192. The core says which wakes to arm, and its events have them armed (2026-12-28)

- Context: each screen that changed a folder was to arm the background wakes again. Restoring a
  sheet, sharing a folder again, pairing with folders did not: nothing woke the phone until the app
  was opened anew. The rule itself was written in Kotlin, from the JSON of the folders, and took
  `devices: null` for a shared folder.
- Choice: `mobile.BackgroundPolicy` gives the rule, from the configuration: no wake, on an unmetered
  network, on any network. `CoreHolder` compares it with the last one armed after each burst of
  events, whatever changed the folders: a screen, a sheet, another device. A folder that cannot be
  opened counts: it is to be tried again.
- The works that already wait get the network of the new policy in place (`updateWork`): a wake that
  waits for the Wi-Fi held back all the following ones once mobile data were allowed.
- A run whose core does not start is tried again three times, by `Result.retry()`; the photo trigger
  does not depend on it (next entry).
- Verification: `TestBackgroundPolicy`, `TestPolicyFollowsTheFolders`, and the emulator.

## D193. The photo trigger is a job of the app, not one of WorkManager (2026-12-28)

- Context: D27 waited for the photos with the content trigger of a WorkManager work, each run adding
  the next one behind itself. When the photo starts the process, WorkManager, as it starts, may set
  all its waiting jobs again (it keeps the row of a job that has run until a day later, and finds it
  without a job: "Reconciling jobs"). That stops the job that has just started, before its worker
  begins, and Android gives the photo only once: it left with the next wake, up to 15 minutes later.
  And a run that failed, the core not starting, took down with it the work that waited behind: no
  photo started anything until the app was opened.
- Choice: `PhotoTrigger`, a `JobService` of the app, waits for the photos and asks WorkManager for a
  synchronization, which has a constraint on the network only. Its job is set again once that is
  recorded, and Android hands it the photos taken meanwhile; if it is stopped before, or fails, it
  is given the same photos again. The photos taken during a run are for a second one, those taken
  while a run waits for the network are for that one.
- Such a job does not outlive a restart of the phone: it is set again each time the process starts,
  if it is not there (setting it again would stop the one that runs), and WorkManager starts the
  process after a restart. A photo taken before that, in the first minute, leaves with the next
  wake, as before.
- Rejected: removing the finished works of WorkManager after each run (it keeps the last one as long
  as another waits behind it); comparing at each start of the process the generation of the media
  index with that of the last run.
- Verification: on the emulator (Android 16), before and after: a photo taken while the app has no
  process did not leave within 40 s, five times out of five; it leaves in 8 s. Also a burst of eight
  photos, photos taken without a network, a core that does not start, a restart of the phone without
  opening the app.

## D194. The phone tells its gallery what the core wrote (2026-12-28)

- Context: a file is written under a hidden name, then renamed. Android's media index does not see
  it: a picture received was in no gallery, and one retouched elsewhere left it, until Android went
  through the whole storage.
- Choice: the core gives the names of the files received, replaced or deleted, in the batches it
  writes them (`node.Options.Applied`), and the app has Android scan them
  (`MediaScannerConnection`), grouped over 2 s, or over the time the last scan took if it was
  longer; beyond 500 names, the root of the folder is scanned instead. A background run waits for
  the end of it, 30 s at most: the process may be stopped right after.
- Not in the event stream: one event per file would push out the others (the history is bounded),
  and no other host needs them.
- Consequence: a picture received wakes the photo trigger once more, for a run of a few seconds that
  finds nothing to send and shows nothing.
- Verification: `TestAppliedNamesTheFiles`, `TestStorageAccessWithdrawn`, and the emulator.

## D195. Android describes the networks, the core judges them (2026-12-28)

- Context: the app gave the addresses and the cost of the default network only. Under a VPN, the
  pairing code held the address of the tunnel alone, and a Wi-Fi without a limit counted as mobile
  data. Reports written from several callbacks could end with an older state.
- Choice: `NetworkMonitor` describes all the networks and the interfaces that belong to none of
  them, at the time of the report and one report after the other; `mobile.SetNetworks` decides,
  where it can be tested. Addresses: the default network's, those of a Wi-Fi or a cable a VPN hides,
  and that of the network the phone makes when it shares its connection (a private IPv4 address on
  an interface that knows multicast, which the interfaces of the mobile network do not). Cost: a VPN
  that Android calls metered counts as the Wi-Fi or the cable it goes through, if it goes through
  nothing else and none of the phone's is metered; in doubt, metered.
- Limit: WorkManager judges alone the "unmetered network" of its constraints: under such a VPN, the
  timed wakes of folders in "Wi-Fi seulement" still wait. They exchange as soon as the app or
  another run is there.
- Verification: `TestPhoneNetworks`, `TestPairingCodeUnderVPN`; no VPN and no real connection
  sharing in the emulator.

## D196. A phone starts without its port (2026-12-28)

- Context: the core refused to start when port 22100 was taken. Two copies of the app, in the
  personal and in the work profile, share the ports of the phone: the second one never started.
- Choice: `node.Options.FreePort`, which only the phone sets: another port on the same interfaces,
  or none. The pairing codes and the local announcement carry the port in use, and a phone calls the
  others anyway. A computer keeps the failure: its port is in the firewall and in the addresses the
  others know.
- Verification: `TestFreePort`; on the emulator, the port held by another program, before and after.

## D197. The key of the phone's secrets is made once (2026-12-28)

- Context: when the Keystore no longer had the key (restored data, a Keystore reset by the system),
  a new one was made in silence, and the start failed on "AEADBadTagException", without saying what
  to do.
- Choice: the key is only made when there is no secret yet. Otherwise, or if a secret does not open,
  the app says that the keys of this device can no longer be read, and to install it again and pair
  it. Nothing is written meanwhile: neither a new identity nor a new key.
- The directory of the secrets is synchronized after each rename: a power cut could give back the
  former secret, or none.
- Verification: on the emulator, a secret that no longer opens, and secrets whose key is gone: the
  message, and no file changed.

## D198. The app asks to be kept although unused (2026-12-28)

- Context: from Android 12, an app that is not opened for a few months is stopped, its alarms and
  its works erased; background work does not count as a use, and the battery exemption does not
  prevent it. An app whose purpose is not to be opened is exactly in that case: the photos stopped
  leaving, without a word.
- Choice: a fourth line in the permissions, with the state of that restriction
  (`PackageManager.isAutoRevokeWhitelisted`, what Android itself reads) and the way to Android's
  screen.
- Rejected: a notification that asks to open the app from time to time.
- Verification: on the emulator, Android's own job for the unused apps, its delay cut to a second:
  the app is stopped and its alarm erased; with the switch the line opens turned off, neither, and
  the line goes away.

## D199. Android: what a screen holds outlives the activity, and what is asked goes on to its end (2026-12-28)

- Context: Android makes the activity anew at each rotation and change of theme. A pairing code
  shown was cancelled, a form was emptied, a link already refused came back, and a screen left
  during an action showed a failure while the action had succeeded.
- Choice: the screens open and what they hold belong to a `ViewModel` (`Session`, `Nav`). An action
  runs in a scope of the application, at most once for a code or a form, and a cancellation is never
  shown as a failure (`attempt` in place of `runCatching`). What is typed in a form is saved by the
  system and survives the end of the process; a recovery sheet, the text of one, a shown code and a
  received code stay in memory only, never in the saved state, which Android writes to the disk. A
  link is read once, when the activity is created and not when it is made again; one that is not a
  code opens nothing.
- Rejected: `configChanges` in the manifest, which hides rotations but neither the end of the
  process nor the other configuration changes; saving everything, secrets included.
- Verification: `TestAndroidCancellation`, `TestPairingCode`; on the emulator, the same gestures
  before and after (rotation, dark theme, end of the process, long links, early Back). Behind the
  home screen, with a folder of 10,000 files left open and the connection kept, the app used 440 to
  570 ticks of processor a minute before, and 2 or 3 after.

## D200. The files of a folder are listed by date, and those no other device has come first (2026-12-28)

- Context: the phone listed the first thousand files by name, the oldest photos: nothing said
  whether those of the day before were backed up.
- Choice: `GET /folders/{id}/files` takes `sort=recent` and `only=nowhere`, and pages with `after`
  as before. The index is read page by page and only the page asked for is kept, so that a large
  folder is never whole in memory. The app shows the files that are nowhere else yet, then all of
  them from the most recent. It reads the lists and the backup summary again only when the folder
  has changed, every 30 seconds at most, and nothing at all while it is not on the screen.
- Rejected: an index of the database by date, a schema change for one screen; sorting in the app,
  which would need every file.
- Verification: `TestFilesRecentFirst`, `TestFilesUnknownOrder`, `TestFilesNowhere`; on the
  emulator, a folder of 10,000 files, read past the thousandth, and new files that leave "Pas encore
  ailleurs" seconds after another device received them.

## D201. A folder goes under a name the storage of the phone accepts (2026-12-28)

- Context: Android's shared storage refuses `" * : < > ? \ |` and names that end with a dot or a
  space. A folder named "Projets: 2026" was accepted at a place where nothing could be written, and
  stayed in error; a sheet that holds one could not be restored on a phone.
- Choice: `engine.StorageName` puts `_` in place of what is refused. The app proposes that place,
  and a restoration uses it on Android; the label itself does not change. Elsewhere, a restoration
  keeps the name of D72.
- Rejected: refusing the folder, or asking the person to find another name.
- Verification: `TestStorageName`, the restoration tests; on the emulator, a folder named "Projets:
  2026" accepted and received, and one named "Notes: 2026" restored on a clean phone from its sheet
  and the untrusted node alone.

## D202. Android prints the recovery sheet itself (2026-12-28)

- Context: the phone asked to print the sheet and could not: screenshots are blocked there, and the
  warning goes away once the sheet exists (D61).
- Choice: **Imprimer** hands Android's print service a document drawn by the app: what the sheet is
  for, its QR code and its text in the groups of the command line. A PDF file is possible, with the
  advice to delete it. The screen asks before it is left, since nothing keeps the sheet. The text
  could already be selected and copied; a button now copies it, marked as sensitive. The restoration
  screen blocks screenshots too. The text ends with the rule that the command line prints, so that
  the core finds its end in a copy of the whole page and can put one wrong character right; the
  restoration screen says when it did, and names the group that lacks a character.
- Rejected: a new "I have printed it" state in the core. The warning still goes away when the sheet
  is made, on every interface: a change of the node, left to do for all of them at once.
- Verification: on the emulator, the PDF made by the print dialog, whose text and code read back as
  the sheet; a new desktop restores from the whole page typed with one wrong character. A phone
  reset to new restores 143 files, identical, from such a sheet and the untrusted node alone.

## D203. The app says what happens to a photo deleted from the phone (2026-12-28)

- Context: "backup" let people believe that a photo deleted to make room stays elsewhere. It is
  removed from the devices that receive it, and kept for a year in their trash.
- Choice: the behaviour stays, as for any folder; the screen that sets the backup up, the
  documentation and the store page say it, and how to keep a photo.
- Rejected: keeping deleted photos on the other devices by default, which changes what a send-only
  folder means for every device of the group.
- Verification: on the emulator, a photo deleted on the phone leaves the desktop's folder for its
  trash.

## D204. Each kind of problem says what to do, in the Android app (2026-12-28)

- Context: some problems had only the English message of the core, and no button.
- Choice: every kind of `fr.Problem` has a sentence `help_<kind>` in `strings.xml`, listed in
  `Labels.kt` like its title, shown whichever device has the problem; the core's message stays
  below, smaller.
- Verification: `TestAndroidHelp` fails when a new kind has no sentence.

## D205. The simulation bench draws what is out of the ordinary, and follows what the users wrote (2026-12-28)

- Context: the bench played three devices with one plain folder, and compared their trees at the
  end. Folders that only receive, exclusions, limits, networks where nothing is exchanged, devices
  that leave and come back, restored indexes, failing or absent disks were not simulated: most of
  the defects found in these areas could not show there. A content lost everywhere at once left
  identical trees, so the bench said nothing. Its disk took creations, renames and deletions at
  once: a forgotten sync of a directory could not be seen, nor an index ahead of its disk.
- Choice: 25 traits, one for each thing out of the ordinary (`sim/traits.go`). A seed draws four of
  them at most, the number of devices, and everything else. `-only=` gives every scenario the traits
  asked for, `-without=` leaves some out, a failure prints the command that replays it, and
  `TestReplay` checks that a scenario depends on its seed alone.
- What the users write is followed (`sim/contents.go`). A content that nobody replaced or removed is
  in the folder at the end, under its name or in a conflict copy: one that is only in a trash is
  lost, since nobody would look for it there. One that a user replaced or removed is in the trash of
  each other device that had it. A directory that a user made and nobody removed is there too, even
  empty, under a name that was deleted elsewhere before (trait `again`).
- Three more checks run all along: a scan reports as deleted only what a user or another device
  removed; what the index says of a file is still on the disk after a power cut; a scan changes
  nothing on the disk, a folder that only sends neither, and a pull does not touch an excluded name.
- The simulated disk keeps a journal of what it has not received (`core/fsys/memcrash.go`): a power
  cut applies a part of it and drops the rest, names, permissions and dates included.
- With settings that hold something back, the bench checks first what each device must have with
  them (`checkRestrained`), then gives a plain folder to all and checks that they agree. A scenario
  that never gets quiet is a failure, and says who waits for what.
- A scan and a pull are coroutines that give way at an operation of the disk or at a block request.
  The user acts there, or the rest of the scenario goes on. All of it runs in one goroutine, in a
  `testing/synctest` bubble that carries the clock.
- Besides what the seeds draw, `TestSimulationOneTrait` gives each trait alone to a few scenarios: a
  short run, `make check` included, leaves none of them to chance, and a failure names its cause.
- The traits that the engine is known to fail with are in one table, `closed` (`sim/sim_test.go`),
  everywhere, next to an untrusted node, or where the devices start with the same files. Each comes
  with the reason and the command that shows it. Removing its lines opens the trait.
- Limits: one thing at a time happens to a file while the engine works on it, never a second write
  in the instant when the first one is put back (`replace`). A file put back on two devices, after
  the same contents one by one, may give way to what one of them did next: nothing tells the two
  apart (D62).
- Rejected: a second bench beside this one, that nobody would keep in step with it; scans and pulls
  in real goroutines, whose failures cannot be replayed; every trait in every scenario, where a
  failure cannot be read; looking at the trash only, or at the folder only, since the first hides
  what a wrong decision threw away and the second what the engine destroyed.
- Verification: `go test ./sim` fails when the engine loses its conflict copies, its trash, the
  atomic swap of two files, the sync of the directories after a rename, or the check of the root of
  the folder. The bench before this one only noticed the first. With the traits that the seeds draw,
  the first failure comes at seed 5, 5, 9, 9 and 1; with the one that matters (none, none,
  `powercut`, `powercut`, `unplug`), at seed 2, 3, 3, 3 and 1.

## D206. The daemons of the acceptance run are judged by how they end and by their log (2026-12-28)

- Context: the acceptance run builds the daemons with the race detector, but nothing read what it
  reports: it goes to the log of the daemon, which is deleted with a test that passes, and to the
  exit code, which was dropped. A data race, a panic that the API survives or a daemon that ends in
  error left the run green. In the same way, three tests are named after a transfer that resumes and
  only checked that the file ends up whole, which it does as well when everything is sent again.
- Choice: each daemon must run until the test stops it, end within a minute with the code of a
  success, or by the signal that the test sent, and its log must hold neither `WARNING: DATA RACE`,
  `panic:`, `panic serving` nor `fatal error:`. A call to `hlekkrctl` is read in the same way. The
  tests of an interrupted transfer count the bytes that pass through their relay once it goes on: no
  more than what was missing, and the eight blocks fetched at a time.
- Rejected: `GORACE=halt_on_error=1` (it stops the daemon in the middle of a test, whose failure is
  then about something else, and says nothing of a panic); a measure of the time taken (it depends
  on the load of the machine).
- Verification: `test/e2e` against daemons broken on purpose: a data race, a panic at the stop, an
  exit code of 3, an end by itself, partial downloads ignored. Each one passed before, each one
  fails now.

## D207. The tests of the firewall traversal must run in the CI (2026-12-28)

- Context: these tests make network namespaces and set up `nftables` in them. Where that is not
  allowed they skipped themselves, without a word in the output of `go test`. The runners of the CI
  have no `nft` installed, and AppArmor refuses the unprivileged namespaces of Ubuntu 24.04: most
  likely they never ran there. In the same way `make shell-test` passed without running anything
  when `node` was absent.
- Choice: the CI installs `nftables`, lifts that restriction for the job, and sets
  `HLEKKR_TEST_FIREWALL=required`, with which the tests fail in place of skipping. `make shell-test`
  says on the error output that `node` is absent, and fails when `CI` is set. On a developer's
  machine nothing changes: what cannot run is skipped.
- Rejected: failing everywhere (a contributor without `nft`, or on macOS, could no longer run `make
  check`); reading the output of `go test -v` to look for skipped tests (it depends on the wording).
- Verification: with a refused `unshare` the package was `ok` in 0.01 s, and fails now with the
  variable; `make shell-test` without `node` gives 0, and 2 with `CI=true`. The CI itself could not
  be run from the development machine. The tests lay a virtual cable (`veth`) in place of a `dummy`
  interface: the runners have containers, whose networks are such cables, and nothing says that they
  have the other.

## D208. One version everywhere, and a phone version that grows (2026-12-28)

- Context: a release sets its version in four files, by hand. Only the one of the Arch package was
  compared with the tag: a release that forgets the phone gives an APK that Android refuses to
  install over the previous one (same `versionCode`), and nothing said so before the publication.
- Choice: `make check` compares `CHANGELOG.md`, `packaging/arch/PKGBUILD`, `versionName` and
  `shell/manifest.json`, and `.github/notes.sh`, which every release goes through, refuses a
  `versionCode` that is not greater than the one of the previous tag. A version being prepared goes
  under `## [Unreleased]`, which the test does not count.
- Rejected: writing the version in a single file and generating the others (F-Droid and the panel's
  manager read theirs from the source as it is).
- Verification: `mobile/versions_test.go`: each file left behind in turn, and the script run in a
  repository made for the test, with the same, a lower and a greater `versionCode`.

## D209. No step for unit tests of the Android application (2026-12-28)

- Context: D74 put the unit tests of the application in the CI. The application has none, and no
  test dependency: Gradle ended with `NO-SOURCE`, and the step was green for having run nothing.
- Choice: the step and the `android-test` target are removed. What the application does is tested in
  Go (`mobile/`), and by the CI on the emulator with the release APK.
- Rejected: adding a test library for a first test (a dependency more, whose license and origin must
  be followed, for code that is mostly the interface).
- Verification: `./gradlew testDebugUnitTest` ran no test before; every command that the workflows
  name exists.

## D210. The ufw profile is a configuration file of the package (2026-12-28)

- Context: `/etc/ufw/applications.d/hlekkr` is where a user who changes the port of Hlekkr writes
  it. It was not declared as such, and an upgrade of the package wrote the original over it without
  a word.
- Choice: `backup=` in the package: `pacman` keeps the edited file and puts the new one beside it as
  `.pacnew`.
- Rejected: moving the profile out of `/etc` (`ufw` reads that directory only).
- Verification: `makepkg --printsrcinfo` gives the file as `backup` of `hlekkr`.

## D211. A node that a restoration waits for is given up by its name, after a question (2026-12-29)

- Context: `restore-pending` had the action `dismiss`, like a warning that was read. Dismissing it
  is a decision: the files that this node alone keeps do not come back. `hlekkrctl status` suggested
  `dismiss restore-pending` without a name, which gave up every node of the sheet at once, and
  another device of the group could do it from afar.
- Choice: the problem has an action of its own, `give-up-node`; the request stays `POST
  /problems/dismiss`. Without a device it is refused when several nodes are waited for. It is given
  on the device that restores only: the list sent to the group has no action for it, and a device
  refuses it from another one. An interface from before does not know the action and shows no
  button. The terminal interface asks first and says what is lost. `hlekkrctl` does not ask, as for
  its other commands: `status` says what is lost and shows the command with the name of the node,
  and the answer names it. The command shown for any other `dismiss` names its folder and its
  devices too, so that it takes away one notice and not all those of the same kind.
- Rejected: a question in `hlekkrctl` (scripts and the panel call it); a new request for the API
  (the one of version 0.14.4 does what is needed, once a device is named).
- Verification: `core/node/give_up_test.go`, `cmd/hlekkrctl/give_up_test.go`,
  `internal/tui/give_up_test.go`.

## D212. A recovery sheet opens nothing until a node has its record, and the devices say so (2026-12-29)

- Context: a node accepts a sheet if it received the record of it (`docs/CRYPTO.md` §6.7). A sheet
  printed while the node was off had its warning gone at once, on every device. Should the computer
  be lost before the node came back, the paper opened nothing, and nobody had been told. The record
  could also be lost by the device that made it, when `state.json` could not be written.
- Choice: a node already lists the records that it has in its cluster configuration. The devices
  keep that in the record itself, `RecoveryRecord.held_by`, whose union grows with what each of them
  hears, and tell each other. An untrusted node adds itself by listing a record, never another one,
  and is not sent the field. A folder that a sheet covers and that none of its nodes has the record
  of is a warning, `sheet-not-received`, which goes by itself. A node that is there has a minute to
  answer before anything is said. The latest sheet that covers the folder is the one that counts:
  the one before may have been thrown away. The record is on the disk before the sheet is given out;
  if it cannot be, there is no sheet. Who makes a sheet while none of its nodes is connected is told
  at once.
- `held_by` is a message, not a repeated field: absent (a record from version 0.14.4) is not the
  same as empty (no node yet). For a record without it, a node seen since the sheet was made has it:
  on the day of the update, a node that is away does not make believe that the sheet opens nothing.
- Rejected: a new message to acknowledge a record (the list that comes with each session does it,
  from the nodes of version 0.14.4 too); refusing to make a sheet while no node is connected (the
  paper is good as soon as one is back, and the device that prints it may never meet the node).
- Left: a device of version 0.14.4 relays the copy of a record that it received first. A device that
  meets the others through it alone keeps the warning until one of them is updated.
- Verification: `core/vault/holders_test.go`, `core/node/sheet_received_test.go`. By hand, with real
  daemons on a local network of their own: a sheet made while the node is off, the node back, the
  computer lost, a new device restored; the same with a node, then a computer, of version 0.14.4;
  the update of a computer, and the way back, on the same state.

## D213. `hlekkrctl` fails when its output is not written, and writes a sheet to a file of its own (2026-12-29)

- Context: `status` suggested `hlekkrctl recovery-sheet > fiche.txt`. On a full disk the file was
  empty or cut, the command ended with code 0, and the warning was gone. Pasted in a synchronized
  folder, the sheet, which opens every folder, went to all the other devices, whose trash kept it
  long after it was deleted here.
- Choice: the output of every command keeps its first error, and the command ends with code 1. For a
  sheet it says to start again. `recovery-sheet --output FILE` is what is suggested now: the file is
  made first, private, never over another one, never through a link into a synchronized folder nor
  in one; then the sheet is asked for, written, and synchronized to the disk. When any of that
  fails, the file goes away, unless another one has come in its place.
- Rejected: finding out where a redirection leads (it only works on some systems, and the shell has
  already emptied the file); reading the sheet back from the file (the error of `fsync` says as
  much).
- Verification: `cmd/hlekkrctl/output_test.go`. By hand: a disk with 0, 4 and 8 KiB left.

## D214. A configuration that is gone is an error, and nothing is forgotten until it is back (2026-12-29)

- Context: a device whose `config.toml` is missing or empty started with the default configuration:
  no folder, no device, "à jour" everywhere, and nothing that says otherwise. Its identity, its keys
  and its indexes were kept, but a restoration in progress was forgotten at that start, with the
  secret of its sheet, and so were the keys of a restored device on a node. A file with only blanks
  passed for a configuration, and the indexes of all the folders were deleted.
- Choice: the core tells it, so that every interface shows it: the problem `config-missing`, an
  error, when the file is missing or has nothing but blanks while the state has other devices,
  folder keys or indexes. It names the file, the folders and the devices. Nothing is written in its
  place, and nothing that the state knows is forgotten. A change that declares neither a folder nor
  a device is refused: the file it would write would look like the choice of somebody who removed
  everything. The first folder or device that is declared again ends it.
- A phone wrote a configuration without any folder in the place of the file. It writes none any
  more: the core is told the name of the phone and its settings (`node.Options.NewDevice`), and the
  first change that is saved writes them. Nobody can put the file back there, so the application
  says to pair the phone again.
- Rejected: stopping the daemon (the interfaces would have nothing to show, neither why nor what to
  put back); rebuilding the configuration from the state (the state has neither the paths of the
  folders nor who shares what; a guess could merge two folders); a copy of the configuration next to
  the state (a second file to keep in agreement, which the loss of the disk takes as well).
- Verification: `core/node/config_missing_test.go`, `TestPhoneWithoutItsConfiguration` (`mobile`).
  By hand: the file taken away, then emptied, then put back, with two real daemons; then folders and
  devices declared again.

## D215. A pairing string can be given on the standard input (2026-12-29)

- Context: every account of a computer can read the arguments of a command while it runs. The string
  of `pair` opens the group, and the one of `adopt` gives the device, to the first one who uses it.
- Choice: `pair -` and `adopt -` read one line of the standard input, and `adopt` without a string
  asks for it in a terminal. The documentation shows these forms where a machine may have other
  accounts. The string as an argument still works, and is still what `pair` and `join` show to
  paste: a device of version 0.14.4 knows no other form.
- Rejected: refusing the argument (it would break the documentation in use and the scripts, for
  computers that mostly have one account); an environment variable (it is inherited by children).
- Verification: `cmd/hlekkrctl/string_test.go`, `cmd/hlekkrctl/string_linux_test.go`. By hand: the
  arguments of all the processes read while a daemon that is held keeps the command waiting.

## D216. The daemon says which version of the API it speaks (2026-12-29)

- Context: an update replaces the programs and leaves the daemon running. `hlekkrctl
  confirm-deletions docs --count 5` then sent a number that a daemon of version 0.14.4 ignores: it
  applied all that waited. `device add` on a known untrusted node, without `--trust`, made that
  daemon take it for a trusted one, and give it the folder keys.
- Choice: `GET /status` has `api`, an integer, 1 now and absent before. It goes up when a request
  starts to say something that an older daemon would ignore without a word. Before such a request
  the client looks at it, and refuses with what to do: restart the daemon. `device add` checks it
  for any device that is known, with or without `--trust`, since that daemon also replaces the name
  and the addresses that are not given. `status` says that the daemon is older, as the terminal
  interface did.
- Rejected: comparing the versions of the programs (they are text, and a version built between two
  releases has none that can be compared); refusing every request to an older daemon (all the others
  are understood); restarting the daemon from the client (it belongs to systemd, or to nobody).
- Left: the Arch package does not restart the user's daemon after an update. That would take an
  installation script or a message, which is the author's choice.
- Verification: `cmd/hlekkrctl/older_daemon_test.go`, `internal/tui/older_daemon_test.go`,
  `core/api/version_test.go`. By hand: this version of the command with a daemon of version 0.14.4,
  then with the daemon restarted.

## D217. In the terminal interface no letter of a word pasted at once is a command, and a code does not outlive the screen (2026-12-29)

- Context: D181 left the first letter out, in a terminal that does not mark what is pasted:
  "projets" suspended the selected folder, and the screen said that the keys were ignored. Ctrl-C,
  or a terminal that is closed, left the pairing code on show valid for five minutes. An adoption
  was given up after 15 seconds, while the daemon gives itself a minute, and the screen said that
  the daemon was not there.
- Choice, which amends that decision: the keys of one read are looked at together before the first
  one does anything; two different letters are a text, and none of it counts. A key that is held is
  the same letter again, and stays a key. In a prompt, a line break that comes with other keys does
  not validate it, even as the first one. When a key has already acted, since the text came in
  several reads, the screen says what it did, then that the rest is ignored. However the interface
  ends, the code that it showed is cancelled if it may still be good, even after an Escape whose
  request got no answer, in one second at most and once the terminal is itself again; if the daemon
  does not answer, the command says until when the code may be good. An adoption has 90 seconds. A
  daemon that is too long to answer is said to be so, by the client too, and not to be absent, nor
  to be started.
- Rejected: waiting a few milliseconds after each letter to see whether others follow (every key
  would be late, and a text that comes byte by byte over a slow link would still pass).
- Verification: `internal/tui/text_test.go`, `internal/tui/input_test.go`,
  `internal/tui/leaving_linux_test.go`, `internal/tui/patience_test.go`, `core/api/client_test.go`.
  By hand: a code shown by the real interface, left in three ways, then presented by another device.

## D218. A notification that could not be shown is told later (2026-12-29)

- Context: the daemon often starts before the desktop that shows its notifications. The first one
  then failed, only the debug log said so, and the problem counted as told: a disk that is missing
  when the session opens was never announced.
- Choice, which amends D180: what the command could not show, because it failed or did not end
  within ten seconds, is still to tell. It is tried again after a minute, then after twice as long
  each time, up to an hour: on a hub where nobody opens a session, that is some thirty processes a
  day. The first failure is a warning in the log, the next ones are not, until one is shown.
- Rejected: looking for the notification server on D-Bus (the command is the user's choice, and may
  show its text some other way); starting the daemon with the graphical session (a hub has none).
- Verification: `cmd/hlekkrd/notify_again_test.go`. By hand: a command that fails until a file is
  there, with a real daemon whose folder is missing.

## D219. A failure names the action, and stays until someone has read it (2026-12-29)

- Context: the desktop application and the panel erased what had failed as soon as the daemon was
  back. A device removed from the group while the daemon restarted was still in it, and the only
  sentence that said so was gone a second later. The sentence did not say which action had failed
  either, once its view was closed.
- Choice: only a person makes a failure go: the button next to it, or another action. It begins with
  what was asked ("Retirer du groupe · NAME : reason"). When it is certain that nothing was done, as
  the daemon was not there at all, the sentence says that instead ("NAME n'a pas été retiré du
  groupe : impossible de joindre le démon"). A daemon that was reached and then said nothing, or
  closed the connection, may have done it: nothing is promised then. To cancel a code of a daemon
  that is not there is no failure, as it only keeps them in its memory. A copy or a printed sheet
  still takes the place of the failure before it.
- Rejected: "was not removed" for every failure (false after a time-out, and for a removal that is
  done but not saved); a list of the past failures (one line is what fits, and the state of the
  folders and devices is on the screen).
- Verification: `failureSaysWhatIsCertain`, `errorOutlivesTheOutage`, `actionWithoutAnAnswer`,
  `cancellingACodeIsNoAction` (`desktop/tests/desktop_tests.cpp`), `failedRemovalIsSaidUntilRead`
  (`desktop/tests/window_tests.cpp`), `test_failureStaysUntilRead`, `test_actionCutInTheMiddle`,
  `test_cancellingACodeHidesNoFailure` (`shell/tests/qml`). By hand: a real daemon stopped under the
  question, then started 0 and 5 seconds later, in the window and in the panel.

## D220. The programs with a screen ask before a restoration waits no more for a node (2026-12-29)

- Context: one press on "Effacer", in the panel, the window and the phone, gave up the node that a
  restoration waits for, with the files that it alone keeps, like a notice that is read.
- Choice: the action `give-up-node` has its own button ("Ne plus attendre ce nœud") and a question
  that says what is lost. The node asked about is the one of the button that was pressed, even if
  the problems change under the question. The daemon of version 0.14.4 gives no action for this
  problem, so no button either. The management window of the panel lists no problem: nothing changes
  there.
- Rejected: a question for every `dismiss` (it would be answered without being read).
- Verification: `givingUpANodeIsAskedFirst` (`desktop/tests/window_tests.cpp`),
  `test_givingUpANodeIsAskedFirst` (`shell/tests/qml/tst_panel.qml`), `TestAndroidActions`
  (`mobile/texts_test.go`), `shell/tests/model.test.js`, `desktop/tests/requests.test.js`. By hand:
  a restoration whose node is off, in the window, in the panel and on an Android emulator: the
  question stays through a rotation, the node is still awaited after "Annuler", and no more after
  the button.

## D221. A recovery sheet that nobody saw is said to be lost (2026-12-29)

- Context: for the daemon a sheet is made as soon as it is asked for, and the warning that there is
  none goes, on every device. When the view was left before the reply, the window said "Fait" for a
  sheet that no one had seen, and nothing led to another one. Quitting with Ctrl+Q asked nothing
  either, even with a sheet on the screen that was not printed.
- Choice: a sheet on its way counts like one on the screen: leaving asks first, in the window and on
  the phone. If it comes once its view is gone, a message that stays says that it is lost and that
  another one is needed. The page of an untrusted node that keeps a folder has the button to create
  one, with or without the warning. Before it quits, the application has its window closed as the
  window's own button does, so that the same question is asked.
- Rejected: showing the sheet again (nothing keeps it, and nothing should).
- Left at the node: the warning goes when the sheet is made, not when someone says that it is
  printed. An application that is killed with a sheet on the screen still loses it without a word.
- Verification: `sheetThatNobodySawIsLost`, `unprintedSheetGoesAwayOnlyOnceGivenUp`
  (`desktop/tests/window_tests.cpp`), `TestAndroidLateSheet` (`mobile/texts_test.go`). By hand:
  Ctrl+Q in a real event loop, with and without a sheet; on an Android emulator, the screen left
  while the sheet is on its way (the question), then before it comes (the message is there more than
  a minute later, through a rotation, until it is closed).

## D222. The panel gives the string of an adopted device on the standard input (2026-12-29)

- Context: the panel ran `hlekkrctl adopt STRING`. Every account of the computer can read the
  arguments of a command, and the first one to use the string has the device in its own group.
- Choice: `hlekkrctl adopt -`, with the string on its standard input, closed after one line. The
  text is checked before it is sent: it has to be the string of a device to adopt. The panel and
  `hlekkrctl` are in the same package, so both know it after an update.
- Rejected: an environment variable (the same account's processes read it, and it goes to children);
  a file (it has to be deleted, and may stay).
- Verification: `test_adoptionTakesTime` (`shell/tests/qml/tst_manager.qml`),
  `shell/tests/model.test.js`. By hand: a real adoption from the panel while the arguments of every
  process are read in a loop: never seen, and seen with the panel from before.

## D223. The window confirms no deletion to a daemon that would not hold to their number (2026-12-29)

- Context: the window asks "apply these 12 deletions?" and sends the number. A daemon of version
  0.14.4, left running by an update, does not read it and applies all that waits by then.
- Choice: the window looks at `api` in `GET /status`, and says to restart the daemon before it asks
  anything. The panel shows the refusal of `hlekkrctl`. The phone has its own daemon.
- Verification: `deletionsWaitForANewerDaemon` (`desktop/tests/window_tests.cpp`),
  `test_deletionsWaitForANewerDaemon` (`shell/tests/qml/tst_panel.qml`).

## D224. A pairing code is forgotten with the daemon that gave it (2026-12-29)

- Context: a daemon only keeps its pairing codes in its memory. After a restart, the window and the
  panel went on showing the QR code from before, "valid for 4 minutes", which every device was
  refused.
- Choice: the code goes when two overviews in a row have another `started`, later than the reply
  that gave the code, and a sentence says to show another one. Nothing is sent: `DELETE /pairing`
  reaches every code of the daemon, those of `hlekkrctl` too. `started` is also given by version
  0.14.4.
- Rejected: the end of the flow of events (it may be cut while the daemon goes on, and a code that
  is still good must not go out of sight); the date alone (a clock that is set back makes a daemon
  that has not moved look younger than its code).
- Verification: `codeIsForgottenWithItsDaemon` (`desktop/tests/desktop_tests.cpp`),
  `codeOfADaemonThatStartedAgain` (`desktop/tests/window_tests.cpp`),
  `test_codeIsForgottenWithItsDaemon` (`shell/tests/qml/tst_panel.qml`),
  `shell/tests/model.test.js`. By hand: a real daemon restarted under the code, which another device
  then tries.

## D225. The keys that a sheet brings are not mixed with those of another folder (2026-12-29, completes D104, D105 and D169)

- Context: a removed folder keeps its keys. A recovery sheet that brought a folder of the same
  identifier (a folder made by hand under that name, another group, or the first try of a sheet
  copied with a mistake) had its keys added to them. Of two keys of the same generation the smaller
  one seals: once in two, the restored device sealed everything again with the key that is on no
  paper, and had the node forget the keys of the sheet. The sheet opened nothing any more, and the
  node removed the device.
- Choice: when the folder is not on the device and none of the keys left is on the sheet, the device
  goes on with the keys of the sheet alone. The others stay in the same secret, in `unused`: they
  may be the only ones that open what another node keeps, so they are not deleted, but they seal
  nothing, open nothing and go to nobody. One key in common, and it is the same folder: its keys are
  put together, as before.
- Two copies of the same sheet (same public key) that do not say the same are never put together,
  even with a key in common: one of them has a mistake, and a sheet of several keys copied with one
  wrong letter has the others right. A folder that is on the device and has a key that only the
  other copy gave has the sheet refused before anything is written, with what to do. Otherwise the
  copy in hand counts, its record takes the place of the other one, and what only the other one gave
  is left unused. The nodes that have the record (`held_by`) stay: it is the record of that sheet.
- Rejected: deleting the keys left; a folder of another name in the secret for them (it would be
  asked to renew its key, like a real one); telling which copy is right (nothing says so without a
  checksum).
- Limits: a version up to 0.14.4 drops `unused` when it writes the secret. Another device that took
  the record of the wrong copy meanwhile keeps it. If the device stops, during the first use of a
  wrong copy, between the keys and the record, the next copy finds no trace of the first one: if
  they have a key in common, their keys are put together, and `no-recovery-sheet` says that the
  current key is on no sheet.
- Verification: `core/node/sheet_keys_test.go`: `TestSheetAfterAnotherFolderOfTheSameID`,
  `TestSheetCopiedAgainWithoutItsMistake`, `TestCopiesOfASheetThatDiffer`,
  `TestKeysOfARemovedFolder`.

## D226. Any key that a device lacked has the nodes read again, wherever it comes from (2026-12-29, completes D99 and D100)

- Context: a device that was off during a renewal has the folder, and not the new key. Given a sheet
  made after the renewal, it stored the key and did nothing else: the entries that it could not open
  stayed as they were, and were no longer counted as unreadable since they are under what is now its
  current key. It said that all was well, with an old version of a file and without another. The
  same silence followed a key that came while the first entries of a node were being opened, or a
  stop between the storing of a key and the request to read again.
- Choice: a key received, read on a sheet or made here goes through the same steps (`keysAdded`):
  the renewal that was waited for is done, the key goes to the trusted devices, the nodes are read
  again, and sent everything again when it is the current one. Entries noted under an unknown key
  are always counted, whichever key that is. When some are under a key that the device has by now,
  the index is read again: this is looked at after each update of a node and at the start of each
  session, which also repairs what earlier versions left. Reading again forgets these notes first: a
  single request is made, whatever is still on its way.
- Rejected: holding back the keys while a batch is opened (it does not cover a stop at the wrong
  time); reading again at every start (an index of 200,000 entries is not free).
- Verification: `TestNewerSheetOnADeviceThatHasTheFolder`, `TestKeyComesWhileTheIndexIsOpened`,
  `TestStopAfterTheKeyIsStored`.

## D227. A restored device that renews a key itself goes on with the node (2026-12-29, completes D106)

- Context: a node takes from a restored device the vaults that its sheet opens no more. A device
  that renewed the key itself, as it is told to when a device is lost, had the old key forgotten,
  was put out at once, and said that all was well: its only backup had stopped.
- Choice: when such a device asks the node to forget the keys of its sheet, the node first adds the
  key to keep to those that the device may use. It gains nothing: it sealed every entry again with
  that key. This is written before anything is forgotten; if it cannot be, nothing is forgotten, and
  the device asks again. It only holds if no other device announced an entry under that key: whoever
  holds a stolen sheet could otherwise wait for the renewal made against him, announce as his own
  the entries that he is sent, and ask for the purge first. A renewal made by another device still
  puts a restored device out, which is how a stolen sheet is closed.
- A device that is put out is told, connected or at its next call, once: it is sent a configuration
  without any folder. No statement can say it, since the node knows this device by its sheet alone.
  Who is still to be told is kept in `state.json` (`untold`).
- Rejected: only showing the problem on the device (its backup would stop all the same); accepting
  the new key whoever else seals with it.
- Limits: two restored devices that both seal with the new key are both put out, and told. The sheet
  opens nothing after the renewal, and the node ignores the one made next until the device is paired
  with it: `no-recovery-sheet` and `docs/UNTRUSTED-NODE.md` say so. The holder of a stolen sheet who
  is registered can stay by making a renewal himself, as he already could by leaving under the old
  key an entry that nobody opens: he is to be removed on the node.
- Verification: `core/node/restored_renewal_test.go`: `TestRestoredDeviceRenewsTheKey`,
  `TestRenewalThatTheNodeCannotNote`, `TestKeyThatAnotherDeviceSealsWith`,
  `TestRestoredDevicePutOut`.

## D228. An untrusted node that said it no longer keeps a folder is shown while it is away (2026-12-29, completes D108 and D117)

- Context: a node that removed a folder, or that no longer accepts this device, counts among the
  keepers no more, and nothing else was said of it once it had left: with a single node, the last
  backup was gone and every device said "ok".
- Choice: the last word of an untrusted node is kept in the index of the folder ("A node that still
  has a folder in clear is shown, and keeps nothing in the meantime"). As long as it is that it does
  not keep it, `share-one-sided` says so, whether the node is there or not, after a restart too,
  with what to do: add the folder again on the node, or adopt the node again from this device. It
  goes when the node keeps the folder again, when the folder is no longer shared with it, or when it
  is removed. One problem at most is said of a device for a folder.
- What any other device said last holds while it is away, for as long as this one runs, so that a
  phone that wakes up now and then is not a new problem each time. It only holds for a folder that
  the device had been told was shared with it: one shared with it since it left, for the first time
  or again, waits for its answer.
- Rejected: another kind of problem (its label would say the same, and versions that do not know it
  would show its bare name); keeping the word of a trusted device over a restart (one of version
  0.14.4 whose network holds a folder does not list it either, and is noted as one that stopped it).
- Verification: `TestNodeThatDoesNotKeepAFolder`, `TestRestoredDevicePutOut`,
  `TestShareWithADeviceThatIsAway`.

## D229. A node is sent the files that it never got (2026-12-29, completes D100 and D107)

- Context: a node goes on from the last number that it received. A file that could not be read when
  it was to be sealed is noted and sent later, but the note went with the share: taken from the node
  and given back, the folder went on after that file, which had no copy anywhere, without a word.
  Version 0.14.4 made no note at all: the update found nothing, and repaired nothing.
- Choice: the notes outlive the share. They are only shown for the devices that have the folder now.
  For an index begun by an earlier version, the device compares once, when it has read all that the
  node holds: its entries up to the number that the node has received, that the node does not hold
  under the current key and that are not noted, take a new number. What is invalid is left alone; so
  is a file over the size limit in force, until that limit is lifted. A mark in the index
  (`node-sent`) says which index was looked at, and up to which size: one that is sent from its
  start by this version needs none.
- Rejected: comparing in both cases, as was first intended. A folder shared again in the same
  session goes on from the position that the session remembers, on the word of a configuration that
  the node sent before: nothing is known then of what it holds. Comparing at each session: a first
  copy in progress would have its numbers changed each time, since a node only holds an entry once
  it has its blocks.
- Limits: a node of version 0.14.4 does not say where its index ends, so nothing is compared before
  it is updated. Going back to 0.14.4 for a while, then forward again, is not noticed. The other
  devices get the entries sent again once more, in the same version, which changes nothing.
- Verification: `core/index/lacking_test.go`, `core/model/lacking_test.go`,
  `TestUnreadableFileOfAFolderSharedAgain`. By hand, a state made by the real 0.14.4, with a file
  that it could not read then: opened by this version, the file is on the node at once, and nothing
  is sent again at the three sessions that follow.

## D230. What keeps an old key open is counted in every kind of folder (2026-12-29, completes D99 and D102)

- Context: `vault-purge-blocked` counted the entries that this device does not take only when it had
  nothing under their name. A file excluded after it was sent, one that was changed here in a
  receive-only folder, or changed elsewhere in a send-only one has an entry here: it kept the former
  key open, and with it a second copy of everything that key had sealed, and nothing said why the
  renewal did not end. One such file is enough.
- Choice: an entry of the node that is not found again under the current key counts as soon as this
  device has nothing to receive for it, and has no valid entry at least as recent to send. The entry
  stays on the node: only the count was missing. Of two entries in conflict, the one that the device
  retained decides, since the other is only read once that one is settled, up to ten minutes later:
  a conflict on its way raises no alarm.
- Only the version of the local entry is read, not the list of its blocks: during a renewal, the
  count is made again each time the node announces something. With 100,000 files to seal again it
  takes 1.2 s instead of 0.75, and 0.3 s for 2,000 files of 2 GB each.
- Rejected: forgetting these entries (they may be the only copy of what they hold); sealing again an
  entry in the name of the device that made it (this device does not have its content, or keeps
  another one on purpose).
- Verification: `core/index/node_stuck_test.go`, `core/model/purge_blocked_test.go`,
  `TestExcludedFileKeepsTheFormerKeyOpen` with a real node.

## D231. A recovery sheet is read from a copy of all its pages (2026-12-29, completes D184 and D202)

- Context: the PDF of a sheet has the date of the sheet and the number of the page at the foot of
  each page. When its text went on to a second page, a copy of the whole document had that line in
  the midst of the code: the restoration was refused, "badly copied", and named as the wrong group a
  word of the page. A sheet with a mistake whose checksum stood alone after the foot of a page was
  worse: it passed for one made before the checksum existed.
- Choice: when no checksum is right in the text as it comes, it is read by lines: those as long as
  most, or the end of a longer one where a viewer joined two pages, then each of the others, 32 at
  most, as the last line, which is shorter. The checksum tells which of these readings is the sheet,
  and one wrong character is still put right in each of them. For a sheet of version 0.14.4 or
  before, which has no checksum, the reading must also leave out no line made of groups of six, and
  be the only one.
- The desktop and the phone now keep the lines to type back on one page when they fit on one, even
  if this leaves the end of the page before it empty. On a narrow paper, the desktop prints fewer
  groups on a line, as the phone did, in place of lines cut in two. The feet of pages end with a
  full stop, which no code has: it tells them from the line that a viewer joins to them.
- Rejected: knowing the feet of pages by their words (they are translated, and those of earlier
  versions stay on paper); keeping every word of six letters and leaving the rest out ("Hlekkr" is
  one, and so is the end of "décembre"); going by the rule that ends the text, which the desktop
  does not print; another format for the sheet, which 0.14.4 would not read; a foot in parentheses,
  which some readers give back as other characters.
- Limits: refused still, a sheet without a checksum whose pages were joined with nothing between
  them, or that is followed by something else on its last line. A long sheet with several mistakes
  takes a few seconds to be refused.
- Verification: `TestSheetPrintedOnSeveralPages`, `TestPagesJoinedByTheViewer`,
  `TestMistypedCharacterNearAFoot`, `TestBadCopyOfSeveralPages`, `TestRefusalNamesNoFoot`,
  `TestSheetWithoutChecksumOnSeveralPages`, `TestPrintedSheetIsReadBack` (phone), `textIsOnOnePage`,
  `narrowPaper` and `pdfReadsBack` (desktop). By hand, the text of 22 PDFs given by `pdftotext`, and
  of 4 as a viewer copies it. On the emulator, the PDF of a sheet of eight folders, which Android's
  print service makes: its whole text is read back by this version, and by the published 0.14.4.

## D232. The state says which conflicts have lost their original (2026-12-29)

- Context: once the file of a conflict is deleted, the only version left is the copy. The node
  refuses "keep the original", and the phone offers the copy alone. The panel, the window, the
  desktop and the terminal went on offering the three choices, without a word on what was gone.
- Choice: the problem `conflict` says `originalGone`, and the folder lists such copies in
  `originalsGone`; both come from the same place. Of a copy that neither names, nothing is known,
  and every answer is offered, as to a daemon of version 0.14.4, which refuses the wrong one. The
  programs then offer the copy only, like the phone, and say that it is the only version left.
  Keeping both would only give it another name.
- A file that is not here is not always gone: a device that receives a folder may have the copy
  first, and on a phone a large original waits for the Wi-Fi. It is gone when every version that is
  not outdated is a deletion, the rule by which the engine receives (`runner.gone`): the old version
  of a device that is away for long does not count, nor what a device keeps for itself. The list of
  the conflicts (`/folders/{id}/conflicts`) says it too, with the same word: the phone and
  `hlekkrctl conflicts` took every file that was not here for a deleted one. The phone then offers
  to keep both, the only choice that needs no original.
- The index alone is read, two entries at most for each conflict that the problems name (50 in a
  folder): a disk that does not answer does not hold the state back. A name shortened to fit the
  disk does not say which file it comes from without reading the directory: unknown.
- Rejected: another type for `conflicts`, which 0.14.4 programs read as names; putting the whole
  description of each conflict in the state, which reads the disk; the choice written in the
  commands that `status` shows, which never choose for the user.
- Verification: `TestConflictWithoutOriginal`, `TestGone`, `TestConflictWhoseOriginalIsToCome`,
  `TestManyConflictsWithoutOriginal` (3 ms for 51 conflicts, nothing without any),
  `TestConflictWithoutItsFile`, `TestConflictsTellWhatIsThere`, `TestAndroidConflicts`,
  `conflictWithoutItsFile`, `test_conflictWithoutItsFile`. On the emulator, a phone on a metered
  network has the copy alone: its card says that the file has not come yet, both are kept, and the
  original comes once the network is not metered any more.

## D233. A question about a problem keeps what it is about (2026-12-29, completes D199)

- Context: on the phone's home screen, the question "Renouveler la clé ?" belonged to the card of
  the problem, and Compose knows a card by its place in the list. A problem that came above it while
  the question was open moved it to another folder: the answer renewed that one's key, and its node
  was sent the whole folder again. The question was also lost on a rotation, or when its card left
  the screen.
- Choice: the question belongs to the screen, with the identifier of the folder or of the node it is
  about, and names it from the present list. It goes away with its problem, once the list is known:
  renewing a key that needs it no more would send the node the whole folder again. Each entry of a
  list that changes has a key made of what it is about, with a rank for two alike.
- Rejected: keys only, the question staying in the card: it goes away with the card.
- Verification: `TestAndroidQuestions` reads the sources: no card of the list holds a state of its
  own. On the emulator, three folders whose key is to be renewed: the first is dealt with on a
  computer while the question about the second is open, which stays, also once the phone is turned;
  it closes when the second is dealt with. Answered for the third, it renews that key alone.

## D234. The core has its own time zone on a phone, which follows it (2026-12-29)

- Context: Go only knows UTC on Android. The app gave its zone to the core once, when the process
  started: with "Rester connecté" that is for weeks, and a phone that traveled had the dates of the
  messages and the month of the mobile data in the zone it had left. Giving it again was not safe:
  `time.Local` is read by every `time.Now`, with nothing to order the two.
- Choice: `node.SetZone` keeps the zone in an atomic pointer, read where a date is told and where a
  month is counted. The app gives it before the start, then on `ACTION_TIMEZONE_CHANGED`. Names in
  the trash and those of conflict copies are in UTC, as before.
- Rejected: writing `time.Local` while the core runs; a clock of the node in that zone
  (`Options.Now`): a time put in another zone loses its monotonic part, and with it every delay that
  the setting of the clock must not change.
- Verification: `TestTimeZone` (the race detector stopped it before),
  `TestDatesAreToldWhereTheDeviceIs`. On the emulator, on New Year's Eve, the month of the mobile
  data is December in Paris, January in Kolkata and December in New York, told by one process.

## D235. A device that is not known here is removed by its full identifier (2026-12-29, completes D148)

- Context: a device restored from a recovery sheet knows the untrusted node and itself. The node
  still holds every former device as trusted, a stolen one included: that one went on receiving what
  the others seal, and having its own changes passed on. `device remove` was refused on the node, as
  D148 wants, and "not found" on the restored device. Nothing put it out.
- Choice: a trusted device signs and passes on the revocation of a device that it does not know,
  given its full identifier, which the node lists. It cannot tell which keys that one had: it asks
  to renew the key of every folder that it has one of, unless the group announces the device as
  untrusted. Nothing changes on a node, nor on a device that was itself removed: not found there.
- The node follows the revocation once it is paired with the restored device. One that was signed
  before comes with the pairing.
- A name, or the start of an identifier, is still refused when no device listed here has it. An
  identifier has no checksum: a wrong copy revokes a device that does not exist, which harms nobody
  but leaves the stolen one in. `hlekkrctl` and the page say to look at the list of the node
  afterwards.
- Rejected: removing the device on the node alone (D148); a restoration that revokes every device
  that the node trusts, since a phone that was only away would be out too; having the node send its
  list to the restored device, to choose from there: an untrusted node would say who is to be put
  out.
- Limits: the stolen device is refused by all those that heard of it, and never learns why: it does
  not know who signed. A member that never heard of the revoked device takes it for a stranger
  (D149): it does not state that revocation again when the device that signed it is removed in turn.
- Verification: `TestLostDeviceRemovedAfterARestoration` (the removal before the pairing with the
  node, and after it), `TestUnknownDeviceRemoved`, `TestKeysOfAnUnknownDevice`,
  `TestDeviceCommands`. By hand, three daemons on an isolated network, in both orders: the node no
  longer lists the stolen device, which receives nothing more.

## D236. A date of contact that is still to come counts from when that shows (2026-12-29, completes D64)

- Context: the last contact with a device, and the day when it was first known, are dates of the
  computer. Noted while its clock was a year ahead, they stayed so once it was right again: the
  device was never said to be absent, nor its files to be waiting for it, for a year.
- Choice: a date later than now stands for the moment when it was first found so. The list of
  devices, the problems, what is told to the others and `state.json` all go through the same
  function. The date itself is kept as long as the daemon runs: it may be the present time that is
  wrong, on a small computer that has not got it from the network yet. Once the clock has passed it,
  the date counts again.
- The dates in the lists of the other devices are bounded when they come (D64): nothing changes
  there.
- Rejected: correcting the dates once and for all when `state.json` is read: a computer without a
  battery starts in 1970, and would say each time that every device has been away since then.
- Limits: `state.json` is written every five minutes and when the daemon stops. Such a computer
  whose power is cut before it was written again with the right time says so at its next start,
  until each device is met again.
- Verification: `TestContactNotedWithAClockAhead`, `TestContactsKeptWithALateClock`.

## D237. The seven days of a replaced key are counted by the clock of the index (2026-12-29, completes D52 and D96)

- Context: a trusted device goes on reading, for seven days after it first saw its current folder
  key, what a node holds under the ones that this key replaced (`docs/CRYPTO.md` §6.4, point 7).
  That first day was a date of the computer. A computer without a battery, late by ten days when it
  saw the key, found the delay over as soon as the network gave it the time: the change of a device
  that had not received the new key yet was refused from the first day.
- Choice: the day is noted, and the delay counted, by the clock that the index keeps for its
  clean-ups (D96). A wrong date is worth a day at most.
- That clock is only read there. The clean-ups alone move it, at each start and then every six
  hours, as D96 has it: a second hand on it would make each wrong date worth more.
- Compatibility: the note has the same form. An index of 0.14.4 has no such clock, which then starts
  from the date of the computer: the delay goes on from where it was. A date that is still to come
  starts it again. 0.14.4 takes the note for a date: its delay ends sooner on a device that was
  often off.
- Rejected: writing the limit down and leaving it, since the clock was there; the time since the
  start of the daemon, which starts again each time.
- Limits: a device that is on once a week reads the replaced keys for seven weeks. Whoever holds one
  of them and controls a node has that much longer to have a change accepted there: the honest node
  forgets these keys long before, at the request of the devices (§6.6). So does a folder whose
  clean-ups fail: its trash is not emptied either.
- Verification: `TestSupersededKeyExpires`, `TestSupersededKeyExpiresWhateverTheClockWas`,
  `TestSupersededKeyNotedByAnEarlierVersion`; 600 scenarios of `TestSimulationKeys`, where the weeks
  now pass with their clean-ups.

## D238. The first start after 0.14.4 knows the directory of a folder by the change times of its files (2026-12-29, amends D78)

- Context: a folder set up by 0.14.4 has a marker without a token, and so has every directory that
  the folder was ever set up in. D78 took any of them that held one file of the index. A folder that
  was moved to a larger disk leaves its first files in the directory that the disk is mounted on. A
  disk mounted a few seconds after the daemon, at the first start that follows the update, was
  enough: 600 files out of 1,000 were there, the directory got the token, the 400 others were
  deleted on the other devices, below the limit of the guard (D79), and the disk was refused once it
  was back.
- Choice: the index of 0.14.4 holds the change time of each file (D63), which no program can give to
  a copy. A directory without a token is taken for the folder:
  - if one file at least has the change time that the index holds for it, and none is a copy: same
    type, size and date, with a change time that is another one and is not later than the latest of
    the index. A later one is what a change of permissions or a hard link leaves after the last
    scan;
  - or if every file of the index is there with its type, size and date, under a marker that names
    this folder: a disk copied whole, or an index that has no file left. Nothing can be deleted;
  - or, when the index holds no change time at all, if one file is there. That is an index made
    before 0.14.1, or the storage of a phone, where no disk is mounted over a folder.
- Otherwise the root is missing. The message says how many files are absent or different, and what
  to do if it is the right directory all the same: remove the folder from the device and add it
  again. The index is then a new one, so that what is missing is received again instead of being
  deleted. A refusal stops one folder until somebody acts; a wrong directory deletes files
  everywhere.
- A disk that keeps no change times shows dates in their place once it is mounted again (exFAT). A
  change time equal to the date of its file, on a step of ten milliseconds, says nothing either way.
- Rejected: a limit on the number of files that are missing (an album that was sorted out while the
  daemon was stopped goes over it, 90 files left out of 100 under the mount point do not); one
  matching change time whatever the others are (an index that 0.14.4 used now with the disk and now
  without it knows files of both); taking the marker of another folder when every file is there (a
  second album with the same photos).
- Limits:
  - Right directories are refused when nothing is left to know them by: every file rewritten since
    0.14.4 stopped, a FAT disk after a change of clock or of time zone, a partial copy, an older
    backup. Following the message costs no file: at worst, what differs from the other devices is
    kept beside theirs as conflict copies.
  - A block copy or a snapshot of the disk is taken for the disk, as with the token (D78).
  - 0.14.4 may have been started without its disk already, and have looked at what is under it: the
    index describes that directory by then, which is taken for the folder, and the deletions have
    left. The disk is refused when it is back. Its files would have come back by themselves at the
    next scan of 0.14.4; with this version, following the message puts them in the trash of the
    disk. No rule tells that disk from an old copy whose files were deleted since. The advice is to
    have the disks mounted at the first start of the new version.
  - A disk mounted on a directory inside the folder and away at that first start is not known to be
    a disk yet (D78).
- Compatibility: nothing is asked of 0.14.4, which goes on opening the folder. Once the folder has
  its token, D78 applies unchanged.
- Verification: `core/engine/firststart_test.go` (eight directories that are not the folder, seven
  that are, a phone, and three right ones that are refused, up to what the message says to do). Two
  real daemons and a disk mounted in a namespace of their own: 0.14.4 stopped with its disk and this
  version started without it answers "400 of the 1000 files", the other device keeps its 1,000
  files, and the folder goes on by itself once the disk is there.

## D239. Permissions given in a receive-only folder stay there, and are no change (2026-12-29, amends D80)

- Context: permissions changed alone in a receive-only folder made a local change. The entry became
  invalid, and an invalid entry is no copy for the others: after a `chmod -R` on the backup, the
  device that sends counted no copy of its files any more, and said so for good, with every byte of
  them on the backup.
- Choice: such a folder does not read permissions, as a device that has `sync_permissions = false`.
  Those given there stay on its disk, and the entry stays the one of the others: two entries of one
  version never differ. When another entry has the same version and the same content, only the
  content is compared. A newer version from the others brings its own permissions. Once the folder
  sends, the next scan finds what was given, and it goes out as a change.
- An entry that an earlier version flagged invalid is looked at again when the folder is first
  opened, without waiting for the next change of its file.
- A date changed alone still counts as a change until the next reception, which puts back that of
  the others.
- Rejected: putting the permissions back, as for a date. It would open again to the other users what
  the owner of the backup has just closed, fail for good on the files that the daemon does not own,
  and read each file again to prove that its content did not move (D92). Rejected too: an entry that
  is flagged, and still counts as a copy: nothing tells it from a name that was excluded.
- Limits: where the entry says no permissions (a file made on a phone), those given while the folder
  only receives do not go out once it sends.
- Compatibility: nothing changes in what is sent. A device left on 0.14.4 counts the copies as soon
  as the valid entries reach it.
- Verification: `TestReceiveOnlyPermissions`, `TestReceiveOnlyPutBack`,
  `TestEqualVersionsOfOtherPermissions` (`core/engine`), `TestPermissionsGivenToABackup`
  (`core/node`), and the simulator, where the user of a receive-only folder gives permissions: 1,000
  seeds.

## D240. The identifiers of blocks under a replaced key go once no node can ask for them (2026-12-29, completes D107)

- Context: a device keeps, for each block that it has encrypted, its identifier under each key. The
  clean-up (D107) only forgot those of the blocks that no file has any more. Each renewal of a
  folder key added one row per block of the folder, for good.
- Choice: the clean-up also forgets the rows of a replaced key when no node of the folder may hold
  an entry sealed with it. A node may, unless it declared that key retired, or has presented entries
  sealed with the current key and none sealed with that one: a node presents what it has in the
  order in which it took it. A folder without a node keeps the rows of its current key only. The
  clean-up goes by parts of 10,000 rows, as before.
- Rejected: the declaration of the node alone. A node that was added after the renewal has never
  held that key, and never declares it: its rows would stay as long as this node does.
- The rows of a key that the device does not know stay: they may be those of a key that is being
  saved.
- Limits: a node on 0.14.4 says neither what it retires nor what it presents. The rows stay until it
  is updated.
- Verification: `TestNodeMayHold`, `TestSealedBlocksOfReplacedKeysAreForgotten` (`core/index`),
  `TestBlocksOfReplacedKeys` (`core/node`), with a real node stopped during a renewal, then removed.
  On an index of 200,000 files, the clean-up that forgets one key takes 16 s, in 40 parts, and the
  next ones 2.5 s.

## D241. macOS: the application carries the daemon, and lives in the menu bar (2026-12-24)

- Requested, by someone who has a Mac, the first one this runs on. D58 left the daemon to install
  by hand, in a terminal, before the window had anything to show.
- `hlekkrd` and `hlekkrctl` (`make build-macos`) are in `Contents/MacOS`, and a launchd agent in
  `Contents/Library/LaunchAgents`, which the application registers with the system
  (`SMAppService`, macOS 13): nothing is copied anywhere, the system's settings show it under the
  application's name, and it goes with the application. Only when the person asks: a button of the
  window, where it said that the daemon does not answer. Once on, it runs with the window closed
  and the application quit.
- Its name, `fr.rvier.hlekkr.daemon`, is not that of the agent installed by hand (D57). Where that
  one is there, the application leaves it alone and registers nothing: two daemons cannot share a
  state directory (D37).
- Not from the disk image, nor from the place macOS runs a download from: the system would remember
  a path that disappears. The window asks to drag the application to Applications first.
- After an update, the daemon of the version before is still running: the application sees it in
  `GET /status`, and has launchd start it again, once.
- launchd expands no `~` in the agent's files, and nothing is there to write the home directory in:
  `hlekkrd -log-file` opens the log itself, `~/Library/Logs/hlekkrd.log` as before, with the
  crashes of the program; over 10 MB, it is set aside as `.old` when the daemon starts.
- The menu bar shows the state (a chain, a dot for a problem, paler when the daemon does not
  answer). Closing the window leaves the application there and takes it out of the Dock; a pairing
  code that it showed is cancelled, and a recovery sheet forgotten. It can be opened with the session, without its window. On macOS alone: a tray is still to come for the
  others (D55).
- The notifications are the application's, for the daemon has no `notify-send` there: the same
  problems and the same rules (`Notices.js`), once each when they have lasted, those of one kind on
  one device together and at most once a minute; in the window's language, one for all when there
  are more than three kinds, none while the window is looked at. They need the application to be
  open, in the menu bar at least. Pairings and revocations are not told.
- `.github/macos-app.sh` signs with the Developer ID that `SIGN` names, and has Apple notarize with
  the keychain profile that `NOTARY` names; without them, signed by nobody as before (D58), which
  is what the CI does. The hardened runtime that notarization asks for has one exception, for the
  window: Qt compiles its QML (`packaging/macos/entitlements.plist`).
- Rejected: the daemon as a child of the application, which would stop with it; copying the agent
  to `~/Library/LaunchAgents`, to clean up by hand once the application is in the trash; a second
  application in SwiftUI, a second interface to maintain for what one already does.
- Verification: `windowOnAMac` (the window, against a made-up Mac), `notices.test.js`,
  `TestOpenLog`; `.github/macos-app.sh` runs the daemon and the window from the disk image.

## D242. A file that has grown is a change, never damage (2026-12-30, amends D91)

- Context: a scan during a long write records what is there so far. The kernel gives a file its
  times when a write starts, so the whole file has the times that were recorded with a part of it.
  If the folder was opened again before the next scan, as when it is shared, D91 took the other
  size for a loss of the disk: an intact file was in error until it was written again, and the
  other devices never received the whole of it. Seen in the CI, by `TestUntrustedNode`: 397,312
  bytes recorded, 3,158,073 on the disk, the same change time.
- Decision: at the same times, only a file that is shorter than what was recorded is judged damaged
  without being read. A longer one is read again and sent. A file already known to be damaged stays
  so, whatever its size.
- Left as it is: a disk that makes a file longer without a new change time, which a repair of the
  filesystem might do, passes for a change. An error that hides an intact file is the worse of the
  two, and the more likely. The version replaced on the other devices is in their trash.
- Verification: `TestFileRecordedWhileWritten`; `TestFileCutShortByTheDisk` still holds.
