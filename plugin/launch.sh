#!/bin/sh
# Started by the plugin's SessionStart hook: sh "${CLAUDE_PLUGIN_ROOT}/launch.sh".
# docs/design.md, "The hook", is the contract.
#
# A SessionStart hook's stdout becomes model context and a non-zero exit shows up as a hook
# error, so this script prints nothing and always exits 0. It copies this platform's binary out
# of the plugin, whose directory moves on every update, to a directory named after the build,
# then runs it with the hook input on stdin.

exec >/dev/null 2>&1

case $0 in
*/*) root=${0%/*} ;;
*) root=. ;;
esac

case $(uname -s) in
Darwin) os=darwin ;;
Linux) os=linux ;;
*) exit 0 ;;
esac
case $(uname -m) in
arm64 | aarch64) arch=arm64 ;;
x86_64 | amd64) arch=amd64 ;;
*) exit 0 ;;
esac

src=$root/dist/souffleur-$os-$arch
[ -f "$src" ] || exit 0

# The build names a directory, so it must be one plain name.
build=
read -r build <"$root/dist/BUILD" || [ -n "$build" ] || exit 0
case $build in
'' | . | .. | *[!A-Za-z0-9._+-]*) exit 0 ;;
esac

if [ -n "${CLAUDE_PLUGIN_DATA:-}" ]; then
	base=$CLAUDE_PLUGIN_DATA
elif [ -n "${SOUFFLEUR_DIR:-}" ]; then
	base=$SOUFFLEUR_DIR/bin
elif [ -n "${HOME:-}" ]; then
	base=$HOME/.claude/souffleur/bin
else
	exit 0
fi

dir=$base/$build
bin=$dir/souffleur

# Copy through a temporary name so that a session starting at the same moment never runs a
# half-written file.
if ! cmp -s "$src" "$bin"; then
	mkdir -p "$dir" || exit 0
	tmp=$dir/.souffleur.$$
	if ! { cp "$src" "$tmp" && chmod 755 "$tmp" && mv -f "$tmp" "$bin"; }; then
		rm -f "$tmp"
		exit 0
	fi
fi
chmod 755 "$bin" || exit 0

# Keep the running build and the newest other one; a session started just before an update
# may still be using it. The current one is touched so that it sorts first.
touch "$dir"
kept=0
# ls is the portable way to sort by time; the names it lists are builds or are skipped. /bin/ls
# because PATH may hold an ls that takes other options.
# shellcheck disable=SC2012
/bin/ls -1t "$base" | while IFS= read -r name; do
	case $name in
	*+*) ;;
	*) continue ;;
	esac
	[ -d "$base/$name" ] || continue
	kept=$((kept + 1))
	[ "$kept" -le 2 ] && continue
	rm -rf "${base:?}/$name"
done

"$bin" hook
exit 0
