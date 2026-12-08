#!/bin/sh
# notes.sh VERSION: prints the section of CHANGELOG.md for VERSION, as the
# notes of its GitHub release. Fails when the release was not prepared: no
# section, or another version in the package.
set -eu
version="$1"
pkgver="$(sed -n 's/^pkgver=//p' packaging/arch/PKGBUILD)"
if [ "$pkgver" != "$version" ]; then
	echo "tag v$version, but packaging/arch/PKGBUILD says $pkgver" >&2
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
