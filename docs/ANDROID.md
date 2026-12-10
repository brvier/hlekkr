# Android app

The app embeds the same core as the Linux daemon: same folders, same pairing, same encryption.
It keeps no connection open permanently: it wakes up when a photo is taken, and every 15 minutes
to receive, exchanges whatever there is to exchange, and goes back to sleep.

It backs up the phone's photos and syncs other folders both ways, receive-only or send-only.

## Install

The app is not on the Play Store: it requests access to all files, which the Play Store reserves
for a few categories of apps.

```sh
make android-apk        # Go core (AAR), then the debug APK
adb install -r android/app/build/outputs/apk/debug/app-debug.apk
```

Android 11 or later. You need the Android SDK and the NDK (see `CLAUDE.md`, Environment
section).

### F-Droid

The app is not on F-Droid yet. What F-Droid needs is in the repository (`docs/DECISIONS.md` D59):

- its page, in `fastlane/metadata/android`: the texts in English and in French, the icon, the
  screenshots, and what each version changes in `changelogs/<versionCode>.txt`, to write at each
  release (`make check` fails without the one of the version being released);
- `make android-release`, the unsigned release APK that F-Droid builds and then signs;
- `packaging/fdroid/fr.rvier.hlekkr.yml`, a draft of the recipe F-Droid builds from.

Sending it is done by the author, on GitLab:

1. Release a version that holds `fastlane/metadata/android`.
2. Fork `https://gitlab.com/fdroid/fdroiddata`, on a branch named `fr.rvier.hlekkr`, and copy
   the draft to `metadata/fr.rvier.hlekkr.yml`, with the version, its code and the full hash of
   its commit.
3. Check it with F-Droid's tools (`fdroid readmeta`, `fdroid rewritemeta fr.rvier.hlekkr`,
   `fdroid checkupdates --allow-dirty fr.rvier.hlekkr`, `fdroid lint fr.rvier.hlekkr`, `fdroid
   build fr.rvier.hlekkr`), or push the branch and let the fork's pipeline run them. They have
   not run the draft yet.
4. Commit as `New App: fr.rvier.hlekkr` and open a merge request.

F-Droid signs what it builds with its own key: an app installed from this repository has to be
uninstalled before F-Droid's can be installed, and it loses its identity and its links to the
other devices, to make again.

The first time, on a phone that is linked to nothing yet, the app opens on **Premiers pas**
(First steps): four pages on what it does, how devices are linked, what is shared, and the
permissions it needs, which can be granted from the last one. **Passer** (Skip) leaves it;
**Réglages** (Settings) › **Premiers pas** shows it again.

The home screen then lists the missing permissions, each with its **Autoriser** (Allow)
button; **Réglages** shows them all with their state, as a single line "Tout est autorisé"
(Everything is allowed) when nothing is missing:

- **Accès aux fichiers** (File access): needed to read `DCIM/Camera` and any synced folder; the
  app asks for it again where it is blocking (accepting a folder, backing up the photos);
- **Activité en arrière-plan** (Background activity; the battery optimization exemption):
  without it, Android delays or forbids sending in the background;
- **Notifications**: a "Synchronisation en cours" (Syncing) notification is shown during a
  background transfer, and only during it. A wake-up that finds nothing to exchange is not
  visible.

## The home screen

A single screen, from top to bottom:

