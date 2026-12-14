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

# Without CLAUDE_PLUGIN_DATA the builds go under the config directory, found as
# internal/config.Dir finds it: SOUFFLEUR_DIR only when absolute (a leading ~/ expanded against
# HOME), since a relative one would land in whatever project the session runs in.
conf=${SOUFFLEUR_DIR:-}
# The tilde is matched as text: it is the value as Claude Code settings pass it, unexpanded.
# shellcheck disable=SC2088
case $conf in
"~/"*) [ -n "${HOME:-}" ] && conf=$HOME/${conf#"~/"} ;;
esac
case $conf in
/*) ;;
*) conf=${HOME:+$HOME/.claude/souffleur} ;;
esac
if [ -n "${CLAUDE_PLUGIN_DATA:-}" ]; then
	base=$CLAUDE_PLUGIN_DATA
elif [ -n "$conf" ]; then
	base=$conf/bin
else
	exit 0
fi

dir=$base/$build
bin=$dir/souffleur

# Where this build's directory belongs, a launch that lost a race with another session's prune
# could once leave an empty file, which made every later launch of this build fail. Remove one.
if [ ! -d "$dir" ] && { [ -e "$dir" ] || [ -L "$dir" ]; }; then
	rm -f "$dir" || exit 0
fi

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
# may still be using it. The running build is never a candidate, whatever the clock did to the
# others' times. Touching it keeps it newest for the other builds' launches; -c because another
# session's prune may have removed the directory since the copy, and a touch without -c would
# then create an empty file in its place.
touch -c "$dir"
kept=0
# ls is the portable way to sort by time; the names it lists are builds or are skipped. /bin/ls
# because PATH may hold an ls that takes other options.
# shellcheck disable=SC2012
/bin/ls -1t "$base" | while IFS= read -r name; do
	case $name in
	"$build") continue ;;
	*+*) ;;
	*) continue ;;
	esac
	[ -d "$base/$name" ] || continue
	kept=$((kept + 1))
	[ "$kept" -le 1 ] && continue
	rm -rf "${base:?}/$name"
done

"$bin" hook
exit 0
