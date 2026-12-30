# Changelog

All notable changes to this project are documented in this file. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

Update every device: one left at 0.14.4 keeps the defects below, and passes some of them on. Have the
disks of the folders mounted, then restart the daemon after the update. Things to look at then: a folder that holds the files of the device
itself, or that has an exclusion pattern that cannot be used, stops with an error that says what to
do. Nothing is deleted from the trash for seven days.

### Added
- Count the files of a folder that no other device has, and what each absent device still has to
  receive; warn when they have waited for more than `waiting_peer_hours` (core)
- Report what went unnoticed: a folder shared on one side only or left in clear on an untrusted
  node, a folder without its key, clocks that differ, changes that are not all seen as they happen,
  files that the disk no longer gives back, a setting that cannot be used, a configuration that is
  gone, a new identity, a state file set aside (core)
- Warn as long as no node has received the last recovery sheet, which would open nothing (core)
- Take back a vault removed on an untrusted node, with `hlekkrctl folder add ID`, in the terminal
  interface or on a phone (ctl, tui, android)
- Write a recovery sheet to a new private file with `hlekkrctl recovery-sheet --output FILE`, and
  read a pairing string from the standard input with `pair -` and `adopt -` (ctl)
- List the files of a folder by date, or only those that no other device has (api, android)
- Tell how many changes made in a receive-only folder are not sent, on the computer as on the phone
  (ctl, tui, shell, desktop)
- Tell the version of the API in `GET /status`; the programs say to restart a daemon left running by
  an update (api)
- Write a default `config.toml` at the first start (daemon)
- Tell the phone's gallery of the files received, replaced and deleted, and print the recovery sheet
  from the phone itself (android)
- Say in the permissions that Android stops an app left unopened for months, photo backup included,
  and lead to the setting that prevents it (android)

### Changed
- Refuse a folder that holds the configuration, the state or the socket of this device, such as the
  whole home directory. One that is already configured stops with an error; the others go on
  (config)
- Stop a folder whose exclusion pattern cannot be used (`!x`, `{a,b}`, `# x`, a backslash before an
  ordinary character) until it is corrected: it excluded nothing. A pattern without `/` excludes the
  name anywhere, a directory with all it holds; adding or removing one never deletes anything
  elsewhere (engine)
- Leave out of the synchronization, on every system, what macOS keeps in folders (`.DS_Store`, `._*`
  and the like): a file named so that was synchronized stays where it is, and is not sent any more
  (engine)
- Ask for a confirmation before more than 500 deletions within an hour, more than half of a folder
  when that makes three or more, or all of it. A confirmation is for the number shown, once. A file
  that was only moved or renamed is no deletion (engine)
- Never change the trust of a known device, nor bring a removed one back, with `hlekkrctl device
  add`: remove it, then pair it again (core)
- Let a removed device come back with a new pairing code, and a code used between two paired devices
  share its folders (core)
- Put out both of two devices that revoke each other, until one of them is paired again; let an
  untrusted node neither remove a device nor vouch for one, nor show a `pair` code (core)
- Add a check to the recovery sheet: one wrong character is put right and told, more are refused.
  The sheets of 0.14.4 still open. A sheet can be used again; two folders of the same name are both
  restored (core)
- Keep what is changed in a receive-only folder on this device alone, as a conflict copy beside the
  newer version (engine)
- Give what comes without permissions 0644, or 0755 for a directory, whatever the umask, and keep
  the most closed permissions of a directory that two devices have (engine)
- Count the retention of the trash in days that the device was on: a wrong clock empties nothing
  (engine)
- Keep a `config.toml` edited while the daemon runs, and refuse every other change until the daemon
  is restarted (config)
- Keep the state directory private, and the socket of the local API in it, no longer in `/tmp`, when
  there is no `XDG_RUNTIME_DIR` (daemon)
- Refuse the arguments and options that a command would ignore, and fail when the output could not
  be written (ctl)
- Answer every request in JSON, with `[]` for a list without elements, and apply none of a request
  that is refused, except for a restoration stopped halfway: the folders already added stay (api)
- Number the events on after a restart, and tell a reader which ones it missed (api)
- Name the first fifty files in error and the first fifty conflicts of a folder, then count the
  others (core)
- Cancel a pairing code once it is out of sight (desktop, shell, tui)
- Ask before a recovery sheet that was not printed goes away (desktop, android)
- Tell the notifications of one kind together, and tell again one that could not be shown (daemon)
- Give the folders restored on a phone the limit of a new one, 25 MB per file on mobile data
  (android)

### Fixed
- A recovery sheet copied with a wrong character emptied the vault of the node, and a restoration
  during the renewal of a key lost the files not sent again yet: a node forgets a key only once
  every entry was found again under the new one (core)
