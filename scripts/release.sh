#!/bin/sh
# Prepares release <version>: builds and packages the plugin in a clean git worktree of HEAD with
# that version set, then sets the version in plugin/.claude-plugin/plugin.json and points the
# marketplace entry in .claude-plugin/marketplace.json at the zip the release workflow will
# attach to tag v<version>, with the zip's sha256.
#
# Committing, tagging and pushing stay with the person; the commands are printed at the end.
# The release workflow rebuilds the zip from the tag and fails unless its sha256 is the one
# written here. The tag will hold HEAD plus the two files this script changes, and the worktree
# holds exactly that, so no uncommitted or untracked file of the working tree can change the
# zip. Two things would still make the tag differ from the worktree, and the script refuses
# them: anything staged (the release commit would carry it), and edits of its own to either of
# the two files it changes.
#
# Usage: scripts/release.sh <version>      for example scripts/release.sh 0.1.1

set -eu
cd "$(dirname "$0")/.."

die() {
	echo "release.sh: $*" >&2
	exit 1
}

[ $# -eq 1 ] || die "usage: scripts/release.sh <version>"
version=$1
printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$' ||
	die "$version is not a version such as 0.1.1 or 0.2.0-rc.1"

repo=https://github.com/swapxss/souffleur--claude-code-prompt
manifest=plugin/.claude-plugin/plugin.json
market=.claude-plugin/marketplace.json
tag=v$version
url=$repo/releases/download/$tag/souffleur-$version.zip

git rev-parse --git-dir >/dev/null 2>&1 || die "not inside the git repository"
if git rev-parse -q --verify "refs/tags/$tag" >/dev/null; then
	die "tag $tag already exists"
fi
git --no-optional-locks diff --cached --quiet ||
	die "the index has staged changes, which the release commit would carry; commit or unstage them first"
[ -z "$(git --no-optional-locks status --porcelain -- "$manifest" "$market")" ] ||
	die "$manifest or $market has uncommitted changes; commit or discard them first"
left=$(git --no-optional-locks status --porcelain --untracked-files=no)

# set_key <file> <key> <value>: replaces the value of the one "key": "..." pair in file. Both
# files hold each of these keys once, so a second match means the file changed shape.
set_key() {
	n=$(grep -c "\"$2\": \"[^\"]*\"" "$1" || true)
	[ "$n" = 1 ] || die "$1 has $n lines with \"$2\"; expected exactly one"
	sed "s|\"$2\": \"[^\"]*\"|\"$2\": \"$3\"|" "$1" >"$1.tmp" && mv "$1.tmp" "$1"
}

work=$(mktemp -d "${TMPDIR:-/tmp}/souffleur-release.XXXXXX")
tree=$work/tree
# The worktree goes with the temporary directory, and git forgets it, however the script ends.
trap 'git worktree remove --force "$tree" >/dev/null 2>&1; rm -rf "$work"; git worktree prune >/dev/null 2>&1' EXIT
trap 'exit 1' HUP INT TERM
git worktree add --detach --quiet "$tree" HEAD || die "git worktree add failed"

set_key "$tree/$manifest" version "$version"
(cd "$tree" && SOUFFLEUR_RELEASE=1 sh scripts/build.sh) || die "build.sh failed"
line=$(cd "$tree" && sh scripts/package.sh) || die "package.sh failed"
sum=${line%% *}
zip=${line#*  }
printf '%s\n' "$sum" | grep -Eq '^[0-9a-f]{64}$' || die "package.sh printed no sha256: $line"
# A copy to look at; the release workflow builds and attaches its own.
mkdir -p build
cp "$tree/$zip" "$zip"

set_key "$manifest" version "$version"
set_key "$market" version "$version"
set_key "$market" url "$url"
set_key "$market" sha256 "$sum"

branch=$(git rev-parse --abbrev-ref HEAD)
cat <<EOF

Release $tag is ready to commit. It was built from HEAD ($(git rev-parse --short HEAD)) in a clean worktree.
  $manifest: version $version
  $market: version $version, sha256 $sum,
    url $url
  $zip stays uncommitted: the release workflow builds its own and compares.
EOF
if [ -n "$left" ]; then
	cat <<EOF

Not in this release: these uncommitted changes stay out of the zip and out of the tag.
$left
EOF
fi
cat <<EOF

Next:
  git add $manifest $market
  git commit -m "Release $tag"
  git tag $tag
  git push origin $tag
      The release workflow runs the CI checks on the tagged commit, rebuilds the zip from it,
      checks its sha256 against $market and attaches it to the GitHub release $tag.
  git push origin $branch
      Once the zip is attached: installs and updates read $market from the default branch,
      so pushing the branch first would point them at a zip that is not there yet.
EOF
