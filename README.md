# Hlekkr

<img src="docs/img/logo.svg" alt="" width="96" align="right">

Peer-to-peer folder synchronization between your devices (Linux, Android), with post-quantum
encryption, without a third-party server. Personal, **unaudited** project: see `docs/CRYPTO.md` for
what is built and what is not guaranteed.

<p align="center">
  <img src="docs/img/bureau.png" alt="Desktop application: a folder, its state and the devices it is shared with" width="560">
  <img src="docs/img/android-accueil.png" alt="Android application: home screen" width="176">
</p>

- Specification: [`SPEC.md`](SPEC.md)
- Architecture decisions: [`docs/DECISIONS.md`](docs/DECISIONS.md)
- Cryptographic construction: [`docs/CRYPTO.md`](docs/CRYPTO.md)
- Protocol: [`docs/PROTOCOL.md`](docs/PROTOCOL.md)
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
make check        # go vet + tests
```

Go 1.27 or newer; no system dependency (no cgo).

Desktop application (Qt 6 with `qmake6`: `qt6-base` and `qt6-declarative` on Arch):

```sh
make desktop       # desktop/build/hlekkr
make desktop-test  # its tests, without a display
```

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

An offered folder that you do not want on this device: `hlekkrctl folder ignore docs`. It is no
longer offered, even after a restart; `hlekkrctl folder add` still accepts it.

A device with no screen and no camera (the Raspberry Pi) displays its own string, which a member
adopts:

```sh
pi$ hlekkrctl join
laptop$ hlekkrctl adopt 'hlekkr://join?…' [--trust untrusted]
```

The other devices of the group learn about the newcomer through a signed announcement; there is no
need to repeat the pairing. `hlekkrctl device remove <name>` revokes a device on all members. An
untrusted device can neither add nor revoke anyone; it keeps the folders shared with it encrypted,
without being able to read them (`docs/UNTRUSTED-NODE.md`).

Declaring a device by hand is still possible (`hlekkrctl device add ID --addr host:port`).

## Omarchy panel

The `shell/` folder is a bar plugin (status icon, number of problems, panel with the actions,
pairing by QR code). Its "Gérer les dossiers et les appareils" (Manage folders and devices) button
opens a window that does the rest without a command line: share a folder with a device or remove it
from that device, create a folder for chosen devices, accept or ignore an offered folder, remove a
device from the group, adopt a headless device.

```sh
ln -s "$PWD/shell" ~/.config/omarchy/plugins/fr.rvier.hlekkr    # or /usr/share/hlekkr/shell
omarchy plugin enable fr.rvier.hlekkr
```

After an update of the plugin, `omarchy restart shell`: Omarchy does not see files added to a plugin
until it restarts.

<p>
  <img src="docs/img/panneau.png" alt="Panel: problems with their actions, an offered folder, folders and devices" width="300">
  <img src="docs/img/panneau-appairage.png" alt="Panel: the QR code that pairs a new device" width="300">
</p>

## Desktop application

`hlekkr` (package `hlekkr-desktop`) opens a window on what the daemon knows. On the left, its
problems with their actions, the folders offered to this computer, its folders and the devices of
the group; on the right, the one that is chosen and what can be done about it: create a folder,
share it, suspend it, stop synchronizing it, accept an offered folder, pair a device with a QR
code, adopt a headless device, join the group of a device that shows a code, remove a device from
the group.

It talks to the daemon's local API on its socket and needs no other program; the daemon
synchronizes with or without it. On Omarchy it follows the current theme. `--socket PATH` names
another daemon's socket, `--language fr` or `en` another language than the desktop's.

<p>
  <img src="docs/img/bureau-appairage.png" alt="Desktop application: the QR code that pairs a new device" width="49%">
  <img src="docs/img/bureau-nouveau-dossier.png" alt="Desktop application: creating a folder" width="49%">
</p>

The view of a folder is at the top of this page.

## Android application

The phone runs the same core as the daemon: same folders, same pairing, same encryption. It backs
up photos as soon as they are taken and syncs other folders both ways, receive-only or send-only.
It keeps no connection open: it wakes up when there is something to exchange. Its first launch
opens on four pages that say what it does and which permissions it needs. Building, installing
and each screen: [`docs/ANDROID.md`](docs/ANDROID.md).

<p>
  <img src="docs/img/android-dossier.png" alt="Android application: a folder, who it is shared with and how many devices keep its files" width="240">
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
| s, u | folder: share it with devices, remove it from one; device: share folders with it, remove one from it |
| p, r | pause or resume, rescan a folder |
| c, d | resolve a conflict, apply the pending deletions |
| x | stop a folder (its files stay), remove a device from the group, ignore an offered folder, after confirmation |
| q | quit |

## What is guaranteed

- Nothing is ever overwritten or deleted without going through the folder's trash (`.hlekkr/trash/`,
  kept for one year). It has one subfolder per date, in UTC time, like the dates of the conflict
  copies: `20261205-144723` for 15:47:23 in Paris in winter.
- A file modified on both sides keeps both versions: the second becomes
  `name.conflict-<device>-<date>.ext`, on all devices.
- A folder whose disk is not mounted propagates no deletion.
- More than 500 deletions at once (or more than half of the folder) wait for `hlekkrctl
  confirm-deletions <folder>`.
- Any anomaly is visible in `hlekkrctl status` and in the panel, with the command that resolves it,
  and triggers a desktop notification: file in error, conflict, absent device, files waiting for an
  absent device, incompatible version, statement from an untrusted device, folder key to renew, hub
  unreachable at its public address, dynamic DNS failure, data tampered with by an untrusted node,
  recovery sheet to print (`docs/API.md`).
- An untrusted node sees neither the names nor the contents; everything it sends back is verified
  before being used.
- `hlekkrctl conflicts <folder>` shows both versions of each conflict (size, date, device); a
  conflict is resolved with `hlekkrctl resolve <folder> <copy> --keep original|conflict|both`, or in
  the Android application; whatever is discarded goes to the trash.

## Files

| File | Role |
|---|---|
| `~/.config/hlekkr/config.toml` | configuration (rewritten by the daemon on changes made through the API) |
| `~/.local/state/hlekkr/identity.key` | device keys (permissions `0600`) |
| `~/.local/state/hlekkr/folder-keys` | folder keys (permissions `0600`) |
| `~/.local/state/hlekkr/group.json` | public keys, announcements and revocations of the group |
| `~/.local/state/hlekkr/index/<folder>.db` | SQLite index of each folder (sealed entries on an untrusted node) |
| `~/.local/state/hlekkr/vault/<folder>/` | encrypted blocks of a vault (untrusted node) |
| `~/.local/state/hlekkr/recovery-pending` | secret of a restore in progress, erased once the nodes have accepted the restore |
| `$XDG_RUNTIME_DIR/hlekkr.sock` | local API (permissions `0600`) |

## License

MIT: see [`LICENSE`](LICENSE). Third-party components contained in the binaries keep their license:
[`NOTICES`](NOTICES) for the Go modules (`make notices`), the application's Réglages, Licences
(Settings, Licenses) screen for the Android libraries,
[`desktop/THIRD-PARTY.md`](desktop/THIRD-PARTY.md) for the desktop application. That one uses the
system's Qt (LGPL-3.0) and does not contain it.
