# External dependencies

Each dependency outside the Go standard library is justified here (`SPEC.md` §0.5). All the
cryptography stays in the standard library: none of the dependencies below provides any. Licenses of
the dependencies and notices to reproduce: D15, `NOTICES` (`make notices`) and, for the application,
the Réglages, Licences (Settings, Licenses) screen.

## Go

| Module | Used by | Reason | Rejected alternative |
|---|---|---|---|
| `github.com/ncruces/go-sqlite3` | `core/index`, `core/vault` | SQLite without cgo, works on `linux/arm64` and Android, including the x86_64 emulator (D2) | `modernc.org/sqlite` (killed by seccomp on Android x86_64), `mattn/go-sqlite3` (cgo) |
| `google.golang.org/protobuf` | `core/protocol`, and the packages of `core/` that use its messages | protocol encoding (D6); `protoc-gen-go` is declared as a tool of the module | home-made encoding |
| `golang.org/x/text` | `core/engine`, `core/fsys`, `core/node`, `internal/tui` | NFC normalization of names and paths (`SPEC.md` §7); on-screen width of characters in the terminal | none in the standard library |
| `golang.org/x/sys` | `core/fsys`, `core/node`, `internal/securefs`, `internal/tui` | system calls missing from `syscall` (`utimensat` on a symbolic link, the swap of two files, `syncfs`, inotify, terminal raw mode) | frozen `syscall` |
| `github.com/BurntSushi/toml` | `core/config` | reading and writing the TOML configuration (`SPEC.md` §11); no transitive dependency | `pelletier/go-toml/v2` (equivalent, arbitrary choice) |
| `golang.org/x/mobile` (`gobind` tool) | `mobile/` | required by `gomobile bind` (D3) | none |
| `golang.org/x/net` | `core/discovery` | `dns/dnsmessage` (mDNS packets) and `ipv4`/`ipv6` (joining multicast groups per interface, receiving interface); same authors as the standard library, which vendors part of it (D12) | `hashicorp/mdns`, `grandcat/zeroconf` (broader); home-made DNS parsing (to be fuzzed) |
| `rsc.io/qr` | `core/pairing` | generation of the pairing QR codes (level M) for the terminal, the panel (matrix) and SVG; no transitive dependency | `skip2/go-qrcode` (bigger, inactive); home-made encoder (Reed-Solomon to rewrite) |

Notable transitive dependencies of `ncruces/go-sqlite3`: `ncruces/go-sqlite3-wasm` (SQLite
translated to Go), `ncruces/julianday`, `golang.org/x/sys`.

On macOS only, the daemon also links Apple's CoreServices framework, through cgo, for FSEvents
(D57): part of the system, nothing to ship, no license to reproduce. Rejected: kqueue through
`golang.org/x/sys` (one open file per watched file), `fsnotify` (kqueue as well).

## Android

| Library | Reason | Rejected alternative |
|---|---|---|
| AndroidX Compose (BOM), `activity-compose`, Material 3 | user interface, required by `SPEC.md` §10 | none |
| `lifecycle-runtime-compose` | `LocalLifecycleOwner` to bind the camera preview to the screen | none |
| `core-ktx` (with `androidx.core`) | permissions and notifications compatible with older Android versions (`ContextCompat`, `NotificationManagerCompat`), `toUri()`, `SharedPreferences.edit { }`; already in the APK, brought in by Compose, WorkManager and CameraX; declared because the application calls it (D44) | none |
| `work-runtime-ktx` (WorkManager) | background synchronization: periodic wake-up that outlives a restart of the phone, network constraint (Wi-Fi only), one run at a time, foreground service during a transfer. New photos and videos are waited for by a job of the app itself (`JobScheduler`), which asks WorkManager for a run: in a process that it has just started, WorkManager may cancel such a job of its own | direct `JobScheduler` for the runs too (more code), permanent service (battery, refused by Android 14+) |
| CameraX (`camera-camera2`, `camera-lifecycle`, `camera-view`) | camera preview to read the pairing and recovery sheet QR codes | direct `camera2` API (several hundred lines); ML Kit and Google's scanner app (Google services, excluded by `SPEC.md` §10) |
| `com.google.zxing:core` | decoding of QR codes in CameraX images; pure Java, without Google services or dependencies | home-made decoder |

The platform provides the rest: `NsdManager` (local discovery), `ConnectivityManager` (metered
network or not), the Keystore (secrets, `docs/CRYPTO.md` §1). No Android library does cryptography
for the core: TLS, signatures and encryption stay in the Go core.

## Desktop application

| Library | Reason | Rejected alternative |
|---|---|---|
| Qt 6: Core, Gui, Network, Qml, Quick, Quick Controls 2 (Material style), Quick Shapes, Quick Dialogs, Widgets and Print Support (the system's print dialog, D61) | the window and its link to the daemon's socket, on Linux, macOS and Windows with one code (D55); `qt6-base` and `qt6-declarative` on Arch | Wails, Flutter, Compose Multiplatform, Fyne (D55) |

Qt is LGPL-3.0 and linked dynamically. On Linux it is the system's, and the package only depends
on it. The macOS application carries it (D58): the Qt Project's own builds of qtbase,
qtdeclarative and qtsvg, version 6.12.1, which `.github/qt-macos.sh` fetches from
`download.qt.io` against the SHA-256 written in it. The license texts, the address of Qt's source
and the Qt Project's account of each module go with them in the application
(`packaging/macos/licenses`), and the libraries stay replaceable files. A build for Windows would
do the same.

On macOS the application also links the system's AppKit, ServiceManagement and UserNotifications
frameworks, for the daemon it carries, the menu bar and the notifications (D241).

Nothing else: no icon font (the icons are drawn), no QR code library (the daemon sends the
matrix), no HTTP library (one request per connection on the local socket). The way it follows
the Omarchy theme is adapted from Omacut, under its MIT license: `desktop/THIRD-PARTY.md`.
