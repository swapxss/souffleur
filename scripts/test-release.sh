#!/bin/sh
# Tests scripts/release.sh in a scratch git repository whose build.sh and package.sh are quick
# stand-ins: package.sh hashes what the zip would hold, so the sha256 release.sh writes shows
# exactly which files reached it. No Go toolchain and no zip are needed.
#
# Usage: scripts/test-release.sh   (exits non-zero when a check fails)

set -u

here=$(cd "$(dirname "$0")" && pwd)
release=$here/release.sh
work=$(mktemp -d "${TMPDIR:-/tmp}/souffleur-release-test.XXXXXX") || exit 1
trap 'rm -rf "$work"' EXIT

checks=0
fails=0

# expect <description> <command...>
expect() {
	what=$1
	shift
	checks=$((checks + 1))
	if "$@"; then
		printf 'ok    %s\n' "$what"
	else
		printf 'FAIL  %s\n' "$what"
		fails=$((fails + 1))
	fi
}

same() { [ "$1" = "$2" ]; }
contains() { grep -q -- "$2" "$1"; }
g() { git -C "$repo" -c user.name=test -c user.email=test@example.invalid "$@"; }

repo=$work/repo
mkdir -p "$repo/scripts" "$repo/plugin/.claude-plugin" "$repo/plugin/hooks" "$repo/.claude-plugin"
cp "$release" "$repo/scripts/release.sh"
cat >"$repo/plugin/.claude-plugin/plugin.json" <<'EOF'
{
  "name": "souffleur",
  "version": "0.1.0",
  "description": "test"
}
EOF
cat >"$repo/.claude-plugin/marketplace.json" <<'EOF'
{
  "plugins": [
    {
      "name": "souffleur",
      "version": "0.1.0",
      "source": {
        "url": "https://example.invalid/old.zip",
        "sha256": "0000000000000000000000000000000000000000000000000000000000000000"
      }
    }
  ]
}
EOF
printf 'export const x = 1\n' >"$repo/plugin/hooks/register.ts"
cat >"$repo/scripts/build.sh" <<'EOF'
#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
mkdir -p plugin/dist
echo "build one" >plugin/dist/BUILD
EOF
# The hash covers every file under plugin/, the way the real zip holds them, plus a tag that
# stands for package.sh's own settings (times, modes).
cat >"$repo/scripts/package.sh" <<'EOF'
#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
version=$(sed -n 's/^  "version": "\([^"]*\)",$/\1/p' plugin/.claude-plugin/plugin.json)
mkdir -p build
out=build/souffleur-$version.zip
{ echo "settings one"; find plugin -type f | LC_ALL=C sort | while IFS= read -r f; do echo "$f"; cat "$f"; done; } >"$out"
if command -v sha256sum >/dev/null 2>&1; then sum=$(sha256sum "$out" | cut -d' ' -f1); else sum=$(shasum -a 256 "$out" | cut -d' ' -f1); fi
printf '%s  %s\n' "$sum" "$out"
EOF
g init -q
g add -A
g commit -q -m "base"

# What the release workflow computes from a commit: build and package a clean checkout of it.
rebuild() {
	rm -rf "$work/ci"
	git clone -q "$repo" "$work/ci"
	git -C "$work/ci" checkout -q "$1"
	(cd "$work/ci" && sh scripts/build.sh && sh scripts/package.sh) | cut -d' ' -f1
}
written() { sed -n 's/.*"sha256": "\([0-9a-f]*\)".*/\1/p' "$repo/.claude-plugin/marketplace.json"; }

echo "# uncommitted and untracked files never reach the zip"
# Each of these changed the zip of the earlier release.sh, which built in the working tree.
sed 's/settings one/settings two/' "$repo/scripts/package.sh" >"$work/p" && cat "$work/p" >"$repo/scripts/package.sh"
sed 's/build one/build two/' "$repo/scripts/build.sh" >"$work/b" && cat "$work/b" >"$repo/scripts/build.sh"
printf 'export const x = 2\n' >"$repo/plugin/hooks/register.ts"
printf 'stray\n' >"$repo/plugin/stray.txt"
if (cd "$repo" && sh scripts/release.sh 0.1.1) >"$work/out" 2>&1; then status=0; else status=$?; fi
expect "release.sh succeeds" same "$status" 0
expect "it says which uncommitted changes stay out" contains "$work/out" "Not in this release"
expect "it sets the version in plugin.json" contains "$repo/plugin/.claude-plugin/plugin.json" '"version": "0.1.1"'
expect "it points the marketplace at the tag's zip" contains "$repo/.claude-plugin/marketplace.json" 'releases/download/v0.1.1/souffleur-0.1.1.zip'
expect "it leaves no worktree behind" same "$(git -C "$repo" worktree list | wc -l | tr -d ' ')" 1
expect "the working tree keeps its own edits" contains "$repo/plugin/hooks/register.ts" 'x = 2'
g add plugin/.claude-plugin/plugin.json .claude-plugin/marketplace.json
g commit -q -m "Release v0.1.1"
expect "the sha256 it wrote is the one the tagged commit rebuilds" same "$(written)" "$(rebuild HEAD)"

echo "# refusals"
g checkout -q -- scripts plugin/hooks
rm -f "$repo/plugin/stray.txt"
printf 'staged\n' >"$repo/notes.txt"
g add notes.txt
if (cd "$repo" && sh scripts/release.sh 0.1.2) >"$work/out" 2>&1; then status=0; else status=$?; fi
expect "refuses while something is staged" same "$status" 1
expect "and says why" contains "$work/out" 'staged changes'
g reset -q notes.txt
printf '\n' >>"$repo/.claude-plugin/marketplace.json"
if (cd "$repo" && sh scripts/release.sh 0.1.2) >"$work/out" 2>&1; then status=0; else status=$?; fi
expect "refuses an edit of its own to marketplace.json" same "$status" 1
g checkout -q -- .claude-plugin/marketplace.json
g tag v0.1.2
if (cd "$repo" && sh scripts/release.sh 0.1.2) >"$work/out" 2>&1; then status=0; else status=$?; fi
expect "refuses a tag that exists" contains "$work/out" 'tag v0.1.2 already exists'

echo "# a failed package leaves the working tree as it was"
printf '#!/bin/sh\nexit 1\n' >"$repo/scripts/package.sh"
g commit -q -am "broken package.sh"
if (cd "$repo" && sh scripts/release.sh 0.1.3) >"$work/out" 2>&1; then status=0; else status=$?; fi
expect "fails" same "$status" 1
expect "leaves no worktree behind" same "$(git -C "$repo" worktree list | wc -l | tr -d ' ')" 1
expect "changes neither plugin.json nor marketplace.json" same "$(git -C "$repo" status --porcelain --untracked-files=no)" ""

echo
echo "$((checks - fails)) of $checks checks passed"
[ "$fails" -eq 0 ]