- After a power cut, or from a restored backup, a device passed its old files for new ones: nothing
  is announced before the disk has it, version counters are named after the device and its index,
  and an index that went back in time is renewed, that of a node too (engine, index, vault)
- An old copy could win over the newer version that the same device had written, and a content the
  user came back to was put aside as an old one (engine)
- A file saved while it was being replaced, or created under a name being received, was lost without
  a copy in the trash; choosing between two versions could take away what had just been saved
  (engine)
- A pattern taken off the exclusions deleted elsewhere what had been deleted here meanwhile, and
  what the others had changed in between never came (engine)
- What the other devices had in a directory excluded here was received, then deleted from them
  (engine)
- A folder taken out of `config.toml`, then put back, deleted elsewhere what had been deleted here
  meanwhile (core)
- An empty mount point, or another disk, could be taken for the folder: its root is known by a
  token. A disk mounted inside a folder no longer counts as deleted when it is away (engine)
- A folder whose disk had been away was no longer watched until the daemon was restarted: its
  changes waited for the hourly scan (core)
- A file created under a name deleted elsewhere before this device joined was deleted here (engine)
- A directory and a file of the same name, a directory changed on one device and deleted on the
  other, or a conflict over a file with a very long name, stayed in error for good (engine)
- The permissions and dates of a phone, or of a FAT, exFAT or NTFS disk, replaced those of the other
  devices; a date before 1677 or after 2262 became an arbitrary one (engine)
- Files whose accented name is decomposed, as applications on a Mac often write them, stayed on the
  Mac (core)
- What a long reception had put in place was recorded late, a scan told the others nothing before
  its end, and both kept the changes made here waiting (engine)
- On a full disk, a file that was moved lost its old name before the new one was there; a reception
  took the disk to its last byte (engine)
- What a disk had refused to write was put in place as zeros at the next attempt (engine)
- A private directory could be made with ordinary permissions, which then opened it to everyone on
  its own device too (engine)
- The files of a directory protected from writing were never received, and a file that cannot be
  read had the folder scanned in a loop (engine)
- A full disk, a damaged index or a folder that could not be opened went unseen: they are shown, and
  tried again. A path of the state directory with `#`, `?` or `%` opened another index (core)
- A disk that does not answer (network share, stuck mount) held up the daemon and the other folders
  (core)
- An index update lost on the way was never sent again; an index put back from a copy was never
  noticed (model)
- On a slow link, the blocks of a large file were given up and asked for again, without end (core)
- A first backup to an untrusted node that was often cut began again at the same file, without end
  (core)
- A device that no longer had a folder went on counting as a copy of its files (core)
- A folder was shown synchronizing, then stuck, for files that only an absent device has (core)
- An untrusted node kept showing blocks that its disk had lost, waited for ever for files excluded
  since, and took back a vault that had just been removed there; it records small files three times
  faster (vault)
- Declaring an untrusted node again made it trusted, and gave it the folder keys (core)
- A removed device stayed connected until the removal was written, could come back by itself, or
  never came back once paired again, depending on the order of the revocations; a device adopted
  again as an untrusted node could stay trusted elsewhere (core)
- A folder key was used before it was saved; a device removed from the group is now followed by a
  warning for each folder whose current key it has, shared with it or not, until that key is renewed
  (core)
- A file too large for one entry of the index (about 400 GiB between trusted devices, 140 GiB on an
  untrusted node) stopped every exchange with the devices of its folder: it is shown in error, alone
  (core)
- A malformed message, an entry too large or a name that is not UTF-8 stopped the daemon or the app
  (protocol, engine, mobile)
- The dead connections of a network left behind, or of a sleep, held the synchronization for minutes
  (core)
- A hub could be said to be unreachable while a device had been connected from outside for more than
  an hour, and a dynamic DNS command that hung kept the daemon from stopping (core)
- What is excluded had the folder scanned again at each of its changes, and a file that takes long
  to be written was read again from its start every two seconds (core, engine)
- What is typed in a form was lost when the daemon refused it, and a daemon that does not answer
  looked stopped, or up to date (desktop, shell, tui)
- A name sent by another device could act on the terminal, or have the window and the panel fetch an
  address (desktop, shell, tui, ctl)
- A text pasted in the terminal interface acted as a series of commands (tui)
- The recovery sheet was printed cut at the end of the page (desktop)
- Without access to all files, Android hides those of the other apps, which counted as deleted
  (android)
- A background synchronization went on for nothing, or stopped with files left to send; a photo
  taken while the app is stopped leaves within seconds (android)
- A folder whose name Android refuses, such as one with a colon, could be neither accepted nor
  restored on a phone (android)
- The app did not start when its port was taken, in a work profile for instance (android)
- Turning the phone emptied a form and cancelled the pairing code on show (android)
- Under a VPN, a phone gave an address that nobody could call, and took a Wi-Fi for mobile data
  (android)
- The daemon did not start when its socket could not be made, nor with a blank `-notify-command`
  (daemon)
