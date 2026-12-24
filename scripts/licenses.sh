#!/bin/sh
# Prints the licence texts of everything that is compiled into Gocker, for all four systems.
# The release puts them next to the programs: scripts/licenses.sh > THIRD_PARTY_LICENSES.txt
set -eu
cd "$(dirname "$0")/.."
root=$(go env GOROOT)
[ -f "$root/LICENSE" ] || root=$(dirname "$root") # Homebrew keeps it one folder higher
echo "Gocker contains the work of other people. Thank you! These are their licences."
{
	echo "Go $(go env GOVERSION) $root"
	for os in linux darwin windows freebsd; do
		GOOS=$os CGO_ENABLED=0 go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/gocker
	done | sort -u
} | while read -r name version dir; do
	found=
	for f in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
		[ -f "$f" ] || continue
		found=1
		printf '\n\n======== %s %s, %s ========\n\n' "$name" "$version" "$(basename "$f")"
		cat "$f"
	done
	if [ -z "$found" ]; then
		echo "no licence file for $name" >&2
		exit 1
	fi
done
for f in web/static/assets/vendor/*/LICENSE; do # what the pages are made of
	printf '\n\n======== %s ========\n\n' "$(basename "$(dirname "$f")")"
	cat "$f"
done