- the **state** in one sentence ("Tout est à jour" (Everything is up to date), "Synchronisation
  en cours"…) in the center of a circle of runes, which spins during a transfer;
- the **problems** to fix, each with its action;
- the **folders**, those another device offers and those that were ignored;
- the **devices**, the first three, connected ones first, and **Tout voir →** (See all) for the
  others.

The **+** button at the top adds a device, a folder or the photo backup; the gear opens
**Réglages** (this phone, background, mobile data, permissions, security). Pulling the screen
down starts a sync. The colors follow the phone's light or dark theme.

## Pair with the hub or a computer

On the computer or the hub:

```sh
hlekkrctl pair --trust trusted
```

On the phone, the home screen's **+** button, **Ajouter un appareil** (Add a device), then
**Scanner son code** (Scan its code): as soon as the camera reads the code, the phone connects,
and the screen shows it ("Connexion à PD4E-X3…", up to 30 seconds), then the result: the
folders the computer offers, to accept right away, or the reason for the failure in plain words
(code expired or already used, device unreachable) with **Réessayer** (Retry). You can also type
or paste the `hlekkr://pair?…` string ("Saisir ou coller le code": type or paste the code), or
open that link on the phone: the app then asks for confirmation before joining. The code is
valid for 5 minutes and can be used only once.

The scanner also reads a light code on a dark background (`hlekkrctl pair` in a light
terminal), and the `hlekkr://join?…` code of a device without a screen (`hlekkrctl join`): the
phone then adds it to the group, choosing its trust level and the folders to entrust to it.

Nothing to open on a computer behind a firewall (ufw on Omarchy) if it is on the same local
network: during pairing, the phone announces itself on that network, and the computer calls it
back. Afterwards, on a network where it finds a device of its group, the phone announces itself
as long as the app is running, and the computer calls it (`docs/PROTOCOL.md`, phones).
Elsewhere, it does not announce itself: its identifier does not travel over public Wi-Fi.

Opening the port (`sudo ufw allow from 192.168.1.0/24 to any app hlekkr`) is now only useful on
a network that does not relay multicast (guest Wi-Fi, client isolation). Outside the local
network, it is the hub that links the phone to the computers.

For another device to scan the phone, **Ajouter un appareil**, **Montrer un code** (Show a code):
choose the trust level (trusted, or untrusted node that sees only encrypted data) and the folders
to share, then **Afficher le code** (Display the code). The screen goes to full brightness while
the code is displayed, with the time it has left; it announces the device that used it, and
leaving the screen cancels the code.

## Back up the photos

Home screen **+** button, **Sauvegarder les photos** (Back up the photos; also offered in the
folder list as long as the photos are not backed up): the trusted devices are checked in
advance, uncheck those that should not receive the photos, then confirm. The `DCIM/Camera`
folder is then sent, without ever receiving or deleting anything on the phone (send-only).

On the receiving device, the folder shows up as offered (`hlekkrctl status`); accept it as
receive-only:

```sh
hlekkrctl folder add photos-xxxxxxx ~/Photos/Téléphone --type receiveonly
```

From then on, every photo or video taken goes out by itself, without opening the app, usually a
few seconds after it is taken.

By default, a photo also goes out over mobile data, but a file larger than 25 MB (a video) waits
for Wi-Fi: see "Mobile data" below.

## Receive folders

A folder shared with the phone from another device shows up as offered in the home screen's
folder list. **Accepter** (Accept) shows what will be done, and a second **Accepter** is enough;
each choice can be changed with a single tap:

- **emplacement** (location): by default at the root of the shared storage, under the folder's
  name ("Stockage interne › Documents" for "Documents"); **Modifier** (Edit) opens a browser of
  the phone's storage: tap a folder to go in, Back to go up, **Choisir ce dossier** (Choose this
  folder) to take the one shown, or **Nouveau dossier ici…** (New folder here) to put the folder
  under a new name, created when it is added; **Saisir** (Type) takes a path typed in full. If
  the place already exists, its content is merged with that of the other devices. A new folder
  (**Nouveau dossier** on the home screen) chooses its place the same way;
- **options**: the **sens** (direction), send and receive (the default), receive-only (changes
  made on the phone do not go out; they are counted in the folder's details) or send-only, and
  the **réseau** (network, see below).

A folder you do not want on the phone: **Ne pas synchroniser sur ce téléphone** (Do not sync on
this phone), under the Accepter button, then **Ignorer** (Ignore). It is no longer offered, but
stays at the bottom of the folder list, marked "Ignoré" (Ignored): tapping it still lets you
accept it. A folder that the other device stops syncing is no longer offered either.

**Nouveau dossier** (New folder), in the home screen's **+** menu, shares a folder of the phone
with the chosen devices; they see it offered in turn.

Files arrive at the next wake-up, at most 15 minutes after they were changed elsewhere, even
with the screen off and the phone in deep sleep, or right away by pulling the home screen down.
This delay assumes the battery optimization exemption: without it, Android may delay the wake-up
and cut the network during sleep.

### Stay connected

**Réglages › Arrière-plan › Rester connecté** (Settings › Background › Stay connected) keeps the
phone reachable between two wake-ups: what changes on the other devices arrives right away, and
a computer that receives the photos no longer waits for the next wake-up to take them. Three
choices:

- **Non** (No; the default): a wake-up every 15 minutes, as described above;
- **En Wi-Fi** (On Wi-Fi): connected as long as the network is not metered; on mobile data, the
  connection stops and resumes with Wi-Fi;
- **Toujours** (Always): connected on mobile data too. "Wi-Fi seulement" (Wi-Fi only) folders
  still wait for Wi-Fi, and the monthly cap applies.

A discreet notification, "Connecté à vos appareils" (Connected to your devices), stays at the
bottom of the notification shade as long as the option is in effect; Android requires it. The
wake-up every 15 minutes goes on alongside: it rescans the phone's folders and restarts the
connection if Android stopped it. The option uses more battery, and requires the battery
optimization exemption: without it, Android may refuse to restart it in the background and cut
the network during sleep.

## Mobile data

A metered Wi-Fi network (tethering from another phone) counts as mobile data. In each folder's
details, the **Réseau** (Network) line sums up the rule in one sentence; tapping it offers the
choices in a single list:

- **Wi-Fi seulement**: nothing is exchanged over mobile data; the folder shows "En attente du
  Wi-Fi" (Waiting for Wi-Fi);
- **Wi-Fi, et données mobiles jusqu'à 5, 25 ou 100 Mo par fichier** (Wi-Fi, and mobile data up
  to 5, 25 or 100 MB per file), or **sans limite** (no limit): larger files wait for Wi-Fi, in
  both directions, and the folder says so ("1 fichier de plus de 25 Mo attend le Wi-Fi"). The
  other devices know it and do not request those files from the phone in the meantime.

