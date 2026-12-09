#!/bin/sh
# macos-check.sh ARCHIVE: on a Mac nobody uses (the CI's), installs the
# archive as README.md tells to, lets launchd start the daemon, and checks
# what only a running Mac shows:
#   - the daemon answers the CLI on the socket both find on their own;
#   - it sees a new file without being asked to rescan;
#   - launchd starts it again when it is killed;
#   - the terminal interface opens and closes.
# The daemon's log is printed whatever happens, and the agent removed.
set -eu
archive="$1"
label=fr.rvier.hlekkrd
domain="gui/$(id -u)"
agent="$HOME/Library/LaunchAgents/$label.plist"
log="$HOME/Library/Logs/hlekkrd.log"

finish() {
	status=$?
	echo "--- $log"
	cat "$log" 2> /dev/null || echo "(no log)"
	launchctl bootout "$domain/$label" 2> /dev/null || true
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

work="$(mktemp -d)"
tar -C "$work" -xzf "$archive"
cd "$work"/hlekkr-*-macos

echo "--- install (README.md, macOS)"
sudo mkdir -p /usr/local/bin
sudo install -m 755 hlekkrd hlekkrctl /usr/local/bin/
mkdir -p ~/Library/LaunchAgents ~/Library/Logs
sed "s|@HOME@|$HOME|" "$label.plist" > "$agent"
plutil -lint "$agent"
launchctl bootstrap "$domain" "$agent"

echo "--- the daemon answers"
within 30 hlekkrctl status || fail "the daemon does not answer the CLI"
hlekkrctl status
[ -S "$HOME/.local/state/hlekkr/hlekkr.sock" ] || fail "the socket is not in the state directory"

echo "--- a new file is seen without a rescan"
# A path with a symbolic link in it (/var), as the system's temporary
# directories are: the events name the folder otherwise.
folder="$work/folder"
mkdir "$folder"
hlekkrctl folder add ci "$folder"
status() { hlekkrctl --json folder ci | tr -d ' \n'; }
scanned() { status | grep -q '"lastScan"'; }
files() { status | grep -q "\"localFiles\":$1[,}]"; }
within 30 scanned || fail "the folder was not scanned"
files 0 || fail "the new folder is not empty: $(status)"
echo one > "$folder/one.txt"
within 30 files 1 || fail "a new file was not seen: $(status)"
mkdir "$folder/sub"
echo two > "$folder/sub/two.txt"
within 30 files 2 || fail "a file in a new directory was not seen: $(status)"
if hlekkrctl --json events | grep -q watch-error; then
	fail "the daemon reports that it cannot watch the folder"
fi

echo "--- launchd starts the daemon again"
pid() { launchctl print "$domain/$label" | awk '$1 == "pid" { print $3 }'; }
before="$(pid)"
[ -n "$before" ] || fail "launchd does not know the daemon's process"
kill -9 "$before"
again() { now="$(pid)" && [ -n "$now" ] && [ "$now" != "$before" ] && hlekkrctl status; }
within 60 again || fail "the daemon was not started again"

echo "--- the terminal interface"
# script gives it a terminal; q leaves the interface.
(printf q | script -q /dev/null hlekkrctl ui > "$work/ui.out" 2>&1) &
ui=$!
left=20
while kill -0 "$ui" 2> /dev/null; do
	left=$((left - 1))
	if [ "$left" -le 0 ]; then
		kill "$ui" 2> /dev/null || true
		fail "the terminal interface did not close"
	fi
	sleep 1
done
wait "$ui" || fail "the terminal interface failed: $(cat "$work/ui.out")"
grep -q "$(printf '\033')\\[?1049h" "$work/ui.out" || fail "the terminal interface drew nothing"

echo "--- all good"
