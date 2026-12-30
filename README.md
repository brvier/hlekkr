# Hlekkr

<img src="docs/img/logo.svg" alt="" width="96" align="right">

Peer-to-peer folder synchronization between your devices (Linux, Android, and macOS as far as a
CI can tell), with post-quantum encryption, without a third-party server. Personal, **unaudited**
project: see `docs/CRYPTO.md` for what is built and what is not guaranteed.

Website: [hlekkr.rvier.fr](https://hlekkr.rvier.fr), in English and in French.

<p align="center">
  <img src="docs/img/bureau.png" alt="Desktop application: a folder, its state and the devices it is shared with" width="560">
  <img src="docs/img/android-accueil.png" alt="Android application: home screen" width="176">
</p>

- Specification: [`SPEC.md`](SPEC.md)
- Architecture decisions: [`docs/DECISIONS.md`](docs/DECISIONS.md)
- Cryptographic construction: [`docs/CRYPTO.md`](docs/CRYPTO.md)
- Protocol: [`docs/PROTOCOL.md`](docs/PROTOCOL.md)
- Configuration file: [`docs/CONFIGURATION.md`](docs/CONFIGURATION.md)
- Local API: [`docs/API.md`](docs/API.md)
- Acceptance tests: [`docs/ACCEPTANCE.md`](docs/ACCEPTANCE.md)
- Hub node (Raspberry Pi, port opening, dynamic DNS): [`docs/HUB.md`](docs/HUB.md)
- Untrusted node, recovery sheet, restore: [`docs/UNTRUSTED-NODE.md`](docs/UNTRUSTED-NODE.md)
- Android application: [`docs/ANDROID.md`](docs/ANDROID.md)

## Status

All the phases of `SPEC.md` §12 are built; the project remains **unaudited**, and the Android
acceptance run has only been run on an emulator (`docs/ACCEPTANCE.md`). Phase 6: the phone also
receives (send and receive or receive-only folders, wake-up every 15 minutes, screen off), resolves
conflicts and shows the files in error, and limits mobile data (maximum size per file, monthly cap).
Already there: backup of photos as soon as they are taken, with the count of the devices that keep
them, untrusted node that keeps encrypted copies (recovery sheet, restore), hub node reachable from
outside (Raspberry Pi, `linux/arm64`), pairing by QR code or by string, group of devices with signed
announcements and revocations, discovery on the local network, local firewall traversal (ufw) with
no rule to add, problems of each device visible from the others (a headless hub is monitored from
the laptop), Omarchy panel, desktop application, desktop notifications.

## Building

```sh
make build        # bin/hlekkrd, bin/hlekkrctl
make build-arm64  # bin/linux-arm64/: the hub (Raspberry Pi)
make build-macos  # bin/macos/, on a Mac: both processors in one binary
make check        # go vet + tests
```

Go 1.27 or newer; no system dependency (no cgo), except on macOS, where being told of file changes
takes cgo and Apple's command line tools.

Desktop application (Qt 6 with `qmake6`: `qt6-base` and `qt6-declarative` on Arch):

```sh
make desktop       # desktop/build/hlekkr
make desktop-test  # its tests, without a display
```

On a Mac, which has no Qt, `.github/qt-macos.sh DIR` fetches the one the CI builds with and prints
where it is; `QT=there .github/macos-app.sh X.Y.Z out pictures`, after `make build-macos`, builds
the application, packs it with that Qt into `out/hlekkr-X.Y.Z-macos.dmg` and checks it.

Android application (Android SDK and NDK, `gomobile`):

```sh
make android-apk  # android/app/build/outputs/apk/debug/app-debug.apk
```

## Installing (Arch, Omarchy)

```sh
make dist && cp dist/hlekkr-*.tar.gz packaging/arch/ && (cd packaging/arch && makepkg -si)
systemctl --user enable --now hlekkrd
journalctl --user -u hlekkrd -f       # structured logs
```

Two packages come out of it: `hlekkr` (the daemon, `hlekkrctl`, the panel) and `hlekkr-desktop`
(the window, which needs Qt). A machine without a screen takes the first one only.

Without a package: `make build`, then `bin/hlekkrd &`. The configuration is created in
`~/.config/hlekkr/config.toml`; by default the daemon listens on port 22100 on all interfaces and
announces itself on the local network (mDNS). `listen = []` turns listening off.

Firewall: between computers on the same local network, no rule is needed, pairing included. The two
devices call each other at the same moment from their listening port, and each firewall lets the
other's call through as the reply to its own (`docs/PROTOCOL.md`). A phone on the same network
announces itself and the computer calls it: nothing to open there either. The package provides a ufw
profile for a network that does not relay multicast (guest Wi-Fi), for example `sudo ufw allow from
192.168.1.0/24 to any app hlekkr`.

## Installing (macOS)

The macOS build is compiled, tested and installed under launchd by the CI, on GitHub's Macs. Its
author has no Mac: a contributor has used it on one with Apple silicon, and nobody on an Intel Mac.

The release's `hlekkr-X.Y.Z-macos.dmg` holds the desktop application, for both processors (macOS
14.4 or later, the oldest that the Qt inside it runs on), with the daemon in it. Open the image,
drag Hlekkr to Applications, open it from there and choose **Activer la synchronisation** (Turn on
synchronization): macOS then starts the daemon with each session, the window closed or not. The
application stays in the menu bar, from where it tells the problems; its menu turns the
synchronization off, and opens the application with the session. `hlekkrctl` is in
`/Applications/Hlekkr.app/Contents/MacOS`.

