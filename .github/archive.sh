#!/bin/sh
# archive.sh VERSION DIR: packs the binaries built by `make build
# build-arm64` into DIR/hlekkr-VERSION-linux-ARCH.tar.gz, with the license
# texts and the systemd unit.
set -eu
version="$1"
out="$2"
for arch in amd64 arm64; do
	bin=bin
	[ "$arch" = arm64 ] && bin=bin/linux-arm64
	name="hlekkr-$version-linux-$arch"
	mkdir -p "$out/$name"
	cp "$bin/hlekkrd" "$bin/hlekkrctl" LICENSE NOTICES README.md packaging/hlekkrd.service "$out/$name/"
	tar -C "$out" -czf "$out/$name.tar.gz" "$name"
	rm -r "$out/$name"
done
