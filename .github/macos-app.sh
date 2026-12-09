#!/bin/sh
# macos-app.sh VERSION DIR PICTURES: on a Mac, builds the desktop application
# with the Qt that QT names (qt-macos.sh), puts Qt and the licenses inside
# it, signs it as nobody and writes DIR/hlekkr-VERSION-macos.dmg (D58). Then
# checks on that disk image what only a Mac shows:
#   - every program in it is for both kinds of Mac, and needs nothing but
#     the application and the system: Qt's own directory is moved away;
#   - the system accepts its signature and reads its properties;
#   - opened as the Finder opens it, next to a daemon of its own, it finds
#     that daemon where both look on their own, shows a window, and writes
#     no QML error.
# Pictures of that window and of the screen go to PICTURES when the system
# lets them be taken: nobody is there to look at the screen. The screen shows
# what the system asks a person: "Allow hlekkrd to find devices on local
# networks?", which nobody answers there.
set -eu
version="$1"
out="$2"
pictures="$3"
: "${QT:?the directory of the Qt to build with (qt-macos.sh)}"
root="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
name=Hlekkr
identifier=fr.rvier.hlekkr
app="$root/desktop/build/$name.app"
mkdir -p "$out" "$pictures"
dmg="$(cd "$out" && pwd)/hlekkr-$version-macos.dmg"
# Short: the daemon's socket is under it, and a socket's path has 104 bytes.
work="$(mktemp -d /tmp/app.XXXXXX)"
mount="$work/mount"
daemon=
opened=

finish() {
	status=$?
	for log in daemon app; do
		echo "--- $log.log"
		cat "$work/$log.log" 2> /dev/null || echo "(none)"
	done
	[ -z "$opened" ] || kill "$opened" 2> /dev/null || true
	[ -z "$daemon" ] || kill "$daemon" 2> /dev/null || true
	hdiutil detach "$mount" -force > /dev/null 2>&1 || true
	[ ! -d "$QT.away" ] || mv "$QT.away" "$QT"
	exit "$status"
}
trap finish EXIT

fail() {
	echo "FAILED: $*" >&2
	exit 1
}

# within SECONDS COMMAND...: tries the command every second until it passes.
within() {
	left="$1"
	shift
	until "$@" > /dev/null 2>&1; do
		left=$((left - 1))
		[ "$left" -gt 0 ] || return 1
		sleep 1
	done
}

echo "--- build"
rm -rf "$app"
VERSION="$version" QMAKE="$QT/bin/qmake" "$root/desktop/bin/build"
[ -x "$app/Contents/MacOS/$name" ] || fail "no application bundle"

echo "--- Qt and the licenses inside"
"$QT/bin/macdeployqt" "$app" -qmldir="$root/desktop/src" -verbose=1 2>&1 | tee "$work/deploy.log"
if grep -q 'Cannot resolve rpath' "$work/deploy.log"; then
	fail "a part of Qt that the application needs is not in $QT"
fi
# The database drivers come along with Qt's plugins, and want libraries no
# Mac has: the application stores nothing in a database.
rm -rf "$app/Contents/PlugIns/sqldrivers"
ls "$app/Contents/Frameworks"
find "$app/Contents/PlugIns" -type f | sed "s|$app/Contents/||"
qtversion="$("$QT/bin/qmake" -query QT_VERSION)"
licenses="$app/Contents/Resources/licenses"
mkdir -p "$licenses"
cp "$root/LICENSE" "$licenses/LICENSE.txt"
cp "$root/desktop/THIRD-PARTY.md" "$root/packaging/macos/licenses/"*.txt "$licenses/"
sed -e "s|@QT_VERSION@|$qtversion|g" -e "s|@QT_MINOR@|${qtversion%.*}|g" -e "s|@APP@|$name.app|g" \
	"$root/packaging/macos/licenses/QT.md" > "$licenses/QT.md"
