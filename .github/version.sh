#!/bin/sh
# Prints "version=X" for a workflow step's outputs: the tag without its "v"
# on a release, what `git describe` says otherwise (as the Makefile does).
set -eu
if [ "${GITHUB_REF_TYPE:-}" = tag ]; then
	echo "version=${GITHUB_REF_NAME#v}"
else
	echo "version=$(git describe --tags --always)"
fi
