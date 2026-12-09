#!/bin/sh
# archive.sh VERSION DIR [linux|macos]: packs binaries into DIR, with the
# license texts and what starts the daemon with the session.
#   linux  those of `make build build-arm64`, with the systemd unit:
#          DIR/hlekkr-VERSION-linux-ARCH.tar.gz
#   macos  those of `make build-macos`, for both processors, with the
#          launchd agent: DIR/hlekkr-VERSION-macos.tar.gz
set -eu
version="$1"
out="$2"
os="${3:-linux}"

# pack NAME BINDIR SERVICE
pack() {
	mkdir -p "$out/$1"
	cp "$2/hlekkrd" "$2/hlekkrctl" LICENSE NOTICES README.md "$3" "$out/$1/"
	tar -C "$out" -czf "$out/$1.tar.gz" "$1"
	rm -r "$out/$1"
}

case "$os" in
linux)
	pack "hlekkr-$version-linux-amd64" bin packaging/hlekkrd.service
	pack "hlekkr-$version-linux-arm64" bin/linux-arm64 packaging/hlekkrd.service
	;;
macos)
	pack "hlekkr-$version-macos" bin/macos packaging/macos/fr.rvier.hlekkrd.plist
	;;
*)
	echo "archive.sh: unknown system: $os" >&2
	exit 2
	;;
esac
