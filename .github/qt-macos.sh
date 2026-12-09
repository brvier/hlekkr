#!/bin/sh
# qt-macos.sh DIR: on a Mac, puts into DIR the Qt that the desktop
# application is built with and carries (D58), and prints "qt=WHERE" for a
# workflow step's outputs: the directory whose bin/ holds qmake.
#
# These are the Qt Project's own builds, for both kinds of Mac, the ones its
# installer fetches. Their names and their SHA-256 are written here, as the
# Qt Project publishes them beside each archive: another version of Qt is a
# change to this file, and to nothing else.
set -eu
dir="$1"
version=6.12.1
build=6.12.1-0-202611180803
base=https://download.qt.io/online/qtsdkrepository/mac_x64/desktop/qt6_6121/qt6_6121/qt.qt6.6121.clang_64
suffix=MacOS-MacOS_26-Clang-MacOS-MacOS_26-X86_64-ARM64.7z

fail() {
	echo "FAILED: $*" >&2
	exit 1
}

mkdir -p "$dir"
cd "$dir"
while read -r module sum; do
	file="$build$module-$suffix"
	echo "--- $file" >&2
	curl -fsSL --retry 3 -o "$file" "$base/$file"
	echo "$sum  $file" | shasum -a 256 -c - >&2
	# The system's tar reads 7z archives; 7z is there for what it cannot.
	if ! tar -xf "$file" 2> /dev/null; then
		7z x -y "$file" > /dev/null || fail "cannot unpack $file"
	fi
	rm "$file"
done <<LIST
qtbase e62976c77ce878b1aa04eac204a5e77eafe08cba7aae7fbf545f00b7df12978c
qtdeclarative 08f53c1a370e2f86f9bc5f7c6b4987b385069f1573fc20555208b54040415106
qtsvg ea786535052c13deea2a54124572df363a5c29d4de0908995f13ce2130df3860
LIST

qmake="$(find "$dir" -type f -path '*/bin/qmake' | head -1)"
[ -n "$qmake" ] || fail "no qmake in the archives"
qt="$(cd "$(dirname "$qmake")/.." && pwd)"

[ "$("$qt/bin/qmake" -query QT_VERSION)" = "$version" ] || fail "not Qt $version: $("$qt/bin/qmake" -query QT_VERSION)"
prefix="$("$qt/bin/qmake" -query QT_INSTALL_PREFIX)"
[ "$(cd "$prefix" && pwd -P)" = "$(cd "$qt" && pwd -P)" ] || fail "qmake thinks Qt is in $prefix, not in $qt"
[ -x "$qt/bin/macdeployqt" ] || fail "no macdeployqt"
lipo -archs "$qt/lib/QtCore.framework/QtCore" >&2
echo "qt=$qt"
