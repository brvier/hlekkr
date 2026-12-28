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

## D8. Equal versions, different contents: treated as concurrent (phase 1)

- Context: resolving a conflict records the merge of the version vectors, without a new event. The
  simulation bench (seed 100886, 4 devices) showed that two devices that resolve conflicts from
  different partial views can obtain the **same vector** for two different states (deleted on one,
  present on the other). Compared on the vector alone, they believed they were up to date and
  diverged forever, with no visible error.
- Choice: two entries with the same vector are considered identical only if everything they say
  about the file is identical (canonical encoding without the sequence number). Otherwise they are
  concurrent and settled by the usual rule (modification before deletion, most recent date, author,
  then encoding), and the loser keeps its conflict copy. Exception: a local modification in a
  receive-only folder, marked invalid, is still grouped by vector alone.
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

## D10. Group declarations: acceptance rules (phase 2)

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

## D14. Omarchy panel: translations, `overview` command, notifications (phase 2)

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

## D16. Hub: self-test, outside proof, dynamic DNS (phase 3)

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

## D19. Receiving many small files: cause of the open issue from phase 1 (phase 3)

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

## D21. What the node decides: nothing beyond dominance (phase 4)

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

## D24. Malicious node for the acceptance tests (phase 4)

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

## D26. "Sauvegardée sur N appareils" (Backed up on N devices): same content, based on the received indexes (phase 5)

- A device counts for a photo if it has announced an equal or newer version of it, not deleted,
  valid, of the same type, and with the same content (block hashes, or the target of a symlink). The
  content is required because two concurrent versions with the same content are merged without a
  conflict (D8): the version alone is not enough.
- The count is based on the received indexes: a copy announced by a device that is now disconnected
  still counts (it has it, barring a loss on its side); a copy being transferred does not count yet.
  Trusted devices and untrusted nodes are counted separately, with a summary per folder: on at least
  one trusted device, on nodes only, nowhere else.
- Rejected: asking the peers to confirm on the fly (traffic, and nothing for the absent ones).

## D27. Background: WorkManager, MediaStore trigger (phase 5)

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

## D49. A file gone during the scan is not an error; media store temporaries (2026-12-07)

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

## D52. Review of the cryptography: fixes to the logic around the primitives (2026-12-07)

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

## D57. macOS: the daemon and the CLI, built and tested by the CI alone (2026-12-09)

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
- Known and left as they are: applications on a Mac often write accented names in decomposed
  Unicode, which the engine reports and does not synchronize (`SPEC.md` §7); the Finder's
  `.DS_Store` files are synchronized like any other. What macOS asks the person at the screen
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

## D60. `stalled`: a block received is progress, and the delay starts when something appears (2026-12-10)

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

## D63. A file of unchanged size and date is read again when its change time has moved (2026-12-11)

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

## D64. A device is absent when no trusted device has seen it (2026-12-14)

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

## D65. A scan reads the index a page at a time (2026-12-17)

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

## D70. Secret files and the local socket use private, descriptor-based filesystem checks (2026-12-27)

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

## D71. A persisted group registry is revalidated against current trust (2026-12-27)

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
- Verification: `TestGroupRevalidateFiltersPersistedTrust`,
  `TestGroupRevalidateRejectsBadSignature`, `TestStartupRevalidatesPersistedRegistryTrust`, and
  `TestUnreadableGroupRegistryIsPreserved`.

## D72. Restoration names are neutral when a label is unsafe (2026-12-27)

- Context: a recovery sheet supplies folder labels, but an empty or unsafe label must not become a path
  outside the restoration directory or reveal whether a folder-ID-named directory exists.
- Choice: unsafe or empty labels become `folder-N`; duplicate and colliding destinations are refused,
  and every destination must be absent or empty. Existing empty directories are accepted, while a
  nonempty directory is never overwritten.
- Rejected: using the folder ID as a fallback name, which would make directory existence an oracle.
- Verification: `TestRestoreFolderName`, `TestRestoreRejectsDuplicateAndUnsafeNames`,
  `TestRestoreUsesNeutralNamesAndAcceptsEmptyDirectories`, and the existing untrusted-node restoration
  integration test.

## D73. Problem reports have a bounded clock skew (2026-12-27)

- Context: a report dated far in the future could suppress later, valid reports and freeze the last
  list retained by a node.
- Choice: `maxReportClockSkew` is five minutes. Far-future report dates are rejected; small advances
  are bounded before a report is retained or relayed.
- Rejected: accepting an unbounded issuer timestamp, which lets one peer prevent updates from every
  other peer.
- Verification: the problem-report tests, including the untrusted-node and future-date cases.

## D74. Node lifecycle calls are serialized and CI exercises the race and acceptance paths (2026-12-27)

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