The release's application is signed by nobody: macOS refuses to open a copy that a browser
downloaded until it is allowed in System Settings (Privacy & Security), or until its mark is removed
with `xattr -dr com.apple.quarantine /Applications/Hlekkr.app`. Built with a Developer ID (`SIGN`
and `NOTARY`, `.github/macos-app.sh`), it opens like any other.

Without the window, or on macOS 13, the release's `hlekkr-X.Y.Z-macos.tar.gz` holds the daemon and
`hlekkrctl` alone, and the launchd agent to install. One or the other: where this agent is
installed, the application uses its daemon and does not start its own.

```sh
curl -LO https://github.com/brvier/hlekkr/releases/download/vX.Y.Z/hlekkr-X.Y.Z-macos.tar.gz
tar xzf hlekkr-X.Y.Z-macos.tar.gz && cd hlekkr-X.Y.Z-macos
sudo mkdir -p /usr/local/bin
sudo install -m 755 hlekkrd hlekkrctl /usr/local/bin/
mkdir -p ~/Library/LaunchAgents ~/Library/Logs
sed "s|@HOME@|$HOME|" fr.rvier.hlekkrd.plist > ~/Library/LaunchAgents/fr.rvier.hlekkrd.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/fr.rvier.hlekkrd.plist
tail -f ~/Library/Logs/hlekkrd.log                    # logs
launchctl bootout gui/$(id -u)/fr.rvier.hlekkrd       # stops it, until the next bootstrap
```

`hlekkrctl` and its terminal interface work as on Linux, with the same files in `~/.config/hlekkr`
and `~/.local/state/hlekkr`. What differs:

- macOS lets a program reach the local network only once the person at the screen has allowed it.
  It asks by itself, the first time the daemon runs: "Allow "hlekkrd" to find devices on local
  networks?" (later: System Settings, Privacy & Security, Local Network). Until `hlekkrd` is
  allowed, it finds no device and connects to none on the network, and its log says that the
  system lets nothing out; the CI's Macs show both, where nobody can answer.
- The binaries are signed by nobody. Fetched with `curl` they carry no mark; a browser marks what it
  downloads, and macOS may then refuse to run it until `xattr -d com.apple.quarantine hlekkrd
  hlekkrctl`.
