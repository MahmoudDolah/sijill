#!/usr/bin/env bash
# Builds the release archives into $OUT (default dist/): one per platform,
# each holding the sijill binary, LICENSE, README.md, CHANGELOG.md and
# SKILL.md, plus SHA256SUMS. The output is reproducible: the same commit
# and Go toolchain give byte-identical files (no cgo, -trimpath, no build
# id, archive entries with fixed owners, sorted order and fixed mtimes).
#
# Usage: scripts/dist.sh VERSION [OUT]
set -euo pipefail

version=${1:?usage: scripts/dist.sh VERSION [OUT]}
out=${2:-dist}
platforms=${PLATFORMS:-"linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"}
# Archive mtimes: the commit time, so a rebuild of the same commit matches.
epoch=${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct)}
ldflags="-s -w -buildid= -X github.com/MahmoudDolah/sijill.Version=${version}"

rm -rf "$out"
mkdir -p "$out"
out=$(cd "$out" && pwd) # absolute, since the archive steps change directory
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

for p in $platforms; do
	os=${p%/*}
	arch=${p#*/}
	name="sijill_${version}_${os}_${arch}"
	dir="$work/$name"
	mkdir -p "$dir"
	exe=sijill
	[ "$os" = windows ] && exe=sijill.exe
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -buildvcs=false -ldflags "$ldflags" -o "$dir/$exe" ./cmd/sijill
	cp LICENSE README.md CHANGELOG.md SKILL.md "$dir/"
	# Fixed permissions and mtimes on every entry, so archives do not depend on the checkout.
	chmod 0644 "$dir"/*
	chmod 0755 "$dir/$exe" "$dir"
	find "$dir" -exec touch -h -d "@$epoch" {} +
	if [ "$os" = windows ]; then
		# -X drops extra attributes (uid/gid, access times); -D drops directory entries.
		# Files are listed in sorted order: zip -r would add them in the order the
		# filesystem lists the directory, which differs between machines.
		(cd "$work" && find "$name" -type f | LC_ALL=C sort | TZ=UTC zip -q -X -D "$out/$name.zip" -@)
	else
		tar --sort=name --owner=0 --group=0 --numeric-owner --mtime="@$epoch" \
			-C "$work" -cf - "$name" | gzip -n -9 >"$out/$name.tar.gz"
	fi
done

(cd "$out" && sha256sum -- *.tar.gz *.zip >SHA256SUMS)
echo "built $(ls "$out" | wc -l) files in $out for $version"
