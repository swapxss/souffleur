#!/bin/sh
# Packs plugin/ into build/souffleur-<version>.zip, the archive the marketplace entry points at,
# and prints its sha256 in sha256sum's format. Run scripts/build.sh first.
#
# The zip is reproducible, so the release workflow can rebuild it from the tag and compare its
# hash with the one in .claude-plugin/marketplace.json:
#   1. Contents: the files under plugin/ that git tracks or would track, without tests and their
#      testdata/, editor config and the engine's generated types, plus the four binaries and BUILD
#      from dist/.
#   2. Every entry has the same time (2026-01-01 00:00 UTC) and a fixed mode: 755 for
#      directories, launch.sh and the binaries, 644 for everything else.
#   3. Entries are sorted bytewise, and zip -X leaves out uid, gid and extended timestamps.
# Info-ZIP keeps the Unix modes, and Claude Code applies them (mode & 0755) when it extracts.

set -eu
cd "$(dirname "$0")/.."

die() {
	echo "package.sh: $*" >&2
	exit 1
}

command -v zip >/dev/null 2>&1 || die "zip (Info-ZIP) is not installed"
version=$(sed -n 's/^  "version": "\([^"]*\)",$/\1/p' plugin/.claude-plugin/plugin.json)
[ -n "$version" ] || die "no version line in plugin/.claude-plugin/plugin.json"
work=$(mktemp -d "${TMPDIR:-/tmp}/souffleur-package.XXXXXX")
trap 'rm -rf "$work"' EXIT
stage=$work/root
mkdir "$stage"

# put <path under plugin/>: copy one file into the staging tree.
put() {
	mkdir -p "$stage/$(dirname "$1")"
	cp "plugin/$1" "$stage/$1"
}

git ls-files --cached --others --exclude-standard -- plugin >"$work/list" || die "git ls-files failed"
while IFS= read -r path; do
	rel=${path#plugin/}
	case $rel in
	*.test.ts | testdata/* | */testdata/* | tsconfig.json | .gitignore | */.gitignore | dist/* | .claude-plugin/types/*) continue ;;
	esac
	# A tracked file deleted from the working tree is listed but not there.
	if [ -f "plugin/$rel" ]; then
		put "$rel"
	fi
done <"$work/list"
for f in BUILD souffleur-darwin-arm64 souffleur-darwin-amd64 souffleur-linux-arm64 souffleur-linux-amd64; do
	[ -f "plugin/dist/$f" ] || die "plugin/dist/$f is missing: run scripts/build.sh first"
	put "dist/$f"
done

find "$stage" -type d -exec chmod 755 {} +
find "$stage" -type f -exec chmod 644 {} +
chmod 755 "$stage/launch.sh" "$stage"/dist/souffleur-*
# Zip stores local time; UTC makes the stored time the same on every machine.
TZ=UTC
export TZ
find "$stage" -exec touch -t 202601010000 {} +

mkdir -p build
out=build/souffleur-$version.zip
# zip adds to an archive that exists, so start from none.
rm -f "$out"
abs=$PWD/$out
(
	cd "$stage"
	find . ! -name . | sed 's|^\./||' | LC_ALL=C sort | zip -X -q -@ "$abs"
) || die "zip failed"

if command -v sha256sum >/dev/null 2>&1; then
	sum=$(sha256sum "$out" | cut -d' ' -f1)
else
	sum=$(shasum -a 256 "$out" | cut -d' ' -f1)
fi
printf '%s  %s\n' "$sum" "$out"
