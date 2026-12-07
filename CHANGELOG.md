# Changelog

All notable changes to this project are documented in this file. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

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