- The local API's socket is `~/.local/state/hlekkr/hlekkr.sock`: macOS has no `XDG_RUNTIME_DIR`.
- File changes come from FSEvents, one watch for a whole folder whatever its size.
- Applications on a Mac often write accented names in the decomposed form of Unicode: they are
  synchronized under the composed form, and keep on the disk the name they have. Elsewhere such a
  name is reported and not synchronized.
- The daemon dials from any port, not from its listening one: a device behind a firewall has to be
  the one that calls the Mac, or has to let it in.
- The daemon alone sends no desktop notification (it does through `notify-send`): the application
  does. No panel.

## Pairing two devices

On a device that is already set up, display a code (valid for 5 minutes, single use), specifying the
folders to share with the newcomer:

```sh
hlekkrctl folder add docs ~/Documents
hlekkrctl pair --folder docs          # QR code in the terminal, and the hlekkr://pair?… string
```

On the new device, scan the code (Android) or paste the string:

```sh
hlekkrctl pair 'hlekkr://pair?…'
hlekkrctl status                      # the docs folder is offered
hlekkrctl folder add docs ~/Documents
```

The other accounts of a machine can read the arguments of a command, and whoever uses the string
first enters the group. On a machine that has some, `hlekkrctl pair -` reads the string on the
standard input: paste it once the command runs. `hlekkrctl adopt`, below, asks for it when it is
left out.

An offered folder that you do not want on this device: `hlekkrctl folder ignore docs`. It is no
longer offered, even after a restart; `hlekkrctl folder add` still accepts it.

What must stay out of the synchronization on this device is excluded when the folder is added
(`hlekkrctl folder add code ~/Projects --ignore node_modules --ignore '*.log'`), or later in
`config.toml` (`ignore = ["node_modules", "*.log"]`; restart the daemon). A name excludes what is
called so anywhere in the folder, a directory with all it holds; `src/build`, or `/build`, is a path
from the root of the folder, where `**` stands for any number of directories. Files already
synchronized stay where they are when they are excluded, on every device.

A device with no screen and no camera (the Raspberry Pi) displays its own string, which a member
adopts:

```sh
pi$ hlekkrctl join
laptop$ hlekkrctl adopt 'hlekkr://join?…' [--trust untrusted]
```

The other devices of the group learn about the newcomer through a signed announcement; there is no
need to repeat the pairing. `hlekkrctl device remove <name>` revokes a device on all members: it is
told, cut off at once, and comes back only if it is paired again, in either of the two ways above.
Two devices that remove each other are both out, so that a stolen one cannot stay by removing first
the one that removes it. An untrusted device can neither add nor revoke anyone; it keeps the folders
shared with it encrypted, without being able to read them (`docs/UNTRUSTED-NODE.md`).

Declaring a device by hand is still possible (`hlekkrctl device add ID --addr host:port`). For a
device that is already known, this changes its name or its addresses and nothing else: its trust
level is the one given when it was paired, and a device that was removed comes back by a pairing
only.

## Omarchy panel

The `shell/` folder is a bar plugin (status icon, number of problems, panel with the actions,
pairing by QR code). Its "Gérer les dossiers et les appareils" (Manage folders and devices) button
opens a window that does the rest without a command line: share a folder with a device or remove it
from that device, create a folder for chosen devices, accept or ignore an offered folder, remove a
device from the group, adopt a headless device. The "fiche de secours non imprimée" (Recovery sheet
not printed) warning's button opens the desktop application on its recovery sheet, when it is
installed: the panel cannot print.

A pairing code opens the group to whoever has it: closing the panel or the window, like leaving
`hlekkrctl ui`, cancels the one on show. Only a code just copied from the panel stays valid, to be
pasted elsewhere. The daemon forgets its codes when it restarts: the one on show then goes, and the
panel or the window says to show another. The deletions held back by the safeguard are applied after
a question that says how many there are, and a node that a restoration waits for is given up after
one that says what is lost with it.

```sh
ln -s "$PWD/shell" ~/.config/omarchy/plugins/fr.rvier.hlekkr    # or /usr/share/hlekkr/shell
omarchy plugin enable fr.rvier.hlekkr
```

