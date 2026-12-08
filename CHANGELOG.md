# Changelog

All notable changes to this project are documented in this file. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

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
