#!/bin/sh
# Prepares release <version>: sets it in plugin/.claude-plugin/plugin.json, builds, packages,
# and points the marketplace entry in .claude-plugin/marketplace.json at the zip the release
# workflow will attach to tag v<version>, with the zip's sha256 and the version.
#
# Committing, tagging and pushing stay with the person; the commands are printed at the end.
# The release workflow rebuilds the zip from the tag and fails unless its sha256 is the one
# written here, so everything that goes into the zip must be committed as it is now: the script
# refuses uncommitted Go code and any change under plugin/ other than the version it sets.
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
[ -z "$(git --no-optional-locks status --porcelain -- go.mod go.sum cmd internal)" ] ||
	die "the Go code has uncommitted changes; commit them first (the build names their commit)"
others=$(git --no-optional-locks status --porcelain -- plugin | grep -v " $manifest\$" || true)
[ -z "$others" ] || die "plugin/ has changes besides $manifest; commit them first:
$others"

# set_key <file> <key> <value>: replaces the value of the one "key": "..." pair in file. Both
# files hold each of these keys once, so a second match means the file changed shape.
set_key() {
	n=$(grep -c "\"$2\": \"[^\"]*\"" "$1" || true)
	[ "$n" = 1 ] || die "$1 has $n lines with \"$2\"; expected exactly one"
	sed "s|\"$2\": \"[^\"]*\"|\"$2\": \"$3\"|" "$1" >"$1.tmp" && mv "$1.tmp" "$1"
}

set_key "$manifest" version "$version"
SOUFFLEUR_RELEASE=1 sh scripts/build.sh
line=$(sh scripts/package.sh)
sum=${line%% *}
zip=${line#*  }
printf '%s\n' "$sum" | grep -Eq '^[0-9a-f]{64}$' || die "package.sh printed no sha256: $line"
set_key "$market" version "$version"
set_key "$market" url "$url"
set_key "$market" sha256 "$sum"

branch=$(git rev-parse --abbrev-ref HEAD)
cat <<EOF

Release $tag is ready to commit.
  $manifest: version $version
  $market: version $version, sha256 $sum,
    url $url
  $zip stays uncommitted: the release workflow builds its own and compares.

Next:
  git add $manifest $market
  git commit -m "Release $tag"
  git tag $tag
  git push origin $tag
      The release workflow rebuilds the zip from the tag, checks its sha256 against
      $market and attaches it to the GitHub release $tag.
  git push origin $branch
      Once the zip is attached: installs and updates read $market from the default branch.
EOF