- With tens of thousands of files that only an absent device has, each reception looked for all of
  them again before what a connected device had just sent (engine)
- Once its cap of mobile data was reached, a phone sent its list of problems again every minute, and
  a paused folder was in error while its disk was away (core)
- A conflict settled by keeping the copy, while the other device went on with the file, lost the
  version that had been chosen (engine)
- A damaged entry among the temporary files stopped its folder (engine)
- A directory that two devices kept while two others replaced it was sent back and forth without end
  (engine)
- A lost device could not be removed after a restoration from a recovery sheet: its full identifier
  is now enough (core, ctl)
- A clock that had been ahead hid for as long that a device was absent, and a month that went back
  started the count of mobile data again (core)
- Removing a device on a computer that is itself out of the group, or on an untrusted node, was said
  to reach the other devices (ctl, tui, shell, desktop)
- `hlekkrctl status` offered to keep the original of a conflict without saying that only the copy is
  left (ctl)
- The nodes of a recovery sheet had no name after a restoration, and a sheet made while no node was
  connected did not say so (core, desktop, android)
- A computer whose clock had been late refused, once it was right, what the others changed under the
  replaced key of a folder, without the seven days it leaves them (core)
- A recovery sheet copied from all the pages of a PDF was refused as badly copied (core)
- The panel, the window, the terminal and the phone offered to keep the original of a conflict that
  had been deleted since; an original still on its way was said to be deleted (shell, desktop, tui,
  android)
- On a phone held sideways, long dialogs could not be scrolled to their last choices (android)
- Common refusals (no network, folder, recovery sheet) were shown in English on the phone (android)
- With 0.14.4, the directory that a disk is mounted on could be taken for the folder, and what it
  lacked deleted elsewhere: the first start after the update knows the folder by the change times of
  its files, and stops in doubt (engine)
- A `chmod` in a receive-only folder made the others count one copy less of its files (engine)
- The index of a folder grew at each renewal of its key, for good (core)

## [0.14.4] - 2026-12-26

### Fixed
- Refuse a name that differs from a neighbour only by case only where the filesystem folds case,
  and check it there before anything is done: Linux devices receive both names (core)

## [0.14.3] - 2026-12-17

### Changed
- Read the index a page at a time during a scan and for the folder summaries, instead of loading
  it whole: a folder of 725,000 files took 1 GB of memory, now 30 MB (core)

## [0.14.2] - 2026-12-15

### Fixed
- A device is absent only when no trusted device has seen it, so that two devices linked by a
  third are not absent to each other (core)

## [0.14.1] - 2026-12-11

### Fixed
- Replace a version by one made from its content, without a conflict copy (core)
- Read again a file of unchanged size and date when its change time has moved (core)

## [0.14.0] - 2026-12-10

### Added
- Create and print the recovery sheet from its warning, in the terminal interface, the desktop
  application and the panel
- Choose a folder's place in a browser of the phone's storage, when accepting or creating a
  folder (android)

## [0.13.0] - 2026-12-10

### Added
- The product website, one static page per language built from the repository (site)
- Build the daemon and the CLI for macOS in the CI, with file change notification through
  FSEvents and a launchd agent (macos)
- Build the desktop application for macOS in the CI, as a disk image that carries Qt (macos)
- Prepare the publication on F-Droid, with the app's page, the unsigned release build and a
  draft of the recipe (android)

### Changed
- Publish the website on GitHub Pages after each release and on demand, with a page for missing
  addresses (ci)
- Record that the APK published by F-Droid carries F-Droid's signature (android)

### Fixed
- Count a block received as progress and start the stall delay when something appears: a large
  file is no longer reported stalled while it arrives (core)

## [0.12.0] - 2026-12-08

### Added
- A Qt Quick window on the daemon's folders, devices and problems (desktop)
- Create a folder, pair with a code, adopt a device, join another device's group (desktop)
- A tour of four pages at first use, opened again from the settings (android)

### Changed
- Package the window as `hlekkr-desktop` with its launcher entry (desktop)
- Check every push, build the Linux binaries, the Arch packages and the APK, publish a release
  on a version tag (ci)
- Show the desktop application, the panel and the Android app in the README, in a group where
  all is well

### Fixed
- Build the Arch packages and the APK from a fresh clone (build)

## [0.11.0] - 2026-12-07

### Added
- A chain of three links in the icon and the logo (android)
- Light stone and a less yellow light theme (android)
- Redraw the icon as the rune stone of the site's style (android)

### Changed
- Translate the documentation to English, with English file names
- Write the project instructions in English

### Fixed
- Void the statements of revoked devices, expire superseded vault keys, limit restored devices
  to their sheet (core). The rules of group statements changed: update every device of a group
  before pairing or revoking one
- A file gone during the scan is not an error, ignore media store temporaries (core)