After an update of the plugin, `omarchy restart shell`: Omarchy does not see files added to a plugin
until it restarts.

<img src="docs/img/panneau-a-jour.png" alt="Panel: the bar icon, and the folders and devices when all is up to date" width="300">

## Desktop application

`hlekkr` (package `hlekkr-desktop`; on macOS, the application Hlekkr of the release's disk
image) opens a window on what the daemon knows. On the left, its
problems with their actions, the folders offered to this computer, its folders and the devices of
the group; on the right, the one that is chosen and what can be done about it: create a folder,
share it, suspend it, stop synchronizing it, accept an offered folder, pair a device with a QR
code, adopt a headless device, join the group of a device that shows a code, remove a device from
the group, create the recovery sheet and print it.

It talks to the daemon's local API on its socket and needs no other program; the daemon
synchronizes with or without it. On Omarchy it follows the current theme. `--socket PATH` names
another daemon's socket, `--language fr` or `en` another language than the desktop's, `--view
sheet` (or `pair`, `new-folder`) the view it opens on.

The recovery sheet is created only on request, from the "fiche de secours non imprimée" warning or
from the page of an untrusted node, and **Imprimer…** (Print) goes through the system's print
dialog: a printer, or a PDF file where none is set up, to delete once printed. A sheet that lists
many folders takes several numbered pages; the text to type back stays on one of them when it has
room there. Leaving the view forgets the sheet, after a question when it was not printed, as leaving
the pairing view or closing the window cancels its code.

<p>
  <img src="docs/img/bureau-appairage.png" alt="Desktop application: the QR code that pairs a new device" width="49%">
  <img src="docs/img/bureau-nouveau-dossier.png" alt="Desktop application: creating a folder" width="49%">
</p>

The view of a folder is at the top of this page.

## Android application

The phone runs the same core as the daemon: same folders, same pairing, same encryption. It backs
up photos as soon as they are taken and syncs other folders both ways, receive-only or send-only.
It keeps no connection open: it wakes up when a photo is taken and every 15 minutes, unless "Rester
connecté" (Stay connected) is turned on in its settings. Its first launch opens on four pages that
say what it does and which permissions it needs. Building, installing and each screen:
[`docs/ANDROID.md`](docs/ANDROID.md).

<p>
  <img src="docs/img/android-dossier.png" alt="Android application: the folder of the photos, who it is shared with and how many devices keep its files" width="240">
  <img src="docs/img/android-premiers-pas.png" alt="Android application: first page of the tour shown at first use" width="240">
  <img src="docs/img/android-reglages.png" alt="Android application: settings, with the permissions and the mobile data used" width="240">
</p>

## Terminal interface

`hlekkrctl ui` opens the same management full screen in a terminal, also over SSH on the hub or a
headless node: folders, offered folders, devices and problems on the left, details of the selected
item on the right, useful keys at the bottom of the screen. The header gives the daemon's version;
if it differs from that of `hlekkrctl` (package updated without restarting the daemon), it says so.

| Key | Action |
|---|---|
| ↑ ↓ (or j k) | select; Enter acts on a problem, an offered folder, "Nouveau dossier" (New folder), "Ajouter un appareil" (Add a device) |
| Page Up, Page Down, Home, End | scroll the details, go to the first or the last item; in a list of choices, go through it |
| s, u | folder: share it with devices, remove it from one; device: share folders with it, remove one from it |
| p, r | pause or resume, rescan a folder |
| c, d | resolve a conflict, apply the pending deletions |
| Enter on "fiche de secours à imprimer" | create the recovery sheet, after confirmation, and show it full screen (text and QR code); Escape hides it |
| x | stop a folder (its files stay), remove a device from the group, ignore an offered folder, after confirmation |
| q | quit; Ctrl-C does it anywhere, even while the daemon does not answer |

A pasted text is only written in a field, where it waits for Enter even if it has several lines.
Anywhere else it is ignored, and so are keys that arrive faster than anyone types: none of them is
taken for a command. In a terminal that neither marks what is pasted nor sends it at once, the first
letter still is; the screen then says what it did, and that the rest is ignored.