# What the Qt Project says of each of its modules, the code of others in
# them and its license included.
mkdir "$licenses/sbom"
cp "$QT/sbom/"*-"$qtversion.spdx" "$licenses/sbom/"
ls -lR "$licenses"

echo "--- signature"
codesign --force --deep --sign - "$app"

echo "--- disk image"
stage="$work/stage"
mkdir "$stage"
ditto "$app" "$stage/$name.app"
ln -s /Applications "$stage/Applications"
ln -s "$name.app/Contents/Resources/licenses" "$stage/Licenses"
rm -f "$dmg"
# hdiutil now and then finds the image busy: Spotlight looks at it.
attempt=1
until hdiutil create -volname "$name" -srcfolder "$stage" -format UDZO -ov "$dmg"; do
	attempt=$((attempt + 1))
	[ "$attempt" -le 5 ] || fail "the disk image was not written"
	sleep 2
done
hdiutil verify "$dmg"
ls -l "$dmg"
mkdir "$mount"
hdiutil attach -nobrowse -readonly -mountpoint "$mount" "$dmg"
ls -l "$mount"
app="$mount/$name.app"
[ -f "$mount/Licenses/QT.md" ] || fail "the licenses are not on the disk image"

echo "--- both kinds of Mac, nothing from outside"
find "$app" -type f > "$work/files"
programs=0
while read -r file; do
	case "$(file -b "$file")" in
	Mach-O*) ;;
	*) continue ;;
	esac
	programs=$((programs + 1))
	archs=" $(lipo -archs "$file") "
	case "$archs" in
	*" arm64 "*) ;;
	*) fail "$file is not for arm64:$archs" ;;
	esac
	case "$archs" in
	*" x86_64 "*) ;;
	*) fail "$file is not for x86_64:$archs" ;;
	esac
	otool -L "$file" | sed -n 's/^[[:space:]]\{1,\}\(.*\) (compatibility.*$/\1/p' | sort -u > "$work/needs"
	outside="$(grep -v -E '^(@rpath|@executable_path|@loader_path|/usr/lib|/System/Library)/' "$work/needs" || true)"
	[ -z "$outside" ] || fail "$file needs $outside"
	# What it takes from Qt is in the application.
	for need in $(sed -n 's|^@rpath/||p' "$work/needs"); do
		[ -e "$app/Contents/Frameworks/$need" ] || fail "$file needs $need, which is not in the application"
	done
done < "$work/files"
echo "$programs programs"
[ "$programs" -gt 10 ] || fail "Qt is not in the application"
du -sh "$app"

echo "--- signature and properties"
codesign --verify --deep --strict --verbose=2 "$app"
# Said for the record: the system trusts no application signed by nobody.
spctl --assess --type execute --verbose=2 "$app" || true
plist="$app/Contents/Info.plist"
plutil -lint "$plist"
plutil -p "$plist"
property() { /usr/libexec/PlistBuddy -c "Print :$1" "$plist"; }
[ "$(property CFBundleIdentifier)" = "$identifier" ] || fail "wrong identifier"
[ "$(property CFBundleExecutable)" = "$name" ] || fail "wrong executable"
property CFBundleShortVersionString | grep -q -E '^[0-9]+\.[0-9]+\.[0-9]+$' || fail "the version is not three numbers"
property LSMinimumSystemVersion | grep -q -E '^[0-9]+(\.[0-9]+)+$' || fail "no oldest macOS"
[ -f "$app/Contents/Resources/$(property CFBundleIconFile)" ] || fail "no icon"
# The icon file is drawn on Linux (docs/img/icon.py): the system reads it.
iconutil --convert iconset --output "$work/icon.iconset" "$app/Contents/Resources/$(property CFBundleIconFile)"
ls "$work/icon.iconset"
drawn="$(ls "$work/icon.iconset" | wc -l)"
[ "$((drawn))" -ge 8 ] || fail "the system does not read every picture of the icon"
cp "$work/icon.iconset/icon_256x256.png" "$pictures/macos-icon.png" 2> /dev/null || true
vtool -show-build "$app/Contents/MacOS/$name" | grep -E 'architecture|minos'