**Réglages**, **Données mobiles** (Mobile data): what the app exchanged this month outside Wi-Fi,
and the optional **plafond mensuel** (monthly cap), chosen by tapping the line. Once it is
reached, nothing more is exchanged over mobile data until the next month ("Plafond mensuel de
données mobiles atteint" on the home screen); Wi-Fi is neither counted nor blocked. The count is
the app's own, not the carrier's, and the cap may be exceeded by whatever was being transferred
(a few MB).

## Conflicts and errors

When a file was changed in two places before the devices talked to each other, both versions are
kept: the most recent under the file's name, the other as a conflict copy. The folder's details
show each conflict, with the size, the date and the device of each version, and three choices:
keep **le fichier** (the file), **la copie** (the copy) or **les deux** (both; the copy then
loses its conflict marker). The discarded version goes to the folder's trash (`.hlekkr/trash/`),
never deleted.

The same screen lists the files in error (name refused by the phone, permissions, storage
full…), with the message and since when. A name with `" * : < > ? \ |`, allowed on Linux, cannot
exist on the phone's storage: rename the file on the other device. The screen also shows the
mass deletions awaiting your confirmation. On the home screen, a problem tied to a folder has an
**Ouvrir le dossier** (Open the folder) button, and the recovery sheet to print a **Créer la
fiche** (Create the sheet) button. Pausing the folder is in its ⋮ menu; **Arrêter la
synchronisation** (Stop syncing), with confirmation, is also at the bottom of the folder screen:
the folder leaves this phone only, its files stay here and on the other devices.

## Knowing what is backed up

The folder's details list, under **Partagé avec** (Shared with), the devices it is shared with:
their trust level and their last connection, as in the device list. A device's cross stops
sharing the folder with it, after confirmation: it keeps the files it already has, but no longer
receives anything of this folder from this phone. If another device also shares it with that
device, you have to remove it there as well. **Partager avec un appareil** (Share with a device)
adds one to the list.

On the home screen, or in **Tout voir →**, tapping a device opens its page: full identifier to
copy, known addresses, folders this phone shares with it (the cross stops sharing one,
**Partager un dossier** (Share a folder) adds one), and **Retirer du groupe** (Remove from the
group). This removal, confirmed first, applies to the whole group: all your devices forget it,
and it will have to be paired again to take it back.

The folder's details show for each photo "Sauvegardée sur N appareils" (Backed up on N devices),
stating how many are untrusted nodes (they keep an encrypted copy, useful with the recovery
sheet). The **Sauvegarde** (Backup) summary, a bar and its legend, counts the photos:

- on at least one trusted device;
- on untrusted nodes only;
- **nulle part ailleurs** (nowhere else): those exist only on this phone.

A device counts when it has announced having exactly this content: a copy being transferred does
not count yet, and a copy already received counts even if the device is off.

## Recovery sheet

**Réglages**, **Fiche de secours** (Recovery sheet): **Créer la fiche** displays the sheet for
the folders kept by an untrusted node (text and QR code), to print and store offline;
screenshots are blocked on this screen. **Restaurer depuis une fiche** (Restore from a sheet;
also offered on the home screen of a phone not yet linked to anything) scans or pastes a sheet,
then restores each folder into an empty subfolder.
See `docs/UNTRUSTED-NODE.md`.

## Licenses

**Réglages**, **Licences** (Licenses): the license of the app (MIT) and those of the components
it contains, Go core and Android libraries, with their texts.

## What the app does not do

- Receive live, without the "Rester connecté" option: a change made elsewhere arrives at the
  next wake-up, not within the second, unless the app is open ("Synchroniser maintenant": sync
  now).
- Be reached while it sleeps, without that option: the phone finds the others and announces
  itself as long as it is open or syncing, not between two wake-ups.
- The phone's secrets (device key, folder keys) are encrypted with an Android Keystore key,
  specific to the app and not exportable (`docs/CRYPTO.md` §1). Uninstalling the app erases
  them: the device will have to be paired again.
- Nothing of the app is backed up by Android, or copied to a new phone during a data transfer
  (D44): on a new phone, install the app and pair it as a new device; the folders come back from
  the devices they are shared with.