## What is guaranteed

- Nothing is ever overwritten or deleted without going through the folder's trash (`.hlekkr/trash/`,
  kept for one year). It is on the disk of the folder: a file deleted from another device makes no
  room there until then, or until you empty the trash by hand. It has one subfolder per date, in UTC
  time, like the dates of the conflict copies: `20261205-144723` for 15:47:23 in Paris in winter.
- A file modified on both sides keeps both versions: the second becomes
  `name.conflict-<device>-<date>.ext`, on all devices. A copy made of a change in a receive-only
  folder stays on that device alone: nothing of that folder is sent.
- A folder whose disk is not mounted propagates no deletion, whatever the directory under the disk
  or another disk in its place holds; nor does a disk mounted inside a folder.
- More than 500 files deleted elsewhere within an hour, more than half of the folder when that makes
  three or more, or all of it, wait for `hlekkrctl confirm-deletions <folder>`. Files that were only
  moved or renamed do not count.
- Any anomaly is visible in `hlekkrctl status` and in the panel, with the command that resolves it
  when a command can, and triggers a desktop notification: file in error, conflict, absent device,
  files waiting for an absent device, incompatible version, statement from an untrusted device,
  folder key to renew, hub unreachable at its public address, dynamic DNS failure, data tampered
  with by an untrusted node, recovery sheet to print, or that no node has received yet
  (`docs/API.md`).
- An untrusted node sees neither the names nor the contents; everything it sends back is verified
  before being used.
- A file is synchronized up to about 400 GiB, and kept by an untrusted node up to about 140 GiB; a
  larger one is reported in error and stays where it is.
- `hlekkrctl conflicts <folder>` shows both versions of each conflict (size, date, device) and the
  command that resolves it, `hlekkrctl resolve <folder> --keep original|conflict|both -- <copy>`;
  the desktop, Android and terminal interfaces do it too. Whatever is discarded goes to the trash.

## Files

| File | Role |
|---|---|
| `~/.config/hlekkr/config.toml` | configuration (rewritten by the daemon on changes made through the API; [`docs/CONFIGURATION.md`](docs/CONFIGURATION.md)) |
| `~/.local/state/hlekkr/identity.key` | device keys (permissions `0600`) |
| `~/.local/state/hlekkr/folder-keys` | folder keys (permissions `0600`) |
| `~/.local/state/hlekkr/group.json` | public keys, announcements and revocations of the group; one that cannot be read is set aside as `group.json.bad` |
| `~/.local/state/hlekkr/state.json` | last contact with each device, warnings not yet dismissed, folder keys to renew; one that cannot be read is set aside as `state.json.bad` |
| `~/.local/state/hlekkr/index/<folder>.db` | SQLite index of each folder (sealed entries on an untrusted node) |
| `~/.local/state/hlekkr/vault/<folder>/` | encrypted blocks of a vault (untrusted node) |
| `~/.local/state/hlekkr/recovery-pending` | secret of a restore in progress, erased once the nodes have accepted the restore |
| `$XDG_RUNTIME_DIR/hlekkr.sock` | local API (permissions `0600`); without `XDG_RUNTIME_DIR`, as on macOS, `~/.local/state/hlekkr/hlekkr.sock` |

## License

MIT: see [`LICENSE`](LICENSE). Third-party components contained in the binaries keep their license:
[`NOTICES`](NOTICES) for the Go modules (`make notices`), the application's Réglages, Licences
(Settings, Licenses) screen for the Android libraries,
[`desktop/THIRD-PARTY.md`](desktop/THIRD-PARTY.md) for the desktop application. That one uses the
system's Qt (LGPL-3.0) and does not contain it, except on macOS: the application of the disk image
carries Qt, with its license, the address of its source and the way to replace it in its
`Licenses` folder ([`packaging/macos/licenses`](packaging/macos/licenses)).
