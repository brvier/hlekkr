# Changelog

All notable changes to this project are documented in this file. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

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