echo "--- alone: Qt's directory is moved away"
mv "$QT" "$QT.away"
"$app/Contents/MacOS/$name" --version | tee "$work/version"
grep -q -F "$version" "$work/version" || fail "the application does not say its version"
# The Intel half, through Rosetta when the machine has it.
if arch -x86_64 /usr/bin/true 2> /dev/null; then
	arch -x86_64 "$app/Contents/MacOS/$name" --version | grep -F "$version"
else
	echo "no Rosetta here: the Intel half is not run"
fi

echo "--- a daemon of its own"
# Both find the socket from XDG_STATE_HOME, as they do from the home
# directory of a person.
export XDG_STATE_HOME="$work/state" XDG_CONFIG_HOME="$work/config"
unset XDG_RUNTIME_DIR
"$root/bin/macos/hlekkrd" > "$work/daemon.log" 2>&1 &
daemon=$!
ctl="$root/bin/macos/hlekkrctl"
within 30 "$ctl" status || fail "the daemon does not answer"
mkdir "$work/Documents"
echo "notes" > "$work/Documents/notes.txt"
echo "list" > "$work/Documents/list.txt"
"$ctl" folder add documents "$work/Documents"
scanned() { "$ctl" --json folder documents | tr -d ' \n' | grep -q '"localFiles":2[,}]'; }
within 30 scanned || fail "the daemon did not scan the folder"

echo "--- opened as the Finder opens it, in French"
# The language is the one the system gives the application: French for a
# person who asked for it, here through the application's own preferences.
defaults write "$identifier" AppleLanguages -array fr
open -n --env "XDG_STATE_HOME=$XDG_STATE_HOME" --env QT_FORCE_STDERR_LOGGING=1 \
	--stdout "$work/app.log" --stderr "$work/app.log" "$app"
running() { pgrep -x "$name"; }
within 30 running || fail "the application did not start"
opened="$(running | head -1)"

# Its windows, as the system lists them: number, width, height.
cat > "$work/windows.swift" <<'SWIFT'
import CoreGraphics
import Foundation

let owner = Int(CommandLine.arguments[1]) ?? -1
let options: CGWindowListOption = [.optionOnScreenOnly, .excludeDesktopElements]
let windows = CGWindowListCopyWindowInfo(options, kCGNullWindowID) as? [[String: Any]] ?? []
for window in windows {
    guard (window[kCGWindowOwnerPID as String] as? Int) == owner,
          (window[kCGWindowLayer as String] as? Int) == 0,
          let number = window[kCGWindowNumber as String] as? Int,
          let bounds = window[kCGWindowBounds as String] as? [String: Any],
          let width = bounds["Width"] as? Double,
          let height = bounds["Height"] as? Double
    else { continue }
    print(number, Int(width), Int(height))
}
SWIFT
swiftc -o "$work/windows" "$work/windows.swift"
shown() { "$work/windows" "$opened" | grep -q .; }
within 30 shown || fail "the application shows no window"
"$work/windows" "$opened"
# Time to ask the daemon and to draw what it answers.
sleep 6
kill -0 "$opened" 2> /dev/null || fail "the application did not stay open"
number="$("$work/windows" "$opened" | head -1 | cut -d ' ' -f 1)"
screencapture -x -o -l"$number" "$pictures/macos-window.png" || echo "no picture of the window"
screencapture -x "$pictures/macos-screen.png" || echo "no picture of the screen"
kill "$opened"
gone() { ! kill -0 "$opened" 2> /dev/null; }
within 15 gone || fail "the application did not close"
opened=
if grep -E 'qrc:/|is not installed|failed to load' "$work/app.log"; then
	fail "the application wrote QML errors"
fi

echo "--- all good"
