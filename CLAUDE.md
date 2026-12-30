# Hlekkr

Read `SPEC.md` in full at the start of every session: it is the reference (phases, acceptance
criteria, working rules §0). Decisions made along the way: `docs/DECISIONS.md`. Cryptographic
construction: `docs/CRYPTO.md`, to be changed **before** the code it describes.

## Commands

- `make check`: `go vet` + `go test ./...` + tests of the panel (`node --test shell/tests/`, which
  also runs its QML tests where Qt 6 is installed; `make panel-test` runs those alone); must pass
  before every commit.
- `make e2e`: acceptance run with real daemons (`test/e2e`), `make e2e-big` with a 2 GiB file.
- `make dist`, then `makepkg -d` in `packaging/arch/`: Arch packages `hlekkr` and
  `hlekkr-desktop` (`-d` because Go comes from mise, not from pacman).
- Panel: `omarchy plugin validate shell/`; `/usr/lib/qt6/bin/qmllint` (the one in `/usr/bin` is
  the silent Qt 5 version).
- `make sim SEEDS=1000`: multi-node simulation bench. A failure prints the command that replays its
  seed. `go test ./sim -args -only=powercut,midpull` gives every scenario these traits, `-without=`
  leaves some out; those the engine is known to fail with are in the table `closed` of
  `sim/sim_test.go`.
- `make fuzz FUZZTIME=30s`: short fuzzing of every target.
- `make build`, `make build-arm64`: Linux binaries (amd64, arm64 without cgo).
- macOS (D57) is built and run by the CI only (`macos` job, `.github/macos-check.sh`):
  `make build-macos` needs a Mac (cgo for FSEvents, `lipo`, `codesign`). From Linux,
  `GOOS=darwin CGO_ENABLED=0 go vet ./...` checks everything but `core/node/watch_darwin.go`.
  The same job builds the desktop application's disk image (D58): `.github/qt-macos.sh` fetches
  the Qt it carries, `.github/macos-app.sh` builds, packs and checks it. Another Qt is a change to
  the first script: version, archive names, SHA-256.
- `make icon`: draws the icons again from `docs/img/icon.py`; the macOS one and the store's need
  `rsvg-convert` (librsvg).
- `make proto`: regenerates the protobuf code (`protoc` + `protoc-gen-go`).
- `make notices`: regenerates `NOTICES` (licenses of the linked Go modules) after a dependency
  change; a test checks it. A new Android library goes into `noticeRules` in
  `android/app/build.gradle.kts`, license checked.
- `make android-aar`, `make android-apk`: Go core as an AAR, then the debug APK.
  `make android-release`: the unsigned release APK, the one F-Droid builds (D59).
- `make desktop`, `make desktop-test`: the Qt Quick application (`desktop/`, Qt 6 and qmake) and
  its tests, which run without a display; `GRAB_DIR=dir make desktop-test` also saves a picture
  of each view (the README's `docs/img/bureau*.png` are `folder`, `pair-code` and `new-folder`).
  Not part of `make check`.
- `make site`: the website (`site/`, node, no dependency) into `site/dist`, one page per
  language from `site/src/index.html` and `site/i18n`; the name, the version and the pictures
  come from `core/brand`, `CHANGELOG.md` and `docs/img`. Its tests are part of `make check`.
  `make site-card` draws `site/src/card.png` again (needs Chromium) when the title changes.
  GitHub Pages serves it at `hlekkr.rvier.fr`: `.github/workflows/site.yml` publishes it after
  each release, and on demand with `gh workflow run site.yml` for a change in between.

## Environment

- Go via mise (1.27.x); `gomobile` and `gobind` installed in the same `bin`.
- Android: `ANDROID_HOME=~/Android/Sdk`, NDK 28.2, Gradle run with
  `JAVA_HOME=/opt/android-studio/jbr` (the system JDK is too recent for Gradle). `adb` is
  `~/Android/Sdk/platform-tools/adb`, not on the `PATH`.
- Emulator: AVD `hlekkr`, files in `~/.config/.android/avd` (`ANDROID_AVD_HOME`). Screenshots
  with `adb emu screenrecord screenshot <file>`: `screencap` fails with the software renderer.

## Conventions

- Code, identifiers, comments and documentation in English. Interface text (Android app, panel,
  `hlekkrctl` output) stays in French.
- Commits: one line, in English, with a Conventional Commits prefix (`feat(android): ...`,
  `fix(core): ...`). Releases: `release: vX.Y.Z`, tag `vX.Y.Z`, `CHANGELOG.md`, and the version
  in `android/app/build.gradle.kts`, `packaging/arch/PKGBUILD` and `shell/manifest.json`. Each
  release also says what it changes for the phone, in 500 characters at most, in
  `fastlane/metadata/android/{en-US,fr-FR}/changelogs/<versionCode>.txt` (`make check` fails
  without them).
- The project name is hard-coded only in `core/brand`.
- Cryptography: Go standard library only.
- Never delete or overwrite a user file outside the trash `.hlekkr/trash/`.
