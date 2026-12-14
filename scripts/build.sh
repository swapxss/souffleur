#!/bin/sh
# Builds souffleur for every platform the plugin ships (darwin and linux, arm64 and amd64) into
# plugin/dist/, and writes the build string to plugin/dist/BUILD for launch.sh.
#
# The build string is <plugin.json version>+<first 7 hex digits of the newest commit that
# changed the Go code>, with -dirty when that code has uncommitted changes. It names the Go
# code's commit rather than HEAD because a release commit only changes versions and hashes:
# scripts/release.sh builds before that commit exists, and the release workflow builds after,
# and both must produce the same bytes.
#
# Go: $GO if set; else go on PATH when it is the version in scripts/go-version; else
# ~/sdk/go<that version>/bin/go; else go on PATH with a warning. With SOUFFLEUR_RELEASE=1 any
# other version is an error, because the release zip has to match the one CI builds.

set -eu
cd "$(dirname "$0")/.."

die() {
	echo "build.sh: $*" >&2
	exit 1
}

want=go$(cat scripts/go-version)
go_version() { "$1" env GOVERSION 2>/dev/null; }

if [ -n "${GO:-}" ]; then
	go=$GO
elif command -v go >/dev/null 2>&1 && [ "$(go_version go)" = "$want" ]; then
	go=go
elif [ -x "$HOME/sdk/$want/bin/go" ]; then
	go=$HOME/sdk/$want/bin/go
elif command -v go >/dev/null 2>&1; then
	go=go
else
	die "no Go toolchain: install $want, or set GO to its go binary"
fi
have=$(go_version "$go") || die "running $go env GOVERSION failed"
if [ "$have" != "$want" ]; then
	if [ "${SOUFFLEUR_RELEASE:-}" = 1 ]; then
		die "$go is $have; a release needs $want (scripts/go-version)"
	fi
	echo "build.sh: warning: $go is $have, not $want; this build will not match the release build" >&2
fi

version=$(sed -n 's/^  "version": "\([^"]*\)",$/\1/p' plugin/.claude-plugin/plugin.json)
[ -n "$version" ] || die "no version line in plugin/.claude-plugin/plugin.json"

# The paths that make up the Go code.
set -- go.mod go.sum cmd internal
commit=$(git log -1 --format=%H -- "$@" 2>/dev/null | cut -c1-7)
[ -n "$commit" ] || die "no commit touches the Go code ($*) yet"
if [ -n "$(git --no-optional-locks status --porcelain -- "$@")" ]; then
	commit=$commit-dirty
fi
build=$version+$commit

rm -rf plugin/dist
mkdir -p plugin/dist
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
	os=${target%/*}
	arch=${target#*/}
	out=plugin/dist/souffleur-$os-$arch
	# -buildvcs=false and an empty -buildid keep the bytes independent of the checkout and
	# the host: only the source, the toolchain and these flags decide them.
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch GOAMD64=v1 GOARM64=v8.0 GOTOOLCHAIN=local GOTELEMETRY=off \
		"$go" build -trimpath -buildvcs=false \
		-ldflags "-s -w -buildid= -X github.com/swapxss/souffleur--claude-code-prompt/internal/build.Version=$build" \
		-o "$out" ./cmd/souffleur || die "go build for $os/$arch failed"
	chmod 755 "$out"
done
printf '%s\n' "$build" >plugin/dist/BUILD
echo "built $build with $have into plugin/dist/"
