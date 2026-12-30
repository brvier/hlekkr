#!/bin/sh
# notes.sh VERSION: prints the section of CHANGELOG.md for VERSION, as the
# notes of its GitHub release. Fails when the release was not prepared: no
# section, another version in the package, or the versionCode of the release
# before. Needs the tags of the earlier releases.
set -eu
version="$1"
pkgver="$(sed -n 's/^pkgver=//p' packaging/arch/PKGBUILD)"
if [ "$pkgver" != "$version" ]; then
	echo "tag v$version, but packaging/arch/PKGBUILD says $pkgver" >&2
	exit 1
fi

# An application is an update for a phone when its versionCode is greater,
# whatever its name says (D59). The tag of this version may exist or not.
gradle=android/app/build.gradle.kts
version_code() { sed -n 's/^ *versionCode = \([0-9]*\)$/\1/p'; }
release="$(git rev-parse -q --verify "v$version^{commit}" || git rev-parse HEAD)"
if ! previous="$(git describe --tags --abbrev=0 --match 'v*' --exclude "v$version" "$release")"; then
	echo "no tag before v$version: is the clone shallow?" >&2
	exit 1
fi
code="$(version_code < "$gradle")"
before="$(git show "$previous:$gradle" | version_code)"
if [ -z "$code" ] || [ -z "$before" ] || [ "$code" -le "$before" ]; then
	echo "$gradle: versionCode is '$code', and '$before' in $previous: no phone would take $version for an update" >&2
	exit 1
fi

notes="$(awk -v v="$version" '
	index($0, "## [" v "]") == 1 { on = 1; next }
	on && /^## \[/ { exit }
	on' CHANGELOG.md)"
if [ -z "$notes" ]; then
	echo "CHANGELOG.md has no section for $version" >&2
	exit 1
fi
printf '%s\n' "$notes"
