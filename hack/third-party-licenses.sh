#!/bin/sh
# Copy the license files of every module linked into the plugin binary into
# third_party/licenses/<module path>/, so release archives carry the notices
# that BSD, MIT and Apache licenses require for binary redistribution.
#
# Usage: hack/third-party-licenses.sh [output dir]
set -eu

out=${1:-third_party/licenses}
rm -rf "$out"
mkdir -p "$out"

# The Go standard library and runtime are linked into every binary.
mkdir -p "$out/go.dev"
cp "$(go env GOROOT)/LICENSE" "$out/go.dev/LICENSE"

self=$(go list -m)
go list -deps -f '{{if not .Standard}}{{with .Module}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cmd/datumctl-netbox |
	sort -u |
	while read -r path dir; do
		[ "$path" = "$self" ] && continue
		found=
		for f in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
			[ -f "$f" ] || continue
			mkdir -p "$out/$path"
			cp "$f" "$out/$path/"
			found=1
		done
		if [ -z "$found" ]; then
			echo "no license file found for $path in $dir" >&2
			exit 1
		fi
	done
echo "wrote $(find "$out" -type f | wc -l | tr -d ' ') license files to $out" >&2
